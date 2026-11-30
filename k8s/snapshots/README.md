# Kubernetes snapshot and restore drill

These examples use the Kubernetes CSI snapshot API. They are applied separately from the main Kustomize bundle. Run the drill on a test deployment using the same CSI driver, snapshot class and restore storage class planned for production. The snapshot controller and CSI snapshot support must already be installed. A provider snapshot and an independent offsite backup cover different failure modes. [Kubernetes volume snapshots](https://kubernetes.io/docs/concepts/storage/volume-snapshots/) · [Restoring a PVC from a snapshot](https://kubernetes.io/docs/concepts/storage/persistent-volumes/#volume-snapshot-and-restore-volume-from-snapshot-support)

## Capture a snapshot

1. Select the Kubernetes context and namespace explicitly. Check that the `stiva` Deployment has one ready replica, its `data` volume uses `stiva-data`, and the PVC is bound. Confirm that the snapshot class uses the source CSI driver and review its deletion policy. Record the pinned Stiva image digest, region and effective source size. Record the keys, version IDs and expected digests for representative objects. Choose test objects that remain within their lifecycle retention throughout the exercise.
2. Copy [the snapshot example](volume-snapshot.example.yaml) to a temporary file. Set a unique snapshot name, the CSI snapshot class and the actual PVC name. Set `STIVA_CONTEXT` and `STIVA_NAMESPACE` to the selected targets, `SNAPSHOT_FILE` to the prepared file and `SNAPSHOT_NAME` to its metadata name. In a maintenance window, pause any controller that could scale Stiva back up. Drain client traffic before scaling down and allow the Pod to terminate normally. Run each command only after the previous one succeeds.

   ```sh
   : "${STIVA_CONTEXT:?Select a Kubernetes context}" "${STIVA_NAMESPACE:?Select a namespace}"
   : "${SNAPSHOT_FILE:?Select the prepared manifest}" "${SNAPSHOT_NAME:?Set the manifest name}"
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" scale deployment/stiva --current-replicas=1 --replicas=0
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" get pods -l app=stiva
   ```

3. Wait until the Deployment has zero replicas and the Pod listing is empty. If termination stalls, investigate it before attempting a snapshot. Create the prepared manifest and wait for the exact snapshot to be ready.

   ```sh
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" create -f "$SNAPSHOT_FILE"
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" wait \
     --for=jsonpath='{.status.readyToUse}'=true "volumesnapshot/$SNAPSHOT_NAME" --timeout=10m
   ```

4. Resume the writer and check readiness.

   ```sh
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" scale deployment/stiva --current-replicas=0 --replicas=1
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" rollout status deployment/stiva --timeout=5m
   ```

   Resume client traffic and reconciliation when the rollout is healthy. If snapshot creation or readiness fails, record that capture as unqualified before restoring service. A snapshot that becomes ready only after the writer has resumed must be excluded from this drill. Record the service interruption and snapshot capture times.

## Restore and verify

1. Copy [the restore PVC](restore-pvc.example.yaml) and [restore Pod](restore-pod.example.yaml) examples to temporary files. Use the exact snapshot name from the completed capture in the same namespace. Select a restore StorageClass supported by that CSI driver and request at least the snapshot restore size reported by `.status.restoreSize`. Set `RESTORE_PVC_FILE` and `RESTORE_POD_FILE` to the prepared manifests. Keep the restored PVC name distinct from the live PVC. Set the probe Pod image to the digest recorded at capture. The restore manifest includes a NetworkPolicy for the drill Pod. Use a namespace with NetworkPolicy enforcement and check for other policies that grant traffic to that Pod.
2. Create a new `stiva-restore-secrets` Secret in the drill namespace using a protected environment file at `DRILL_ENV_FILE`. Set distinct drill credentials for `STIVA_ACCESS_KEY`, `STIVA_SECRET_KEY`, `STIVA_JWT_SECRET` and `STIVA_METRICS_TOKEN`. Preserve `STIVA_REGION` if it differs from the default. Supply the original `STIVA_SERVICE_KEY_SECRET` if the snapshot contains a service key registry. Retrieve any SSE-C key separately.
3. Create the PVC and probe Pod using the prepared files. Use `create` so existing resources fail the operation. Start the Pod before waiting for readiness so a StorageClass using `WaitForFirstConsumer` can provision the volume.

   ```sh
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" create secret generic stiva-restore-secrets --from-env-file="$DRILL_ENV_FILE"
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" create -f "$RESTORE_PVC_FILE"
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" create -f "$RESTORE_POD_FILE"
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" wait --for=condition=Ready pod/stiva-restore --timeout=10m
   kubectl --context "$STIVA_CONTEXT" -n "$STIVA_NAMESPACE" port-forward --address 127.0.0.1 pod/stiva-restore 19000:9000
   ```

4. With the drill credentials, point an S3 client at `http://127.0.0.1:19000`. Read a current object and a historical version and compare their digests against the inventory from capture. Check that the recorded delete marker is listed and hides the current key. Retrieve the SSE-C fixture with its original customer key and check its plaintext digest. Compare bucket versioning and lifecycle settings. Record the time from PVC creation to successful reads, the CSI driver and class names, the snapshot identity and the image digest.
5. After recording the result, remove only the drill resources in accordance with the applicable retention policy. Keep the source PVC and the selected snapshot available for their intended retention period.

## Automated fixture

On a disposable cluster with a CSI driver and snapshot controller installed, run [the snapshot smoke script](../../scripts/k8s-snapshot-smoke.sh) with `STIVA_K8S_TEST_CONTEXT`, `STIVA_CSI_STORAGE_CLASS`, `STIVA_CSI_SNAPSHOT_CLASS` and `STIVA_TEST_IMAGE` set. It requires kubectl, AWS CLI, OpenSSL and Python 3 with PyYAML. The script creates its own namespace, writes disposable objects, restores onto a distinct PVC and checks S3 reads and bucket settings. Its snapshot resources follow the selected class's deletion policy.
