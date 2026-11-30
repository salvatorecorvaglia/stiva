#!/usr/bin/env bash
# Qualify the production Compose backup hooks against disposable local data.
set -euo pipefail
: "${STIVA_TEST_IMAGE:?Required}"
repo=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
export COMPOSE_PROJECT_NAME="stiva-backup-test-$(basename "$work" | tr '[:upper:].' '[:lower:]-')"
export STIVA_ENV_FILE="$work/production.env"
export STIVA_BACKUP_ROOT="$work/backup"
export STIVA_DATA_PATH="$work/data"
export STIVA_TEXTFILE_DIR="$work/metrics"
export STIVA_RESTORE_ROOT="$work/restore"
export STIVA_IMAGE="$STIVA_TEST_IMAGE"
export AWS_DEFAULT_REGION=us-east-1 AWS_EC2_METADATA_DISABLED=true AWS_PAGER=""
export AWS_ACCESS_KEY_ID=backup-drill-admin AWS_SECRET_ACCESS_KEY
AWS_SECRET_ACCESS_KEY=$(openssl rand -hex 32)
export STIVA_RESTIC_TAG=stiva-compose-drill RESTIC_PASSWORD=disposable-fixture
export RESTIC_REPOSITORY="$work/repository"
mkdir "$STIVA_BACKUP_ROOT" "$STIVA_DATA_PATH" "$STIVA_TEXTFILE_DIR" "$STIVA_RESTORE_ROOT"
chmod 0777 "$STIVA_DATA_PATH"
cat >"$STIVA_ENV_FILE" <<ENV
STIVA_IMAGE=$STIVA_IMAGE
CADDY_IMAGE=caddy:2-alpine
STIVA_S3_HOST=localhost
STIVA_DATA_PATH=$STIVA_DATA_PATH
STIVA_ACCESS_KEY=$AWS_ACCESS_KEY_ID
STIVA_SECRET_KEY=$AWS_SECRET_ACCESS_KEY
STIVA_JWT_SECRET=$(openssl rand -hex 32)
STIVA_METRICS_TOKEN=$(openssl rand -hex 32)
ENV
chmod 600 "$STIVA_ENV_FILE"
restored_container=
compose() { docker compose --env-file "$STIVA_ENV_FILE" -f "$repo/deployment/compose.production.yml" "$@"; }
cleanup() {
 if [ -n "$restored_container" ]; then docker rm -f "$restored_container" >/dev/null 2>&1 || true; fi
 compose down -v >/dev/null 2>&1 || true
 rm -rf -- "$work"
}
trap cleanup EXIT

restic init
compose up -d --no-deps --wait --wait-timeout 90 stiva
console=http://127.0.0.1:9001
token=$(curl -fsS "$console/api/login" -H 'Content-Type: application/json' \
 -d "{\"accessKey\":\"$AWS_ACCESS_KEY_ID\",\"secretKey\":\"$AWS_SECRET_ACCESS_KEY\"}" |
 python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')
curl -fsS "$console/api/buckets" -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
 -d '{"name":"compose-drill"}' >/dev/null
printf 'Stiva production Compose backup fixture\n' >"$work/expected"
curl -fsS "$console/api/buckets/compose-drill/objects/upload?key=check.txt" -H "Authorization: Bearer $token" \
 -F "file=@$work/expected" >/dev/null

bash "$repo/scripts/backup-production.sh"
snapshot=$(restic snapshots --tag "$STIVA_RESTIC_TAG" --json |
 python3 -c 'import json,sys; [snapshot]=json.load(sys.stdin); print(snapshot["id"])')
bash "$repo/scripts/restore-offsite.sh" "$snapshot"
shopt -s nullglob
paths=("$STIVA_RESTORE_ROOT"/stiva-restore.*/output/data)
[ "${#paths[@]}" -eq 1 ]
restored_container=$(docker run -d --user "$(id -u):$(id -g)" -p 127.0.0.1::9000 \
 -e STIVA_ACCESS_KEY="$AWS_ACCESS_KEY_ID" -e STIVA_SECRET_KEY="$AWS_SECRET_ACCESS_KEY" \
 -v "${paths[0]}:/data" "$STIVA_IMAGE")
port=$(docker port "$restored_container" 9000/tcp | awk -F: '{print $NF}')
endpoint="http://127.0.0.1:$port"
ready=false
for _ in $(seq 1 30); do
 if curl -fsS "$endpoint/_ready" >/dev/null 2>&1; then ready=true; break; fi
 sleep 1
done
[ "$ready" = true ]
aws --endpoint-url "$endpoint" s3api get-object --bucket compose-drill --key check.txt "$work/recovered" >/dev/null
cmp "$work/expected" "$work/recovered"
[ -f "$STIVA_TEXTFILE_DIR/stiva-backup-offsite.prom" ]
[ -f "$STIVA_TEXTFILE_DIR/stiva-backup-restore.prom" ]
printf 'Production Compose backup and restic restore passed\n'
