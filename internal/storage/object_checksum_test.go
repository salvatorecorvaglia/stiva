package storage

import (
	"io"
	"strings"
	"testing"
)

func TestObjectChecksumMetadataSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	open := func() *FilesystemEngine {
		t.Helper()
		engine, err := NewFilesystemEngine(dir, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = engine.Close() })
		return engine
	}
	engine := open()
	const bucket = "checksums"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	data := strings.Repeat("logical bytes ", 1024)
	for _, key := range []string{"legacy", "current"} {
		info, err := engine.PutObject(ctx, bucket, key, strings.NewReader(data), int64(len(data)), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		if key == "legacy" {
			info.Checksum = nil
			if err := engine.metadata.PutObjectMetaRaw(info); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	engine = open()
	for _, key := range []string{"legacy", "current"} {
		reader, info, err := engine.GetObject(ctx, bucket, key, "")
		if err != nil {
			t.Fatal(err)
		}
		read, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || string(read) != data {
			t.Fatalf("read %s: %v", key, err)
		}
		if key == "legacy" {
			if info.Checksum != nil {
				t.Fatal("legacy metadata should remain without checksum")
			}
			continue
		}
		header, digest := objectChecksumHash(ctx)
		_, _ = io.WriteString(digest, data)
		if info.Checksum == nil || *info.Checksum != *fullObjectChecksum(header, digest) {
			t.Fatalf("invalid persisted checksum: %+v", info.Checksum)
		}
	}
}
