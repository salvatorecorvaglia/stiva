#!/usr/bin/env bash

# Publish a complete textfile with an atomic rename. Callers supply a metric
# name and may override the default timestamp with a duration in seconds.
publish_backup_metric() {
 local filename=$1 name=$2 metric value
 value=${3:-$(date +%s)}
 metric=$(mktemp "$STIVA_TEXTFILE_DIR/.$filename.XXXXXX") || return
 if ! printf '%s %s\n' "$name" "$value" > "$metric" ||
    ! chmod 644 "$metric" ||
    ! mv "$metric" "$STIVA_TEXTFILE_DIR/$filename.prom"; then
  rm -f "$metric"
  return 1
 fi
}
