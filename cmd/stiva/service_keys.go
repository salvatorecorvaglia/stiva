package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/salvatorecorvaglia/stiva/internal/auth"
	"github.com/salvatorecorvaglia/stiva/internal/config"
	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func serviceKeyCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("service-key requires create or revoke")
	}
	cfg := config.Load()
	flags := flag.NewFlagSet("service-key "+args[0], flag.ContinueOnError)
	dataDir := flags.String("data-dir", cfg.DataDir, "stopped Stiva data directory")
	bucket := flags.String("bucket", "", "exact bucket name")
	prefix := flags.String("prefix", "", "literal key prefix")
	actions := flags.String("actions", "", "comma-separated S3 actions")
	accessKey := flags.String("access-key", "", "key to revoke")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || (args[0] != "create" && args[0] != "revoke") {
		return errors.New("service-key requires create or revoke")
	}
	secret := cfg.ServiceKeySecret
	if len(secret) < 32 {
		return errors.New("STIVA_SERVICE_KEY_SECRET must have at least 32 characters")
	}
	if _, err := os.Stat(filepath.Join(*dataDir, "stiva.db")); err != nil { // #nosec G703 -- This local CLI flag explicitly selects the database directory.
		return fmt.Errorf("open existing Stiva data directory: %w", err)
	}
	metadata, err := storage.NewMetadataStore(*dataDir)
	if err != nil {
		return fmt.Errorf("open Stiva metadata with the server stopped: %w", err)
	}
	defer metadata.Close()
	record, err := metadata.GetSystemValue(auth.ServiceKeysRecord)
	if err != nil {
		return err
	}
	keys, err := auth.DecodeServiceKeys(record, secret)
	if err != nil {
		return err
	}
	var created *auth.Credentials
	switch args[0] {
	case "create":
		if !storage.IsValidBucketName(*bucket) {
			return errors.New("create requires a valid --bucket")
		}
		requested := strings.Split(*actions, ",")
		for _, action := range requested {
			if !auth.ValidServiceAction(action) {
				return fmt.Errorf("unknown service key action %q", action)
			}
		}
		if len(keys) >= 128 {
			return errors.New("service key registry is full")
		}
		credentials := auth.Credentials{AccessKey: "stiva-" + rand.Text(), SecretKey: rand.Text() + rand.Text()}
		keys = append(keys, auth.ServiceKey{Credentials: credentials, Bucket: *bucket, Prefix: *prefix, Actions: requested})
		created = &credentials
	case "revoke":
		index := slices.IndexFunc(keys, func(k auth.ServiceKey) bool { return k.AccessKey == *accessKey })
		if index < 0 {
			return errors.New("service access key not found")
		}
		keys = slices.Delete(keys, index, index+1)
	}
	record, err = auth.EncodeServiceKeys(keys, secret)
	if err != nil {
		return err
	}
	if err := metadata.PutSystemValue(auth.ServiceKeysRecord, record); err != nil {
		return err
	}
	if created != nil {
		return json.NewEncoder(os.Stdout).Encode(created) // #nosec G117 -- The create command returns the generated credentials to the operator.
	}
	return nil
}
