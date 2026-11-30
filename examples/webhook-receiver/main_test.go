package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/salvatorecorvaglia/stiva/internal/storage"

	bolt "go.etcd.io/bbolt"
)

func TestSignedReceiptsAreDeduplicatedAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inbox.db")
	db, err := openInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	secret := []byte("fixture-secret")
	handler := webhookHandler(db, secret)
	const eventID = "7ca7594c-59f5-407f-b781-df3161de9c13"
	const payload = `{"id":"` + eventID + `","eventName":"s3:ObjectCreated:Put","key":"example"}`
	sign := func(body string) string {
		mac := hmac.New(sha256.New, secret)
		_, _ = mac.Write([]byte(body))
		return "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	request := func(body, signature string) int {
		req := httptest.NewRequest(http.MethodPost, "/webhooks/stiva", strings.NewReader(body))
		if signature != "" {
			req.Header.Set("X-Stiva-Signature", signature)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, tc := range []struct {
		body, signature string
		want            int
	}{
		{payload, "", http.StatusUnauthorized},
		{payload + " ", sign(payload), http.StatusUnauthorized},
		{`{"eventName":"s3:ObjectCreated:Put"}`, sign(`{"eventName":"s3:ObjectCreated:Put"}`), http.StatusBadRequest},
		{strings.Repeat("x", maxEventBytes+1), sign(payload), http.StatusRequestEntityTooLarge},
	} {
		if status := request(tc.body, tc.signature); status != tc.want {
			t.Fatalf("status = %d, want %d", status, tc.want)
		}
	}
	count := func() int {
		t.Helper()
		var count int
		if err := db.View(func(tx *bolt.Tx) error {
			count = tx.Bucket(inboxBucket).Stats().KeyN
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count() != 0 {
		t.Fatal("a rejected request changed the inbox")
	}
	statuses := make(chan int, 12)
	for range cap(statuses) {
		go func() { statuses <- request(payload, sign(payload)) }()
	}
	for range cap(statuses) {
		if status := <-statuses; status != http.StatusNoContent {
			t.Errorf("concurrent duplicate returned %d", status)
		}
	}
	if count() != 1 {
		t.Fatal("concurrent delivery created more than one receipt")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = openInbox(path)
	if err != nil {
		t.Fatal(err)
	}
	handler = webhookHandler(db, secret)
	if status := request(payload, sign(payload)); status != http.StatusNoContent {
		t.Fatalf("restarted receiver returned %d", status)
	}
	conflict := strings.Replace(payload, "example", "different", 1)
	if status := request(conflict, sign(conflict)); status != http.StatusConflict || count() != 1 {
		t.Fatalf("conflicting ID returned %d, inbox rows = %d", status, count())
	}
}

func TestReceiveFromDurableStivaSender(t *testing.T) {
	inbox, err := openInbox(filepath.Join(t.TempDir(), "inbox.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer inbox.Close()
	const secret = "integration-fixture-secret"
	handler := webhookHandler(inbox, []byte(secret))
	served := make(chan struct{}, 1)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
		select {
		case served <- struct{}{}:
		default:
		}
	}))
	defer remote.Close()
	engine, err := storage.NewFilesystemEngine(t.TempDir(), nil, remote.URL+"/webhooks/stiva")
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	engine.SetMetrics(&storage.MetricsTracker{})
	engine.SetWebhookSecret(secret)
	if err := engine.ConfigureDurableWebhook(10); err != nil {
		t.Fatal(err)
	}
	const bucket, key = "receiver-fixture", "key.txt"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.PutObject(t.Context(), bucket, key, strings.NewReader("data"), 4, "text/plain"); err != nil {
		t.Fatal(err)
	}
	engine.StartDurableWebhooks()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("durable sender did not reach the receiver")
	}
	var payload storage.WebhookPayload
	if err := inbox.View(func(tx *bolt.Tx) error {
		_, body := tx.Bucket(inboxBucket).Cursor().First()
		return json.Unmarshal(body, &payload)
	}); err != nil {
		t.Fatal(err)
	}
	if payload.ID == "" || payload.Bucket != bucket || payload.Key != key || payload.EventName != "s3:ObjectCreated:Put" {
		t.Fatalf("unexpected receipt: %+v", payload)
	}
}
