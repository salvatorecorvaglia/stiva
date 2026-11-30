package console

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func TestRestoreVersionPreservesHistoryAndSSEC(t *testing.T) {
	h, engine, token := newHandlerFixture(t)
	const bucket = "restore"
	const key = "source.txt"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetBucketVersioning(bucket, "Enabled"); err != nil {
		t.Fatal(err)
	}
	customerKey := []byte(strings.Repeat("k", 32))
	md := md5.Sum(customerKey)
	protected := context.WithValue(t.Context(), storage.SSECContextKey, &storage.SSECParams{
		Algorithm: "AES256", Key: customerKey, KeyMD5: base64.StdEncoding.EncodeToString(md[:]),
	})
	old, err := engine.PutObject(protected, bucket, key, strings.NewReader("previous"), 8, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.SetObjectTags(bucket, key, old.VersionID, []storage.ObjectTag{{Key: "source", Value: "old"}}); err != nil {
		t.Fatal(err)
	}
	current, err := engine.PutObject(t.Context(), bucket, key, strings.NewReader("latest"), 6, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/buckets/" + bucket + "/versions/restore"
	request := func(secret string) []byte {
		body, _ := json.Marshal(map[string]string{"key": key, "versionId": old.VersionID, "customerKey": secret})
		return body
	}
	if w := do(t, h, http.MethodPost, path, "", request("")); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := do(t, h, http.MethodPost, path, token, request("")); w.Code != 400 {
		t.Fatalf("missing SSE-C: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, http.MethodPost, path, token, request(base64.StdEncoding.EncodeToString(customerKey))); w.Code != 201 {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	reader, latest, err := engine.GetObject(protected, bucket, key, "")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || string(data) != "previous" || latest.VersionID == old.VersionID || latest.VersionID == current.VersionID ||
		len(latest.Tags) != 1 || latest.Tags[0].Value != "old" {
		t.Fatalf("restored version: %+v, %q, %v", latest, data, err)
	}
	for _, info := range []*storage.ObjectInfo{old, current} {
		ctx := t.Context()
		if info == old {
			ctx = protected
		}
		if _, err := engine.HeadObject(ctx, bucket, key, info.VersionID); err != nil {
			t.Fatalf("lost version %s: %v", info.VersionID, err)
		}
	}
	if err := engine.SetBucketVersioning(bucket, "Suspended"); err != nil {
		t.Fatal(err)
	}
	if w := do(t, h, http.MethodPost, path, token, request(base64.StdEncoding.EncodeToString(customerKey))); w.Code != 400 {
		t.Fatalf("suspended restore: %d %s", w.Code, w.Body)
	}
}

func TestConsoleMultipartStatusAndIdempotentCompletion(t *testing.T) {
	h, engine, token := newHandlerFixture(t)
	const bucket, key = "resume", "file"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetBucketVersioning(bucket, "Enabled"); err != nil {
		t.Fatal(err)
	}
	const base = "/api/buckets/" + bucket + "/multipart"
	init := do(t, h, http.MethodPost, base+"/initiate", token, []byte(`{"key":"file","resumable":true}`))
	var upload struct {
		UploadID string `json:"uploadId"`
	}
	if init.Code != 200 || json.Unmarshal(init.Body.Bytes(), &upload) != nil || upload.UploadID == "" {
		t.Fatalf("init: %d %s", init.Code, init.Body)
	}
	part, err := engine.UploadPart(t.Context(), bucket, key, upload.UploadID, 1, strings.NewReader("data"), 4)
	if err != nil || part.Checksum == nil {
		t.Fatalf("recorded part: %+v, %v", part, err)
	}
	query := url.Values{"key": {key}, "uploadId": {upload.UploadID}}.Encode()
	status := do(t, h, http.MethodGet, base+"/status?"+query, token, nil)
	if status.Code != 200 || !strings.Contains(status.Body.String(), part.Checksum.Value) {
		t.Fatalf("pending: %d %s", status.Code, status.Body)
	}
	body, _ := json.Marshal(map[string]any{
		"key": key, "uploadId": upload.UploadID,
		"parts": []map[string]any{{"partNumber": 1, "etag": part.ETag, "sha256": part.Checksum.Value}},
	})
	for range 2 {
		if w := do(t, h, http.MethodPost, base+"/complete", token, body); w.Code != 200 {
			t.Fatalf("complete: %d %s", w.Code, w.Body)
		}
	}
	status = do(t, h, http.MethodGet, base+"/status?"+query, token, nil)
	if status.Code != 200 || !strings.Contains(status.Body.String(), `"completed":true`) {
		t.Fatalf("completed: %d %s", status.Code, status.Body)
	}
	versions, err := engine.ListObjectVersions(&storage.ListVersionsInput{Bucket: bucket, Prefix: key, MaxKeys: 10})
	if err != nil || len(versions.Versions) != 1 {
		t.Fatalf("completion published duplicate versions: %+v, %v", versions, err)
	}
}
