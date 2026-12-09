package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"
)

// RecoverOrphans holds the same exclusive central database lock as the server.
// It inventories all references before reporting or removing any candidates.
func RecoverOrphans(dataDir string, apply bool, report io.Writer) error {
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	open := func(name string, readOnly bool) (*bolt.DB, error) {
		info, err := root.Lstat(name)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("metadata is not a regular file: %s", name)
		}
		return bolt.Open(filepath.Join(dataDir, name), 0600, &bolt.Options{ReadOnly: readOnly, Timeout: time.Second})
	}
	central, err := open("stiva.db", false)
	if err != nil {
		return fmt.Errorf("lock stopped data directory: %w", err)
	}
	defer central.Close()

	blobs := make(map[string]bool)
	uploads := make(map[string]bool)
	registered := make(map[string]bool)
	inventory := func(tx *bolt.Tx) error {
		if objects := tx.Bucket(objectsBucket); objects != nil {
			if err := objects.ForEach(func(_, value []byte) error {
				var info ObjectInfo
				if err := json.Unmarshal(value, &info); err != nil {
					return err
				}
				if info.BlobID != "" {
					if !IsValidBucketName(info.Bucket) || !isBlobID(info.BlobID) {
						return errors.New("invalid object blob reference")
					}
					blobs[info.Bucket+"/"+info.BlobID] = true
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if parts := tx.Bucket(multipartBucket); parts != nil {
			return parts.ForEach(func(_, value []byte) error {
				var upload MultipartMeta
				if err := json.Unmarshal(value, &upload); err != nil {
					return err
				}
				if !IsValidBucketName(upload.Bucket) || !canonicalUploadID(upload.UploadID) {
					return errors.New("invalid multipart upload reference")
				}
				uploads[upload.Bucket+"/"+upload.UploadID] = true
				return nil
			})
		}
		return nil
	}
	if err := central.View(func(tx *bolt.Tx) error {
		buckets := tx.Bucket(bucketsBucket)
		if buckets == nil {
			return errors.New("missing bucket registry")
		}
		if err := buckets.ForEach(func(key, _ []byte) error {
			if !IsValidBucketName(string(key)) {
				return errors.New("invalid bucket registry entry")
			}
			registered[string(key)] = true
			return nil
		}); err != nil {
			return err
		}
		return inventory(tx)
	}); err != nil {
		return err
	}
	metadata, err := root.Lstat("metadata")
	if err != nil || !metadata.IsDir() {
		return errors.New("metadata directory is missing or is not a directory")
	}
	entries, err := fs.ReadDir(root.FS(), "metadata")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		bucket, ok := strings.CutSuffix(entry.Name(), ".db")
		if !ok {
			continue
		}
		db, err := open("metadata/"+entry.Name(), true)
		if err != nil {
			return err
		}
		if err := errors.Join(db.View(func(tx *bolt.Tx) error {
			if tx.Bucket(objectsBucket) == nil || tx.Bucket(multipartBucket) == nil {
				return errors.New("missing object or multipart metadata")
			}
			return inventory(tx)
		}), db.Close()); err != nil {
			return fmt.Errorf("inventory %s: %w", entry.Name(), err)
		}
		delete(registered, bucket)
	}

	var candidates []string
	for _, dir := range []string{"blobs", "multipart"} {
		if err := fs.WalkDir(root.FS(), dir, func(path string, entry fs.DirEntry, walkErr error) error {
			if errors.Is(walkErr, fs.ErrNotExist) && path == dir {
				return nil
			}
			if walkErr != nil {
				return walkErr
			}
			parts := strings.Split(path, "/")
			if len(parts) < 3 || !IsValidBucketName(parts[1]) {
				return nil
			}
			bucket := parts[1]
			if dir == "multipart" && len(parts) == 3 && entry.IsDir() && canonicalUploadID(parts[2]) {
				if registered[bucket] {
					return fmt.Errorf("missing metadata database for %s", bucket)
				}
				if !uploads[bucket+"/"+parts[2]] {
					candidates = append(candidates, path)
				}
				return fs.SkipDir
			}
			if dir == "blobs" && len(parts) == 5 && entry.Type().IsRegular() {
				id := parts[4]
				if isBlobID(id) && parts[2] == id[:2] && parts[3] == id[2:4] {
					if registered[bucket] {
						return fmt.Errorf("missing metadata database for %s", bucket)
					}
					if !blobs[bucket+"/"+id] {
						candidates = append(candidates, path)
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, path := range candidates {
		if _, err := fmt.Fprintln(report, path); err != nil {
			return err
		}
		if apply {
			remove := root.Remove
			if strings.HasPrefix(path, "multipart/") {
				remove = root.RemoveAll
			}
			if err := remove(path); err != nil {
				return err
			}
		}
	}
	return nil
}

func canonicalUploadID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
