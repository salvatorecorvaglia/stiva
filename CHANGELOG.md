# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- Exclude local environment files and build artifacts from the Docker build
  context.
- Update pnpm to `12.31.0` and Biome to `2.6.12`.
- Configure Dependabot cooldowns, grouped minor and patch updates, scoped commit
  messages, and remove the deployment directory from Docker checks.

## [1.4.1] - 2026-12-22

### Added

- Add a GitHub Pages site with a web console gallery showing the dashboard,
  buckets, and objects.

### Changed

- Require Node.js `24.15.0` or later for the development tools.
- Deploy the GitHub Pages site from `site/` with GitHub Actions.
- Require successful CI for the tagged commit before building release artifacts, and skip ordinary CI jobs during release builds.
- Update container bases to Go `1.27.4` and Alpine `3.25`, update `actions/setup-node` to `7.2.0`, and refresh development dependencies including Biome `2.6.11` and Playwright `1.66.1`. Refresh Go dependencies including `bbolt` `1.5.1` and `smithy-go` `1.30.0`, and extend Dependabot to `/tests/s3-sdk`.
- Expand `.dockerignore` and `.gitignore` to exclude local state, deployment
  secrets, Kubernetes and AWS credentials, tool caches, coverage and Playwright
  output, Python helpers, and agent tooling.
- Rename the Docker Compose files to `compose.yaml` and
  `deployment/compose.yaml` and update documentation, backup and deployment
  scripts, and production validation to use them.

### Security

- Require `STIVA_SECRET_KEY` in Docker Compose and reject the example secret
  at startup. Production requires a custom access key and a secret key of
  at least 32 characters.
- Sandbox object responses with `Content-Security-Policy: sandbox` while preserving S3 response metadata.

## [1.4.0] - 2026-12-09

### Added

- Add `stiva recover-orphans` to report unreferenced blob files and multipart upload directories while Stiva is stopped. Use `--apply` to remove the reported paths.
- Run a live Chromium console test in CI that logs in, creates a bucket, uploads an object, and verifies the downloaded contents.

### Changed

- Limit concurrent best-effort webhook retries and allow durable delivery to progress across buckets in parallel.
- Avoid write transactions and directory syncs when reopening an initialized bucket metadata database.
- Publish both quick-start Docker Compose ports on loopback by default.

### Fixed

- Reject lifecycle retention periods that overflow, recheck rules before applying them, and resume expiration scans past full batches.
- Prevent object reads from returning a spurious 404 during a concurrent overwrite.
- Correct multipart upload listings when combining prefixes, delimiters, and continuation markers.
- Keep stale share-link responses from replacing the current link and bind public-access changes to the bucket shown in the confirmation.
- Make folder navigation keyboard-accessible, preserve focus during automatic listing refresh, and announce upload progress to assistive technology.

### Security

- Update Go to `1.26.11` in both modules and the container builder to address GO-2026-6859.
- Keep presigned URL query strings and referrers out of Stiva bucket access logs. Redact query strings and request headers from Caddy access and error logs, including SSE-C customer keys.

## [1.3.2] - 2026-12-01

### Added

- Restore a historical object from the console as a new current version, preserving its tags and user metadata and supporting SSE-C with the original customer key.
- Resume interrupted console multipart uploads after reselecting the file, with SHA-256 verification of reusable parts.
- Support ETag-based conditional writes on PUT, copy and multipart completion, and source ETag conditions on copy and part copy.
- Add version-specific S3 object tagging and user metadata, including copy metadata directives, and support tag and size filters in lifecycle rules.
- Persist single-object and multipart checksums and return them on checksum-enabled full reads and HEAD requests. Support both full-object and composite multipart checksums.
- Add per-bucket logical storage quotas, an instance-wide multipart staging limit, and capacity monitoring with Prometheus alerts and a Grafana dashboard.
- Add optional durable webhooks with stable event IDs, bounded queues, retries, failed-event listing and administrative replay. Include an example HMAC-verifying receiver that deduplicates deliveries.
- Add opt-in restic export and verified offsite restore, backup and restore metrics, and Kubernetes CSI snapshot and restore examples with a separate recovery PVC.
- Expand S3 compatibility tests to cover AWS CLI, AWS SDK for Go, rclone, restic and Terraform S3 state locking. Add automated Compose and CSI recovery drills.

### Changed

- Resume replication backfills from destination-specific checkpoints and report remote failures, SSE-C exclusions, backlog age and the time of the last successful replication.
- Update pnpm, Biome, and the CI setup-go action. Use AWS SDK for Go v2 `1.41.5` and its S3 client `1.97.3` in the S3 compatibility tests. Update the Go JWT library to `5.4.0`.

### Fixed

- Accept SigV4 Authorization fields separated by commas without spaces, as used by restic.
- Recheck lifecycle tag and size conditions under the object lock before expiring a version.
- Read per-part checksums from multipart completion requests and handle shutdown signals during webhook receiver startup.

### Security

- Add S3 service keys scoped to a bucket, an optional key prefix and selected actions. Store the registry encrypted and provide offline commands to issue and revoke keys.

## [1.3.1] - 2026-11-20

### Added

- Add Kustomize-based Kubernetes manifests with environment configuration through ConfigMap and Secret, persistent storage, a single-replica Deployment, health probes, and an internal S3/console Service.
- Document Kubernetes credential setup, image pinning, configuration updates, Stiva Browser connectivity, and optional S3 Ingress with TLS.

### Changed

- Update `golang.org/x/sys` to `v0.50.0`, Biome to `2.6.8`, and Playwright to `1.65.1`; refresh dependency overrides and lockfiles.
- Streamline the README.
- Update the runtime container base to Alpine `3.24`.
- Add weekly Dependabot checks for GitHub Actions, Go and frontend dependencies, and the container base; refresh CI actions.
- Preserve tag-triggered CI runs, skip external vulnerability checks during release checks, and bound release validation time.

## [1.3.0] - 2026-11-01

### Added

- Add controlled Compose image updates with health checks, a persistent image journal, and recovery to previous images.
- Add Chromium browser regression tests, storage and S3 performance benchmarks, and a performance profiling script.
- Enforce package-specific coverage floors for authentication, console, S3 API and storage in CI.

### Changed

- Remove the pull-request Dependency Review job from CI.
- Update Biome to `2.6.4`, refresh console branding, and add Playwright for browser testing.
- Publish the exact AMD64 and ARM64 container images tested by CI, retaining provenance and SBOMs instead of rebuilding for release.
- Run container qualification on native AMD64 and ARM64 runners, shard Windows tests, and validate release archives in CI.
- Deliver pending replication updates with four bounded workers, releasing object locks before remote transfers while retaining revision-aware acknowledgements.
- Reduce allocations when collecting storage usage by decoding only the required metadata fields.
- Split console navigation, dialogs, folder deletion and transfers into dedicated modules, and separate storage publication, metadata, versioning and cleanup logic.

### Fixed

- Apply bucket versioning changes made during uploads when publishing objects, and allow explicit deletion of legacy null versions before promotion.
- Measure noncurrent-version retention from when a version became noncurrent, and recheck lifecycle candidates under the object lock before deleting them.
- Propagate corrupt metadata and storage errors instead of treating them as missing objects or uploads; retain failed multipart cleanup operations for retry and bound cleanup batches.
- Clear stale content length and range headers from S3 XML responses, and apply the configured maximum object size to request verification.
- Initialize storage metrics tracking when starting the server.
- Prevent stale console listing responses from replacing newer navigation state, settle cancelled confirmation dialogs, and delete folder contents in bounded pages with progress and failure reporting.
- Return a token-refill-based `Retry-After` header for rate-limited console requests.

### Security

- Confine blob directory creation, legacy null-version blob writes and cleanup, and parent-directory synchronization to the data root using `os.Root`, rejecting invalid bucket names and symlink escapes.
- Bound console rate-limiter client tracking to 10,000 entries.

## [1.2.0] - 2026-10-26

### Added

- Console bucket lifecycle controls to add prefix-based object expiration rules, enable or disable rules, and remove rules while preserving existing lifecycle actions.
- Console bucket versioning controls and paginated, prefix-filtered history with object versions, delete markers and version-specific downloads.
- Console storage overview and per-bucket usage with logical current and previous version sizes, object and version counts, delete markers and available disk space, backed by cached snapshots refreshed every minute.
- Offline `backup`, `verify-backup` and `restore` commands with file checksums, bbolt integrity checks, a writer lock and staged publication.
- Production Compose with HTTPS reverse proxy, private console, digest validation, independent secrets and bounded logs.
- Durable replication journal committed with object metadata, startup backfill, retry/reconciliation and pending/failure metrics.
- Storage readiness probes, request duration histograms, inode metrics and Prometheus alert rules.
- Container qualification scripts for AWS CLI compatibility, concurrent transfers, SIGKILL recovery, ENOSPC recovery and backup restoration.
- Production operations, backup scheduling and rollback instructions.
- Biome linting and formatting for console JavaScript and CSS, with console lint and test checks in CI.
- CI workflow validation with actionlint, plus manual, merge queue and weekly scheduled CI runs.

### Changed

- Flush object/part data and directory entries before publishing metadata; use immutable multipart part files while keeping legacy parts readable.
- Copy legacy object data into durable blobs before promoting null versions; defer obsolete object cleanup until metadata commits.
- Require Go 1.26.10, pin container base images, and gate tag releases on the full CI workflow with container smoke tests.
- Produce image provenance, SBOMs and immutable digest summaries for releases.
- Use `corvaglia91/stiva:latest` in Docker examples and the default Compose configuration.
- Update `golang.org/x/sys` to v0.49.0 and Biome to v2.6.2.
- Pin GitHub Actions to commit hashes, disable persisted checkout credentials, and bound workflow jobs and tests with timeouts.
- Expand CI builds to Linux ARM64 and macOS AMD64, and pin Windows tests to Windows Server 2025.
- Require valid release versions and matching, nonempty changelog entries before publishing releases.

### Fixed

- Allow explicit null-version reads of objects written before versioning was enabled, before their metadata is promoted to a version record.
- Prevent path and symlink traversal outside the storage root when promoting legacy null versions.
- Keep prerelease Docker images from updating the `latest` tag.
- Fail CI when total coverage is missing or invalid, or the coverage artifact is absent.

## [1.1.0] - 2026-10-15

### Added

- Configurable incomplete multipart upload expiry through `STIVA_MULTIPART_EXPIRY` (default: seven days; minimum: one hour).
- Console API origin allowlist through `STIVA_CONSOLE_ALLOWED_ORIGINS` for reverse proxies and local frontend development.
- Console folder uploads with preserved directory structure, upload cancellation, recursive folder deletion, and batch object deletion.
- Short-lived, single-use console download links that let browsers stream large files without buffering them in memory.
- Unauthenticated `/_health` endpoints on both the S3 API and console servers.
- Verification of upload `Content-MD5` and S3 checksum headers, plus signed and unsigned AWS streaming checksum trailers.

### Changed

- Store new object data in independent blob files, supporting overlapping keys such as `a` and `a/b`, folder markers, and keys differing only in case. Existing objects remain readable in the legacy layout and move to blobs when overwritten.
- Stream large signed and AWS chunked uploads through integrity verification instead of spooling the entire payload to temporary files.
- Use file-backed downloads for uncompressed, unencrypted objects to enable sendfile transfers.
- Run multipart and lifecycle cleanup at startup and hourly, and bound replication and webhook shutdown by the shutdown deadline.
- Update release workflow runners to Ubuntu 24.04.

### Fixed

- Require SigV4 signatures to cover the Host header and correctly encode spaces in presigned URL query parameters.
- Invalidate console sessions after access or secret key rotation and isolate session signing state per handler.
- Correct object and version listing pagination, including delimiter prefixes and deleted version markers.
- Preserve objects written before versioning was enabled as null versions, handle suspended versioning correctly, and keep replication consistent when deleting versions.
- Coordinate concurrent bucket creation, object commits, and deletion to prevent missing data and inconsistent metadata.
- Validate lifecycle filters and reject unsupported conditions instead of expiring more objects than intended.
- Correct encrypted range seeking, repeated pooled gzip reader closure, and multipart upload metrics after restart.
- Improve S3 conditional request handling, SSE-C response headers, and propagation of upload integrity and storage errors.
- Show actionable console upload and download errors and distinguish invalid login credentials from expired sessions.
- Keep Docker Compose data in the mounted `/data` volume and probe both servers over HTTP or HTTPS for container health.
- Report listener failures and wait for background cleanup before closing storage during shutdown.

## [1.0.0] - 2026-09-23

### Added

- First implementation of Stiva.
