package storage

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestReplicationBackfillResumesAndTracksDestination(t *testing.T) {
	var mu sync.Mutex
	requests := make(map[string]int)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.Method+" "+r.URL.Path]++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer remote.Close()
	calls := func(method, path string) int {
		mu.Lock()
		defer mu.Unlock()
		return requests[method+" "+path]
	}
	dir := t.TempDir()
	open := func(cfg *SyncConfig) *FilesystemEngine {
		t.Helper()
		engine, err := NewFilesystemEngine(dir, cfg, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = engine.Close() })
		engine.durableReplication = cfg != nil
		engine.SetMetrics(&MetricsTracker{})
		return engine
	}
	ctx := t.Context()
	engine := open(nil)
	closeEngine := func() {
		t.Helper()
		if err := engine.Close(); err != nil {
			t.Fatal(err)
		}
	}
	const bucket = "source"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	put := func(key string) {
		t.Helper()
		if _, err := engine.PutObject(ctx, bucket, key, strings.NewReader("data"), 4, "text/plain"); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"a", "c", "z"} {
		put(key)
	}
	closeEngine()

	cfg := &SyncConfig{Endpoint: remote.URL, Bucket: "first", AccessKey: "initial", Region: "us-east-1"}
	engine = open(cfg)
	destination := replicationDestination(cfg)
	done, err := engine.metadata.backfillReplicationPage(ctx, bucket, destination, 1)
	if err != nil || done || pendingCount(t, engine, bucket) != 1 {
		t.Fatalf("first page done=%t err=%v", done, err)
	}
	if err := engine.reconcilePending(ctx); err != nil {
		t.Fatal(err)
	}
	if got := calls("PUT", "/first/source/a"); got != 1 {
		t.Fatalf("first page was not delivered: %d", got)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := engine.metadata.backfillReplicationPage(cancelled, bucket, destination, 1); !errors.Is(err, context.Canceled) ||
		pendingCount(t, engine, bucket) != 0 {
		t.Fatalf("cancelled page changed journal: %v", err)
	}
	// A key inserted before the saved cursor must still be journaled.
	put("0-new")
	if _, _, err := engine.DeleteObject(bucket, "z", ""); err != nil {
		t.Fatal(err)
	}
	closeEngine()

	rotate := *cfg
	rotate.AccessKey = "rotated"
	rotate.SecretKey = "new-secret"
	rotate.Region = "us-west-2"
	engine = open(&rotate)
	seedAndDeliver := func() {
		t.Helper()
		if err := engine.seedReplication(ctx); err != nil {
			t.Fatal(err)
		}
		if err := engine.reconcilePending(ctx); err != nil {
			t.Fatal(err)
		}
	}
	seedAndDeliver()
	seedAndDeliver()
	for _, key := range []string{"0-new", "a", "c"} {
		if got := calls("PUT", "/first/source/"+key); got != 1 {
			t.Errorf("same destination: %s delivered %d times", key, got)
		}
	}
	if gone := calls("DELETE", "/first/source/z"); gone != 1 {
		t.Fatalf("pending deletion delivered %d times", gone)
	}
	closeEngine()

	switched := *cfg
	switched.Bucket = "second"
	engine = open(&switched)
	seedAndDeliver()
	for _, key := range []string{"0-new", "a", "c"} {
		if got := calls("PUT", "/second/source/"+key); got != 1 {
			t.Errorf("changed destination: %s delivered %d times", key, got)
		}
	}
	closeEngine()

	engine = open(nil)
	put("while-disabled")
	if got := pendingCount(t, engine, bucket); got != 0 {
		t.Fatalf("disabled replication enqueued %d items", got)
	}
	closeEngine()
	engine = open(&switched)
	seedAndDeliver()
	if got := calls("PUT", "/second/source/while-disabled"); got != 1 {
		t.Fatalf("re-enabled replication delivered the new key %d times", got)
	}

	previousDeliveries := calls("PUT", "/second/source/a")
	closeEngine()
	switched.BackfillGeneration = "repair-1"
	engine = open(&switched)
	seedAndDeliver()
	if got := calls("PUT", "/second/source/a"); got != previousDeliveries+1 {
		t.Fatalf("explicit rescan delivered a %d times, wanted one additional delivery", got)
	}
}
