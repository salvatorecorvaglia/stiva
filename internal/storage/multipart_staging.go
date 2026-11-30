package storage

import (
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// multipartStaging accounts for the byte lengths of multipart part files and
// active assembly files. The lock covers reservation and release, not disk I/O.
type multipartStaging struct {
	mu      sync.Mutex
	limit   int64
	used    int64
	root    string
	parts   map[string]map[string]int64 // upload directory -> file -> bytes
	metrics *MetricsTracker
}

// SetMultipartStagingLimit must run before serving requests, after selecting
// the metrics tracker. Zero disables staging accounting and enforcement.
func (fs *FilesystemEngine) SetMultipartStagingLimit(limit int64) error {
	if limit < 0 {
		return errors.New("multipart staging limit must not be negative")
	}
	if limit == 0 {
		fs.multipartStaging = nil
		atomic.StoreInt64(&fs.Metrics().MultipartStagingLimit, 0)
		atomic.StoreInt64(&fs.Metrics().MultipartStagingBytes, 0)
		return nil
	}
	root := filepath.Join(fs.dataDir, "multipart")
	staging := &multipartStaging{
		limit: limit, root: root, parts: make(map[string]map[string]int64), metrics: fs.Metrics(),
	}
	err := filepath.WalkDir(root, func(path string, entry iofs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() < 0 || info.Size() > math.MaxInt64-staging.used {
			return errors.New("invalid multipart staging file size")
		}
		staging.used += info.Size()
		staging.recordPart(path, info.Size())
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan multipart staging files: %w", err)
	}
	atomic.StoreInt64(&staging.metrics.MultipartStagingLimit, limit)
	staging.publishUsage()
	fs.multipartStaging = staging
	return nil
}

func (s *multipartStaging) publishUsage() {
	atomic.StoreInt64(&s.metrics.MultipartStagingBytes, s.used)
}

func (s *multipartStaging) reserve(bytes int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bytes > 0 && bytes > s.limit-s.used {
		return &S3Error{Code: "MultipartStagingLimitExceeded", Message: "The temporary multipart storage limit would be exceeded."}
	}
	s.used += bytes
	s.publishUsage()
	return nil
}

func (s *multipartStaging) release(bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.used -= bytes
	s.publishUsage()
}

// Parts live below multipart/<bucket>/<upload ID>/<object key>. Group by
// upload root so Abort and Complete release nested object-key paths as well.
func (s *multipartStaging) uploadDirectory(path string) string {
	relative, err := filepath.Rel(s.root, path)
	if err == nil {
		fields := strings.SplitN(relative, string(filepath.Separator), 3)
		if len(fields) == 3 {
			return filepath.Join(s.root, fields[0], fields[1])
		}
	}
	return filepath.Dir(path)
}

// recordPart runs with the lock held, or during startup before publication.
func (s *multipartStaging) recordPart(path string, bytes int64) {
	dir := s.uploadDirectory(path)
	if s.parts[dir] == nil {
		s.parts[dir] = make(map[string]int64)
	}
	s.parts[dir][path] = bytes
}

func (s *multipartStaging) releasePart(path string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.uploadDirectory(path)
	parts := s.parts[dir]
	s.used -= parts[path]
	delete(parts, path)
	if len(parts) == 0 {
		delete(s.parts, dir)
	}
	s.publishUsage()
}

func (fs *FilesystemEngine) removeMultipartStagingDir(path string) error {
	if err := removeUploadDir(path); err != nil {
		return err
	}
	if s := fs.multipartStaging; s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, bytes := range s.parts[path] {
			s.used -= bytes
		}
		delete(s.parts, path)
		s.publishUsage()
	}
	return nil
}

type multipartStagingWriter struct {
	dest    io.Writer
	staging *multipartStaging
	bytes   int64
}

// Without a limit, return the original writer so io.Copy can use file-to-file
// transfers for an uncompressed assembly.
func (fs *FilesystemEngine) stageMultipart(dest io.Writer) (io.Writer, *multipartStagingWriter) {
	if fs.multipartStaging == nil {
		return dest, nil
	}
	writer := &multipartStagingWriter{dest: dest, staging: fs.multipartStaging}
	return writer, writer
}

func (w *multipartStagingWriter) Write(data []byte) (int, error) {
	if err := w.staging.reserve(int64(len(data))); err != nil {
		return 0, err
	}
	n, err := w.dest.Write(data)
	if unused := len(data) - n; unused > 0 {
		w.staging.release(int64(unused))
	}
	w.bytes += int64(n)
	return n, err
}

func (w *multipartStagingWriter) commitPart(path string) {
	if w != nil {
		w.staging.mu.Lock()
		defer w.staging.mu.Unlock()
		w.staging.recordPart(path, w.bytes)
		w.bytes = 0 // The part record now owns the reservation.
	}
}

func (w *multipartStagingWriter) release() {
	if w != nil && w.bytes > 0 {
		w.staging.release(w.bytes)
		w.bytes = 0
	}
}

func removeMultipartStagingFile(path string) bool {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("[Storage] Could not remove multipart staging file", "path", path, "error", err)
		return false
	}
	return true
}
