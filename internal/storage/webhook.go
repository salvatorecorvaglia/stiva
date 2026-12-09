package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
)

// WebhookPayload represents the event payload sent to the configured webhook URL.
type WebhookPayload struct {
	ID        string    `json:"id,omitempty"`
	EventName string    `json:"eventName"`
	Bucket    string    `json:"bucket"`
	Key       string    `json:"key"`
	Size      int64     `json:"size,omitempty"`
	ETag      string    `json:"etag,omitempty"`
	VersionID string    `json:"versionId,omitempty"`
	Time      time.Time `json:"time"`
}

var webhookClient = &http.Client{
	Timeout: 5 * time.Second,
}

// Durable events are tied to the configured URL, including across restarts.
var durableWebhookClient = &http.Client{
	Timeout:       webhookClient.Timeout,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type webhookTask struct {
	url     string
	payload WebhookPayload
}

const webhookQueueSize = 5000
const webhookWorkerCount = 10

func (fs *FilesystemEngine) initWebhookDispatcher() {
	fs.webhookQueue = make(chan webhookTask, webhookQueueSize)
	fs.webhookRetries = make(chan struct{}, webhookWorkerCount)
	ctx := fs.dispatchContext()
	for i := 0; i < webhookWorkerCount; i++ {
		fs.webhookWG.Add(1)
		go func() {
			defer fs.webhookWG.Done()
			for task := range fs.webhookQueue {
				// Past the shutdown deadline the rest of the queue is
				// abandoned rather than delivered.
				if ctx.Err() != nil {
					fs.Metrics().IncWebhookDropped()
					continue
				}
				fs.sendWebhookEvent(task.url, task.payload)
			}
		}()
	}
}

// StopWebhookDispatcher halts webhook processing, flushes remaining
// notifications, and waits for workers to terminate. It waits as long as that
// takes; use Shutdown to bound it.
func (fs *FilesystemEngine) StopWebhookDispatcher() {
	fs.beginWebhookStop()
	fs.webhookWG.Wait()
}

// beginWebhookStop refuses new events and closes the queue so the workers exit
// once it is drained. It is idempotent.
func (fs *FilesystemEngine) beginWebhookStop() {
	fs.webhookMu.Lock()
	defer fs.webhookMu.Unlock()
	if atomic.SwapInt32(&fs.isWebhookShuttingDown, 1) == 1 {
		return
	}
	if fs.durableWebhookCancel != nil {
		fs.durableWebhookCancel()
	}
	if fs.webhookQueue != nil {
		close(fs.webhookQueue)
	}
}

// triggerWebhook parses the configuration and sends the event asynchronously.
func (fs *FilesystemEngine) triggerWebhook(eventName string, info *ObjectInfo) {
	if fs.webhookURL == "" || fs.metadata.webhookOutboxLimit > 0 {
		return
	}

	fs.webhookMu.Lock()
	defer fs.webhookMu.Unlock()

	if atomic.LoadInt32(&fs.isWebhookShuttingDown) == 1 {
		slog.Warn("[Webhook] Webhook dispatcher shutting down, ignoring event", "event", eventName, "bucket", info.Bucket, "key", info.Key)
		return
	}

	fs.webhookOnce.Do(func() {
		fs.initWebhookDispatcher()
	})

	payload := newWebhookPayload(eventName, info)

	task := webhookTask{
		url:     fs.webhookURL,
		payload: payload,
	}

	select {
	case fs.webhookQueue <- task:
	default:
		fs.Metrics().IncWebhookDropped()
		slog.Warn("[Webhook] Webhook queue full, dropping event", "event", eventName, "bucket", info.Bucket, "key", info.Key)
	}
}

func newWebhookPayload(eventName string, info *ObjectInfo) WebhookPayload {
	return WebhookPayload{
		EventName: "s3:" + eventName,
		Bucket:    info.Bucket,
		Key:       info.Key,
		Size:      info.Size,
		ETag:      info.ETag,
		VersionID: info.VersionID,
		Time:      time.Now().UTC(),
	}

}

const (
	webhookMaxRetries  = 3
	webhookBaseBackoff = time.Second
)

func (fs *FilesystemEngine) sendWebhookEvent(url string, payload WebhookPayload) {
	data, err := json.Marshal(payload)
	if err != nil {
		slog.Error("[Webhook] Failed to marshal payload", "error", err)
		return
	}

	// Reserve one slot for the entire retry chain, including backoff.
	ctx := fs.dispatchContext()
	var attempt func(n int)
	attempt = func(n int) {
		if fs.deliverWebhook(ctx, url, data) {
			return
		}
		if atomic.LoadInt32(&fs.isWebhookShuttingDown) == 1 {
			fs.Metrics().IncWebhookDropped()
			slog.Warn("[Webhook] Dispatcher shutting down, abandoning retry", "event", payload.EventName)
			return
		}
		if n >= webhookMaxRetries {
			slog.Error("[Webhook] Failed to deliver event after retries",
				"event", payload.EventName, "retries", webhookMaxRetries)
			return
		}
		if !sleepCtx(ctx, webhookBaseBackoff<<n) {
			fs.Metrics().IncWebhookDropped()
			return
		}
		attempt(n + 1)
	}
	if fs.deliverWebhook(ctx, url, data) {
		return
	}
	if atomic.LoadInt32(&fs.isWebhookShuttingDown) == 1 {
		fs.Metrics().IncWebhookDropped()
		return
	}
	select {
	case fs.webhookRetries <- struct{}{}:
		fs.webhookWG.Add(1)
		go func() {
			defer fs.webhookWG.Done()
			defer func() { <-fs.webhookRetries }()
			if sleepCtx(ctx, webhookBaseBackoff) {
				attempt(1)
			} else {
				fs.Metrics().IncWebhookDropped()
			}
		}()
	default:
		fs.Metrics().IncWebhookDropped()
	}
}

// deliverWebhook performs a single delivery attempt, reporting success.
func (fs *FilesystemEngine) deliverWebhook(ctx context.Context, url string, data []byte) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		slog.Error("[Webhook] Failed to create request", "error", err)
		return true // Unrecoverable: do not retry a malformed URL.
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Stiva-Webhook-Dispatcher")

	if fs.webhookSecret != "" {
		mac := hmac.New(sha256.New, []byte(fs.webhookSecret))
		_, _ = mac.Write(data)
		req.Header.Set("X-Stiva-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}

	client := webhookClient
	if fs.metadata.webhookOutboxLimit > 0 {
		client = durableWebhookClient
	}
	resp, err := client.Do(req)
	if err != nil {
		slog.Warn("[Webhook] Dispatch failed", "error", err)
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true
	}
	slog.Warn("[Webhook] Server returned error status", "status", resp.StatusCode)
	return false
}
