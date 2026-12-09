package storage

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStartupSweepRemovesOrphanedTempFiles covers the startup sweep that
// reclaims partial files left by a crash. Its prefix list omitted
// "stiva-chunked-" — the temp files decodeStreamingPayload writes for
// aws-chunked uploads — so those were never reclaimed, by the sweep or
// otherwise.
func TestStartupSweepRemovesOrphanedTempFiles(t *testing.T) {
	dataDir := t.TempDir()

	dirs := map[string]string{
		"buckets":   filepath.Join(dataDir, "buckets"),
		"multipart": filepath.Join(dataDir, "multipart"),
		"tmp":       filepath.Join(dataDir, "tmp"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	orphans := []string{
		filepath.Join(dirs["buckets"], ".stiva-tmp-123"),
		filepath.Join(dirs["buckets"], ".stiva-multipart-123"),
		filepath.Join(dirs["multipart"], ".part-tmp-123"),
		filepath.Join(dirs["tmp"], "stiva-body-123"),
		filepath.Join(dirs["tmp"], "stiva-chunked-123"),
	}
	for _, f := range orphans {
		if err := os.WriteFile(f, []byte("partial"), 0o600); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
	}

	// A real object file must survive the sweep.
	keep := filepath.Join(dirs["buckets"], "real-object.txt")
	if err := os.WriteFile(keep, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write %s: %v", keep, err)
	}

	eng, err := NewFilesystemEngine(dataDir, nil, "")
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	defer eng.Close()

	for _, f := range orphans {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("orphaned temp file %s was not swept", filepath.Base(f))
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("sweep removed a real object file: %v", err)
	}
}

func TestStartupSweepDoesNotFollowExternalDirectorySymlink(t *testing.T) {
	dataDir := t.TempDir()
	outside := t.TempDir()
	keep := filepath.Join(outside, ".stiva-tmp-external")
	if err := os.WriteFile(keep, []byte("external data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dataDir, "buckets")); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	cleanupOrphanedTempFiles(dataDir)
	data, err := os.ReadFile(keep)
	if err != nil || string(data) != "external data" {
		t.Fatalf("cleanup escaped its root: data=%q error=%v", data, err)
	}
}

func TestRecoverOrphansPreservesLiveData(t *testing.T) {
	dir := t.TempDir()
	engine, err := NewFilesystemEngine(dir, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	const bucket = "recover-test"
	if err := engine.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	live, err := engine.PutObject(t.Context(), bucket, "live", strings.NewReader("data"), 4, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := engine.CreateMultipartUpload(t.Context(), bucket, "pending", "")
	if err != nil {
		t.Fatal(err)
	}
	_, orphan, err := engine.newBlob(bucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan, []byte("unused"), 0600); err != nil {
		t.Fatal(err)
	}
	livePath := engine.blobPath(bucket, live.BlobID)
	pendingDir, err := engine.multipartUploadPath(bucket, pending.UploadID)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	var report strings.Builder
	if err := RecoverOrphans(dir, false, &report); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(report.String(), filepath.Base(orphan)) {
		t.Fatalf("orphan was not reported: %s", report.String())
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatal(err)
	}
	if err := RecoverOrphans(dir, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan was not removed: %v", err)
	}
	for _, path := range []string{livePath, pendingDir} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("live path %s: %v", path, err)
		}
	}
}
