package storage

import (
	"errors"
	"strings"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func requireQuotaExceeded(t *testing.T, err error) {
	t.Helper()
	var s3Err *S3Error
	if !errors.As(err, &s3Err) || s3Err.Code != "QuotaExceeded" {
		t.Fatalf("got %v, want QuotaExceeded", err)
	}
}

func TestBucketQuotaSerializesConcurrentPublications(t *testing.T) {
	engine := setupTestEngine(t)
	ctx := t.Context()
	const bucket = "quota-race"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.SetBucketQuota(bucket, 5); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, key := range []string{"a", "b"} {
		go func() {
			<-start
			_, err := engine.PutObject(ctx, bucket, key, strings.NewReader("data"), 4, "text/plain")
			results <- err
		}()
	}
	close(start)
	accepted := 0
	for range 2 {
		if err := <-results; err == nil {
			accepted++
		} else {
			requireQuotaExceeded(t, err)
		}
	}
	quota, err := engine.GetBucketQuota(bucket)
	if err != nil || accepted != 1 || quota != (BucketQuota{LimitBytes: 5, UsedBytes: 4}) {
		t.Fatalf("accepted=%d quota=%+v err=%v", accepted, quota, err)
	}
	usage, err := engine.CollectStorageUsage(ctx)
	if err != nil || usage.Objects != 1 || usage.LogicalBytes != quota.UsedBytes {
		t.Fatalf("unexpected stored usage: %+v, %v", usage, err)
	}
}

func TestBucketQuotaVersionsAndMultipartRetry(t *testing.T) {
	engine := setupTestEngine(t)
	ctx := t.Context()
	const bucket = "quota-versions"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	put := func(key, data string) *ObjectInfo {
		t.Helper()
		info, err := engine.PutObject(ctx, bucket, key, strings.NewReader(data), int64(len(data)), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	assertUsage := func(want int64) {
		t.Helper()
		quota, err := engine.GetBucketQuota(bucket)
		if err != nil || quota.UsedBytes != want {
			t.Fatalf("quota=%+v err=%v want used=%d", quota, err, want)
		}
	}
	put("key", "legacy")
	if _, err := engine.SetBucketQuota(bucket, 4); err != nil {
		t.Fatal(err)
	}
	assertUsage(6)
	put("key", "old")
	assertUsage(3)
	if err := engine.SetBucketVersioning(bucket, "Enabled"); err != nil {
		t.Fatal(err)
	}
	marker, _, err := engine.DeleteObject(bucket, "key", "")
	if err != nil || !marker {
		t.Fatalf("delete marker: %v %v", marker, err)
	}
	assertUsage(3)
	if err := engine.SetBucketVersioning(bucket, "Suspended"); err != nil {
		t.Fatal(err)
	}
	put("key", "four")
	assertUsage(4)
	put("key", "one")
	assertUsage(3)
	upload, err := engine.CreateMultipartUpload(ctx, bucket, "multipart", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	part, err := engine.UploadPart(ctx, bucket, "multipart", upload.UploadID, 1, strings.NewReader("hi"), 2)
	if err != nil {
		t.Fatal(err)
	}
	parts := []CompletePart{{PartNumber: 1, ETag: part.ETag}}
	_, err = engine.CompleteMultipartUpload(ctx, bucket, "multipart", upload.UploadID, parts)
	requireQuotaExceeded(t, err)
	assertUsage(3)
	if _, _, err := engine.DeleteObject(bucket, "key", "null"); err != nil {
		t.Fatal(err)
	}
	assertUsage(0)
	if _, err := engine.CompleteMultipartUpload(ctx, bucket, "multipart", upload.UploadID, parts); err != nil {
		t.Fatalf("retry after releasing quota: %v", err)
	}
	assertUsage(2)
}

func TestBucketQuotaRebuildRepairsStaleUsage(t *testing.T) {
	dir := t.TempDir()
	engine, err := NewFilesystemEngine(dir, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	const bucket = "quota-restart"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := engine.PutObject(ctx, bucket, "existing", strings.NewReader("data"), 4, "text/plain"); err != nil {
		t.Fatal(err)
	}
	// Simulate a bucket modified by a binary unable to update the quota record.
	db, release, err := engine.metadata.acquireBucketDB(bucket)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		return writeBucketQuota(tx, BucketQuota{LimitBytes: 4})
	})
	release()
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFilesystemEngine(dir, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	quota, err := reopened.GetBucketQuota(bucket)
	if err != nil || quota != (BucketQuota{LimitBytes: 4, UsedBytes: 4}) {
		t.Fatalf("restart quota: %+v, %v", quota, err)
	}
	_, err = reopened.PutObject(ctx, bucket, "new", strings.NewReader("x"), 1, "text/plain")
	requireQuotaExceeded(t, err)
}
