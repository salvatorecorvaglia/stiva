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

func TestConditionalPutConcurrentCreate(t *testing.T) {
	rt, engine, creds := newHardeningRouter(t)
	if err := engine.CreateBucket("conditional"); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetBucketVersioning("conditional", "Enabled"); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan int, 2)
	for _, payload := range []string{"first", "second"} {
		go func() {
			req := httptest.NewRequest(http.MethodPut, "/conditional/key", nil)
			req.Header.Set("If-None-Match", "*")
			signPut(req, creds, "us-east-1", time.Now().UTC(), []byte(payload))
			rec := httptest.NewRecorder()
			<-start
			rt.ServeHTTP(rec, req)
			results <- rec.Code
		}()
	}
	close(start)
	first, second := <-results, <-results
	if (first != http.StatusOK || second != http.StatusPreconditionFailed) &&
		(first != http.StatusPreconditionFailed || second != http.StatusOK) {
		t.Fatalf("expected one publication and one rejection, got %d and %d", first, second)
	}
}

func TestUnsupportedLifecycleFieldsPreserveConfiguration(t *testing.T) {
	rt, engine, creds := newHardeningRouter(t)
	if err := engine.CreateBucket("lifecycle"); err != nil {
		t.Fatal(err)
	}
	put := func(id, fields string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/lifecycle?lifecycle", nil)
		signPut(req, creds, "us-east-1", time.Now().UTC(), []byte(
			"<LifecycleConfiguration><Rule><ID>"+id+"</ID><Status>Enabled</Status>"+fields+"</Rule></LifecycleConfiguration>"))
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		return rec.Code
	}
	if status := put("existing", "<Expiration><Days>1</Days></Expiration>"); status != 200 {
		t.Fatalf("valid lifecycle returned %d", status)
	}
	for _, fields := range []string{
		"<Expiration><Days>2</Days><Date>2030-01-01T00:00:00Z</Date></Expiration>",
		"<Expiration><Days>2</Days></Expiration><Transition><Days>3</Days></Transition>",
		"<Filter><Unexpected/></Filter><Expiration><Days>2</Days></Expiration>",
	} {
		if status := put("replacement", fields); status != 400 {
			t.Fatalf("unsupported lifecycle returned %d", status)
		}
	}
	config, err := engine.GetBucketLifecycle("lifecycle")
	if err != nil || len(config.Rules) != 1 || config.Rules[0].ID != "existing" {
		t.Fatalf("configuration changed: %+v, err=%v", config, err)
	}
}

func TestConditionalCopyAndMultipartKeepExistingVersion(t *testing.T) {
	rt, engine, creds := newHardeningRouter(t)
	seedObject(t, engine, "conditional", "target", "original", "text/plain")
	ctx := t.Context()
	current, err := engine.HeadObject(ctx, "conditional", "target", "")
	if err != nil {
		t.Fatal(err)
	}
	upload, err := engine.CreateMultipartUpload(ctx, "conditional", "target", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	part, err := engine.UploadPart(ctx, "conditional", "target", upload.UploadID, 1, strings.NewReader("next"), 4)
	if err != nil {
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

	copyResponse := request(http.MethodPut, "/conditional/copy", "", map[string]string{
		"X-Amz-Copy-Source":          "/conditional/target",
		"X-Amz-Copy-Source-If-Match": `"stale"`,
	})
	if copyResponse.Code != http.StatusPreconditionFailed {
		t.Fatalf("copy returned %d: %s", copyResponse.Code, copyResponse.Body)
	}

	body := fmt.Sprintf("<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>", part.ETag)
	path := "/conditional/target?uploadId=" + upload.UploadID
	complete := request(http.MethodPost, path, body, map[string]string{"If-None-Match": "*"})
	if complete.Code != http.StatusPreconditionFailed {
		t.Fatalf("completion returned %d: %s", complete.Code, complete.Body)
	}
	after, err := engine.HeadObject(ctx, "conditional", "target", "")
	if err != nil || after.ETag != current.ETag {
		t.Fatalf("conditional failure changed the target: %+v, %v", after, err)
	}

	complete = request(http.MethodPost, path, body, map[string]string{"If-Match": `"` + current.ETag + `"`})
	if complete.Code != http.StatusOK {
		t.Fatalf("retry returned %d: %s", complete.Code, complete.Body)
	}
}

func TestLifecycleFilterXMLRoundTrip(t *testing.T) {
	for _, filter := range []string{
		"<Tag><Key>state</Key><Value>expired</Value></Tag>",
		"<ObjectSizeGreaterThan>100</ObjectSizeGreaterThan>",
		"<And><Prefix>logs/</Prefix><Tag><Key>state</Key><Value>expired</Value></Tag>" +
			"<Tag><Key>tier</Key><Value>cold</Value></Tag><ObjectSizeLessThan>1024</ObjectSizeLessThan></And>",
	} {
		body := "<LifecycleConfiguration><Rule><Status>Enabled</Status><Filter>" + filter +
			"</Filter><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>"
		config, err := decodeLifecycle(strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if err := config.Validate(); err != nil {
			t.Fatal(err)
		}
		encoded, err := xml.Marshal(config)
		if err != nil || !strings.Contains(string(encoded), "<Filter>"+filter+"</Filter>") {
			t.Fatalf("filter did not round-trip: %s, %v", encoded, err)
		}
		if _, err := decodeLifecycle(strings.NewReader(string(encoded))); err != nil {
			t.Fatalf("serialized rule cannot be read again: %v", err)
		}
		duplicate := strings.Replace(body, "</Filter>", "</Filter><Filter/>", 1)
		if _, err := decodeLifecycle(strings.NewReader(duplicate)); err == nil {
			t.Fatal("duplicate Filter was accepted")
		}
	}
}

func TestBucketQuotaS3ErrorPreservesObject(t *testing.T) {
	rt, engine, creds := newHardeningRouter(t)
	seedObject(t, engine, "quota-wire", "key", "original", "text/plain")
	if _, err := engine.SetBucketQuota("quota-wire", 8); err != nil {
		t.Fatal(err)
	}
	const path = "/quota-wire/key"
	req := httptest.NewRequest(http.MethodPut, path, nil)
	signPut(req, creds, "us-east-1", time.Now().UTC(), []byte("replacement"))
	resp := httptest.NewRecorder()
	rt.ServeHTTP(resp, req)
	if resp.Code != http.StatusForbidden || !strings.Contains(resp.Body.String(), "<Code>QuotaExceeded</Code>") {
		t.Fatalf("quota response: %d %s", resp.Code, resp.Body)
	}
	req = httptest.NewRequest(http.MethodGet, path, nil)
	signPut(req, creds, "us-east-1", time.Now().UTC(), nil)
	resp = httptest.NewRecorder()
	rt.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK || resp.Body.String() != "original" {
		t.Fatalf("object after rejected write: %d %s", resp.Code, resp.Body)
	}
}
