package storage

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	bolt "go.etcd.io/bbolt"
)

var bucketQuotaKey = []byte("logical_quota_v1")

type BucketQuota struct {
	LimitBytes int64 `json:"limitBytes"`
	UsedBytes  int64 `json:"usedBytes"`
}

func readBucketQuota(tx *bolt.Tx) (BucketQuota, error) {
	stats := tx.Bucket(statsBucket)
	if stats == nil {
		return BucketQuota{}, nil
	}
	value := stats.Get(bucketQuotaKey)
	if value == nil {
		return BucketQuota{}, nil
	}
	if len(value) != 16 {
		return BucketQuota{}, errors.New("invalid bucket quota record")
	}
	quota := BucketQuota{
		LimitBytes: int64(binary.BigEndian.Uint64(value[:8])),
		UsedBytes:  int64(binary.BigEndian.Uint64(value[8:])),
	}
	if quota.LimitBytes <= 0 || quota.UsedBytes < 0 {
		return BucketQuota{}, errors.New("invalid bucket quota values")
	}
	return quota, nil
}

func writeBucketQuota(tx *bolt.Tx, quota BucketQuota) error {
	stats, err := tx.CreateBucketIfNotExists(statsBucket)
	if err != nil {
		return err
	}
	if quota.LimitBytes == 0 {
		return stats.Delete(bucketQuotaKey)
	}
	var value [16]byte
	binary.BigEndian.PutUint64(value[:8], uint64(quota.LimitBytes))
	binary.BigEndian.PutUint64(value[8:], uint64(quota.UsedBytes))
	return stats.Put(bucketQuotaKey, value[:])
}

func quotaRecordSize(key, value []byte) (int64, error) {
	if value == nil {
		return 0, nil
	}
	_, suffix, found := bytes.Cut(key, []byte{0})
	if !found {
		return 0, errors.New("invalid object metadata key")
	}
	var record usageObjectMeta
	if err := json.Unmarshal(value, &record); err != nil {
		return 0, err
	}
	if record.IsDeleteMarker || (record.VersionID != "" && !bytes.ContainsRune(suffix, '\x00')) {
		return 0, nil // Headers for versioned objects duplicate the version record.
	}
	if record.Size < 0 {
		return 0, errors.New("negative object size in quota accounting")
	}
	return record.Size, nil
}

func scanQuotaBytes(tx *bolt.Tx) (int64, error) {
	var total int64
	err := tx.Bucket(objectsBucket).ForEach(func(key, value []byte) error {
		size, err := quotaRecordSize(key, value)
		if err != nil {
			return err
		}
		if size > math.MaxInt64-total {
			return errors.New("bucket logical size overflows quota accounting")
		}
		total += size
		return nil
	})
	return total, err
}

type quotaRecords struct {
	*bolt.Bucket
	quota BucketQuota
}

func (b *quotaRecords) updateSize(key, value []byte) error {
	if b.quota.LimitBytes == 0 {
		return nil
	}
	old, err := quotaRecordSize(key, b.Get(key))
	if err != nil {
		return err
	}
	next, err := quotaRecordSize(key, value)
	if err != nil {
		return err
	}
	if b.quota.UsedBytes < old || next > math.MaxInt64-(b.quota.UsedBytes-old) {
		return errors.New("invalid quota usage delta")
	}
	b.quota.UsedBytes = b.quota.UsedBytes - old + next
	return nil
}

func (b *quotaRecords) Put(key, value []byte) error {
	if err := b.updateSize(key, value); err != nil {
		return err
	}
	return b.Bucket.Put(key, value)
}

func (b *quotaRecords) Delete(key []byte) error {
	if err := b.updateSize(key, nil); err != nil {
		return err
	}
	return b.Bucket.Delete(key)
}

// updateQuotaObjects ties quota accounting to the exact object records that
// changed. Failed writes roll back metadata, quota, and replication together.
func updateQuotaObjects(db *bolt.DB, mutate func(*bolt.Tx, *quotaRecords) error) error {
	return db.Update(func(tx *bolt.Tx) error {
		quota, err := readBucketQuota(tx)
		if err != nil {
			return err
		}
		objects := &quotaRecords{Bucket: tx.Bucket(objectsBucket), quota: quota}
		if err := mutate(tx, objects); err != nil {
			return err
		}
		if objects.quota.UsedBytes == quota.UsedBytes {
			return nil
		}
		if objects.quota.UsedBytes > quota.UsedBytes && objects.quota.UsedBytes > quota.LimitBytes {
			return &S3Error{Code: "QuotaExceeded", Message: "The bucket's logical storage quota would be exceeded."}
		}
		return writeBucketQuota(tx, objects.quota)
	})
}

func (fs *FilesystemEngine) GetBucketQuota(bucket string) (BucketQuota, error) {
	unlock, err := fs.lockBucketForCommit(bucket)
	if err != nil {
		return BucketQuota{}, err
	}
	defer unlock()
	return fs.metadata.getBucketQuota(bucket)
}

func (fs *FilesystemEngine) SetBucketQuota(bucket string, limit int64) (BucketQuota, error) {
	if limit < 0 {
		return BucketQuota{}, &S3Error{Code: "InvalidArgument", Message: "The quota must be zero or a positive byte count."}
	}
	unlock, err := fs.lockBucketForCommit(bucket)
	if err != nil {
		return BucketQuota{}, err
	}
	defer unlock()
	return fs.metadata.setBucketQuota(bucket, limit)
}

func (m *MetadataStore) getBucketQuota(bucket string) (BucketQuota, error) {
	db, release, err := m.acquireBucketDB(bucket)
	if err != nil {
		return BucketQuota{}, err
	}
	defer release()
	var quota BucketQuota
	err = db.View(func(tx *bolt.Tx) error {
		var err error
		quota, err = readBucketQuota(tx)
		return err
	})
	return quota, err
}

func (m *MetadataStore) setBucketQuota(bucket string, limit int64) (BucketQuota, error) {
	db, release, err := m.acquireBucketDB(bucket)
	if err != nil {
		return BucketQuota{}, err
	}
	defer release()
	quota := BucketQuota{LimitBytes: limit}
	err = db.Update(func(tx *bolt.Tx) error {
		if limit > 0 {
			var err error
			quota.UsedBytes, err = scanQuotaBytes(tx)
			if err != nil {
				return err
			}
		}
		return writeBucketQuota(tx, quota)
	})
	if err != nil {
		return BucketQuota{}, err
	}
	return quota, nil
}

// Recount configured buckets on startup so a downgrade that wrote data with
// quota-unaware code cannot leave stale counters when Stiva is upgraded again.
func (m *MetadataStore) rebuildBucketQuotas() error {
	buckets, err := m.ListBuckets()
	if err != nil {
		return err
	}
	for _, bucket := range buckets {
		quota, err := m.getBucketQuota(bucket.Name)
		if err != nil {
			return fmt.Errorf("read quota for bucket %q: %w", bucket.Name, err)
		}
		if quota.LimitBytes > 0 {
			if _, err := m.setBucketQuota(bucket.Name, quota.LimitBytes); err != nil {
				return fmt.Errorf("rebuild quota for bucket %q: %w", bucket.Name, err)
			}
		}
	}
	return nil
}
