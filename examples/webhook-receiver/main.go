package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	bolt "go.etcd.io/bbolt"
)

const maxEventBytes = 64 << 10

var inboxBucket = []byte("events")
var errConflictingEvent = errors.New("event ID already used for a different body")

func webhookHandler(db *bolt.DB, secret []byte) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /webhooks/stiva", func(w http.ResponseWriter, r *http.Request) {
		signatures := r.Header.Values("X-Stiva-Signature")
		if len(signatures) != 1 {
			http.Error(w, "missing or invalid signature", http.StatusUnauthorized)
			return
		}
		signature, hasPrefix := strings.CutPrefix(signatures[0], "sha256=")
		digest, err := hex.DecodeString(signature)
		if !hasPrefix || err != nil || len(digest) != sha256.Size {
			http.Error(w, "missing or invalid signature", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEventBytes))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "event too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "could not read event", http.StatusBadRequest)
			}
			return
		}
		mac := hmac.New(sha256.New, secret)
		_, _ = mac.Write(body)
		if !hmac.Equal(mac.Sum(nil), digest) {
			http.Error(w, "missing or invalid signature", http.StatusUnauthorized)
			return
		}
		var event struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &event); err != nil {
			http.Error(w, "invalid event JSON", http.StatusBadRequest)
			return
		}
		id, err := uuid.Parse(event.ID)
		if err != nil || id == uuid.Nil {
			http.Error(w, "a durable event UUID is required", http.StatusBadRequest)
			return
		}

		// Acknowledgement follows the durable transaction. Recording the
		// payload here is the example's effect, including on concurrent retry.
		err = db.Update(func(tx *bolt.Tx) error {
			inbox := tx.Bucket(inboxBucket)
			if previous := inbox.Get(id[:]); previous != nil {
				if !bytes.Equal(previous, body) {
					return errConflictingEvent
				}
				return nil
			}
			return inbox.Put(id[:], body)
		})
		switch {
		case errors.Is(err, errConflictingEvent):
			http.Error(w, "conflicting event ID", http.StatusConflict)
		case err != nil:
			log.Printf("could not record webhook event: %v", err)
			http.Error(w, "inbox unavailable", http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	return mux
}

func openInbox(path string) (*bolt.DB, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return nil, err
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		_, err := tx.CreateBucketIfNotExists(inboxBucket)
		return err
	}); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func run() error {
	secret := os.Getenv("STIVA_WEBHOOK_SECRET")
	if secret == "" {
		return errors.New("STIVA_WEBHOOK_SECRET is required")
	}
	path := os.Getenv("STIVA_WEBHOOK_RECEIVER_DB")
	if path == "" {
		path = "./webhook-inbox.db"
	}
	addr := os.Getenv("STIVA_WEBHOOK_RECEIVER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:9080"
	}
	db, err := openInbox(path)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           webhookHandler(db, []byte(secret)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	log.Printf("webhook receiver listening on %s", listener.Addr())
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdown)
		if err != nil {
			_ = srv.Close()
		}
		<-done
		return err
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
