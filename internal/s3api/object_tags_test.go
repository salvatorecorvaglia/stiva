package s3api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/salvatorecorvaglia/stiva/internal/auth"
)

func TestObjectTaggingPreservesVersions(t *testing.T) {
	_, engine, admin := newHardeningRouter(t)
	if err := engine.CreateBucket("tagged"); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetBucketVersioning("tagged", "Enabled"); err != nil {
		t.Fatal(err)
	}
	service := auth.NewCredentials("tag-editor", "scoped-secret")
	rt := NewRouter(RouterOptions{
		Engine: engine, Creds: admin,
		ServiceKeys: []auth.ServiceKey{{
			Credentials: *service, Bucket: "tagged", Prefix: "app/",
			Actions: []string{"GetObjectTagging", "PutObjectTagging", "DeleteObjectTagging"},
		}},
	})
	t.Cleanup(rt.Close)
	request := func(method, path, body, md5 string, identity *auth.Credentials) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		if md5 != "" {
			req.Header.Set("Content-MD5", md5)
		}
		if identity != nil {
			signPut(req, identity, "us-east-1", time.Now().UTC(), []byte(body))
		}
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, req)
		return resp
	}
	const object = "/tagged/app/file"
	first := request(http.MethodPut, object, "first", "", admin)
	second := request(http.MethodPut, object, "second", "", admin)
	version := first.Header().Get(amzVersionIDHeader)
	currentVersion := second.Header().Get(amzVersionIDHeader)
	if first.Code != 200 || second.Code != 200 || version == "" || currentVersion == "" {
		t.Fatal("versioned PUT failed")
	}
	current := object + "?tagging"
	old := current + "&versionId=" + version
	const oldTag = "<Tagging><TagSet><Tag><Key>state</Key><Value>old</Value></Tag></TagSet></Tagging>"
	const newTag = "<Tagging><TagSet><Tag><Key>state</Key><Value>new</Value></Tag></TagSet></Tagging>"
	for _, change := range []struct {
		path, body string
		identity   *auth.Credentials
	}{{old, oldTag, admin}, {current, newTag, service}} {
		if w := request(http.MethodPut, change.path, change.body, "", change.identity); w.Code != 200 {
			t.Fatalf("put tags: %d %s", w.Code, w.Body)
		}
	}
	if w := request(http.MethodGet, old, "", "", admin); w.Code != 200 || !strings.Contains(w.Body.String(), "<Value>old</Value>") ||
		w.Header().Get(amzVersionIDHeader) != version {
		t.Fatalf("old tags: %d %s", w.Code, w.Body)
	}
	for _, test := range []struct {
		path, body, md5, code string
	}{
		{current, oldTag, "AAAAAAAAAAAAAAAAAAAAAA==", "BadDigest"},
		{current, "<Tagging><TagSet><Unknown/></TagSet></Tagging>", "", "MalformedXML"},
		{current, newTag + "<Tagging/>", "", "MalformedXML"},
		{current, strings.Replace(newTag, "</TagSet>", "<Tag><Key>state</Key><Value>other</Value></Tag></TagSet>", 1), "", "InvalidTag"},
		{current + "&uploadId=other", newTag, "", "NotImplemented"},
	} {
		w := request(http.MethodPut, test.path, test.body, test.md5, admin)
		if !strings.Contains(w.Body.String(), "<Code>"+test.code+"</Code>") {
			t.Fatalf("invalid tagging: %d %s", w.Code, w.Body)
		}
	}
	for _, path := range []string{old, "/tagged/elsewhere?tagging"} {
		if w := request(http.MethodGet, path, "", "", service); w.Code != 403 {
			t.Fatalf("scoped tagging read: %d %s", w.Code, w.Body)
		}
	}
	if err := engine.SetBucketPublic("tagged", true); err != nil {
		t.Fatal(err)
	}
	if w := request(http.MethodGet, current, "", "", nil); w.Code != 403 {
		t.Fatalf("anonymous tags: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodGet, current, "", "", service); w.Code != 200 || !strings.Contains(w.Body.String(), "<Value>new</Value>") {
		t.Fatalf("current tags: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodDelete, current, "", "", service); w.Code != 204 {
		t.Fatalf("delete tags: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodGet, current, "", "", service); w.Code != 200 || !strings.Contains(w.Body.String(), "<TagSet></TagSet>") {
		t.Fatalf("empty tags: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodGet, object, "", "", admin); w.Code != 200 || w.Body.String() != "second" ||
		w.Header().Get(amzVersionIDHeader) != currentVersion || w.Header().Get("ETag") != second.Header().Get("ETag") {
		t.Fatalf("tag removal changed the object: %d %s", w.Code, w.Body)
	}
	if w := request(http.MethodGet, old, "", "", admin); w.Code != 200 || !strings.Contains(w.Body.String(), "<Value>old</Value>") {
		t.Fatalf("tag removal changed older tags: %d %s", w.Code, w.Body)
	}
}
