package console

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func TestBucketQuotaConfigurationAPI(t *testing.T) {
	h, engine, token := newHandlerFixture(t)
	const bucket = "quota-console"
	const path = "/api/buckets/" + bucket + "/quota"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.PutObject(t.Context(), bucket, "item", strings.NewReader("hello"), 5, "text/plain"); err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, http.MethodPut, path, "", []byte(`{"limitBytes":4}`)); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d %s", w.Code, w.Body)
	}
	w := do(t, h, http.MethodPut, path, token, []byte(`{"limitBytes":4}`))
	if w.Code != http.StatusOK {
		t.Fatalf("set quota: %d %s", w.Code, w.Body)
	}
	for _, invalid := range []string{`{}`, `{"limitBytes":null}`, `{"limitBytes":-1}`, `{"limitBytes":3.1}`} {
		if w := do(t, h, http.MethodPut, path, token, []byte(invalid)); w.Code != http.StatusBadRequest {
			t.Fatalf("set invalid quota %s: %d %s", invalid, w.Code, w.Body)
		}
	}
	w = do(t, h, http.MethodGet, path, token, nil)
	var quota storage.BucketQuota
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &quota) != nil ||
		quota != (storage.BucketQuota{LimitBytes: 4, UsedBytes: 5}) {
		t.Fatalf("get quota: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, http.MethodPut, path, token, []byte(`{"limitBytes":0}`)); w.Code != http.StatusOK {
		t.Fatalf("disable quota: %d %s", w.Code, w.Body)
	}
	if _, err := engine.PutObject(t.Context(), bucket, "new", strings.NewReader("new"), 3, "text/plain"); err != nil {
		t.Fatalf("disabled quota blocked a write: %v", err)
	}
}
