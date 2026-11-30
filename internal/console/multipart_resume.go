package console

import (
	"net/http"
)

func (h *Handler) multipartStatus(w http.ResponseWriter, r *http.Request, bucket string) {
	q := r.URL.Query()
	key, uploadID := q.Get("key"), q.Get("uploadId")
	if key == "" || uploadID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key and uploadId are required"})
		return
	}
	if current, err := h.engine.HeadObject(r.Context(), bucket, key, ""); err == nil && current.MultipartUploadID == uploadID {
		writeJSON(w, http.StatusOK, map[string]bool{"completed": true})
		return
	}

	parts, err := h.engine.ListParts(bucket, key, uploadID)
	if err != nil {
		writeStorageError(w, err, "could not find the pending upload")
		return
	}
	type responsePart struct {
		PartNumber int    `json:"partNumber"`
		Size       int64  `json:"size"`
		ETag       string `json:"etag"`
		SHA256     string `json:"sha256,omitempty"`
	}
	items := make([]responsePart, 0, len(parts))
	for _, part := range parts {
		item := responsePart{PartNumber: part.PartNumber, Size: part.Size, ETag: part.ETag}
		if part.Checksum != nil && part.Checksum.Header == "x-amz-checksum-sha256" {
			item.SHA256 = part.Checksum.Value
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"completed": false, "parts": items})
}
