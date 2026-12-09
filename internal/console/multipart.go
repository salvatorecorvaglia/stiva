package console

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"

	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func (h *Handler) initiateMultipart(w http.ResponseWriter, r *http.Request, bucket string) {
	var req struct {
		Key         string `json:"key"`
		ContentType string `json:"contentType"`
		Resumable   bool   `json:"resumable"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
		return
	}
	if req.Key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing key"})
		return
	}
	if req.ContentType == "" {
		req.ContentType = "application/octet-stream"
	}

	ctx := r.Context()
	if req.Resumable {
		ctx = storage.WithMultipartResume(ctx)
	}
	info, err := h.engine.CreateMultipartUpload(ctx, bucket, req.Key, req.ContentType)
	if err != nil {
		writeStorageError(w, err, "failed to start multipart upload")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"uploadId": info.UploadID,
		"key":      info.Key,
	})
}

// uploadPart streams a single multipart chunk to the engine.
//
// Like uploadObject, it reads the multipart body part-by-part rather than
// calling ParseMultipartForm, which spooled the whole chunk into the *OS* temp
// directory — ignoring STIVA_DATA_DIR — before any of it reached storage. That
// fix was applied to uploadObject but not here, even though parts are the
// larger of the two by design.
//
// Streaming means the metadata fields are only visible if they precede the file
// part. The console sends them in that order; a client that does not is told so
// explicitly rather than having its upload silently misfiled.
func (h *Handler) uploadPart(w http.ResponseWriter, r *http.Request, bucket string) {
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to parse upload"})
		return
	}

	var (
		uploadID   = r.URL.Query().Get("uploadId")
		key        = r.URL.Query().Get("key")
		partNumber int
		partInfo   *storage.PartInfo
	)
	if v := r.URL.Query().Get("partNumber"); v != "" {
		partNumber, _ = strconv.Atoi(v)
	}

	readField := func(part *multipart.Part) (string, error) {
		buf, err := io.ReadAll(io.LimitReader(part, 4096))
		part.Close()
		return string(buf), err
	}

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to parse upload"})
			return
		}

		switch part.FormName() {
		case "uploadId":
			v, err := readField(part)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
				return
			}
			if uploadID == "" {
				uploadID = v
			}

		case "key":
			v, err := readField(part)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
				return
			}
			if key == "" {
				key = v
			}

		case "partNumber":
			v, err := readField(part)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
				return
			}
			if partNumber == 0 {
				partNumber, _ = strconv.Atoi(v)
			}

		case "file":
			if partNumber < 1 || partNumber > storage.MaxPartNumber {
				part.Close()
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error": fmt.Sprintf("part number must be between 1 and %d, and must be sent before the file part", storage.MaxPartNumber),
				})
				return
			}
			if uploadID == "" || key == "" {
				part.Close()
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error": "uploadId and key must be sent before the file part",
				})
				return
			}

			// Size is unknown when streaming, so pass -1 and let the engine
			// record whatever was actually written.
			partInfo, err = h.engine.UploadPart(r.Context(), bucket, key, uploadID, partNumber, part, -1)
			part.Close()
			if err != nil {
				writeStorageError(w, err, "failed to upload part")
				return
			}

		default:
			part.Close()
		}
	}

	if partInfo == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no file chunk provided"})
		return
	}

	result := map[string]any{"etag": partInfo.ETag, "partNumber": partInfo.PartNumber}
	if partInfo.Checksum != nil && partInfo.Checksum.Header == "x-amz-checksum-sha256" {
		result["sha256"] = partInfo.Checksum.Value
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) completeMultipart(w http.ResponseWriter, r *http.Request, bucket string) {
	var req struct {
		UploadID string `json:"uploadId"`
		Key      string `json:"key"`
		Parts    []struct {
			PartNumber int    `json:"partNumber"`
			ETag       string `json:"etag"`
			SHA256     string `json:"sha256"`
		} `json:"parts"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
		return
	}

	if len(req.Parts) > maxCompleteParts {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("too many parts: at most %d are allowed", maxCompleteParts),
		})
		return
	}

	var s3Parts []storage.CompletePart
	for _, p := range req.Parts {
		entry := storage.CompletePart{
			PartNumber: p.PartNumber,
			ETag:       p.ETag,
		}
		if p.SHA256 != "" {
			entry.Checksums = map[string]string{"x-amz-checksum-sha256": p.SHA256}
		}
		s3Parts = append(s3Parts, entry)
	}

	info, err := h.engine.CompleteMultipartUpload(storage.WithMultipartResume(r.Context()), bucket, req.Key, req.UploadID, s3Parts)
	if err != nil {
		writeStorageError(w, err, "failed to complete multipart upload")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"key":  info.Key,
		"size": info.Size,
		"etag": info.ETag,
	})
}

func (h *Handler) abortMultipart(w http.ResponseWriter, r *http.Request, bucket string) {
	var req struct {
		UploadID string `json:"uploadId"`
		Key      string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
		return
	}

	err := h.engine.AbortMultipartUpload(bucket, req.Key, req.UploadID)
	if err != nil {
		writeStorageError(w, err, "failed to abort multipart upload")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "aborted"})
}
