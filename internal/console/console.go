package console

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/salvatorecorvaglia/stiva/internal/auth"
	"github.com/salvatorecorvaglia/stiva/internal/config"
	"github.com/salvatorecorvaglia/stiva/internal/httpx"
	"github.com/salvatorecorvaglia/stiva/internal/storage"
)

const (
	errInvalidRequest = "invalid request"
	contentTypeHeader = "Content-Type"
	errMissingKey     = "missing key parameter"

	// maxJSONRequestBody bounds the JSON body accepted by the console API.
	// These handlers decoded straight from r.Body with no ceiling, unlike their
	// S3-API counterparts, so a caller could force unbounded decoder
	// allocation — on /api/login, without authenticating at all.
	maxJSONRequestBody = 1 << 20 // 1MB
	// maxCompleteParts bounds the parts array accepted when completing a
	// multipart upload, matching the S3 limit on parts per upload.
	maxCompleteParts = storage.MaxPartNumber

	// defaultPresignExpiry is used when the caller does not specify one.
	defaultPresignExpiry = time.Hour
	// defaultMaxPresignExpiry caps generated links. S3 itself allows at most 7
	// days for SigV4 presigned URLs, and these are signed with root credentials.
	defaultMaxPresignExpiry = 7 * 24 * time.Hour
)

//go:embed static/*
var staticFiles embed.FS

type clientRateLimit struct {
	tokens     float64
	lastAccess time.Time
}

type rateLimiter struct {
	mu          sync.Mutex
	clients     map[string]*clientRateLimit
	rate        float64 // tokens per second
	burst       float64
	lastCleanup time.Time
	disabled    bool
}

func newRateLimiter(limitPerMin int) *rateLimiter {
	return &rateLimiter{
		clients:     make(map[string]*clientRateLimit),
		rate:        float64(limitPerMin) / 60.0,
		burst:       float64(limitPerMin),
		lastCleanup: time.Now(),
		// A limit of 0 previously meant "allow nothing", which permanently
		// locked operators out of the console when they set it expecting
		// "unlimited". Disabling is now explicit and 0 is rejected by config
		// validation.
		disabled: config.RateLimitDisabled(limitPerMin),
	}
}

func (rl *rateLimiter) allow(ip string) bool {
	if rl.disabled {
		return true
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()

	// Passive stale client cleanup (older than 10 minutes, runs at most once per minute)
	if now.Sub(rl.lastCleanup) > 1*time.Minute {
		for k, v := range rl.clients {
			if now.Sub(v.lastAccess) > 10*time.Minute {
				delete(rl.clients, k)
			}
		}
		rl.lastCleanup = now
	}

	client, exists := rl.clients[ip]
	if !exists {
		if len(rl.clients) >= 10000 {
			for k, v := range rl.clients {
				if now.Sub(v.lastAccess) > 1*time.Minute {
					delete(rl.clients, k)
				}
			}
		}
		if len(rl.clients) >= 10000 {
			return false
		}
		client = &clientRateLimit{
			tokens:     rl.burst,
			lastAccess: now,
		}
		rl.clients[ip] = client
	}

	elapsed := now.Sub(client.lastAccess).Seconds()
	client.tokens += elapsed * rl.rate
	if client.tokens > rl.burst {
		client.tokens = rl.burst
	}
	client.lastAccess = now

	if client.tokens >= 1 {
		client.tokens -= 1
		return true
	}
	return false
}

// retryAfter reports the next token's availability for a denied request.
func (rl *rateLimiter) retryAfter(ip string) int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if client := rl.clients[ip]; client != nil && rl.rate > 0 {
		return max(1, int(math.Ceil((1-client.tokens)/rl.rate)))
	}
	return 1
}

// getClientIP resolves the rate-limiting key for a request.
//
// Proxy trust now comes from the handler's configuration rather than a
// package-level env lookup, so the console and the S3 API can no longer
// disagree about whether X-Forwarded-For is trustworthy.
func (h *Handler) getClientIP(r *http.Request) string {
	return httpx.ClientIP(r, h.trustProxy, h.trustedProxyHops)
}

// Options configures a console Handler. It replaces a seven-argument
// constructor in which the proxy-trust setting was not threaded through at all.
type Options struct {
	Usage            *storage.UsageTracker
	Engine           storage.DataStore
	Creds            *auth.Credentials
	S3Port           int
	Region           string
	S3Endpoint       string
	LoginRateLimit   int
	APIRateLimit     int
	TrustProxy       bool
	TrustedProxyHops int
	// MaxPresignExpiry bounds how far in the future a generated presigned URL
	// may be valid. Zero selects defaultMaxPresignExpiry.
	MaxPresignExpiry time.Duration
	// MetricsToken, if set, is the bearer token required to read /metrics
	// independent of a console session. Empty means only a valid console
	// session token is accepted.
	MetricsToken string
	// AllowedOrigins lists exact origins, besides the console's own, that may
	// call the API cross-origin (normalized as config.Load does).
	AllowedOrigins []string
	// Metrics and DataDir feed /metrics: the counters to report, and the
	// directory whose disk usage is reported. Nil Metrics selects
	// storage.GlobalMetrics; empty DataDir reports the working directory.
	Metrics *storage.MetricsTracker
	DataDir string
	// JWTSecret signs console session tokens. Empty means a random secret,
	// so sessions end when the process does.
	JWTSecret []byte
}

// Handler serves the web console UI and its REST API.
type Handler struct {
	usage            *storage.UsageTracker
	engine           storage.DataStore
	creds            *auth.Credentials
	s3Port           int
	region           string
	s3Endpoint       string
	mux              *http.ServeMux
	apiPaths         *http.ServeMux
	loginLimiter     *rateLimiter
	apiLimiter       *rateLimiter
	trustProxy       bool
	trustedProxyHops int
	maxPresignExpiry time.Duration
	metricsToken     string
	allowedOrigins   []string
	tokens           sessionTokens
	// spentLinks remembers the IDs of download links already used, until
	// they expire, so each link works exactly once.
	spentLinks   map[string]time.Time
	spentLinksMu sync.Mutex
	metrics      *storage.MetricsTracker
	dataDir      string
}

// NewHandler creates a new console handler.
func NewHandler(opts Options) *Handler {
	hops := opts.TrustedProxyHops
	if hops < 1 {
		hops = 1
	}
	maxExpiry := opts.MaxPresignExpiry
	if maxExpiry <= 0 {
		maxExpiry = defaultMaxPresignExpiry
	}

	h := &Handler{
		usage:            opts.Usage,
		engine:           opts.Engine,
		creds:            opts.Creds,
		s3Port:           opts.S3Port,
		region:           opts.Region,
		s3Endpoint:       opts.S3Endpoint,
		mux:              http.NewServeMux(),
		apiPaths:         http.NewServeMux(),
		loginLimiter:     newRateLimiter(opts.LoginRateLimit),
		apiLimiter:       newRateLimiter(opts.APIRateLimit),
		trustProxy:       opts.TrustProxy,
		trustedProxyHops: hops,
		maxPresignExpiry: maxExpiry,
		metricsToken:     opts.MetricsToken,
		allowedOrigins:   opts.AllowedOrigins,
		tokens:           newSessionTokens(opts.JWTSecret),
		spentLinks:       make(map[string]time.Time),
		metrics:          opts.Metrics,
		dataDir:          opts.DataDir,
	}
	if h.metrics == nil {
		h.metrics = storage.GlobalMetrics
	}
	if h.dataDir == "" {
		h.dataDir = "."
	}
	h.setupRoutes()
	return h
}

func (h *Handler) rateLimitMiddleware(limiter *rateLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !limiter.allow(h.getClientIP(r)) {
			w.Header().Set("Retry-After", strconv.Itoa(limiter.retryAfter(h.getClientIP(r))))
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests"})
			return
		}
		next(w, r)
	}
}

// bucketRoute adapts a bucket-scoped handler to a ServeMux pattern carrying a
// {bucket} wildcard, validating the name once here instead of in each handler.
func (h *Handler) bucketRoute(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bucket := r.PathValue("bucket")
		if !storage.IsValidBucketName(bucket) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid bucket name"})
			return
		}
		next(w, r, bucket)
	}
}

// setupRoutes declares the console API as method-and-path patterns.
//
// This used to be a single "/api/buckets/" catch-all that hand-parsed the
// remainder of the path and dispatched through a fourteen-arm switch on
// (action, method), with each arm re-deriving the bucket name. ServeMux has
// expressed exactly this since Go 1.22.
//
// The routes are declared once, in a table, and registered into two muxes: the
// real one, and a method-agnostic copy used only to tell a wrong-method request
// (405) from an unknown endpoint (404). ServeMux answers 405 by itself, but
// only when no other pattern matches the path at all — and the SPA's "/"
// catch-all matches everything, so without this a PUT to a GET-only API route
// would be answered with index.html and a 200.
func (h *Handler) setupRoutes() {
	// api wraps a handler in the rate limiter and the session check.
	api := func(next http.HandlerFunc) http.HandlerFunc {
		return h.rateLimitMiddleware(h.apiLimiter, h.authMiddleware(next))
	}
	// bucketAPI additionally resolves and validates the {bucket} wildcard.
	bucketAPI := func(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
		return api(h.bucketRoute(next))
	}

	routes := []struct {
		method  string
		path    string
		handler http.HandlerFunc
	}{
		{http.MethodPost, "/api/login", h.rateLimitMiddleware(h.loginLimiter, h.handleLogin)},
		{http.MethodGet, "/api/config", api(h.handleGetConfig)},
		{http.MethodGet, "/api/storage/usage", api(h.getStorageUsage)},

		{http.MethodGet, "/api/buckets", api(h.listBuckets)},
		{http.MethodPost, "/api/buckets", api(h.createBucket)},
		{http.MethodDelete, "/api/buckets/{bucket}", bucketAPI(h.deleteBucket)},

		{http.MethodGet, "/api/buckets/{bucket}/webhooks/failed", bucketAPI(h.listFailedWebhooks)},
		{http.MethodPost, "/api/buckets/{bucket}/webhooks/replay", bucketAPI(h.replayFailedWebhook)},
		{http.MethodGet, "/api/buckets/{bucket}/quota", bucketAPI(h.getBucketQuota)},
		{http.MethodPut, "/api/buckets/{bucket}/quota", bucketAPI(h.setBucketQuota)},
		{http.MethodGet, "/api/buckets/{bucket}/versioning", bucketAPI(h.getVersioning)},
		{http.MethodPost, "/api/buckets/{bucket}/versioning", bucketAPI(h.setVersioning)},
		{http.MethodGet, "/api/buckets/{bucket}/versions", bucketAPI(h.listVersions)},
		{http.MethodPost, "/api/buckets/{bucket}/versions/restore", bucketAPI(h.restoreVersion)},
		{http.MethodGet, "/api/buckets/{bucket}/public", bucketAPI(h.handleGetBucketPublic)},
		{http.MethodPost, "/api/buckets/{bucket}/public", bucketAPI(h.handleSetBucketPublic)},

		{http.MethodGet, "/api/buckets/{bucket}/objects", bucketAPI(h.listObjects)},
		{http.MethodDelete, "/api/buckets/{bucket}/objects", bucketAPI(h.deleteObject)},
		{http.MethodGet, "/api/buckets/{bucket}/objects/presign", bucketAPI(h.handlePresignObject)},
		{http.MethodPost, "/api/buckets/{bucket}/objects/upload", bucketAPI(h.uploadObject)},
		{http.MethodGet, "/api/buckets/{bucket}/objects/download", bucketAPI(h.downloadObject)},
		{http.MethodPost, "/api/buckets/{bucket}/objects/download-link", bucketAPI(h.createDownloadLink)},
		{http.MethodPost, "/api/buckets/{bucket}/objects/delete", bucketAPI(h.batchDelete)},

		// Authorized by the single-use token in the path rather than a
		// session header: a browser navigating to it to download sends none.
		{http.MethodGet, "/api/download/{token}", h.rateLimitMiddleware(h.apiLimiter, h.serveDownloadLink)},

		{http.MethodGet, "/api/buckets/{bucket}/multipart/status", bucketAPI(h.multipartStatus)},
		{http.MethodPost, "/api/buckets/{bucket}/multipart/initiate", bucketAPI(h.initiateMultipart)},
		{http.MethodPost, "/api/buckets/{bucket}/multipart/upload-part", bucketAPI(h.uploadPart)},
		{http.MethodPost, "/api/buckets/{bucket}/multipart/complete", bucketAPI(h.completeMultipart)},
		{http.MethodPost, "/api/buckets/{bucket}/multipart/abort", bucketAPI(h.abortMultipart)},

		{http.MethodGet, "/api/buckets/{bucket}/lifecycle", bucketAPI(h.handleGetLifecycle)},
		{http.MethodPost, "/api/buckets/{bucket}/lifecycle", bucketAPI(h.handlePutLifecycle)},
		{http.MethodDelete, "/api/buckets/{bucket}/lifecycle", bucketAPI(h.handleDeleteLifecycle)},
	}

	registered := make(map[string]bool, len(routes))
	for _, rt := range routes {
		h.mux.HandleFunc(rt.method+" "+rt.path, rt.handler)
		if !registered[rt.path] {
			registered[rt.path] = true
			h.apiPaths.HandleFunc(rt.path, func(http.ResponseWriter, *http.Request) {})
		}
	}

	// Anything else under /api/ is either a known path reached with the wrong
	// method, or no endpoint at all. Either way it must not reach the SPA
	// fallback below and come back as index.html.
	h.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := h.apiPaths.Handler(r); pattern != "" {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	})

	// Prometheus metrics endpoint
	h.mux.HandleFunc("/metrics", h.handleMetrics)

	// Unauthenticated liveness probe for container healthchecks. It used to
	// be pointed at the SPA's "/", which answers with the whole index page.
	// GET patterns also match HEAD.
	h.mux.HandleFunc("GET /_health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	h.mux.HandleFunc("GET /_ready", httpx.ReadinessHandler(h.engine))

	// Static files (embedded frontend) with SPA wildcard fallback
	staticFS, _ := fs.Sub(staticFiles, "static")
	fileServer := http.FileServer(http.FS(staticFS))
	h.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			fileServer.ServeHTTP(w, r)
			return
		}

		// If the file exists in staticFS, serve it
		f, err := staticFS.Open(path)
		if err == nil {
			_ = f.Close()
			fileServer.ServeHTTP(w, r)
			return
		}

		// If requesting a file path (contains extension) that doesn't exist, return 404
		if strings.Contains(path, ".") {
			http.NotFound(w, r)
			return
		}

		// Otherwise, serve index.html for client-side SPA routing
		r.URL.Path = "/"
		fileServer.ServeHTTP(w, r)
	})
}

// securityHeaders applies the baseline browser protections the console was
// serving without: framing, MIME sniffing, referrer leakage and a CSP.
//
// The CSP permits inline *styles* because the SPA sets style attributes, both
// in index.html and on the nodes app.js builds. It deliberately does not
// permit inline scripts: index.html carries no inline handlers and no inline
// <script>, only <script src="app.js">, so 'unsafe-inline' bought nothing
// there while disarming the main protection a script-src offers — under it,
// an injected on*= attribute (say, from an object key rendered into the file
// browser) would still execute. 'frame-ancestors none' is the modern
// equivalent of DENY.
func securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy",
		"default-src 'self'; "+
			"img-src 'self' data: blob:; "+
			"media-src 'self' blob:; "+
			"style-src 'self' 'unsafe-inline'; "+
			"script-src 'self'; "+
			"connect-src 'self'; "+
			"font-src 'self'; "+
			"frame-src 'self' blob:; "+
			"object-src 'none'; "+
			"base-uri 'none'; "+
			"form-action 'self'; "+
			"frame-ancestors 'none'")
}

// ServeHTTP implements the http.Handler interface.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w)

	// Set CORS headers for console
	// CORS: Only allow requests from the same origin.
	// In production, this should be set to the actual console URL.
	origin := r.Header.Get("Origin")
	if origin != "" {
		if isValidConsoleOrigin(origin, r.Host, h.allowedOrigins) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
		} else {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "unauthorized origin"})
			return
		}
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	w.Header().Set("Access-Control-Max-Age", "3600")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}

	h.mux.ServeHTTP(w, r)
}

// authMiddleware wraps a handler with JWT authentication.
func (h *Handler) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}

		token := strings.TrimPrefix(authHeader, "Bearer ")
		_, err := h.tokens.validate(token, h.creds)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}

		next(w, r)
	}
}

// handleGetConfig exposes non-sensitive server settings the UI needs to
// render itself correctly — currently just the S3 API port, which the
// top-bar badge used to hardcode as "Port 9000" regardless of the operator's
// actual STIVA_S3_PORT.
func (h *Handler) handleGetConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int{"s3Port": h.s3Port})
}

// handleLogin handles POST /api/login.
func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AccessKey string `json:"accessKey"`
		SecretKey string `json:"secretKey"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
		return
	}

	// Constant-time comparison: a plain != leaks the secret's prefix length
	// through response timing, one byte at a time.
	accessOK := subtle.ConstantTimeCompare([]byte(req.AccessKey), []byte(h.creds.AccessKey)) == 1
	secretOK := subtle.ConstantTimeCompare([]byte(req.SecretKey), []byte(h.creds.SecretKey)) == 1
	if !accessOK || !secretOK {
		slog.Warn("[Console] Failed login attempt", "ip", h.getClientIP(r))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}

	token, err := h.tokens.generate(h.creds)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to generate token"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"token": token})
}

func (h *Handler) listBuckets(w http.ResponseWriter, _ *http.Request) {
	buckets, err := h.engine.ListBuckets()
	if err != nil {
		writeStorageError(w, err, "failed to list buckets")
		return
	}

	type bucketResp struct {
		Name         string `json:"name"`
		CreationDate string `json:"creationDate"`
		ObjectCount  int    `json:"objectCount"`
		IsPublic     bool   `json:"isPublic"`
	}

	var result []bucketResp
	for _, b := range buckets {
		count, _ := h.engine.CountObjects(b.Name)
		result = append(result, bucketResp{
			Name:         b.Name,
			CreationDate: b.CreationDate.UTC().Format("2006-01-02T15:04:05.000Z"),
			ObjectCount:  count,
			IsPublic:     b.IsPublic,
		})
	}

	if result == nil {
		result = []bucketResp{}
	}

	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) createBucket(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	// Validate bucket name (SEC-7)
	if !storage.IsValidBucketName(req.Name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid bucket name: must be 3-63 characters, lowercase letters, numbers, hyphens and periods"})
		return
	}

	if err := h.engine.CreateBucket(req.Name); err != nil {
		writeStorageError(w, err, "failed to create bucket")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]string{"name": req.Name})
}

func (h *Handler) deleteBucket(w http.ResponseWriter, _ *http.Request, name string) {
	if err := h.engine.DeleteBucket(name); err != nil {
		writeStorageError(w, err, "failed to delete bucket")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": name})
}

func (h *Handler) handleSetBucketPublic(w http.ResponseWriter, r *http.Request, bucket string) {
	// Anything unrecognised used to mean "false" and return 200, so a typo in
	// a call meant to publish a bucket reported success while doing the
	// opposite. For a control over public access, say so instead.
	publicStr := r.URL.Query().Get("public")
	var public bool
	switch strings.ToLower(publicStr) {
	case "true", "1", "yes", "on":
		public = true
	case "false", "0", "no", "off":
		public = false
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": `the "public" parameter must be true or false`,
		})
		return
	}

	if err := h.engine.SetBucketPublic(bucket, public); err != nil {
		writeStorageError(w, err, "failed to update bucket access")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"bucket": bucket, "public": public})
}

func (h *Handler) handleGetBucketPublic(w http.ResponseWriter, _ *http.Request, bucket string) {
	public, err := h.engine.IsBucketPublic(bucket)
	if err != nil {
		writeStorageError(w, err, "failed to read bucket access")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"public": public})
}

func (h *Handler) listObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	prefix := r.URL.Query().Get("prefix")
	delimiter := r.URL.Query().Get("delimiter")
	if delimiter == "" {
		delimiter = "/"
	}

	// Clamped to the same ceiling the S3 API applies. This used to accept any
	// positive value, so a single console request could ask the engine to
	// accumulate an unbounded number of objects in memory.
	maxKeys := httpx.MaxKeys(r.URL.Query().Get("maxKeys"), httpx.MaxPageSize)

	continuationToken := r.URL.Query().Get("continuationToken")

	effectivePrefix := prefix
	effectiveDelimiter := delimiter
	if r.URL.Query().Get("recursive") == "1" {
		// Every key under the prefix, flat: what folder delete needs.
		effectiveDelimiter = ""
	}
	if searchPrefix := r.URL.Query().Get("searchPrefix"); searchPrefix != "" {
		effectivePrefix = prefix + searchPrefix
		effectiveDelimiter = "" // Recursive search
	}

	output, err := h.engine.ListObjects(&storage.ListObjectsInput{
		Bucket:            bucket,
		Prefix:            effectivePrefix,
		Delimiter:         effectiveDelimiter,
		MaxKeys:           maxKeys,
		ContinuationToken: continuationToken,
	})
	if err != nil {
		writeStorageError(w, err, "failed to list objects")
		return
	}

	type objectResp struct {
		Key          string `json:"key"`
		Size         int64  `json:"size"`
		LastModified string `json:"lastModified"`
		ETag         string `json:"etag"`
		ContentType  string `json:"contentType,omitempty"`
		IsPrefix     bool   `json:"isPrefix"`
	}

	var items []objectResp

	// Add common prefixes (folders)
	for _, p := range output.CommonPrefixes {
		items = append(items, objectResp{
			Key:      p,
			IsPrefix: true,
		})
	}

	// Add objects
	for _, obj := range output.Objects {
		items = append(items, objectResp{
			Key:          obj.Key,
			Size:         obj.Size,
			LastModified: obj.LastModified.UTC().Format("2006-01-02T15:04:05.000Z"),
			ETag:         obj.ETag,
			ContentType:  obj.ContentType,
			IsPrefix:     false,
		})
	}

	if items == nil {
		items = []objectResp{}
	}

	type listObjectsResp struct {
		Items                 []objectResp `json:"items"`
		IsTruncated           bool         `json:"isTruncated"`
		NextContinuationToken string       `json:"nextContinuationToken,omitempty"`
	}

	writeJSON(w, http.StatusOK, listObjectsResp{
		Items:                 items,
		IsTruncated:           output.IsTruncated,
		NextContinuationToken: output.NextContinuationToken,
	})
}

func (h *Handler) uploadObject(w http.ResponseWriter, r *http.Request, bucket string) {
	// Stream the multipart body part-by-part instead of calling
	// ParseMultipartForm, which spooled the entire upload into the *OS* temp
	// directory (ignoring STIVA_DATA_DIR) before a single byte reached storage.
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to parse upload"})
		return
	}

	// Prefer the key from the query string. Streaming means form fields are only
	// visible if they precede the file part, so relying on field order alone
	// would silently fall back to the bare filename and flatten folder uploads.
	var (
		key         = r.URL.Query().Get("key")
		filename    string
		contentType string
		info        *storage.ObjectInfo
	)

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
		case "key":
			// Form fields are small; bound them anyway so a hostile client
			// cannot stream an unbounded "key".
			buf, err := io.ReadAll(io.LimitReader(part, 4096))
			part.Close()
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
				return
			}
			if key == "" {
				key = string(buf)
			}

		case "file":
			filename = part.FileName()
			contentType = part.Header.Get(contentTypeHeader)
			if contentType == "" {
				contentType = "application/octet-stream"
			}

			objectKey := key
			if objectKey == "" {
				objectKey = filename
			}
			if objectKey == "" {
				part.Close()
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing key"})
				return
			}

			// Size is unknown when streaming, so pass -1 and let the engine
			// record whatever was actually written.
			info, err = h.engine.PutObject(r.Context(), bucket, objectKey, part, -1, contentType)
			part.Close()
			if err != nil {
				// A storage error (missing bucket, over-long key,
				// object too large) says what the user can fix; this used to
				// be a bare 500 "upload failed" whatever went wrong.
				writeStorageError(w, err, "upload failed")
				return
			}

		default:
			part.Close()
		}
	}

	if info == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no file provided"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"key":  info.Key,
		"size": info.Size,
		"etag": info.ETag,
	})
}

func (h *Handler) downloadObject(w http.ResponseWriter, r *http.Request, bucket string) {
	key := r.URL.Query().Get("key")
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMissingKey})
		return
	}
	h.serveObject(w, r, bucket, key, r.URL.Query().Get("versionId"))
}

// serveObject streams an object as an attachment, for the session download
// endpoint and for download links.
func (h *Handler) serveObject(w http.ResponseWriter, r *http.Request, bucket, key, versionID string) {
	reader, info, err := h.engine.GetObject(r.Context(), bucket, key, versionID)
	if err != nil {
		// Every failure used to read as 404 "object not found", including
		// an SSE-C object, which exists but needs its customer key.
		writeStorageError(w, err, "failed to read object")
		return
	}
	defer reader.Close()

	// Extract filename from key and sanitize for Content-Disposition header (SEC-6)
	parts := strings.Split(key, "/")
	filename := parts[len(parts)-1]

	w.Header().Set(contentTypeHeader, info.ContentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	// Content is user-supplied: never let the browser sniff it into something
	// executable, and never render it inline in this origin.
	w.Header().Set("X-Content-Type-Options", "nosniff")

	// Serve through ServeContent when the object is seekable, so Range
	// requests and conditional headers work. Without it the whole body was
	// always written from the start, which is why seeking in the console's
	// audio and video previews did nothing. A compressed object's reader is
	// not seekable and still falls back to a straight copy.
	if rs, ok := reader.(io.ReadSeeker); ok {
		http.ServeContent(w, r, filename, info.LastModified, rs)
		return
	}

	w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	w.Header().Set("Accept-Ranges", "none")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, reader)
}

// createDownloadLink issues a short-lived, single-use URL for one object.
//
// The console used to download by fetching the whole object into browser
// memory and saving that blob, which ran out of memory on large files. A
// link on the console's own origin lets the browser stream the download
// natively instead.
func (h *Handler) createDownloadLink(w http.ResponseWriter, r *http.Request, bucket string) {
	var req struct {
		Key       string `json:"key"`
		VersionID string `json:"versionId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBody)).Decode(&req); err != nil || req.Key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMissingKey})
		return
	}
	if _, err := h.engine.HeadObject(r.Context(), bucket, req.Key, req.VersionID); err != nil {
		writeStorageError(w, err, "failed to read object")
		return
	}
	token, err := h.tokens.generateVersionDownload(h.creds, bucket, req.Key, req.VersionID, time.Now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create download link"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": "/api/download/" + token})
}

// serveDownloadLink streams the object a download link grants, once.
func (h *Handler) serveDownloadLink(w http.ResponseWriter, r *http.Request) {
	claims, err := h.tokens.validateDownload(r.PathValue("token"), h.creds)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid or expired download link"})
		return
	}
	if !h.spendDownloadLink(claims) {
		writeJSON(w, http.StatusGone, map[string]string{"error": "this download link has already been used"})
		return
	}
	h.serveObject(w, r, claims.Bucket, claims.Key, claims.VersionID)
}

// spendDownloadLink records a link as used, reporting false if it already
// was. Entries are dropped once the link has expired anyway, which bounds
// the set by how many links can be issued within downloadLinkTTL.
func (h *Handler) spendDownloadLink(c *downloadClaims) bool {
	h.spentLinksMu.Lock()
	defer h.spentLinksMu.Unlock()
	now := time.Now()
	for id, exp := range h.spentLinks {
		if now.After(exp) {
			delete(h.spentLinks, id)
		}
	}
	if _, used := h.spentLinks[c.ID]; used {
		return false
	}
	h.spentLinks[c.ID] = c.Expiry
	return true
}

// maxBatchDelete matches the S3 limit on keys per DeleteObjects call.
const maxBatchDelete = 1000

// batchDelete deletes up to maxBatchDelete keys in one request, reporting
// each key's outcome. The console used to send one DELETE per object.
func (h *Handler) batchDelete(w http.ResponseWriter, r *http.Request, bucket string) {
	var req struct {
		Keys []string `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errInvalidRequest})
		return
	}
	if len(req.Keys) == 0 || len(req.Keys) > maxBatchDelete {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("send between 1 and %d keys", maxBatchDelete),
		})
		return
	}

	type keyError struct {
		Key   string `json:"key"`
		Error string `json:"error"`
	}
	deleted := []string{}
	failed := []keyError{}
	for _, key := range req.Keys {
		if key == "" {
			failed = append(failed, keyError{Key: key, Error: errMissingKey})
			continue
		}
		if _, _, err := h.engine.DeleteObject(bucket, key, ""); err != nil {
			msg := "failed to delete object"
			var s3Err *storage.S3Error
			if errors.As(err, &s3Err) {
				msg = s3Err.Message
			} else {
				slog.Error("[Console] Batch delete error", "bucket", bucket, "key", key, "error", err)
			}
			failed = append(failed, keyError{Key: key, Error: msg})
			continue
		}
		deleted = append(deleted, key)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"deleted": deleted, "errors": failed})
}

func (h *Handler) deleteObject(w http.ResponseWriter, r *http.Request, bucket string) {
	key := r.URL.Query().Get("key")
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMissingKey})
		return
	}

	if _, _, err := h.engine.DeleteObject(bucket, key, ""); err != nil {
		writeStorageError(w, err, "failed to delete object")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"deleted": key})
}

// writeStorageError renders an engine error for a console caller.
//
// Engine errors routinely carry filesystem paths ("failed to create object
// directory: mkdir /data/buckets/..."), and the console passed err.Error()
// straight through on every mutating endpoint. The S3 side is explicit that
// internal error text must never reach a caller; this brings the console into
// line. A *storage.S3Error describes a caller-facing condition and its message
// is safe to return; anything else is logged and replaced with fallback.
func writeStorageError(w http.ResponseWriter, err error, fallback string) {
	var s3Err *storage.S3Error
	if errors.As(err, &s3Err) {
		status := http.StatusBadRequest
		switch s3Err.Code {
		case "NoSuchBucket", "NoSuchKey", "NoSuchUpload", "NoSuchLifecycleConfiguration", "NoSuchWebhook":
			status = http.StatusNotFound
		case "BucketAlreadyOwnedByYou", "BucketAlreadyExists", "BucketNotEmpty":
			status = http.StatusConflict
		case "EntityTooLarge":
			status = http.StatusRequestEntityTooLarge
		case "MultipartStagingLimitExceeded", "WebhookOutboxFull":
			status = http.StatusServiceUnavailable
		case "QuotaExceeded":
			status = http.StatusForbidden
		}
		writeJSON(w, status, map[string]string{"error": s3Err.Message})
		return
	}
	slog.Error("[Console] Internal error", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fallback})
}

func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set(contentTypeHeader, "application/json")
	// API responses describe account state and must not be cached by browsers
	// or intermediaries.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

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

func (h *Handler) handlePresignObject(w http.ResponseWriter, r *http.Request, bucket string) {
	key := r.URL.Query().Get("key")
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errMissingKey})
		return
	}

	// Presigned URLs are signed with the root credentials, so an unbounded
	// expiry effectively hands out a permanent root-signed link. Clamp it.
	expires := defaultPresignExpiry
	if expiresStr := r.URL.Query().Get("expires"); expiresStr != "" {
		val, err := strconv.Atoi(expiresStr)
		if err != nil || val <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expires must be a positive number of seconds"})
			return
		}
		expires = time.Duration(val) * time.Second
	}
	if expires > h.maxPresignExpiry {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("expires must not exceed %d seconds", int(h.maxPresignExpiry.Seconds())),
		})
		return
	}

	s3Endpoint := h.s3Endpoint
	if s3Endpoint == "" {
		// Resolve the S3 host from the incoming request (replacing port)
		scheme := "http"
		if r.TLS != nil || (h.trustProxy && r.Header.Get("X-Forwarded-Proto") == "https") {
			scheme = "https"
		}

		hostWithoutPort := r.Host
		if strings.Contains(r.Host, ":") {
			h, _, err := net.SplitHostPort(r.Host)
			if err == nil {
				hostWithoutPort = h
			}
		}

		// Build the S3 endpoint URL
		s3Endpoint = fmt.Sprintf("%s://%s:%d", scheme, hostWithoutPort, h.s3Port)
	}

	// Recipients open a share link directly, outside the console origin, so
	// there's no <a download> to fall back on and the object would otherwise
	// just render inline per its stored Content-Type. Opt-in via ?download=1
	// so other callers of this endpoint aren't forced into that behavior.
	extraParams := url.Values{}
	if r.URL.Query().Get("download") == "1" {
		filename := key
		if idx := strings.LastIndex(key, "/"); idx != -1 {
			filename = key[idx+1:]
		}
		extraParams.Set("response-content-disposition",
			mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	}

	presignedURL, err := auth.PresignGetObject(
		h.creds.AccessKey,
		h.creds.SecretKey,
		h.region,
		bucket,
		key,
		expires,
		s3Endpoint,
		extraParams,
	)
	if err != nil {
		slog.Error("[Console] Failed to build presigned URL", "bucket", bucket, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to generate presigned URL"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"url": presignedURL})
}

func (h *Handler) handleMetrics(w http.ResponseWriter, r *http.Request) {
	authorized := false

	authHeader := r.Header.Get("Authorization")
	if h.metricsToken != "" {
		expected := "Bearer " + h.metricsToken
		if subtle.ConstantTimeCompare([]byte(authHeader), []byte(expected)) == 1 {
			authorized = true
		}
	}

	if !authorized && authHeader != "" && strings.HasPrefix(authHeader, "Bearer ") {
		token := strings.TrimPrefix(authHeader, "Bearer ")
		if _, err := h.tokens.validate(token, h.creds); err == nil {
			authorized = true
		}
	}

	if !authorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="Metrics"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	metricsStr := h.metrics.FormatPrometheus(h.dataDir)
	if h.usage != nil {
		metricsStr += h.usage.FormatCapacityPrometheus()
	}
	w.Header().Set(contentTypeHeader, "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(metricsStr))
}

// isValidConsoleOrigin reports whether a cross-origin caller may use the
// console: its own origin (the Origin's host matches the request's Host), or
// one listed in STIVA_CONSOLE_ALLOWED_ORIGINS.
//
// Any localhost origin used to be accepted on any port or scheme, letting any
// other web app on the operator's machine call the API. The explicit list also
// covers deployments where a reverse proxy rewrites Host, which the same-host
// check alone rejects.
func isValidConsoleOrigin(origin, requestHost string, allowed []string) bool {
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, requestHost) {
		return true
	}
	normalized := strings.ToLower(origin)
	for _, a := range allowed {
		if normalized == a {
			return true
		}
	}
	return false
}

func (h *Handler) handleGetLifecycle(w http.ResponseWriter, _ *http.Request, bucket string) {
	lc, err := h.engine.GetBucketLifecycle(bucket)
	if err != nil {
		writeStorageError(w, err, "failed to read lifecycle configuration")
		return
	}
	writeJSON(w, http.StatusOK, lc)
}

func (h *Handler) handlePutLifecycle(w http.ResponseWriter, r *http.Request, bucket string) {
	var req storage.LifecycleConfiguration
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	if err := h.engine.PutBucketLifecycle(bucket, &req); err != nil {
		writeStorageError(w, err, "failed to update lifecycle configuration")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "lifecycle configuration updated"})
}

func (h *Handler) handleDeleteLifecycle(w http.ResponseWriter, _ *http.Request, bucket string) {
	if err := h.engine.DeleteBucketLifecycle(bucket); err != nil {
		writeStorageError(w, err, "failed to delete lifecycle configuration")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "lifecycle configuration deleted"})
}
