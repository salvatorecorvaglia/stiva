<p align="center">
  <img src="resources/stiva.svg" alt="Stiva logo" width="96" height="96">
</p>

<p align="center">
  <a href="https://github.com/salvatorecorvaglia/stiva/releases/latest"><img src="https://img.shields.io/github/v/release/salvatorecorvaglia/stiva?label=release&style=flat-square&labelColor=14161b&color=397dbf" alt="Release"></a>
  <a href="https://hub.docker.com/r/corvaglia91/stiva"><img src="https://img.shields.io/docker/pulls/corvaglia91/stiva?label=docker%20pulls&style=flat-square&labelColor=14161b&color=449160" alt="Docker pulls"></a>
  <a href="https://github.com/salvatorecorvaglia/stiva"><img src="https://img.shields.io/github/stars/salvatorecorvaglia/stiva?label=stars&logo=github&logoColor=white&style=flat-square&labelColor=14161b&color=af7928" alt="Stars"></a>
  <a href="https://github.com/salvatorecorvaglia/stiva/commits/main"><img src="https://img.shields.io/github/last-commit/salvatorecorvaglia/stiva?label=last%20commit&style=flat-square&labelColor=14161b&color=c3437b" alt="Last commit"></a>
  <a href="https://github.com/salvatorecorvaglia/stiva/blob/main/LICENSE"><img src="https://img.shields.io/github/license/salvatorecorvaglia/stiva?label=license&style=flat-square&labelColor=14161b&color=6850d8" alt="License"></a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Windows-x64-397dbf?style=flat-square&labelColor=14161b" alt="Windows x64">
  <img src="https://img.shields.io/badge/macOS-Apple%20Silicon%20%7C%20Intel-c3437b?style=flat-square&labelColor=14161b&logo=apple&logoColor=white" alt="macOS Apple Silicon | Intel">
  <img src="https://img.shields.io/badge/Linux-x64%20%7C%20ARM64-af7928?style=flat-square&labelColor=14161b&logo=linux&logoColor=white" alt="Linux x64 | ARM64">
  <img src="https://img.shields.io/badge/built%20with-Go%20%C2%B7%20bbolt%20%C2%B7%20Vanilla%20JS-6850d8?style=flat-square&labelColor=14161b" alt="Built with Go · bbolt · Vanilla JS">
</p>

# Stiva

**Self-hosted, high-performance S3-compatible object storage server with web console**

**Stiva** is a high-performance object storage server written in Go that implements the Amazon S3 API. It's designed for self-hosted environments where you need S3 compatibility without the complexity of a full distributed system.

![Stiva dashboard](images/dashboard.png)

---

## Features ✨

### 📡 S3 API Compatibility
*   **Core Bucket & Object Operations**: Full support for listing, creating, and deleting buckets, as well as putting, getting, and deleting objects.
*   **Multipart Uploads**: High-performance concurrent multipart upload support, allowing you to upload large files in chunks with optimized lock contention, including server-side part copying (`UploadPartCopy`) from existing objects.
*   **Bucket Lifecycle Rules**: Automatic object expiration rules based on actual object age (`LastModified` timestamp checks).
*   **Virtual-Host Routing**: Seamless virtual-host bucket resolution support based on custom base domain suffixes.
*   **CORS (Cross-Origin Resource Sharing)**: Highly configurable CORS handlers supporting exact/wildcard domain matches with scheme, port, and credential header validation.
*   **SSE-C Encryption**: Server-Side Encryption with Customer-provided keys utilizing constant-time cryptographic checks.
*   **Partial Content / Range Requests**: Seekable `GetObject` range requests supporting chunk buffering for compressed streams.
*   **Streaming SigV4 Payloads**: Full verification of `STREAMING-AWS4-HMAC-SHA256-PAYLOAD` (aws-chunked) uploads, validating each chunk's signature against the chain seeded by the request signature.
*   **Configurable Upload Size Limits**: Optional `STIVA_MAX_OBJECT_SIZE` cap enforced at the storage engine level, closing signing-mode bypasses (e.g. `UNSIGNED-PAYLOAD`).

### 🖥️ Built-In Web Admin Console
*   **Stunning Dashboard UI**: Modern SPA dashboard built with vanilla HTML, CSS, and JS (zero heavy npm builds required) featuring rate-limit feedback, ARIA accessibility markup, and ESC key modal closing shortcuts.
*   **Bucket Management**: Create and delete buckets directly from the UI.
*   **Object Browser**: Interactive object navigation, supporting folder-like path hierarchies.
*   **Drag & Drop Uploads**: Fast, intuitive file uploading directly to your S3 storage with progress tracking.
*   **Rich Previews**: Instant browser previews for text, images, and sandboxed PDF files (with strict script-only iframe boundaries).
*   **Presigned Links**: Generate temporary, shareable download links for objects with custom expiry windows.

### 🔄 Replication & Event Notifications
*   **Active-Passive Mirroring**: Asynchronous replication dispatcher that automatically mirrors newly uploaded objects to a remote S3-compatible destination.
*   **Webhook Events**: Lightweight JSON payload webhook dispatcher that POSTs notifications to target endpoints on object creation or deletion, with optional HMAC-SHA256 payload signing (`STIVA_WEBHOOK_SECRET`) and retries with exponential backoff.
*   **Prometheus Metrics**: High-performance `/metrics` endpoint presenting native storage metrics — including dropped webhook/replication event counters — secured with a custom token or Console session JWT.

### 🛡️ Production Hardening & Reliability
*   **Structured Logging**: Production-grade JSON or text structured logs via Go's native `log/slog`.
*   **LRU Database Caching**: Bounded LRU caching for per-bucket bbolt metadata connection handles to optimize file descriptor usage and memory footprint under multi-bucket workloads.
*   **Access Log Buffering**: High-throughput access log worker that batches disk writes (up to 100 entries or every 5s) to reduce lock contention and I/O.
*   **Graceful Shutdown**: Monitors shutdown signals (`SIGINT`/`SIGTERM`) and tracks active requests using a `sync.WaitGroup` to ensure no connection is dropped mid-flight.
*   **Orphan Cleanups**: Automated startup sweep that identifies and deletes partial multipart/temporary files left over by unexpected system crashes.

---

## Getting Started 🚀

For production, use the hardened configuration in `deployment/compose.yaml` and `deployment/production.env.example`. The quick-start configuration exposes both ports and uses development credentials; replace these before exposing the service.

---

### Method 1: Using Docker Compose (Recommended)

Stiva is distributed as a multi-arch container image. You can spin up Stiva with a persistent volume using `compose.yaml`:

1. Copy the environment variables:
   ```bash
   umask 077
   awk '!/^(STIVA_SECRET_KEY)=/' .env.example > .env
   echo "STIVA_SECRET_KEY=$(openssl rand -hex 32)" >> .env
   ```
2. Run Docker Compose:
   ```bash
   docker compose up -d
   ```
3. Access the services:
   *   **S3 API**: `http://localhost:9000`
   *   **Web Console**: `http://localhost:9001` (use `stiva` and the secret generated in `.env`)

The quick-start Compose stack publishes both ports on loopback. Use the production Compose configuration for remote access with custom credentials and TLS.

---

### Method 2: Running with Docker CLI

Set `STIVA_SECRET_KEY` in your shell first. For a new installation, use `export STIVA_SECRET_KEY="$(openssl rand -hex 32)"` and save the value securely for future starts.

Alternatively, run the official pre-built image from Docker Hub:

```bash
docker run -d \
  -p 9000:9000 \
  -p 9001:9001 \
  -v $(pwd)/data:/data \
  -e STIVA_ACCESS_KEY=stiva \
  -e STIVA_SECRET_KEY="${STIVA_SECRET_KEY:?Set STIVA_SECRET_KEY first}" \
  corvaglia91/stiva:latest
```

To build and run the image locally instead:

```bash
# Build the Docker image locally
docker build -t stiva .

# Run the local container
docker run -d \
  -p 9000:9000 \
  -p 9001:9001 \
  -v $(pwd)/data:/data \
  -e STIVA_ACCESS_KEY=stiva \
  -e STIVA_SECRET_KEY="${STIVA_SECRET_KEY:?Set STIVA_SECRET_KEY first}" \
  stiva
```

---

### Method 3: Building from Source

1. Clone the repository:
   ```bash
   git clone https://github.com/salvatorecorvaglia/stiva.git
   cd stiva
   ```
2. Configure your environment variables:
   ```bash
   umask 077
   awk '!/^(STIVA_SECRET_KEY)=/' .env.example > .env
   echo "STIVA_SECRET_KEY=$(openssl rand -hex 32)" >> .env
   ```
3. Build the binary:
   ```bash
   go build -ldflags="-w -s" -o stiva ./cmd/stiva
   ```
4. Run Stiva with environment configuration loaded:
   ```bash
   export $(grep -v '^#' .env | xargs) && ./stiva
   ```

---

## ⚙️ Configuration Reference

Stiva is configured exclusively via environment variables. You can find a baseline configuration file template in [.env.example](.env.example).

| Environment Variable | Default Value | Description |
| :--- | :--- | :--- |
| **`STIVA_PRODUCTION`** | `false` | Enables strict startup validation of production credentials and secrets. |
| **`STIVA_TRUSTED_PROXY_HOPS`** | `1` | Number of trusted reverse-proxy hops when proxy trust is enabled. |
| **`STIVA_ACCESS_KEY`** | `stiva` | Access key used for S3 client credentials and Web Console login. |
| **`STIVA_SECRET_KEY`** | Required | Secret key used for S3 client credentials and Web Console login. |
| **`STIVA_DATA_DIR`** | `/data` (Docker) / `./data` (source) | Path to the directory where metadata and S3 objects are stored. |
| **`STIVA_S3_PORT`** | `9000` | Port the S3-compatible API server listens on. |
| **`STIVA_CONSOLE_PORT`**| `9001` | Port the Admin Web Console listens on. |
| **`STIVA_REGION`** | `us-east-1` | S3 region reported by the API. |
| **`STIVA_DOMAIN`** | *None* | Base domain for virtual-host style bucket requests (e.g., `mybucket.domain.com`). |
| **`STIVA_S3_ENDPOINT`** | *None* | Custom public S3 endpoint URL for generating presigned links in the console. |
| **`STIVA_TLS_ENABLED`** | `false` | Set to `true` to enable TLS/HTTPS for S3 API and Console. |
| **`STIVA_TLS_CERT`** | *None* | Absolute path to SSL/TLS certificate file. |
| **`STIVA_TLS_KEY`** | *None* | Absolute path to SSL/TLS private key file. |
| **`STIVA_JWT_SECRET`** | *Autogenerated* | Secret key for Console session signing. Recommended to set statically to preserve sessions. |
| **`STIVA_TRUST_PROXY`** | `false` | Trusts `X-Forwarded-For` proxy headers from reverse proxies (Nginx/Caddy/Cloudflare). |
| **`STIVA_LOGIN_RATE_LIMIT`**| `5` | Maximum console login attempts allowed per minute per IP address. |
| **`STIVA_API_RATE_LIMIT`**  | `60` | Maximum console API requests allowed per minute per IP address. |
| **`STIVA_MULTIPART_EXPIRY`** | `7d` | How long an incomplete multipart upload is kept before the background sweep aborts it (e.g. `36h`, `7d`, `2d12h`; minimum `1h`). |
| **`STIVA_CONSOLE_ALLOWED_ORIGINS`** | *None* | Comma-separated origins (e.g. `https://admin.example.com,http://localhost:5173`) allowed to call the console API besides the console's own. Needed when a reverse proxy rewrites `Host`, or for a local frontend dev server. |
| **`STIVA_METRICS_TOKEN`** | *None* | Bearer token required to scrape `/metrics`. If empty, requires a console JWT session. |
| **`STIVA_MAX_OBJECT_SIZE`** | `5368709120` (5GiB) | Maximum size in bytes accepted for a single object or multipart part, enforced by the storage engine regardless of signing mode. `0` disables the cap. |
| **`STIVA_LOG_LEVEL`** | `info` | Logging verbosity level (`debug`, `info`, `warn`, `error`). |
| **`STIVA_LOG_FORMAT`** | `text` | Log presentation format (`text` or `json`). |
| **`STIVA_SYNC_ENDPOINT`** | *None* | Remote S3 API endpoint URL target for asynchronous replication. |
| **`STIVA_SYNC_BUCKET`** | *None* | Remote target bucket name for asynchronous replication. |
| **`STIVA_SYNC_ACCESS_KEY`**| *None* | Remote credentials Access Key. |
| **`STIVA_SYNC_SECRET_KEY`**| *None* | Remote credentials Secret Key. |
| **`STIVA_SYNC_REGION`** | `us-east-1` | Remote target region. |
| **`STIVA_WEBHOOK_URL`** | *None* | Destination HTTP POST endpoint URL to receive webhook event payloads. |
| **`STIVA_WEBHOOK_SECRET`** | *None* | Shared secret used to sign outgoing webhook payloads (`X-Stiva-Signature: sha256=<hmac>`) so receivers can verify authenticity. |
| **`STIVA_DISABLE_MIN_PART_SIZE`**| `false` | Disables S3 5MB minimum multipart part size requirement (highly useful for dev/testing). |

---

## Replication monitoring

The replication metrics distinguish remote failures from SSE-C revisions that Stiva cannot mirror without the customer key. An excluded revision leaves the remote object unchanged. Treat the mirror as potentially stale for that key. Failed remote requests stay in the journal for retry. The oldest pending timestamp is retained across updates to the same queued key and process restarts. For journal entries from older releases without a timestamp, Stiva reports the time of first observation after upgrade.

Backfill checkpoints are stored per bucket and tied to the mirror endpoint and target bucket. A restart resumes after the last committed page. Changing the endpoint or target bucket starts a fresh scan, while rotating credentials or changing the signing region keeps the checkpoint. Set a new stable `STIVA_SYNC_BACKFILL_GENERATION` value and restart to deliberately rescan the same mirror after a repair. Use a dedicated target bucket when switching destinations. A fresh scan mirrors current objects and pending deletions. It does not compare against arbitrary objects already at the destination. A mutation while replication is disabled invalidates the affected checkpoint, so reenabling scans current data again. Deletions that were never journaled still require independent reconciliation at the mirror.

Use `stiva_sync_remote_failures_total`, `stiva_sync_sse_c_skipped_total`, `stiva_sync_oldest_pending_timestamp_seconds` and `stiva_sync_last_success_timestamp_seconds` to distinguish a destination failure from a growing backlog. The last success timestamp resets on restart. [Prometheus alert rules](deployment/alerts.yml)

---

## Durable webhooks

Set `STIVA_WEBHOOK_DURABLE=true` with `STIVA_WEBHOOK_URL` to store each webhook event in the same transaction as its object mutation. The default dispatcher remains best effort. Durable events include an `id` in the JSON payload. Retries and administrative replay preserve this ID. Receivers should use it for deduplication because delivery is at least once and order can vary. Existing HMAC signing via `STIVA_WEBHOOK_SECRET` covers the full payload.

The per-bucket limit `STIVA_WEBHOOK_OUTBOX_LIMIT` defaults to 5000 events and includes pending and failed deliveries. A full outbox rejects new event-producing operations with HTTP 503 and S3 error code `WebhookOutboxFull`. A bucket with outstanding webhook events stays available for delivery and replay. Retry uses exponential backoff. Exhausted events move to the failed queue and are counted by `stiva_webhook_outbox_deliveries_total`.

Use the authenticated console API `GET /api/buckets/{bucket}/webhooks/failed?limit=100` to list failed events and pass `nextAfter` as `after` to page. POST `{"id":"EVENT_UUID"}` to `/api/buckets/{bucket}/webhooks/replay` to put an event back in the queue. Pending events for a previous URL move to the failed queue without using the new destination. Add `"retarget":true` to the replay request only when the current receiver should receive that event.

### Example receiver

Start the example with the same `STIVA_WEBHOOK_SECRET` as the sender.

```sh
STIVA_WEBHOOK_RECEIVER_DB=./webhook-inbox.db go run ./examples/webhook-receiver
```

For Stiva running on the same host, set `STIVA_WEBHOOK_URL=http://127.0.0.1:9080/webhooks/stiva`. Use a reachable HTTPS endpoint for deployments across hosts. The receiver listens on loopback by default. Set `STIVA_WEBHOOK_RECEIVER_ADDR` to use a different listener.

The example verifies HMAC over the original bytes and records each signed event in a bbolt inbox before acknowledging it. It also acknowledges identical retries and rejects a reused ID with a different payload. Keep the inbox file on persistent storage. The example retains receipts indefinitely and does not trigger external actions.

---

## Capacity monitoring

Set `STIVA_LOGICAL_WARNING_BYTES` and `STIVA_MULTIPART_WARNING_BYTES` to enable instance-wide warnings. A value of zero disables the corresponding warning. Thresholds are advisory and evaluated against the one-minute usage snapshot. Logical data counts the current and historical object versions. Multipart data counts recorded parts of in-progress uploads, before encryption overhead, and excludes uncommitted temporary file writes. Physical disk availability remains a separate measure.

Prometheus scrapes aggregate capacity metrics from the authenticated `/metrics` endpoint. Import the [Grafana capacity dashboard](deployment/grafana-capacity.json) and select the Prometheus data source. The [alert rules](deployment/alerts.yml) include capacity thresholds and stale snapshots.

### Bucket quotas

The authenticated console API exposes `GET /api/buckets/{bucket}/quota` and `PUT /api/buckets/{bucket}/quota`. Send `{"limitBytes":1073741824}` to set a 1 GiB limit or `{"limitBytes":0}` to disable it. The response reports the configured limit and the bytes accounted for by the active quota. Unconfigured buckets start without a quota.

Quotas count logical bytes across current and historical versions. A write that increases usage beyond the limit fails with HTTP 403 and S3 error code `QuotaExceeded`. Reads, deletes and changes that do not increase usage remain available when a bucket is over its limit. A rejected multipart completion keeps its uploaded parts available for retry or abort. Recorded multipart bytes and physical disk capacity are monitored separately. Stiva rebuilds counters for configured buckets at startup.

Set `STIVA_MULTIPART_STAGING_LIMIT_BYTES` to cap the combined byte length of pending multipart parts and temporary assembly files across the instance. The default value of zero disables enforcement. The limit reserves bytes before writing and includes both the previous and replacement file while a part is overwritten. Allow room for the parts and the assembly output to coexist during completion. Requests that would exceed the limit receive HTTP 503 with S3 error code `MultipartStagingLimitExceeded`. Aborting an upload frees its staging capacity. The staging byte and limit gauges are available at `/metrics`. Physical disk usage can also include filesystem overhead and unrelated files.

---

## Console recovery

In a bucket with versioning enabled, select **Restore as New Version** for a historical object. Stiva makes the restored content current and preserves the source version, its user metadata and tags. For SSE-C objects, enter the original customer key in base64.

To continue an interrupted console multipart upload, select the same file and destination in the same browser profile. The console checks the SHA-256 digest of each reusable part before sending the remaining parts. Resume requires browser storage and a secure context with Web Crypto, such as HTTPS or localhost, and is available for transfers with parts up to 64 MiB. Pending uploads remain subject to multipart expiration and lifecycle rules.

## Offsite backup and restore

The production backup script creates a native copy on a separate filesystem, restarts Stiva and verifies the copy. Set `STIVA_RESTIC_TAG` to also export verified copies to an independent restic repository. Initialize the repository separately and provide its path and credentials to the host-side backup job. Use absolute paths for repository and password files and for local repository locations. Retain the restic password and the Stiva deployment secrets separately from the data volume.

Use a separate repository or a unique tag per deployment. Configure restic retention for that deployment independently. The export does not prune snapshots.

```sh
restic snapshots --tag "$STIVA_RESTIC_TAG"
STIVA_RESTORE_ROOT=/srv/stiva-restore bash scripts/restore-offsite.sh SNAPSHOT_ID
```

The restore drill requires the Stiva image digest used for the backup, recorded by the operator, and the same restic repository configuration. It restores the specified snapshot into a new directory under the existing `STIVA_RESTORE_ROOT` and verifies the native manifest and database. To test service recovery, mount the printed directory on an isolated Stiva instance with replication and webhooks disabled. Check a current object, a historical version, a delete marker and an SSE-C object using its separately retained key. Record the elapsed time to a usable service.

The node exporter textfile collector receives separate timestamps for local creation, local verification, offsite export and verified data restore, plus the duration of the last successful data restore. A failed export or restore leaves its previous success metrics intact.

For CSI volumes, use the [Kubernetes snapshot and restore drill](k8s/snapshots/README.md) to qualify recovery on a separate PVC.

To exercise the production Compose backup and a restic restore on disposable data, run [the Compose smoke script](scripts/backup-compose-smoke.sh) with `STIVA_TEST_IMAGE` set to a locally available Stiva image. The test requires Docker Compose, restic, AWS CLI and local port 9001.

---

### Recover orphaned files

Stop Stiva and make a backup before applying recovery. Run `stiva recover-orphans --data-dir /path/to/data` to print final-name blobs and multipart directories with no metadata reference. Add `--apply` to remove those paths. The command takes the central database lock and inventories metadata before making changes.

## S3 service keys

Use a dedicated service key to give an application access to one bucket and, optionally, a literal key prefix. Service keys authenticate to the S3 API. The administrator key continues to authenticate to the web console.

Generate an independent `STIVA_SERVICE_KEY_SECRET` with `openssl rand -hex 32` and supply it to both the server and the administrative command. Keep it alongside your deployment secrets and back it up independently of the data volume. Stiva encrypts the service key registry in the data directory with this secret.

Stop Stiva before managing keys. Run the command as the owner of the existing data directory. The server loads the registry on startup.

```sh
stiva service-key create --data-dir /data --bucket backups --prefix 'app/' \
  --actions ListBucket,GetObject,PutObject
```

The command prints the generated access and secret key once. Store this output in the application's secret manager. For a key with prefix `app/`, list operations must explicitly request `app/` or a narrower prefix. Copy operations require read permission on the source and write permission on the destination.

Supported action names are `GetObject`, `GetObjectVersion`, `PutObject`, `DeleteObject`, `DeleteObjectVersion`, `ListBucket`, `ListBucketVersions`, `ListBucketMultipartUploads`, `AbortMultipartUpload`, `ListMultipartUploadParts` and `GetBucketLocation`. `PutObject` covers creation, part upload and completion of multipart uploads. Batch delete checks each requested object or version. Object tagging has separate `GetObjectTagging`, `PutObjectTagging`, `DeleteObjectTagging`, `GetObjectVersionTagging`, `PutObjectVersionTagging` and `DeleteObjectVersionTagging` actions.

To rotate a service key, issue a replacement, restart Stiva and update the application. Once the replacement is in use, stop Stiva, revoke the old key and restart.

```sh
stiva service-key revoke --data-dir /data --access-key "$OLD_ACCESS_KEY"
```

---

## S3 compatibility checks

| Capability | Supported behavior | Regression coverage |
| --- | --- | --- |
| Core operations | Create and list buckets, put, copy, get, head and delete objects | Go router tests and AWS CLI smoke for core transfers, ranges and listing |
| Conditional writes | Destination ETag conditions for `PutObject`, `CopyObject` and `CompleteMultipartUpload`, plus source ETag conditions for copy and part copy | Go regression tests and AWS CLI create-only conflict smoke |
| Multipart | Scheduled cleanup, part copy, completion and abort | Go storage and router tests, AWS CLI upload and completion smoke |
| Versioning | Enable or suspend versioning, version listing, version reads and deletions | Go storage and router tests |
| Lifecycle | Prefix, tag and object-size filters (including `And`), expiration in days, noncurrent expiration and prefix-scoped multipart abort | Go lifecycle and API regression tests |
| Presigned URLs | SigV4 query authentication and console-generated download URLs | Go signature tests and AWS CLI presigned download smoke |
| Object tagging | Read, replace or clear the tag set of the current object or an explicit version | Go router regression tests |
| User metadata | Version-specific `x-amz-meta-*` on PUT and multipart initiation, GET and HEAD, and copy with `COPY` or `REPLACE` | Go router regression tests |
| Checksums | Verification of supported upload checksums in headers and streaming trailers, persisted checksums for single PUT and multipart `FULL_OBJECT` or `COMPOSITE` uploads, and checksum-mode full reads | Go checksum, authentication and router tests |

For single PUT uploads, Stiva stores the selected supported checksum or defaults to CRC64NVME. Multipart uploads can negotiate a `FULL_OBJECT` checksum with CRC64NVME, CRC32 or CRC32C. Stiva verifies a supplied whole-object checksum before publication. Multipart uploads can also negotiate `COMPOSITE` with CRC32, CRC32C, SHA1 or SHA256. Supply each selected part checksum when completing a composite upload. Stiva returns a composite checksum with the part count suffix. Request it with `--checksum-mode ENABLED` on a full object read or HEAD. Older versions without stored checksums remain readable.

The [AWS CLI smoke suite](scripts/smoke-s3.sh) creates an isolated bucket on the endpoint supplied as `STIVA_TEST_ENDPOINT`. Use disposable credentials and an endpoint designated for testing.

| Client verified | Tested workflow |
| --- | --- |
| AWS CLI v1.42.0 | Core transfers, presigned download, multipart, lifecycle and conditional creation |
| AWS SDK for Go v2, S3 v1.95.0 | Versioning, conditional writes, metadata, multipart checksums, pagination and presigned download |
| rclone v1.71.2 | Path-style copy, byte verification and download with scoped credentials |
| restic v0.19.1 | S3 repository initialization, backup, full data check and restore with scoped credentials |
| Terraform v1.13.5 | S3 backend state persistence and lockfile contention and release with scoped credentials |

The [Go SDK suite](tests/s3-sdk) runs with `go test ./...` from that directory and the same endpoint and credentials. The [client smoke script](scripts/smoke-s3-clients.sh) needs one pre-created disposable bucket for each of rclone, restic and Terraform. Use the variables in the script to pass each bucket and optional scoped credentials. For the tested scope, grant `ListBucket`, `GetObject` and `PutObject` on the corresponding bucket. Add `GetBucketLocation` for rclone and restic, and `DeleteObject` for restic and Terraform. The rclone fixture sets `AWS_REQUEST_CHECKSUM_CALCULATION=WHEN_REQUIRED` for uploads over HTTP.

---

## Contributing 🤝

Contributions are welcome! Please see [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines.

## Changelog 📜

Detailed release history and version changes can be found in [CHANGELOG.md](CHANGELOG.md).

## Security 🔐

If you discover a security vulnerability, please see our [Security Policy](SECURITY.md).

## License 📝

Distributed under the MIT License. See [LICENSE](LICENSE) for more information.

## Author ✍️

[Salvatore Corvaglia](https://github.com/salvatorecorvaglia)
