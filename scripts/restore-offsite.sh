#!/usr/bin/env bash
# Restore a specific restic snapshot into a fresh, isolated Stiva data directory.
set -euo pipefail
umask 077
: "${STIVA_RESTORE_ROOT:?Existing directory for isolated restoration exercises}"
: "${STIVA_IMAGE:?Use the Stiva image digest associated with the backup}"
: "${STIVA_TEXTFILE_DIR:?Node exporter textfile collector directory}"

if [ "$#" -ne 1 ] || [[ ! "$1" =~ ^[0-9a-fA-F]{8,64}$ ]]; then
 printf 'Usage: %s SNAPSHOT_ID\n' "$0" >&2
 exit 2
fi

repo=$(cd "$(dirname "$0")/.." && pwd)
source "$repo/scripts/backup-metrics.sh"
base=$(cd -P -- "$STIVA_RESTORE_ROOT" && pwd)
drill=$(mktemp -d "$base/stiva-restore.XXXXXX")
scratch="$drill/snapshot"
keep=false
cleanup() {
 if [ "$keep" = true ]; then
  rm -rf -- "$scratch"
 else
  rm -rf -- "$drill"
 fi
}
trap cleanup EXIT

start=$(date +%s)
mkdir "$scratch" "$drill/output"
restic restore "$1" --target "$scratch"
shopt -s nullglob
candidates=("$scratch"/stiva-*)
if [ "${#candidates[@]}" -ne 1 ] || [ ! -d "${candidates[0]}" ] || [ -L "${candidates[0]}" ]; then
 printf 'Expected one native Stiva backup directory in snapshot %s\n' "$1" >&2
 exit 1
fi
name=${candidates[0]##*/}
# The native command verifies the manifest and bbolt before and after staging
# the target. Neither the running service nor its volume is mounted here.
docker run --rm --network none --user "$(id -u):$(id -g)" \
 -v "$scratch:/snapshot:ro" -v "$drill/output:/drill" \
 "$STIVA_IMAGE" restore --source "/snapshot/$name" --output /drill/data

duration=$(( $(date +%s) - start ))
keep=true
publish_backup_metric stiva-backup-restore-duration stiva_backup_last_restore_duration_seconds "$duration"
publish_backup_metric stiva-backup-restore stiva_backup_last_restored_timestamp_seconds
printf 'Restored and verified data directory: %s/output/data\n' "$drill"
