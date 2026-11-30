package main

import (
	"strings"
	"testing"

	"github.com/salvatorecorvaglia/stiva/internal/auth"
	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func TestServiceKeyRegistryLifecycle(t *testing.T) {
	dir := t.TempDir()
	secret := strings.Repeat("test-", 10)
	t.Setenv("STIVA_SERVICE_KEY_SECRET", secret)
	metadata, err := storage.NewMetadataStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := metadata.Close(); err != nil {
		t.Fatal(err)
	}
	if err := serviceKeyCommand([]string{"create", "--data-dir", dir, "--bucket", "backups", "--prefix", "app/", "--actions", "GetObject"}); err != nil {
		t.Fatal(err)
	}
	read := func() (string, []auth.ServiceKey) {
		t.Helper()
		metadata, err := storage.NewMetadataStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer metadata.Close()
		record, err := metadata.GetSystemValue(auth.ServiceKeysRecord)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := auth.DecodeServiceKeys(record, secret)
		if err != nil {
			t.Fatal(err)
		}
		return record, keys
	}
	record, keys := read()
	if len(keys) != 1 || strings.Contains(record, keys[0].SecretKey) || !keys[0].Allows("GetObject", "backups", "app/file") {
		t.Fatal("expected one encrypted scoped key")
	}
	if _, err := auth.DecodeServiceKeys(record, strings.Repeat("wrong", 8)); err == nil {
		t.Fatal("wrong registry secret was accepted")
	}
	if err := serviceKeyCommand([]string{"revoke", "--data-dir", dir, "--access-key", keys[0].AccessKey}); err != nil {
		t.Fatal(err)
	}
	if _, keys := read(); len(keys) != 0 {
		t.Fatal("revoked key remains in registry")
	}
}
