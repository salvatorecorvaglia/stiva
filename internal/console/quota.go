package console

import (
	"encoding/json"
	"io"
	"net/http"
)

func (h *Handler) getBucketQuota(w http.ResponseWriter, _ *http.Request, bucket string) {
	quota, err := h.engine.GetBucketQuota(bucket)
	if err != nil {
		writeStorageError(w, err, "failed to read bucket quota")
		return
	}
	writeJSON(w, http.StatusOK, quota)
}

func (h *Handler) setBucketQuota(w http.ResponseWriter, r *http.Request, bucket string) {
	var req struct {
		LimitBytes *int64 `json:"limitBytes"`
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxJSONRequestBody+1))
	if err != nil || len(data) > maxJSONRequestBody || json.Unmarshal(data, &req) != nil || req.LimitBytes == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limitBytes is required as an integer"})
		return
	}
	quota, err := h.engine.SetBucketQuota(bucket, *req.LimitBytes)
	if err != nil {
		writeStorageError(w, err, "failed to update bucket quota")
		return
	}
	writeJSON(w, http.StatusOK, quota)
}
