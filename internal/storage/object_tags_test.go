package storage

import (
	"strings"
	"testing"
)

func TestLegacyNullVersionTagsSurvivePromotion(t *testing.T) {
	fs := setupTestEngine(t)
	const bucket, key = "tags-bucket", "item"
	if err := fs.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	first, err := fs.PutObject(ctx, bucket, key, strings.NewReader("old"), 3, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.SetBucketVersioning(bucket, "Enabled"); err != nil {
		t.Fatal(err)
	}
	selected, err := fs.SetObjectTags(bucket, key, "null", []ObjectTag{{Key: "stage", Value: "legacy"}})
	if err != nil || selected != "null" {
		t.Fatalf("tag legacy: %q, %v", selected, err)
	}
	if _, err := fs.PutObject(ctx, bucket, key, strings.NewReader("new"), 3, "text/plain"); err != nil {
		t.Fatal(err)
	}
	historical, err := fs.HeadObject(ctx, bucket, key, "null")
	if err != nil {
		t.Fatal(err)
	}
	if historical.ETag != first.ETag || historical.LastModified != first.LastModified ||
		len(historical.Tags) != 1 || historical.Tags[0].Value != "legacy" {
		t.Fatalf("legacy metadata changed after promotion: %+v", historical)
	}
	if tags, _, err := fs.GetObjectTags(bucket, key, ""); err != nil || len(tags) != 0 {
		t.Fatalf("unexpected current tags: %v, %v", tags, err)
	}
}
