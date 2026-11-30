package backup_test

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/salvatorecorvaglia/stiva/internal/backup"
	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func TestBackupRestoreAndCorruption(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	archive := filepath.Join(root, "archive")
	restored := filepath.Join(root, "restored")
	engine, err := storage.NewFilesystemEngine(data, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.CreateBucket("production"); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := engine.SetBucketVersioning("production", "Enabled"); err != nil {
		t.Fatal(err)
	}
	if err := engine.PutBucketLifecycle("production", &storage.LifecycleConfiguration{
		Rules: []storage.LifecycleRule{{ID: "old-logs", Status: "Enabled", Prefix: "logs/",
			Expiration: &storage.LifecycleExpiration{Days: 30}}},
	}); err != nil {
		t.Fatal(err)
	}
	put := func(ctx context.Context, key, payload string) *storage.ObjectInfo {
		t.Helper()
		info, err := engine.PutObject(ctx, "production", key, strings.NewReader(payload), int64(len(payload)), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	const dataKey = "nested/data.db"
	historical := put(ctx, dataKey, "previous version")
	payload := strings.Repeat("backup payload", 1000)
	put(ctx, dataKey, payload)
	deleted := put(ctx, "deleted", "deleted object")
	isMarker, marker, err := engine.DeleteObject("production", "deleted", "")
	if err != nil || !isMarker || marker == "" {
		t.Fatalf("create delete marker: %s %v", marker, err)
	}
	customerKey := []byte(strings.Repeat("k", 32))
	keyMD5 := md5.Sum(customerKey)
	protectedCtx := context.WithValue(ctx, storage.SSECContextKey, &storage.SSECParams{
		Algorithm: "AES256", Key: customerKey, KeyMD5: base64.StdEncoding.EncodeToString(keyMD5[:]),
	})
	put(protectedCtx, "protected", "encrypted content")
	// A live server owns the central database exclusively.
	if err := backup.Create(data, archive); err == nil {
		t.Fatal("backup accepted a running engine")
	}
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	if err := backup.Create(data, archive); err != nil {
		t.Fatal(err)
	}
	if err := backup.Verify(archive); err != nil {
		t.Fatal(err)
	}
	if err := backup.Restore(archive, restored); err != nil {
		t.Fatal(err)
	}
	if err := backup.Restore(archive, restored); err == nil {
		t.Fatal("restore overwrote an existing destination")
	}
	recovered, err := storage.NewFilesystemEngine(restored, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	assertRead := func(ctx context.Context, key, version, want string) {
		t.Helper()
		reader, _, err := recovered.GetObject(ctx, "production", key, version)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(reader)
		reader.Close()
		if err != nil || string(got) != want {
			t.Fatalf("restored data mismatch for %s version %q: %v", key, version, err)
		}
	}
	assertRead(ctx, dataKey, "", payload)
	assertRead(ctx, dataKey, historical.VersionID, "previous version")
	assertRead(ctx, "deleted", deleted.VersionID, "deleted object")
	assertRead(protectedCtx, "protected", "", "encrypted content")
	if info, err := recovered.HeadObject(ctx, "production", "deleted", ""); err == nil ||
		info == nil || !info.IsDeleteMarker || info.VersionID != marker {
		t.Fatalf("restored delete marker: %+v, %v", info, err)
	}
	if status, err := recovered.GetBucketVersioning("production"); err != nil || status != "Enabled" {
		t.Fatalf("restored versioning: %s, %v", status, err)
	}
	if lifecycle, err := recovered.GetBucketLifecycle("production"); err != nil ||
		len(lifecycle.Rules) != 1 || lifecycle.Rules[0].EffectivePrefix() != "logs/" {
		t.Fatalf("restored lifecycle: %+v, %v", lifecycle, err)
	}
	if err := os.WriteFile(filepath.Join(archive, "extra"), []byte("unexpected"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := backup.Verify(archive); err == nil {
		t.Fatal("extra file accepted")
	}
	if err := os.Remove(filepath.Join(archive, "extra")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archive, "stiva.db"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := backup.Restore(archive, filepath.Join(root, "bad")); err == nil {
		t.Fatal("corrupt backup restored")
	}
}

func TestBackupRejectsNestedDestination(t *testing.T) {
	root := t.TempDir()
	if err := backup.Create(root, filepath.Join(root, "nested")); err == nil {
		t.Fatal("nested backup accepted")
	}
}

func TestBackupRejectsMalformedAndUnsafeSources(t *testing.T) {
	root := t.TempDir()
	for _, raw := range []string{"{", `{"version":2,"files":{"stiva.db":"x"}}`, `{"version":1,"files":{}}`} {
		p := filepath.Join(root, "backup-manifest.json")
		if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if err := backup.Verify(root); err == nil {
			t.Fatalf("invalid manifest accepted: %s", raw)
		}
	}
	if err := backup.Verify(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing backup accepted")
	}
	if err := backup.Restore(root, filepath.Join(root, "restore")); err == nil {
		t.Fatal("invalid backup restored")
	}
	// A symlink anywhere in a backup is rejected before reading its target.
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := backup.Verify(root); err == nil {
		t.Fatal("symlink accepted")
	}
	if err := backup.Create(root, filepath.Join(t.TempDir(), "backup")); err == nil {
		t.Fatal("symlink data directory accepted")
	}
}
