#!/usr/bin/env bash
# Exercise real clients against disposable buckets on a Stiva test instance.
set -euo pipefail
: "${STIVA_TEST_ENDPOINT:?Required}"
: "${AWS_ACCESS_KEY_ID:?Required}"
: "${AWS_SECRET_ACCESS_KEY:?Required}"
: "${STIVA_TEST_RCLONE_BUCKET:?Pre-created disposable bucket}"
: "${STIVA_TEST_RESTIC_BUCKET:?Pre-created disposable bucket}"
: "${STIVA_TEST_TERRAFORM_BUCKET:?Pre-created disposable bucket}"
export AWS_DEFAULT_REGION="${AWS_DEFAULT_REGION:-us-east-1}" AWS_EC2_METADATA_DISABLED=true
export TF_IN_AUTOMATION=1
work=$(mktemp -d)
gate="$work/gate"
mkdir "$gate"
export STIVA_TERRAFORM_GATE="$gate"
runner=
cleanup() {
 if [ -n "$runner" ]; then
  touch "$gate/release"
  wait "$runner" || true
 fi
 rm -rf -- "$work"
}
trap cleanup EXIT
mkdir -p "$work/source" "$work/rclone-output" "$work/restored" "$work/first" "$work/second"
printf 'Stiva client interoperability\n' > "$work/source/source.txt"

export RCLONE_CONFIG_STIVA_TYPE=s3 RCLONE_CONFIG_STIVA_PROVIDER=Other
export RCLONE_CONFIG_STIVA_ENV_AUTH=true RCLONE_CONFIG_STIVA_ENDPOINT="$STIVA_TEST_ENDPOINT"
export RCLONE_CONFIG_STIVA_REGION="$AWS_DEFAULT_REGION" RCLONE_CONFIG_STIVA_FORCE_PATH_STYLE=true
export RCLONE_CONFIG_STIVA_NO_CHECK_BUCKET=true
run_rclone() {
 AWS_REQUEST_CHECKSUM_CALCULATION=WHEN_REQUIRED \
 AWS_ACCESS_KEY_ID="${STIVA_TEST_RCLONE_ACCESS_KEY:-$AWS_ACCESS_KEY_ID}" \
 AWS_SECRET_ACCESS_KEY="${STIVA_TEST_RCLONE_SECRET_KEY:-$AWS_SECRET_ACCESS_KEY}" rclone --config /dev/null "$@"
}
run_rclone copy "$work/source" "stiva:$STIVA_TEST_RCLONE_BUCKET/smoke"
run_rclone check --download "$work/source" "stiva:$STIVA_TEST_RCLONE_BUCKET/smoke"
run_rclone copy "stiva:$STIVA_TEST_RCLONE_BUCKET/smoke" "$work/rclone-output"
cmp "$work/source/source.txt" "$work/rclone-output/source.txt"

export RESTIC_REPOSITORY="s3:${STIVA_TEST_ENDPOINT%/}/$STIVA_TEST_RESTIC_BUCKET/smoke"
export RESTIC_PASSWORD=stiva-disposable-smoke-fixture
run_restic() {
 AWS_ACCESS_KEY_ID="${STIVA_TEST_RESTIC_ACCESS_KEY:-$AWS_ACCESS_KEY_ID}" \
 AWS_SECRET_ACCESS_KEY="${STIVA_TEST_RESTIC_SECRET_KEY:-$AWS_SECRET_ACCESS_KEY}" restic "$@"
}
run_restic init
(cd "$work/source" && run_restic backup source.txt)
run_restic check --read-data
run_restic restore latest --target "$work/restored"
cmp "$work/source/source.txt" "$work/restored/source.txt"

python3 - "$work/first/main.tf.json" <<'PY'
import json, os, sys
backend = {
    "bucket": os.environ["STIVA_TEST_TERRAFORM_BUCKET"],
    "key": "smoke/terraform.tfstate",
    "region": os.environ["AWS_DEFAULT_REGION"],
    "endpoints": {"s3": os.environ["STIVA_TEST_ENDPOINT"]},
    "use_path_style": True,
    "use_lockfile": True,
    "skip_credentials_validation": True,
    "skip_requesting_account_id": True,
    "skip_metadata_api_check": True,
    "skip_region_validation": True,
}
# terraform_data is built in; the fixture needs no provider downloads.
provisioner = {"local-exec": {"command": """
touch "$STIVA_TERRAFORM_GATE/held"
for i in $(seq 1 60); do
    [ ! -e "$STIVA_TERRAFORM_GATE/release" ] || exit 0
    sleep 1
done
exit 1
"""}}
with open(sys.argv[1], "w") as stream:
    json.dump({
        "terraform": {"backend": {"s3": backend}},
        "resource": {"terraform_data": {"fixture": {"input": "stiva", "provisioner": [provisioner]}}},
    }, stream)
PY
cp "$work/first/main.tf.json" "$work/second/main.tf.json"
export AWS_ACCESS_KEY_ID="${STIVA_TEST_TERRAFORM_ACCESS_KEY:-$AWS_ACCESS_KEY_ID}"
export AWS_SECRET_ACCESS_KEY="${STIVA_TEST_TERRAFORM_SECRET_KEY:-$AWS_SECRET_ACCESS_KEY}"
terraform -chdir="$work/first" init -input=false -no-color
terraform -chdir="$work/second" init -input=false -no-color
terraform -chdir="$work/first" apply -input=false -auto-approve -no-color >"$work/holder.log" 2>&1 &
runner=$!
for _ in $(seq 1 30); do
 [ ! -e "$gate/held" ] || break
 kill -0 "$runner" 2>/dev/null || break
 sleep 1
done
if [ ! -e "$gate/held" ]; then
 cat "$work/holder.log" >&2
 exit 1
fi
if terraform -chdir="$work/second" plan -input=false -no-color -lock-timeout=1s >"$work/contender.log" 2>&1; then
 printf 'Terraform acquired an already held lock\n' >&2
 exit 1
fi
grep -F 'Error acquiring the state lock' "$work/contender.log"
touch "$gate/release"
if ! wait "$runner"; then
 cat "$work/holder.log" >&2
 exit 1
fi
runner=
terraform -chdir="$work/second" plan -input=false -no-color -lock-timeout=5s
printf 'rclone, restic and Terraform S3 smoke tests passed\n'
