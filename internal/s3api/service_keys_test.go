package s3api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/salvatorecorvaglia/stiva/internal/auth"
)

func TestServiceKeyScope(t *testing.T) {
	_, engine, admin := newHardeningRouter(t)
	seedObject(t, engine, "scoped-bucket", "outside.txt", "outside", "text/plain")
	creds := auth.Credentials{AccessKey: "app", SecretKey: "app-secret"}
	grant := auth.ServiceKey{
		Credentials: creds, Bucket: "scoped-bucket", Prefix: "app/",
		Actions: []string{"GetObject", "PutObject", "ListBucket", "DeleteObject"},
	}
	rt := NewRouter(RouterOptions{Engine: engine, Creds: admin, ServiceKeys: []auth.ServiceKey{grant}})
	t.Cleanup(rt.Close)
	request := func(method, path, payload, source string, identity *auth.Credentials) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		if source != "" {
			req.Header.Set("x-amz-copy-source", source)
		}
		if identity != nil {
			signPut(req, identity, "us-east-1", time.Now().UTC(), []byte(payload))
		}
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		return rec
	}
	for _, tc := range []struct {
		method, path, source string
		status               int
	}{
		{"PUT", "/scoped-bucket/app/file", "", 200},
		{"GET", "/scoped-bucket/app/file", "", 200},
		{"GET", "/scoped-bucket/outside.txt", "", 403},
		{"GET", "/scoped-bucket?list-type=2", "", 403},
		{"GET", "/scoped-bucket?list-type=2&prefix=app%2F", "", 200},
		{"GET", "/scoped-bucket?versions&prefix=app%2F", "", 403},
		{"GET", "/scoped-bucket/app/file?versionId=null", "", 403},
		{"GET", "/", "", 403},
		{"PUT", "/scoped-bucket/app/copy", "/scoped-bucket/outside.txt", 403},
		{"PUT", "/scoped-bucket/copy", "/scoped-bucket/app/file", 403},
		{"PUT", "/scoped-bucket/app/copy", "/scoped-bucket/app/file", 200},
		{"PUT", "/scoped-bucket?versioning", "", 403},
	} {
		resp := request(tc.method, tc.path, "", tc.source, &creds)
		if resp.Code != tc.status {
			t.Errorf("%s %s got %d, want %d: %s", tc.method, tc.path, resp.Code, tc.status, resp.Body)
		}
	}
	resp := request("POST", "/scoped-bucket?delete",
		"<Delete><Object><Key>app/copy</Key></Object><Object><Key>outside.txt</Key></Object></Delete>", "", &creds)
	if resp.Code != 200 || !strings.Contains(resp.Body.String(), "<Code>AccessDenied</Code>") ||
		!strings.Contains(resp.Body.String(), "<Deleted><Key>app/copy</Key>") {
		t.Fatalf("batch result: %d %s", resp.Code, resp.Body)
	}
	if err := engine.SetBucketPublic("scoped-bucket", true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		identity *auth.Credentials
		status   int
	}{{nil, 200}, {admin, 200}, {&creds, 403}, {auth.NewCredentials("revoked", "old-secret"), 403}} {
		if resp := request("GET", "/scoped-bucket/outside.txt", "", "", tc.identity); resp.Code != tc.status {
			t.Errorf("public request got %d, want %d: %s", resp.Code, tc.status, resp.Body)
		}
	}
	for _, key := range []string{"app/file", "outside.txt"} {
		url, err := auth.PresignGetObject(creds.AccessKey, creds.SecretKey, "us-east-1", "scoped-bucket", key, time.Minute, "http://example.com", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp := request("GET", url, "", "", nil)
		if (key == "app/file" && resp.Code != 200) || (key == "outside.txt" && resp.Code != 403) {
			t.Errorf("presigned GET %s returned %d: %s", key, resp.Code, resp.Body)
		}
	}
}
