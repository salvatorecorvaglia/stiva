#!/usr/bin/env bash
# Run as the deployment operator. Destination must be on a separate mounted
# filesystem that is independently backed up/off-host (not the Stiva volume).
set -euo pipefail
: "${STIVA_ENV_FILE:?Absolute path to production.env}"
: "${STIVA_BACKUP_ROOT:?Absolute path to existing backup filesystem}"
: "${STIVA_DATA_PATH:?Absolute path to Stiva data directory}"
: "${STIVA_IMAGE:?Exact deployed Stiva image digest}"
: "${STIVA_TEXTFILE_DIR:?Node exporter textfile collector directory}"
repo=$(cd "$(dirname "$0")/.." && pwd)
source "$repo/scripts/backup-metrics.sh"
restic_tag=${STIVA_RESTIC_TAG:-}
if [ -n "$restic_tag" ]; then
 if [[ ! "$restic_tag" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]]; then
  printf 'STIVA_RESTIC_TAG must be a single portable tag\n' >&2
  exit 1
 fi
 command -v restic >/dev/null
 if [ -z "${RESTIC_REPOSITORY:-}${RESTIC_REPOSITORY_FILE:-}" ]; then
  printf 'Configure RESTIC_REPOSITORY or RESTIC_REPOSITORY_FILE before enabling export\n' >&2
  exit 1
 fi
 # Restic resolves file options after changing to the backup root.
 case "${RESTIC_REPOSITORY:-}" in
  ""|/*|local:/*) ;;
  local:*) printf 'A local restic repository path must be absolute\n' >&2; exit 1 ;;
  *:*) ;;
  *) printf 'A local restic repository path must be absolute\n' >&2; exit 1 ;;
 esac
 for setting in RESTIC_REPOSITORY_FILE RESTIC_PASSWORD_FILE; do
  if [ -n "${!setting:-}" ] && [[ "${!setting}" != /* ]]; then
   printf '%s must be an absolute path\n' "$setting" >&2
   exit 1
  fi
 done
fi
compose() { docker compose --env-file "$STIVA_ENV_FILE" -f "$repo/deployment/compose.production.yml" "$@"; }
# A directory lock prevents overlapping scheduled runs.
lock="$STIVA_BACKUP_ROOT/.stiva-backup-lock"
mkdir "$lock"
restart=false
cleanup() {
 if [ "$restart" = true ]; then compose start stiva; fi
 rmdir "$lock"
}
trap cleanup EXIT
# Require a running service so cleanup preserves the previous operating state.
[ -n "$(compose ps --status running -q stiva)" ]
restart=true
compose stop stiva
stamp=$(date -u +%Y%m%dT%H%M%SZ)
name="stiva-$stamp"
docker run --rm --user "$(id -u):$(id -g)" \
 -v "$STIVA_DATA_PATH:/data:ro" -v "$STIVA_BACKUP_ROOT:/backup" \
 "$STIVA_IMAGE" backup --data-dir /data --output "/backup/$name"
# Start serving again before reading the entire backup for verification.
compose start stiva
restart=false
publish_backup_metric stiva-backup-created stiva_backup_last_created_timestamp_seconds

# Measure service readiness independently of whether the copy verifies.
ready=false
for ((attempt=0; attempt<30; attempt++)); do
 if compose exec -T stiva wget -q -T 2 --spider http://127.0.0.1:9000/_ready; then
  ready=true
  break
 fi
 sleep 1
done
# Verify using the same binary; publish freshness only after verification.
docker run --rm --user "$(id -u):$(id -g)" -v "$STIVA_BACKUP_ROOT:/backup:ro" \
 "$STIVA_IMAGE" verify-backup --source "/backup/$name"
publish_backup_metric stiva-backup stiva_backup_last_verified_timestamp_seconds
if [ -n "$restic_tag" ]; then
 # A relative operand produces one top-level directory in the snapshot.
 # An unsuccessful or partial restic backup must not update freshness.
 (cd -- "$STIVA_BACKUP_ROOT" && restic backup --tag "$restic_tag" -- "$name")
 publish_backup_metric stiva-backup-offsite stiva_backup_last_offsite_timestamp_seconds
fi
if [ "$ready" != true ]; then
 printf 'Verified backup, but Stiva did not become ready: %s/%s\n' "$STIVA_BACKUP_ROOT" "$name" >&2
 exit 1
fi
printf 'Verified backup: %s/%s\n' "$STIVA_BACKUP_ROOT" "$name"
