#!/usr/bin/env bash
# Qualify one CSI snapshot/restore path on a disposable Kubernetes cluster.
set -euo pipefail
: "${STIVA_K8S_TEST_CONTEXT:?Select an isolated test cluster explicitly}"
: "${STIVA_CSI_STORAGE_CLASS:?Required}"
: "${STIVA_CSI_SNAPSHOT_CLASS:?Required}"
: "${STIVA_TEST_IMAGE:?Required}"
repo=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
namespace="stiva-drill-$(basename "$work" | tr '[:upper:].' '[:lower:]-')"
kubectl_test() { kubectl --context "$STIVA_K8S_TEST_CONTEXT" "$@"; }
kube() { kubectl_test -n "$namespace" "$@"; }
forward_pid=
cleanup() {
 if [ -n "$forward_pid" ]; then kill "$forward_pid" 2>/dev/null || true; wait "$forward_pid" 2>/dev/null || true; fi
 kubectl_test delete namespace "$namespace" --ignore-not-found --wait=false >/dev/null 2>&1 || true
 rm -rf -- "$work"
}
kubectl_test get storageclass "$STIVA_CSI_STORAGE_CLASS" >/dev/null
kubectl_test get volumesnapshotclass "$STIVA_CSI_SNAPSHOT_CLASS" >/dev/null
kubectl_test create namespace "$namespace"
trap cleanup EXIT

export AWS_ACCESS_KEY_ID=stiva-snapshot-fixture AWS_SECRET_ACCESS_KEY AWS_DEFAULT_REGION=us-east-1
export AWS_EC2_METADATA_DISABLED=true AWS_PAGER="" AWS_CONFIG_FILE="$work/aws-config"
AWS_SECRET_ACCESS_KEY=$(openssl rand -hex 32)
printf '[default]\ns3 =\n    addressing_style = path\n' >"$AWS_CONFIG_FILE"
for name in stiva-secrets stiva-restore-secrets; do
 kube create secret generic "$name" \
  --from-literal=STIVA_ACCESS_KEY="$AWS_ACCESS_KEY_ID" \
  --from-literal=STIVA_SECRET_KEY="$AWS_SECRET_ACCESS_KEY" \
  --from-literal=STIVA_JWT_SECRET="$(openssl rand -hex 32)" \
  --from-literal=STIVA_METRICS_TOKEN="$(openssl rand -hex 32)" >/dev/null
done

kubectl kustomize "$repo/k8s" >"$work/live.yaml"
python3 - "$work" "$repo/k8s/snapshots" "$STIVA_CSI_STORAGE_CLASS" "$STIVA_CSI_SNAPSHOT_CLASS" "$STIVA_TEST_IMAGE" <<'PY'
from pathlib import Path
import sys, yaml

work, examples = map(Path, sys.argv[1:3])
storage_class, snapshot_class, image = sys.argv[3:]
def load(path):
    return list(yaml.safe_load_all(path.read_text()))
def write(name, docs):
    (work / name).write_text(yaml.safe_dump_all(docs, sort_keys=False))
live = load(work / "live.yaml")
for doc in live:
    if doc["kind"] == "Deployment":
        container = doc["spec"]["template"]["spec"]["containers"][0]
        container.update(image=image, imagePullPolicy="IfNotPresent")
    elif doc["kind"] == "PersistentVolumeClaim":
        doc["spec"]["storageClassName"] = storage_class
        doc["spec"]["resources"]["requests"]["storage"] = "1Gi"
write("live.yaml", live)
snapshot = load(examples / "volume-snapshot.example.yaml")
snapshot[0]["spec"]["volumeSnapshotClassName"] = snapshot_class
write("snapshot.yaml", snapshot)
claim = load(examples / "restore-pvc.example.yaml")
claim[0]["spec"]["storageClassName"] = storage_class
claim[0]["spec"]["resources"]["requests"]["storage"] = "1Gi"
write("claim.yaml", claim)
restore = load(examples / "restore-pod.example.yaml")
for doc in restore:
    if doc["kind"] == "Pod":
        doc["spec"]["containers"][0].update(image=image, imagePullPolicy="IfNotPresent")
write("restore.yaml", restore)
PY
forward() {
 if [ -n "$forward_pid" ]; then kill "$forward_pid" 2>/dev/null || true; wait "$forward_pid" 2>/dev/null || true; fi
 kubectl --context "$STIVA_K8S_TEST_CONTEXT" -n "$namespace" port-forward --address 127.0.0.1 "$1" :9000 >"$work/forward.log" 2>&1 &
 forward_pid=$!
 for _ in $(seq 1 30); do
  endpoint=$(sed -n 's/^Forwarding from \(127\.0\.0\.1:[0-9]*\) .*$/http:\/\/\1/p' "$work/forward.log" | head -1)
  if [ -n "$endpoint" ]; then return; fi
  kill -0 "$forward_pid" 2>/dev/null || break
  sleep 1
 done
 cat "$work/forward.log" >&2
 return 1
}
s3() { aws --endpoint-url "$endpoint" s3api "$@"; }
kube create -f "$work/live.yaml"
kube rollout status deployment/stiva --timeout=5m
forward deployment/stiva
bucket=csi-drill
s3 create-bucket --bucket "$bucket" >/dev/null
s3 put-bucket-versioning --bucket "$bucket" --versioning-configuration Status=Enabled
printf previous >"$work/previous"
printf latest >"$work/latest"
printf confidential >"$work/protected"
openssl rand 32 >"$work/customer-key"
older=$(s3 put-object --bucket "$bucket" --key object --body "$work/previous" --query VersionId --output text)
s3 put-object --bucket "$bucket" --key object --body "$work/latest" >/dev/null
s3 put-object --bucket "$bucket" --key deleted --body "$work/latest" >/dev/null
marker=$(s3 delete-object --bucket "$bucket" --key deleted --query VersionId --output text)
s3 put-object --bucket "$bucket" --key protected --body "$work/protected" \
 --sse-customer-algorithm AES256 --sse-customer-key "fileb://$work/customer-key" >/dev/null
cat >"$work/lifecycle.json" <<'JSON'
{"Rules":[{"ID":"fixture","Status":"Disabled","Filter":{"Prefix":"logs/"},"Expiration":{"Days":30}}]}
JSON
s3 put-bucket-lifecycle-configuration --bucket "$bucket" --lifecycle-configuration "file://$work/lifecycle.json"
kube scale deployment/stiva --current-replicas=1 --replicas=0
terminated=false
for _ in $(seq 1 90); do
 pods=$(kube get pods -l app=stiva -o name)
 if [ -z "$pods" ]; then terminated=true; break; fi
 sleep 1
done
[ "$terminated" = true ]
kube create -f "$work/snapshot.yaml"
kube wait --for=jsonpath='{.status.readyToUse}'=true volumesnapshot/stiva-data-example --timeout=5m
kube scale deployment/stiva --current-replicas=0 --replicas=1
kube rollout status deployment/stiva --timeout=5m
kube create -f "$work/claim.yaml"
kube create -f "$work/restore.yaml"
kube wait --for=condition=Ready pod/stiva-restore --timeout=5m
forward pod/stiva-restore
s3 get-object --bucket "$bucket" --key object "$work/restored-latest" >/dev/null
cmp "$work/latest" "$work/restored-latest"
s3 get-object --bucket "$bucket" --key object --version-id "$older" "$work/restored-previous" >/dev/null
cmp "$work/previous" "$work/restored-previous"
actual_marker=$(s3 list-object-versions --bucket "$bucket" --prefix deleted --query 'DeleteMarkers[0].VersionId' --output text)
[ "$actual_marker" = "$marker" ]
if s3 head-object --bucket "$bucket" --key deleted >"$work/marker.log" 2>&1; then
 printf 'Restored delete marker did not hide the current object\n' >&2
 exit 1
fi
s3 get-object --bucket "$bucket" --key protected \
 --sse-customer-algorithm AES256 --sse-customer-key "fileb://$work/customer-key" "$work/restored-protected" >/dev/null
cmp "$work/protected" "$work/restored-protected"
[ "$(s3 get-bucket-versioning --bucket "$bucket" --query Status --output text)" = Enabled ]
[ "$(s3 get-bucket-lifecycle-configuration --bucket "$bucket" --query 'Rules[0].ID' --output text)" = fixture ]
printf 'CSI snapshot restore passed for current, historical, deleted and SSE-C objects\n'
