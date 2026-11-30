package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"
)

var replicationBucket = []byte("replication-pending")
var replicationLegacyObservedKey = []byte("replication_legacy_observed_at")

func pendingSince(value []byte, legacySince int64) (int64, error) {
	switch len(value) {
	case 8:
		return legacySince, nil
	case 16:
		return int64(binary.BigEndian.Uint64(value[8:])), nil
	default:
		return 0, errors.New("invalid replication journal entry")
	}
}

func legacyPendingSince(tx *bolt.Tx, fallback int64) int64 {
	if stats := tx.Bucket(statsBucket); stats != nil {
		if raw := stats.Get(replicationLegacyObservedKey); len(raw) == 8 {
			return int64(binary.BigEndian.Uint64(raw))
		}
	}
	return fallback
}

// markReplication is part of the object's metadata transaction: either both
// commit, or neither does. Revisions prevent an old delivery clearing new work.
func (m *MetadataStore) markReplication(tx *bolt.Tx, key string) error {
	if !m.replication {
		// A change made while replication is disabled is not journaled.
		// Invalidate a previous checkpoint so reenabling scans current state.
		if stats := tx.Bucket(statsBucket); stats != nil && stats.Get(replicationBackfillKey) != nil {
			return stats.Delete(replicationBackfillKey)
		}
		return nil
	}
	b := tx.Bucket(replicationBucket)
	if b == nil {
		var err error
		b, err = tx.CreateBucketIfNotExists(replicationBucket)
		if err != nil {
			return err
		}
	}
	seq, err := b.NextSequence()
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	since := now
	if pending := b.Get([]byte(key)); pending != nil {
		since, err = pendingSince(pending, legacyPendingSince(tx, now))
		if err != nil {
			return err
		}
	}
	var revision [16]byte
	binary.BigEndian.PutUint64(revision[:8], seq)
	binary.BigEndian.PutUint64(revision[8:], uint64(since))
	return b.Put([]byte(key), revision[:])
}

type pendingReplica struct {
	key      string
	revision []byte
}

// StartDurableReplication must be called before serving requests. It selects
// the durable reconciler in place of the best-effort channel dispatcher.
func (fs *FilesystemEngine) StartDurableReplication() {
	if fs.syncConfig == nil {
		return
	}
	fs.durableOnce.Do(func() {
		fs.durableReplication = true
		fs.durableStop = make(chan struct{})
		fs.syncWG.Add(1)
		go func() {
			defer fs.syncWG.Done()
			// The saved cursor avoids repeating earlier backfill pages.
			// Existing revisions keep their enqueue time.
			seeded := false
			timer := time.NewTicker(5 * time.Second)
			defer timer.Stop()
			for {
				select {
				case <-fs.durableStop:
					return
				default:
				}
				if !seeded {
					if err := fs.seedReplication(fs.dispatchContext()); err != nil {
						if errors.Is(err, context.Canceled) {
							return
						}
						slog.Error("[Sync] Backfill failed; retrying next scan", "error", err)
						fs.Metrics().IncSyncFailure()
					} else {
						seeded = true
					}
				}
				if err := fs.reconcilePending(fs.dispatchContext()); err != nil {
					slog.Error("[Sync] Reconciliation failed", "error", err)
					fs.Metrics().IncSyncFailure()
				}
				select {
				case <-fs.durableStop:
					return
				case <-timer.C:
				}
			}
		}()
	})
}

func (fs *FilesystemEngine) reconcilePending(ctx context.Context) error {
	buckets, err := fs.metadata.ListBuckets()
	if err != nil {
		return err
	}
	var total, oldest int64
	scannedAt := time.Now().Unix()
	for _, bucket := range buckets {
		db, release, err := fs.metadata.acquireBucketDB(bucket.Name)
		if err != nil {
			return err
		}
		err = db.View(func(tx *bolt.Tx) error {
			b := tx.Bucket(replicationBucket)
			if b == nil {
				return nil
			}
			legacy := legacyPendingSince(tx, scannedAt)
			return b.ForEach(func(_, value []byte) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				since, err := pendingSince(value, legacy)
				if err != nil {
					return err
				}
				total++
				if oldest == 0 || since < oldest {
					oldest = since
				}
				return nil
			})
		})
		release()
		if err != nil {
			return err
		}
	}
	atomic.StoreInt64(&fs.Metrics().SyncPending, total)
	atomic.StoreInt64(&fs.Metrics().SyncOldestPending, oldest)
	for _, bucket := range buckets {
		var after []byte
		for {
			select {
			case <-fs.durableStop:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			db, release, err := fs.metadata.acquireBucketDB(bucket.Name)
			if err != nil {
				return err
			}
			var batch []pendingReplica
			err = db.View(func(tx *bolt.Tx) error {
				b := tx.Bucket(replicationBucket)
				if b == nil {
					return nil
				}
				c := b.Cursor()
				k, v := c.First()
				if after != nil {
					k, v = c.Seek(after)
					if bytes.Equal(k, after) {
						k, v = c.Next()
					}
				}
				for ; k != nil && len(batch) < 100; k, v = c.Next() {
					batch = append(batch, pendingReplica{string(k), bytes.Clone(v)})
				}
				return nil
			})
			release()
			if err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			// Each page contains distinct keys. Bounded workers overlap remote
			// latency while the next page waits, preserving per-key ordering.
			jobs := make(chan pendingReplica)
			var workers sync.WaitGroup
			for range 4 {
				workers.Add(1)
				go func() {
					defer workers.Done()
					for item := range jobs {
						if err := fs.deliverPending(ctx, bucket.Name, item); err != nil {
							fs.Metrics().IncSyncFailure()
							slog.Error("[Sync] Pending object retained for retry", "bucket", bucket.Name, "key", item.key, "error", err)
						}
					}
				}()
			}
			for _, item := range batch {
				select {
				case jobs <- item:
				case <-ctx.Done():
				}
				if ctx.Err() != nil {
					break
				}
			}
			close(jobs)
			workers.Wait()
			if ctx.Err() != nil {
				return ctx.Err()
			}

			after = []byte(batch[len(batch)-1].key)
		}
	}
	atomic.StoreInt64(&fs.Metrics().SyncLastScan, time.Now().Unix())
	return nil
}

func (fs *FilesystemEngine) deliverPending(ctx context.Context, bucket string, item pendingReplica) error {
	db, release, err := fs.metadata.acquireBucketDB(bucket)
	if err != nil {
		return err
	}
	defer release()
	op := "DELETE"
	unlock := fs.lockObjectKey(bucket, item.key)
	err = db.View(func(tx *bolt.Tx) error {
		data := tx.Bucket(objectsBucket).Get(objectMetaKey(bucket, item.key))
		if data == nil {
			return nil
		}
		var info ObjectInfo
		if err := json.Unmarshal(data, &info); err != nil {
			return err
		}
		if !info.IsDeleteMarker {
			op = "PUT"
		}
		return nil
	})
	if err != nil {
		unlock()
		return err
	}
	req, err := prepareSyncRequest(ctx, fs, fs.syncConfig, bucket, item.key, op)
	unlock()
	skipped := errors.Is(err, errSkipSSEC)
	if err != nil && !skipped {
		return err
	}
	if !skipped {
		if err := sendSyncRequest(fs.syncClient, fs.syncConfig, req); err != nil {
			if ctx.Err() == nil {
				atomic.AddUint64(&fs.Metrics().SyncRemoteFailures, 1)
			}
			return err
		}
	}
	acknowledged := false
	if err := db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(replicationBucket)
		if b == nil {
			return errors.New("replication journal missing")
		}
		if bytes.Equal(b.Get([]byte(item.key)), item.revision) {
			acknowledged = true
			return b.Delete([]byte(item.key))
		}
		return nil
	}); err != nil {
		return err
	}
	if skipped {
		if acknowledged {
			atomic.AddUint64(&fs.Metrics().SyncSSECSkipped, 1)
			slog.Warn("[Sync] SSE-C revision excluded; mirror may be stale", "bucket", bucket, "key", item.key)
		}
		return nil
	}
	atomic.StoreInt64(&fs.Metrics().SyncLastSuccess, time.Now().Unix())
	return nil
}

// CheckReady tests database reads and durable writes on the storage volume.
func (fs *FilesystemEngine) CheckReady() error {
	fs.readyMu.Lock()
	defer fs.readyMu.Unlock()
	if time.Since(fs.readyAt) < time.Second {
		return fs.readyErr
	}
	fs.readyErr = fs.checkReady()
	fs.readyAt = time.Now()
	return fs.readyErr
}

func (fs *FilesystemEngine) checkReady() error {
	if _, err := fs.metadata.ListBuckets(); err != nil {
		return fmt.Errorf("metadata unavailable: %w", err)
	}
	return fs.probeDisk()
}
