package s3api

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestVersionedUserMetadataAndCopyDirectives(t *testing.T) {
	rt, engine, creds := newHardeningRouter(t)
	if err := engine.CreateBucket("metadata"); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetBucketVersioning("metadata", "Enabled"); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, headers http.Header) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		for key, values := range headers {
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
		signPut(req, creds, "us-east-1", time.Now().UTC(), []byte(body))
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, req)
		return w
	}
	first := request(http.MethodPut, "/metadata/key", "first", http.Header{
		"X-Amz-Meta-Origin": {"one", "two"}, "Content-Type": {"text/plain"},
	})
	version := first.Header().Get(amzVersionIDHeader)
	if first.Code != 200 || version == "" {
		t.Fatalf("put: %d %s", first.Code, first.Body)
	}
	second := request(http.MethodPut, "/metadata/key", "second", http.Header{"X-Amz-Meta-Current": {"yes"}})
	if second.Code != 200 {
		t.Fatalf("put: %d %s", second.Code, second.Body)
	}
	old := "/metadata/key?versionId=" + version
	headers := request(http.MethodHead, old, "", nil)
	current := request(http.MethodGet, "/metadata/key", "", nil)
	if headers.Code != 200 || headers.Header().Get("X-Amz-Meta-Origin") != "one,two" ||
		current.Code != 200 || current.Header().Get("X-Amz-Meta-Origin") != "" || current.Header().Get("X-Amz-Meta-Current") != "yes" {
		t.Fatalf("per-version metadata: %v / %v", headers.Header(), current.Header())
	}

	copied := request(http.MethodPut, "/metadata/copy", "", http.Header{
		"X-Amz-Copy-Source": {old}, "X-Amz-Meta-New": {"ignored"},
	})
	if copied.Code != 200 {
		t.Fatalf("copy: %d %s", copied.Code, copied.Body)
	}
	copyRead := request(http.MethodGet, "/metadata/copy", "", nil)
	if copyRead.Body.String() != "first" || copyRead.Header().Get("X-Amz-Meta-Origin") != "one,two" ||
		copyRead.Header().Get("Content-Type") != "text/plain" || copyRead.Header().Get("X-Amz-Meta-New") != "" {
		t.Fatalf("copied metadata: %v %s", copyRead.Header(), copyRead.Body)
	}

	replaced := request(http.MethodPut, "/metadata/copy", "", http.Header{
		"X-Amz-Copy-Source": {"/metadata/copy"}, "X-Amz-Metadata-Directive": {"REPLACE"},
		"X-Amz-Meta-New": {"replacement"}, "Content-Type": {"application/json"},
	})
	if replaced.Code != 200 {
		t.Fatalf("replace: %d %s", replaced.Code, replaced.Body)
	}
	copyHead := request(http.MethodHead, "/metadata/copy", "", nil)
	if copyHead.Header().Get("X-Amz-Meta-Origin") != "" || copyHead.Header().Get("X-Amz-Meta-New") != "replacement" ||
		copyHead.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("replaced metadata: %v", copyHead.Header())
	}

	cleared := request(http.MethodPut, "/metadata/copy", "", http.Header{
		"X-Amz-Copy-Source": {"/metadata/copy"}, "X-Amz-Metadata-Directive": {"REPLACE"},
	})
	clearedHead := request(http.MethodHead, "/metadata/copy", "", nil)
	if cleared.Code != 200 || clearedHead.Header().Get("X-Amz-Meta-New") != "" ||
		clearedHead.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("empty replacement: %d %s / %v", cleared.Code, cleared.Body, clearedHead.Header())
	}

	oversize := request(http.MethodPut, "/metadata/key", "new", http.Header{
		"X-Amz-Meta-Large": {strings.Repeat("é", 1024)},
	})
	if oversize.Code != 400 || !strings.Contains(oversize.Body.String(), "<Code>MetadataTooLarge</Code>") {
		t.Fatalf("oversize: %d %s", oversize.Code, oversize.Body)
	}
	after := request(http.MethodGet, "/metadata/key", "", nil)
	if after.Body.String() != "second" || after.Header().Get("X-Amz-Meta-Current") != "yes" {
		t.Fatal("oversize metadata changed the object")
	}

	created := request(http.MethodPost, "/metadata/multipart?uploads", "", http.Header{"X-Amz-Meta-Origin": {"initiation"}})
	var upload InitiateMultipartUploadResult
	if created.Code != 200 || xml.Unmarshal(created.Body.Bytes(), &upload) != nil || upload.UploadId == "" {
		t.Fatalf("initiate: %d %s", created.Code, created.Body)
	}
	part := request(http.MethodPut, "/metadata/multipart?partNumber=1&uploadId="+upload.UploadId, "multipart", http.Header{
		"X-Amz-Meta-Origin": {"part"},
	})
	if part.Code != 200 {
		t.Fatalf("part: %d %s", part.Code, part.Body)
	}
	body := fmt.Sprintf("<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>",
		strings.Trim(part.Header().Get("ETag"), `"`))
	complete := request(http.MethodPost, "/metadata/multipart?uploadId="+upload.UploadId, body, nil)
	got := request(http.MethodGet, "/metadata/multipart", "", nil)
	if complete.Code != 200 || got.Body.String() != "multipart" || got.Header().Get("X-Amz-Meta-Origin") != "initiation" {
		t.Fatalf("multipart: %d %s / %v %s", complete.Code, complete.Body, got.Header(), got.Body)
	}
}
