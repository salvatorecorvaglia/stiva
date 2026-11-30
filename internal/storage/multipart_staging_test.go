package storage

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func requireStagingLimit(t *testing.T, err error) {
	t.Helper()
	var s3Err *S3Error
	if !errors.As(err, &s3Err) || s3Err.Code != "MultipartStagingLimitExceeded" {
		t.Fatalf("got %v, want MultipartStagingLimitExceeded", err)
	}
}

func TestMultipartStagingLimitConcurrentUnknownSizeParts(t *testing.T) {
	engine := setupTestEngine(t)
	engine.SetMetrics(&MetricsTracker{})
	if err := engine.SetMultipartStagingLimit(100_000); err != nil {
		t.Fatal(err)
	}
	const bucket, key = "staging", "nested/parts"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	upload, err := engine.CreateMultipartUpload(ctx, bucket, key, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	const size = 70_000
	for _, number := range []int{1, 2} {
		go func() {
			<-start
			_, err := engine.UploadPart(ctx, bucket, key, upload.UploadID, number, strings.NewReader(strings.Repeat("a", size)), -1)
			results <- err
		}()
	}
	close(start)
	accepted := 0
	for range 2 {
		if err := <-results; err == nil {
			accepted++
		} else {
			requireStagingLimit(t, err)
		}
	}
	if used := atomic.LoadInt64(&engine.Metrics().MultipartStagingBytes); accepted != 1 || used != size {
		t.Fatalf("accepted=%d staged=%d", accepted, used)
	}
	if err := engine.AbortMultipartUpload(bucket, key, upload.UploadID); err != nil {
		t.Fatal(err)
	}
	if used := atomic.LoadInt64(&engine.Metrics().MultipartStagingBytes); used != 0 {
		t.Fatalf("abort of nested path left %d bytes staged", used)
	}
}

func TestMultipartStagingLimitReplacementCompletionAndRestart(t *testing.T) {
	dir := t.TempDir()
	open := func() *FilesystemEngine {
		t.Helper()
		engine, err := NewFilesystemEngine(dir, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		engine.SetMetrics(&MetricsTracker{})
		if err := engine.SetMultipartStagingLimit(12); err != nil {
			_ = engine.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = engine.Close() })
		return engine
	}
	engine := open()
	ctx := t.Context()
	const bucket, key = "staging", "nested/file"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	begin := func(key string) *MultipartUploadInfo {
		t.Helper()
		upload, err := engine.CreateMultipartUpload(ctx, bucket, key, "application/octet-stream")
		if err != nil {
			t.Fatal(err)
		}
		return upload
	}
	send := func(up *MultipartUploadInfo, value string) (*PartInfo, error) {
		return engine.UploadPart(ctx, bucket, up.Key, up.UploadID, 1, strings.NewReader(value), int64(len(value)))
	}
	checkUsed := func(want int64) {
		t.Helper()
		if used := atomic.LoadInt64(&engine.Metrics().MultipartStagingBytes); used != want {
			t.Fatalf("staged=%d want=%d", used, want)
		}
	}
	upload := begin(key)
	first, err := send(upload, "123456")
	if err != nil {
		t.Fatal(err)
	}
	_, err = send(upload, "1234567")
	requireStagingLimit(t, err)
	checkUsed(6)
	listed, err := engine.ListParts(bucket, key, upload.UploadID)
	if err != nil || len(listed) != 1 || listed[0].ETag != first.ETag {
		t.Fatalf("failed replacement changed stored part: %+v, %v", listed, err)
	}
	replacement, err := send(upload, "654321")
	if err != nil {
		t.Fatal(err)
	}
	checkUsed(6)
	filler := begin("filler")
	if _, err := send(filler, "a"); err != nil {
		t.Fatal(err)
	}
	checkUsed(7)
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	engine = open()
	checkUsed(7)
	parts := []CompletePart{{PartNumber: 1, ETag: replacement.ETag}}
	_, err = engine.CompleteMultipartUpload(ctx, bucket, key, upload.UploadID, parts)
	requireStagingLimit(t, err)
	checkUsed(7)
	if err := engine.AbortMultipartUpload(bucket, filler.Key, filler.UploadID); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.CompleteMultipartUpload(ctx, bucket, key, upload.UploadID, parts); err != nil {
		t.Fatalf("completion after freeing staging capacity: %v", err)
	}
	checkUsed(0)
}

func TestMultipartStagingLimitAccountsForEncryptionOverhead(t *testing.T) {
	engine := setupTestEngine(t)
	engine.SetMetrics(&MetricsTracker{})
	if err := engine.SetMultipartStagingLimit(17); err != nil {
		t.Fatal(err)
	}
	const bucket, key = "staging-encrypted", "file"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), SSECContextKey, ssecParamsForKey([]byte(strings.Repeat("k", 32))))
	upload, err := engine.CreateMultipartUpload(ctx, bucket, key, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.UploadPart(ctx, bucket, key, upload.UploadID, 1, strings.NewReader("ab"), 2)
	requireStagingLimit(t, err)
	if used := atomic.LoadInt64(&engine.Metrics().MultipartStagingBytes); used != 0 {
		t.Fatalf("failed encrypted part left %d bytes staged", used)
	}
	if _, err := engine.UploadPart(ctx, bucket, key, upload.UploadID, 1, strings.NewReader("a"), 1); err != nil {
		t.Fatal(err)
	}
	if used := atomic.LoadInt64(&engine.Metrics().MultipartStagingBytes); used != 17 {
		t.Fatalf("encrypted part accounted for %d bytes, want 17", used)
	}
}
