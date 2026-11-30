package s3api

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPersistedPutChecksum(t *testing.T) {
	rt, engine, creds := newHardeningRouter(t)
	if err := engine.CreateBucket("checksums"); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetBucketVersioning("checksums", "Enabled"); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		signPut(req, creds, "us-east-1", time.Now().UTC(), []byte(body))
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		return rec
	}
	const path = "/checksums/key"
	const shaHeader = "X-Amz-Checksum-Sha256"
	const crcHeader = "X-Amz-Checksum-Crc64nvme"
	const typeHeader = "X-Amz-Checksum-Type"
	const checksumMode = "X-Amz-Checksum-Mode"
	sum := sha256.Sum256([]byte("first"))
	sha := base64.StdEncoding.EncodeToString(sum[:])
	first := request(http.MethodPut, path, "first", map[string]string{shaHeader: sha})
	if first.Code != 200 || first.Header().Get(shaHeader) != sha || first.Header().Get(typeHeader) != "FULL_OBJECT" {
		t.Fatalf("PUT: %d %v %s", first.Code, first.Header(), first.Body)
	}
	version := first.Header().Get(amzVersionIDHeader)
	if version == "" {
		t.Fatal("missing first version ID")
	}
	if bad := request(http.MethodPut, path, "bad", map[string]string{shaHeader: sha}); bad.Code != http.StatusBadRequest {
		t.Fatalf("bad digest: %d %s", bad.Code, bad.Body)
	}
	head := request(http.MethodHead, path, "", map[string]string{checksumMode: "ENABLED"})
	if head.Code != 200 || head.Header().Get(amzVersionIDHeader) != version {
		t.Fatalf("failed upload changed the current version: %d %v", head.Code, head.Header())
	}
	const crc = "rosUhgp5mIg="
	next := request(http.MethodPut, path, "123456789", nil)
	if next.Code != 200 || next.Header().Get(crcHeader) != crc {
		t.Fatalf("default checksum: %d %v", next.Code, next.Header())
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		response := request(method, path+"?versionId="+version, "", map[string]string{checksumMode: "ENABLED"})
		if response.Code != 200 || response.Header().Get(shaHeader) != sha || response.Header().Get(typeHeader) != "FULL_OBJECT" {
			t.Errorf("%s version: %d %v", method, response.Code, response.Header())
		}
	}
	withoutMode := request(http.MethodGet, path, "", nil)
	partial := request(http.MethodGet, path, "", map[string]string{checksumMode: "ENABLED", "Range": "bytes=0-2"})
	if withoutMode.Code != 200 || withoutMode.Header().Get(crcHeader) != "" ||
		partial.Code != 206 || partial.Body.String() != "123" || partial.Header().Get(crcHeader) != "" {
		t.Fatalf("unexpected full/range response: %d %v / %d %v %s",
			withoutMode.Code, withoutMode.Header(), partial.Code, partial.Header(), partial.Body)
	}
}
