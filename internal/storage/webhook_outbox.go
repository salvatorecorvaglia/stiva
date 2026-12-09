package storage

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"
)

var webhookPendingBucket = []byte("webhook-pending")
var webhookFailedBucket = []byte("webhook-failed")
var webhookCountKey = []byte("webhook_count_v1")

type WebhookDelivery struct {
	Payload  WebhookPayload `json:"payload"`
	Attempts int            `json:"attempts"`
	Failure  string         `json:"failure,omitempty"`
}

type webhookOutboxRecord struct {
	WebhookDelivery
	Destination [sha256.Size]byte `json:"destination"`
	NextAttempt int64             `json:"nextAttempt,omitempty"`
}

// ConfigureDurableWebhook selects the durable outbox before serving requests.
func (fs *FilesystemEngine) ConfigureDurableWebhook(limit int) error {
	if limit <= 0 {
		return errors.New("durable webhook outbox limit must be positive")
	}
	parsed, err := url.Parse(fs.webhookURL)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return errors.New("durable webhooks require a valid HTTP or HTTPS destination")
	}
	fs.metadata.webhookOutboxLimit = limit
	fs.metadata.webhookDestination = sha256.Sum256([]byte(fs.webhookURL))
	return nil
}

func countWebhooks(tx *bolt.Tx) (uint64, error) {
	if stats := tx.Bucket(statsBucket); stats != nil {
		if raw := stats.Get(webhookCountKey); raw != nil {
			if len(raw) != 8 {
				return 0, errors.New("invalid webhook outbox count")
			}
			return binary.BigEndian.Uint64(raw), nil
		}
	}
	var count uint64
	for _, key := range [][]byte{webhookPendingBucket, webhookFailedBucket} {
		if b := tx.Bucket(key); b != nil {
			count += uint64(b.Stats().KeyN)
		}
	}
	return count, nil
}

func setWebhookCount(tx *bolt.Tx, count uint64) error {
	stats, err := tx.CreateBucketIfNotExists(statsBucket)
	if err != nil {
		return err
	}
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], count)
	return stats.Put(webhookCountKey, encoded[:])
}

func (m *MetadataStore) enqueueWebhook(tx *bolt.Tx, event string, info *ObjectInfo) error {
	if m.webhookOutboxLimit == 0 {
		return nil
	}
	count, err := countWebhooks(tx)
	if err != nil {
		return err
	}
	if count >= uint64(m.webhookOutboxLimit) {
		return &S3Error{Code: "WebhookOutboxFull", Message: "The durable webhook outbox is full. Retry after events have been delivered."}
	}
	payload := newWebhookPayload(event, info)
	payload.ID = uuid.NewString()
	record := webhookOutboxRecord{
		WebhookDelivery: WebhookDelivery{Payload: payload},
		Destination:     m.webhookDestination,
	}
	pending, err := tx.CreateBucketIfNotExists(webhookPendingBucket)
	if err != nil {
		return err
	}
	if err := storeWebhookRecord(pending, record); err != nil {
		return err
	}
	return setWebhookCount(tx, count+1)
}

func storeWebhookRecord(bucket *bolt.Bucket, record webhookOutboxRecord) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return bucket.Put([]byte(record.Payload.ID), raw)
}

func (fs *FilesystemEngine) StartDurableWebhooks() {
	if fs.metadata.webhookOutboxLimit == 0 {
		return
	}
	fs.webhookMu.Lock()
	defer fs.webhookMu.Unlock()
	if fs.durableWebhookCancel != nil || atomic.LoadInt32(&fs.isWebhookShuttingDown) != 0 {
		return
	}
	ctx, cancel := context.WithCancel(fs.dispatchContext())
	fs.durableWebhookCancel = cancel
	fs.webhookWG.Add(1)
	go func() {
		defer fs.webhookWG.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			if err := fs.deliverWebhookOutbox(ctx, time.Now()); err != nil && ctx.Err() == nil {
				slog.Error("[Webhook] Durable delivery scan failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (fs *FilesystemEngine) deliverWebhookOutbox(ctx context.Context, now time.Time) error {
	buckets, err := fs.metadata.ListBuckets()
	if err != nil {
		return err
	}
	if len(buckets) == 0 {
		return nil
	}
	failures := make([]error, len(buckets))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(len(buckets), 4) {
		workers.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					continue
				}
				name := buckets[i].Name
				if err := fs.deliverWebhookBucket(ctx, name, now); err != nil {
					failures[i] = fmt.Errorf("bucket %q: %w", name, err)
				}
			}
		})
	}
enqueue:
	for i := range buckets {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break enqueue
		}
	}
	close(jobs)
	workers.Wait()
	return errors.Join(append(failures, ctx.Err())...)
}

const webhookDeliveryBatchSize = 32

var errWebhookBatchFull = errors.New("webhook delivery batch full")

func (fs *FilesystemEngine) deliverWebhookBucket(ctx context.Context, bucket string, now time.Time) error {
	db, release, err := fs.metadata.acquireBucketDB(bucket)
	if err != nil {
		return err
	}
	defer release()
	var due []webhookOutboxRecord
	err = db.View(func(tx *bolt.Tx) error {
		pending := tx.Bucket(webhookPendingBucket)
		if pending == nil {
			return nil
		}
		return pending.ForEach(func(_, value []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(due) >= webhookDeliveryBatchSize {
				return errWebhookBatchFull
			}
			var record webhookOutboxRecord
			if err := json.Unmarshal(value, &record); err != nil {
				return err
			}
			if record.NextAttempt <= now.UnixNano() {
				due = append(due, record)
			}
			return nil
		})
	})
	if err != nil && !errors.Is(err, errWebhookBatchFull) {
		return err
	}
	for _, record := range due {
		if err := ctx.Err(); err != nil {
			return err
		}
		delivered := false
		if record.Destination != fs.metadata.webhookDestination {
			record.Failure = "destination changed"
		} else {
			data, err := json.Marshal(record.Payload)
			if err != nil {
				return err
			}
			delivered = fs.deliverWebhook(ctx, fs.webhookURL, data)
			if err := ctx.Err(); err != nil {
				return err // Leave the event pending after ambiguous outcomes.
			}
			record.Attempts++
			if !delivered && record.Attempts >= webhookMaxRetries+1 {
				record.Failure = "delivery attempts exhausted"
			}
		}
		next := now.Add(webhookBaseBackoff << max(record.Attempts-1, 0))
		if err := finishWebhookAttempt(db, record, delivered, next); err != nil {
			return err
		}
		if delivered {
			atomic.AddUint64(&fs.Metrics().WebhookDurableDelivered, 1)
		} else if record.Failure != "" {
			atomic.AddUint64(&fs.Metrics().WebhookDurableFailed, 1)
			slog.Warn("[Webhook] Event moved to the failed queue",
				"bucket", record.Payload.Bucket, "id", record.Payload.ID, "reason", record.Failure)
		}
	}
	return nil
}

func finishWebhookAttempt(db *bolt.DB, record webhookOutboxRecord, delivered bool, next time.Time) error {
	return db.Update(func(tx *bolt.Tx) error {
		pending := tx.Bucket(webhookPendingBucket)
		if pending == nil {
			return errors.New("missing webhook outbox")
		}
		id := []byte(record.Payload.ID)
		if delivered {
			count, err := countWebhooks(tx)
			if err != nil {
				return err
			}
			if count == 0 || pending.Get(id) == nil {
				return errors.New("missing pending webhook")
			}
			if err := pending.Delete(id); err != nil {
				return err
			}
			return setWebhookCount(tx, count-1)
		}
		if record.Failure == "" {
			record.NextAttempt = next.UnixNano()
			return storeWebhookRecord(pending, record)
		}
		failed, err := tx.CreateBucketIfNotExists(webhookFailedBucket)
		if err != nil {
			return err
		}
		record.NextAttempt = 0
		if err := storeWebhookRecord(failed, record); err != nil {
			return err
		}
		return pending.Delete(id)
	})
}
