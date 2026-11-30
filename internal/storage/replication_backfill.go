package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"
)

var replicationBackfillKey = []byte("replication_backfill_v1")

const replicationBackfillPageSize = 256

type replicationBackfill struct {
	Destination [sha256.Size]byte `json:"destination"`
	Cursor      []byte            `json:"cursor,omitempty"`
	Done        bool              `json:"done"`
}

// Credentials and signing region can change without selecting a new mirror.
func replicationDestination(cfg *SyncConfig) [sha256.Size]byte {
	return sha256.Sum256([]byte(cfg.Endpoint + "\x00" + cfg.Bucket + "\x00" + cfg.BackfillGeneration))
}

func (fs *FilesystemEngine) seedReplication(ctx context.Context) error {
	buckets, err := fs.metadata.ListBuckets()
	if err != nil {
		return err
	}
	destination := replicationDestination(fs.syncConfig)
	for _, bucket := range buckets {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			select {
			case <-fs.durableStop:
				return context.Canceled
			default:
			}
			done, err := fs.metadata.backfillReplicationPage(ctx, bucket.Name, destination, replicationBackfillPageSize)
			if err != nil {
				return fmt.Errorf("backfill bucket %q: %w", bucket.Name, err)
			}
			if done {
				break
			}
		}
	}
	return nil
}

// The page and its cursor commit together. A mutation before the cursor is
// still represented by the journal while replication is configured.
func (m *MetadataStore) backfillReplicationPage(ctx context.Context, bucket string, destination [sha256.Size]byte, limit int) (bool, error) {
	db, release, err := m.acquireBucketDB(bucket)
	if err != nil {
		return false, err
	}
	defer release()

	var done bool
	err = db.Update(func(tx *bolt.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		stats, err := tx.CreateBucketIfNotExists(statsBucket)
		if err != nil {
			return err
		}
		journal := tx.Bucket(replicationBucket)
		if journal != nil && stats.Get(replicationLegacyObservedKey) == nil {
			var observed [8]byte
			binary.BigEndian.PutUint64(observed[:], uint64(time.Now().Unix()))
			if err := stats.Put(replicationLegacyObservedKey, observed[:]); err != nil {
				return err
			}
		}
		var progress replicationBackfill
		if raw := stats.Get(replicationBackfillKey); raw != nil {
			if err := json.Unmarshal(raw, &progress); err != nil {
				return err
			}
		}
		if progress.Destination != destination {
			progress = replicationBackfill{Destination: destination}
		}
		if progress.Done {
			done = true
			return nil
		}

		prefix := []byte(bucket + "\x00")
		cursor := tx.Bucket(objectsBucket).Cursor()
		key, _ := cursor.Seek(prefix)
		if len(progress.Cursor) != 0 {
			key, _ = cursor.Seek(progress.Cursor)
			if bytes.Equal(key, progress.Cursor) {
				key, _ = cursor.Next()
			}
		}
		for scanned := 0; scanned < limit && bytes.HasPrefix(key, prefix); scanned++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			progress.Cursor = bytes.Clone(key)
			objectKey := key[len(prefix):]
			// Only the current pointer, including delete markers, describes
			// what should appear at the mirror.
			if !bytes.ContainsRune(objectKey, '\x00') {
				if journal == nil || journal.Get(objectKey) == nil {
					if err := m.markReplication(tx, string(objectKey)); err != nil {
						return err
					}
					journal = tx.Bucket(replicationBucket)
				}
			}
			key, _ = cursor.Next()
		}
		done = !bytes.HasPrefix(key, prefix)
		progress.Done = done
		if done {
			progress.Cursor = nil
		}
		data, err := json.Marshal(progress)
		if err != nil {
			return err
		}
		return stats.Put(replicationBackfillKey, data)
	})
	return done, err
}
