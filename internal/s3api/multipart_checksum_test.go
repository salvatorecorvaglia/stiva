package s3api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/salvatorecorvaglia/stiva/internal/checksum"
	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func TestMultipartFullObjectChecksum(t *testing.T) {
	rt, engine, creds := newHardeningRouter(t)
	engine.(*storage.FilesystemEngine).SetDisableMinPartSize(true)
	seedObject(t, engine, "checksums", "key", "original", "text/plain")
	const path = "/checksums/key"
	request := func(method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		signPut(req, creds, "us-east-1", time.Now().UTC(), []byte(body))
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, req)
		return resp
	}

	for _, algo := range []string{"CRC64NVME", "CRC32", "CRC32C"} {
		t.Run(algo, func(t *testing.T) {
			header := "x-amz-checksum-" + strings.ToLower(algo)
			digest := func(data string) string {
				h, _ := checksum.New(header)
				_, _ = h.Write([]byte(data))
				return base64.StdEncoding.EncodeToString(h.Sum(nil))
			}
			initial := request(http.MethodPost, path+"?uploads", "", map[string]string{
				"x-amz-checksum-algorithm": algo, "x-amz-checksum-type": "FULL_OBJECT",
			})
			var initiated InitiateMultipartUploadResult
			if initial.Code != 200 || xml.Unmarshal(initial.Body.Bytes(), &initiated) != nil || initiated.UploadId == "" {
				t.Fatalf("initiate: %d %s", initial.Code, initial.Body)
			}
			upload := path + "?uploadId=" + initiated.UploadId
			var parts string
			for i, body := range []string{"1234", "56789"} {
				part := request(http.MethodPut, fmt.Sprintf("%s&partNumber=%d", upload, i+1), body, nil)
				if part.Code != 200 || part.Header().Get(header) != digest(body) {
					t.Fatalf("upload part: %d %v %s", part.Code, part.Header(), part.Body)
				}
				tag := strings.Trim(part.Header().Get("ETag"), `"`)
				parts += fmt.Sprintf("<Part><PartNumber>%d</PartNumber><ETag>%s</ETag><Checksum%s>%s</Checksum%s></Part>",
					i+1, tag, algo, digest(body), algo)
			}
			list := request(http.MethodGet, upload, "", nil)
			if list.Code != 200 || !strings.Contains(list.Body.String(), digest("1234")) {
				t.Fatalf("list parts checksum: %d %s", list.Code, list.Body)
			}
			before := request(http.MethodHead, path, "", nil).Header().Get("ETag")
			body := "<CompleteMultipartUpload>" + parts + "</CompleteMultipartUpload>"
			badPart := request(http.MethodPost, upload, strings.Replace(body, digest("1234"), digest("bad"), 1), nil)
			if badPart.Code != 400 || !strings.Contains(badPart.Body.String(), "<Code>InvalidPart</Code>") {
				t.Fatalf("bad part checksum: %d %s", badPart.Code, badPart.Body)
			}
			bad := request(http.MethodPost, upload, body, map[string]string{header: digest("bad")})
			if bad.Code != 400 || !strings.Contains(bad.Body.String(), "<Code>BadDigest</Code>") {
				t.Fatalf("bad digest: %d %s", bad.Code, bad.Body)
			}
			if after := request(http.MethodHead, path, "", nil).Header().Get("ETag"); after != before {
				t.Fatal("a checksum failure replaced the current object")
			}
			want := digest("123456789")
			done := request(http.MethodPost, upload, body, map[string]string{header: want})
			if done.Code != 200 || done.Header().Get(header) != want ||
				!strings.Contains(done.Body.String(), "<Checksum"+algo+">"+want+"</Checksum"+algo+">") {
				t.Fatalf("complete: %d %s", done.Code, done.Body)
			}
			get := request(http.MethodGet, path, "", map[string]string{"x-amz-checksum-mode": "ENABLED"})
			if get.Code != 200 || get.Header().Get(header) != want || get.Body.String() != "123456789" {
				t.Fatalf("get: %d %v %s", get.Code, get.Header(), get.Body)
			}
		})
	}
}

func TestMultipartCompositeChecksum(t *testing.T) {
	rt, engine, creds := newHardeningRouter(t)
	engine.(*storage.FilesystemEngine).SetDisableMinPartSize(true)
	seedObject(t, engine, "checksums", "key", "original", "text/plain")
	const path = "/checksums/key"
	const header = "x-amz-checksum-sha256"
	request := func(method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, nil)
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		signPut(req, creds, "us-east-1", time.Now().UTC(), []byte(body))
		resp := httptest.NewRecorder()
		rt.ServeHTTP(resp, req)
		return resp
	}
	initial := request(http.MethodPost, path+"?uploads", "", map[string]string{"x-amz-checksum-algorithm": "SHA256"})
	var initiated InitiateMultipartUploadResult
	if initial.Code != 200 || initial.Header().Get("x-amz-checksum-type") != "COMPOSITE" ||
		xml.Unmarshal(initial.Body.Bytes(), &initiated) != nil || initiated.UploadId == "" {
		t.Fatalf("initiate: %d %v %s", initial.Code, initial.Header(), initial.Body)
	}
	upload := path + "?uploadId=" + initiated.UploadId
	combined := sha256.New()
	partXML := make([]string, 0, 2)
	for i, payload := range []string{"first", "second"} {
		sum := sha256.Sum256([]byte(payload))
		_, _ = combined.Write(sum[:])
		want := base64.StdEncoding.EncodeToString(sum[:])
		part := request(http.MethodPut, fmt.Sprintf("%s&partNumber=%d", upload, i+1), payload, map[string]string{header: want})
		if part.Code != 200 || part.Header().Get(header) != want {
			t.Fatalf("upload part: %d %v %s", part.Code, part.Header(), part.Body)
		}
		partXML = append(partXML, fmt.Sprintf("<Part><PartNumber>%d</PartNumber><ETag>%s</ETag><ChecksumSHA256>%s</ChecksumSHA256></Part>",
			i+1, strings.Trim(part.Header().Get("ETag"), `"`), want))
	}
	list := request(http.MethodGet, upload, "", nil)
	if list.Code != 200 || strings.Count(list.Body.String(), "<ChecksumSHA256>") != 2 {
		t.Fatalf("list: %d %s", list.Code, list.Body)
	}
	wrap := func(parts string) string {
		return "<CompleteMultipartUpload>" + parts + "</CompleteMultipartUpload>"
	}
	previous := request(http.MethodHead, path, "", nil).Header().Get("ETag")
	body := wrap(strings.Join(partXML, ""))
	missing := request(http.MethodPost, upload, wrap(partXML[1]), nil)
	if missing.Code != 400 || !strings.Contains(missing.Body.String(), "<Code>InvalidPartOrder</Code>") {
		t.Fatalf("nonconsecutive parts: %d %s", missing.Code, missing.Body)
	}
	withoutDigest := request(http.MethodPost, upload, strings.Replace(body, "ChecksumSHA256", "Ignored", 2), nil)
	if withoutDigest.Code != 400 || !strings.Contains(withoutDigest.Body.String(), "<Code>InvalidPart</Code>") {
		t.Fatalf("missing part checksum: %d %s", withoutDigest.Code, withoutDigest.Body)
	}
	want := base64.StdEncoding.EncodeToString(combined.Sum(nil))
	bad := request(http.MethodPost, upload, body, map[string]string{header: want + "-3"})
	if bad.Code != 400 || !strings.Contains(bad.Body.String(), "<Code>BadDigest</Code>") {
		t.Fatalf("wrong checksum: %d %s", bad.Code, bad.Body)
	}
	if current := request(http.MethodHead, path, "", nil).Header().Get("ETag"); current != previous {
		t.Fatal("failed completion replaced the original object")
	}
	success := request(http.MethodPost, upload, body, map[string]string{header: want})
	if success.Code != 200 || success.Header().Get(header) != want+"-2" ||
		!strings.Contains(success.Body.String(), "<ChecksumSHA256>"+want+"-2</ChecksumSHA256>") {
		t.Fatalf("complete: %d %v %s", success.Code, success.Header(), success.Body)
	}
	got := request(http.MethodGet, path, "", map[string]string{"x-amz-checksum-mode": "ENABLED"})
	if got.Code != 200 || got.Body.String() != "firstsecond" || got.Header().Get(header) != want+"-2" ||
		got.Header().Get("x-amz-checksum-type") != "COMPOSITE" {
		t.Fatalf("get: %d %v %s", got.Code, got.Header(), got.Body)
	}
}
