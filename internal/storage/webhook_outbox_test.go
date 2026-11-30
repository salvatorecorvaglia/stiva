package storage

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDurableWebhookRetriesSameIDAfterRestart(t *testing.T) {
	type received struct {
		payload   WebhookPayload
		signature string
		body      []byte
	}
	events := make(chan received, 4)
	receive := func() received {
		t.Helper()
		select {
		case event := <-events:
			return event
		default:
			t.Fatal("expected a webhook at the receiver")
			return received{}
		}
	}
	var healthy atomic.Bool
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event received
		event.body, _ = io.ReadAll(r.Body)
		_ = json.Unmarshal(event.body, &event.payload)
		event.signature = r.Header.Get("X-Stiva-Signature")
		events <- event
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer remote.Close()

	dir := t.TempDir()
	open := func() *FilesystemEngine {
		t.Helper()
		engine, err := NewFilesystemEngine(dir, nil, remote.URL)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = engine.Close() })
		engine.SetMetrics(&MetricsTracker{})
		engine.SetWebhookSecret("receiver-secret")
		if err := engine.ConfigureDurableWebhook(1); err != nil {
			t.Fatal(err)
		}
		return engine
	}
	engine := open()
	const bucket, key = "source", "object"
	ctx := t.Context()
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	original, err := engine.PutObject(ctx, bucket, key, strings.NewReader("original"), 8, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = engine.DeleteObject(bucket, key, "")
	var s3Err *S3Error
	if !errors.As(err, &s3Err) || s3Err.Code != "WebhookOutboxFull" {
		t.Fatalf("delete with full outbox: %v", err)
	}
	if info, err := engine.HeadObject(ctx, bucket, key, ""); err != nil || info.ETag != original.ETag {
		t.Fatalf("failed delete changed object: %+v, %v", info, err)
	}
	now := time.Now()
	if err := engine.deliverWebhookOutbox(ctx, now); err != nil {
		t.Fatal(err)
	}
	first := receive()
	if first.payload.ID == "" || first.payload.EventName != "s3:ObjectCreated:Put" {
		t.Fatalf("invalid first event: %+v", first.payload)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	engine = open()
	healthy.Store(true)
	if err := engine.deliverWebhookOutbox(ctx, now.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	retried := receive()
	mac := hmac.New(sha256.New, []byte("receiver-secret"))
	_, _ = mac.Write(retried.body)
	if retried.payload.ID != first.payload.ID || string(retried.body) != string(first.body) ||
		retried.signature != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatal("retry changed event identity, body or HMAC")
	}
	if _, _, err := engine.DeleteObject(bucket, key, ""); err != nil {
		t.Fatal(err)
	}
	if err := engine.DeleteBucket(bucket); err == nil {
		t.Fatal("bucket deletion discarded its pending webhook")
	}
	if err := engine.deliverWebhookOutbox(ctx, now.Add(20*time.Second)); err != nil {
		t.Fatal(err)
	}
	deleted := receive()
	if deleted.payload.ID == first.payload.ID || deleted.payload.EventName != "s3:ObjectRemoved:Delete" {
		t.Fatalf("incorrect delete event: %+v", deleted.payload)
	}
	if err := engine.DeleteBucket(bucket); err != nil {
		t.Fatalf("bucket delete after delivery: %v", err)
	}
}

func TestDurableWebhookFailureQueueAndExplicitRetarget(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer old.Close()
	var deliveries atomic.Int64
	newTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		deliveries.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer newTarget.Close()
	dir := t.TempDir()
	open := func(url string) *FilesystemEngine {
		t.Helper()
		engine, err := NewFilesystemEngine(dir, nil, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = engine.Close() })
		engine.SetMetrics(&MetricsTracker{})
		if err := engine.ConfigureDurableWebhook(2); err != nil {
			t.Fatal(err)
		}
		return engine
	}
	engine := open(old.URL)
	const bucket = "source"
	ctx := t.Context()
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	put := func(key string) {
		t.Helper()
		if _, err := engine.PutObject(ctx, bucket, key, strings.NewReader("x"), 1, "text/plain"); err != nil {
			t.Fatal(err)
		}
	}
	put("exhausted")
	now := time.Now()
	if err := engine.deliverWebhookOutbox(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := engine.deliverWebhookOutbox(ctx, now); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= webhookMaxRetries; i++ {
		if err := engine.deliverWebhookOutbox(ctx, now.Add(time.Duration(i)*10*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	failed, _, err := engine.ListFailedWebhooks(bucket, "", 1)
	if err != nil || len(failed) != 1 || failed[0].Attempts != webhookMaxRetries+1 ||
		failed[0].Failure != "delivery attempts exhausted" {
		t.Fatalf("failed queue: %+v, %v", failed, err)
	}
	put("destination-changed")
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	engine = open(newTarget.URL)
	if err := engine.deliverWebhookOutbox(ctx, now); err != nil {
		t.Fatal(err)
	}
	if deliveries.Load() != 0 {
		t.Fatal("event sent to a destination it was not queued for")
	}
	first, next, err := engine.ListFailedWebhooks(bucket, "", 1)
	if err != nil || len(first) != 1 || next == "" {
		t.Fatalf("first page: %+v %q %v", first, next, err)
	}
	second, after, err := engine.ListFailedWebhooks(bucket, next, 1)
	if err != nil || len(second) != 1 || after != "" || first[0].Payload.ID == second[0].Payload.ID {
		t.Fatalf("second page: %+v %q %v", second, after, err)
	}
	for _, event := range append(first, second...) {
		id := event.Payload.ID
		if err := engine.ReplayFailedWebhook(bucket, id, false); err == nil {
			t.Fatal("replay retargeted without operator intent")
		}
		if err := engine.ReplayFailedWebhook(bucket, id, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.deliverWebhookOutbox(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if deliveries.Load() != 2 {
		t.Fatalf("replayed deliveries = %d, want 2", deliveries.Load())
	}
	if failed, _, err := engine.ListFailedWebhooks(bucket, "", 100); err != nil || len(failed) != 0 {
		t.Fatalf("failed queue not empty after replay: %+v %v", failed, err)
	}
}
