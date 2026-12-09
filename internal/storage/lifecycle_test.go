package storage

import (
	"context"
	"encoding/xml"
	"errors"
	"strings"
	"testing"
	"time"
)

// newLifecycleTestEngine returns an engine with one bucket holding an object
// under logs/ and one outside it, both backdated so any rule matching them
// with Days=1 would expire them.
func newLifecycleTestEngine(t *testing.T) (*FilesystemEngine, string) {
	t.Helper()
	engine, err := NewFilesystemEngine(t.TempDir(), nil, "")
	if err != nil {
		t.Fatalf("NewFilesystemEngine: %v", err)
	}
	t.Cleanup(func() { engine.Close() })

	const bucket = "lifecycle-bucket"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	for _, key := range []string{"logs/old.log", "keep/important.dat"} {
		info, err := engine.PutObject(context.Background(), bucket, key, strings.NewReader("x"), 1, "text/plain")
		if err != nil {
			t.Fatalf("PutObject %s: %v", key, err)
		}
		info.LastModified = time.Now().UTC().Add(-48 * time.Hour)
		if err := engine.Metadata().PutObjectMetaRaw(info); err != nil {
			t.Fatalf("PutObjectMetaRaw %s: %v", key, err)
		}
	}
	return engine, bucket
}

func objectExists(t *testing.T, engine *FilesystemEngine, bucket, key string) bool {
	t.Helper()
	_, err := engine.HeadObject(context.Background(), bucket, key, "")
	return err == nil
}

// TestLifecyclePrefixFormsOnlyExpireMatchingKeys is the regression test for
// rules that silently applied to the whole bucket. Only <Filter><Prefix> was
// parsed; the legacy rule-level <Prefix> (still sent by s3cmd and older SDKs)
// and <Filter><And><Prefix> both decoded to an empty prefix, so a rule meant
// for logs/ expired every object in the bucket.
func TestLifecyclePrefixFormsOnlyExpireMatchingKeys(t *testing.T) {
	cases := map[string]string{
		"filter prefix": `<LifecycleConfiguration><Rule><ID>r</ID><Filter><Prefix>logs/</Prefix></Filter>` +
			`<Status>Enabled</Status><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`,
		"legacy rule-level prefix": `<LifecycleConfiguration><Rule><ID>r</ID><Prefix>logs/</Prefix>` +
			`<Status>Enabled</Status><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`,
		"and operator prefix": `<LifecycleConfiguration><Rule><ID>r</ID><Filter><And><Prefix>logs/</Prefix></And></Filter>` +
			`<Status>Enabled</Status><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			engine, bucket := newLifecycleTestEngine(t)

			var lc LifecycleConfiguration
			if err := xml.Unmarshal([]byte(body), &lc); err != nil {
				t.Fatalf("xml.Unmarshal: %v", err)
			}
			if err := engine.PutBucketLifecycle(bucket, &lc); err != nil {
				t.Fatalf("PutBucketLifecycle: %v", err)
			}
			if err := engine.CleanExpiredObjects(context.Background()); err != nil {
				t.Fatalf("CleanExpiredObjects: %v", err)
			}

			if objectExists(t, engine, bucket, "logs/old.log") {
				t.Error("logs/old.log should have expired")
			}
			if !objectExists(t, engine, bucket, "keep/important.dat") {
				t.Fatal("keep/important.dat was deleted by a rule scoped to logs/")
			}
		})
	}
}

// Reject ambiguous or inapplicable filters before the sweep can use them.
func TestLifecycleInvalidFiltersAreRejected(t *testing.T) {
	cases := map[string]string{
		"uncombined filters": `<LifecycleConfiguration><Rule><ID>r</ID><Filter><Prefix>logs/</Prefix><Tag><Key>k</Key><Value>v</Value></Tag></Filter>` +
			`<Status>Enabled</Status><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`,
		"multiple size filters": `<LifecycleConfiguration><Rule><ID>r</ID><Filter><ObjectSizeGreaterThan>1024</ObjectSizeGreaterThan><ObjectSizeLessThan>2048</ObjectSizeLessThan></Filter>` +
			`<Status>Enabled</Status><Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			engine, bucket := newLifecycleTestEngine(t)

			var lc LifecycleConfiguration
			if err := xml.Unmarshal([]byte(body), &lc); err != nil {
				t.Fatalf("xml.Unmarshal: %v", err)
			}
			err := engine.PutBucketLifecycle(bucket, &lc)
			var s3Err *S3Error
			if !errors.As(err, &s3Err) || s3Err.Code != "MalformedXML" {
				t.Fatalf("PutBucketLifecycle error = %v, want MalformedXML", err)
			}

			if _, err := engine.GetBucketLifecycle(bucket); err == nil {
				t.Error("a rejected configuration must not be stored")
			}
		})
	}
}

func TestLifecycleMalformedRulesAreRejected(t *testing.T) {
	cases := map[string]*LifecycleConfiguration{
		"no rules": {},
		"prefix and filter prefix both set": {Rules: []LifecycleRule{{
			ID: "r", Status: "Enabled", Prefix: "a/", Filter: LifecycleFilter{Prefix: "b/"},
			Expiration: &LifecycleExpiration{Days: 1},
		}}},
		"unknown status": {Rules: []LifecycleRule{{
			ID: "r", Status: "On", Expiration: &LifecycleExpiration{Days: 1},
		}}},
		"negative days": {Rules: []LifecycleRule{{
			ID: "r", Status: "Enabled", Expiration: &LifecycleExpiration{Days: -1},
		}}},
	}

	for name, lc := range cases {
		t.Run(name, func(t *testing.T) {
			engine, bucket := newLifecycleTestEngine(t)
			err := engine.PutBucketLifecycle(bucket, lc)
			var s3Err *S3Error
			if !errors.As(err, &s3Err) {
				t.Fatalf("PutBucketLifecycle error = %v, want an S3Error", err)
			}
		})
	}
}

// TestLifecycleRuleEffectivePrefix pins down the normalization the sweep relies on.
func TestLifecycleRuleEffectivePrefix(t *testing.T) {
	cases := []struct {
		rule LifecycleRule
		want string
	}{
		{LifecycleRule{}, ""},
		{LifecycleRule{Prefix: "legacy/"}, "legacy/"},
		{LifecycleRule{Filter: LifecycleFilter{Prefix: "filter/"}}, "filter/"},
		{LifecycleRule{Filter: LifecycleFilter{And: &LifecycleAndOperator{Prefix: "and/"}}}, "and/"},
	}
	for _, tc := range cases {
		if got := tc.rule.EffectivePrefix(); got != tc.want {
			t.Errorf("EffectivePrefix(%+v) = %q, want %q", tc.rule, got, tc.want)
		}
	}
}

// TestCleanupSweepsStopWhenCancelled: the hourly sweeps used to ignore
// shutdown entirely, so Close could run while a sweep was still deleting
// objects and using the metadata databases. They now take a context and stop
// between items once it is cancelled.
func TestCleanupSweepsStopWhenCancelled(t *testing.T) {
	engine, bucket := newLifecycleTestEngine(t)
	lc := &LifecycleConfiguration{Rules: []LifecycleRule{{
		ID: "all", Status: "Enabled", Expiration: &LifecycleExpiration{Days: 1},
	}}}
	if err := engine.PutBucketLifecycle(bucket, lc); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.CreateMultipartUpload(context.Background(), bucket, "upload.bin", "application/octet-stream"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := engine.CleanExpiredObjects(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("CleanExpiredObjects with a cancelled context returned %v, want context.Canceled", err)
	}
	if !objectExists(t, engine, bucket, "logs/old.log") || !objectExists(t, engine, bucket, "keep/important.dat") {
		t.Error("a cancelled sweep still deleted objects")
	}

	if err := engine.CleanExpiredMultipartUploads(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("CleanExpiredMultipartUploads with a cancelled context returned %v, want context.Canceled", err)
	}
	uploads, _, err := engine.ListMultipartUploads(bucket, "", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(uploads) != 1 {
		t.Error("a cancelled sweep still aborted multipart uploads")
	}
}

func TestLifecycleTagAndSizeConjunction(t *testing.T) {
	engine, bucket := newLifecycleTestEngine(t)
	ctx := t.Context()
	minSize, maxSize := int64(2), int64(5)
	tag := ObjectTag{Key: "state", Value: "expired"}
	tier := ObjectTag{Key: "tier", Value: "cold"}
	rule := LifecycleRule{
		Status: "Enabled",
		Filter: LifecycleFilter{And: &LifecycleAndOperator{
			Prefix: "logs/", Tags: []LifecycleTag{tag, tier},
			ObjectSizeGreaterThan: &minSize, ObjectSizeLessThan: &maxSize,
		}},
		Expiration: &LifecycleExpiration{Days: 1},
	}
	cases := []struct {
		key, data string
		tags      []ObjectTag
		expires   bool
	}{
		{"logs/match", "xyz", []ObjectTag{tag, tier}, true},
		{"outside/match", "xyz", []ObjectTag{tag, tier}, false},
		{"logs/missing-tag", "xyz", []ObjectTag{tag}, false},
		{"logs/wrong-tag", "xyz", []ObjectTag{tag, {Key: "tier", Value: "hot"}}, false},
		{"logs/min-bound", "xx", []ObjectTag{tag, tier}, false},
		{"logs/max-bound", "xxxxx", []ObjectTag{tag, tier}, false},
	}
	for _, tc := range cases {
		info, err := engine.PutObject(ctx, bucket, tc.key, strings.NewReader(tc.data), int64(len(tc.data)), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		info.LastModified = time.Now().UTC().Add(-48 * time.Hour)
		info.Tags = tc.tags
		if err := engine.Metadata().PutObjectMetaRaw(info); err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.PutBucketLifecycle(bucket, &LifecycleConfiguration{Rules: []LifecycleRule{rule}}); err != nil {
		t.Fatal(err)
	}
	if err := engine.CleanExpiredObjects(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		exists := objectExists(t, engine, bucket, tc.key)
		if exists == tc.expires {
			t.Errorf("object %s exists = %t, want %t", tc.key, exists, !tc.expires)
		}
	}
}

func TestLifecycleRechecksTagAfterScan(t *testing.T) {
	engine, bucket := newLifecycleTestEngine(t)
	ctx := t.Context()
	if err := engine.SetBucketVersioning(bucket, "Enabled"); err != nil {
		t.Fatal(err)
	}
	tag := ObjectTag{Key: "state", Value: "expired"}
	rule := LifecycleRule{
		Status: "Enabled", Filter: LifecycleFilter{Tag: &tag},
		Expiration:                  &LifecycleExpiration{Days: 1},
		NoncurrentVersionExpiration: &NoncurrentVersionExpiration{NoncurrentDays: 1},
	}
	const key = "versioned"
	versions := make([]*ObjectInfo, 0, 2)
	for _, value := range []string{"old", "new"} {
		info, err := engine.PutObject(ctx, bucket, key, strings.NewReader(value), 3, "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := engine.SetObjectTags(bucket, key, info.VersionID, []ObjectTag{tag}); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, info)
	}
	old, current := versions[0], versions[1]
	future := time.Now().Add(48 * time.Hour)

	// Simulate tag changes after the sweep selected both candidates.
	for _, info := range versions {
		if _, err := engine.SetObjectTags(bucket, key, info.VersionID, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := engine.expireCurrentVersion(bucket, key, current.VersionID, current.LastModified, rule); err != nil {
		t.Fatal(err)
	}
	if err := engine.expireNoncurrentVersion(bucket, key, old.VersionID, future, 24*time.Hour, rule); err != nil {
		t.Fatal(err)
	}
	for _, info := range versions {
		if _, err := engine.HeadObject(ctx, bucket, key, info.VersionID); err != nil {
			t.Fatalf("version %s expired after its tag was removed: %v", info.VersionID, err)
		}
	}
	if latest, err := engine.HeadObject(ctx, bucket, key, ""); err != nil || latest.VersionID != current.VersionID {
		t.Fatalf("current selection changed: %+v, %v", latest, err)
	}
	if _, err := engine.SetObjectTags(bucket, key, old.VersionID, []ObjectTag{tag}); err != nil {
		t.Fatal(err)
	}
	if err := engine.expireNoncurrentVersion(bucket, key, old.VersionID, future, 24*time.Hour, rule); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.HeadObject(ctx, bucket, key, old.VersionID); err == nil {
		t.Fatal("tagged noncurrent version did not expire")
	}
}

func TestLifecycleRejectsOverflowingRetention(t *testing.T) {
	maxDays := int((1<<63 - 1) / int64(lifecycleDay))
	cases := []LifecycleRule{
		{Status: "Enabled", Expiration: &LifecycleExpiration{Days: maxDays + 1}},
		{Status: "Enabled", NoncurrentVersionExpiration: &NoncurrentVersionExpiration{NoncurrentDays: maxDays + 1}},
		{Status: "Enabled", AbortIncompleteMultipartUpload: &AbortIncompleteMultipartUpload{DaysAfterInitiation: maxDays + 1}},
	}
	for _, rule := range cases {
		if err := rule.validate(); err == nil {
			t.Errorf("accepted a rule above the maximum duration: %+v", rule)
		}
	}
	if !validLifecycleDays(maxDays) || validLifecycleDays(0) {
		t.Fatal("incorrect lifecycle interval boundary")
	}
}
