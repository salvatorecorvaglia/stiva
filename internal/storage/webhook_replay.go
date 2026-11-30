package storage

import (
	"bytes"
	"encoding/json"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"
)

const MaxFailedWebhookPageSize = 100

func (fs *FilesystemEngine) ListFailedWebhooks(bucket, after string, limit int) ([]WebhookDelivery, string, error) {
	if after != "" {
		cursor, err := uuid.Parse(after)
		if err != nil {
			return nil, "", &S3Error{Code: "InvalidArgument", Message: "Invalid webhook cursor."}
		}
		after = cursor.String()
	}
	if limit < 1 || limit > MaxFailedWebhookPageSize {
		limit = MaxFailedWebhookPageSize
	}
	unlock, err := fs.lockBucketForCommit(bucket)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	db, release, err := fs.metadata.acquireBucketDB(bucket)
	if err != nil {
		return nil, "", err
	}
	defer release()

	items := []WebhookDelivery{}
	var next string
	err = db.View(func(tx *bolt.Tx) error {
		failed := tx.Bucket(webhookFailedBucket)
		if failed == nil {
			return nil
		}
		cursor := failed.Cursor()
		key, value := cursor.Seek([]byte(after))
		if after != "" && bytes.Equal(key, []byte(after)) {
			key, value = cursor.Next()
		}
		for ; key != nil; key, value = cursor.Next() {
			if len(items) == limit {
				next = items[len(items)-1].Payload.ID
				break
			}
			var record webhookOutboxRecord
			if err := json.Unmarshal(value, &record); err != nil {
				return err
			}
			items = append(items, record.WebhookDelivery)
		}
		return nil
	})
	return items, next, err
}

func (fs *FilesystemEngine) ReplayFailedWebhook(bucket, id string, retarget bool) error {
	eventID, err := uuid.Parse(id)
	if err != nil {
		return &S3Error{Code: "InvalidArgument", Message: "A valid webhook event ID is required."}
	}
	id = eventID.String()
	if fs.metadata.webhookOutboxLimit == 0 {
		return &S3Error{Code: "InvalidRequest", Message: "Durable webhooks are disabled."}
	}
	unlock, err := fs.lockBucketForCommit(bucket)
	if err != nil {
		return err
	}
	defer unlock()
	db, release, err := fs.metadata.acquireBucketDB(bucket)
	if err != nil {
		return err
	}
	defer release()

	return db.Update(func(tx *bolt.Tx) error {
		failed := tx.Bucket(webhookFailedBucket)
		var raw []byte
		if failed != nil {
			raw = failed.Get([]byte(id))
		}
		if raw == nil {
			return &S3Error{Code: "NoSuchWebhook", Message: "The failed webhook event does not exist."}
		}
		var record webhookOutboxRecord
		if err := json.Unmarshal(raw, &record); err != nil {
			return err
		}
		if record.Destination != fs.metadata.webhookDestination && !retarget {
			return &S3Error{Code: "InvalidRequest", Message: "The destination changed. Set retarget to replay to the current URL."}
		}
		pending, err := tx.CreateBucketIfNotExists(webhookPendingBucket)
		if err != nil {
			return err
		}
		record.Destination = fs.metadata.webhookDestination
		record.Attempts, record.Failure, record.NextAttempt = 0, "", 0
		if err := storeWebhookRecord(pending, record); err != nil {
			return err
		}
		return failed.Delete([]byte(id))
	})
}
