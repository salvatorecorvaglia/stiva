package console

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/salvatorecorvaglia/stiva/internal/httpx"
	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

func (h *Handler) listFailedWebhooks(w http.ResponseWriter, r *http.Request, bucket string) {
	query := r.URL.Query()
	limit := min(httpx.MaxKeys(query.Get("limit"), storage.MaxFailedWebhookPageSize), storage.MaxFailedWebhookPageSize)
	items, next, err := h.engine.ListFailedWebhooks(bucket, query.Get("after"), limit)
	if err != nil {
		writeStorageError(w, err, "failed to list webhook delivery failures")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Items     []storage.WebhookDelivery `json:"items"`
		NextAfter string                    `json:"nextAfter,omitempty"`
	}{Items: items, NextAfter: next})
}

func (h *Handler) replayFailedWebhook(w http.ResponseWriter, r *http.Request, bucket string) {
	var request struct {
		ID       string `json:"id"`
		Retarget bool   `json:"retarget"`
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxJSONRequestBody+1))
	if err != nil || len(data) > maxJSONRequestBody || json.Unmarshal(data, &request) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
		return
	}
	if err := h.engine.ReplayFailedWebhook(bucket, request.ID, request.Retarget); err != nil {
		writeStorageError(w, err, "failed to replay webhook")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"id": request.ID})
}
