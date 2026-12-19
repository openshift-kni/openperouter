set -euo pipefail

OPENPEROUTER_DATAPATH=${OPENPEROUTER_DATAPATH:-kernel}
GROUT_TEST_MODE=${GROUT_TEST_MODE:-true}
GROUT_TAP_UNDERLAY=${GROUT_TAP_UNDERLAY:-true}

# Outside test mode grout runs on hugepages, which only the workers have: the
# default tolerations would also place the router on the control plane.
hugepage_grout_spec() {
  if [ "$OPENPEROUTER_DATAPATH" != "grout" ] || [ "$GROUT_TEST_MODE" != "false" ]; then
    return
  fi
  cat <<EOF
  nodeSelector:
    node-role.kubernetes.io/worker: ""
  grout:
    resources:
      requests:
        cpu: 4
        memory: 4Gi
        hugepages-1Gi: 4Gi
      limits:
        cpu: 4
        memory: 4Gi
        hugepages-1Gi: 4Gi
EOF
}

echo "=== Patching OpenPerouter CSV to set GROUT_TEST_MODE, GROUT_MAX_MTU and GROUT_TAP_UNDERLAY  ==="
echo "Needed until https://github.com/openperouter/openperouter/issues/866 is fixed"

CSV_NAME=$(oc get csv -n openshift-openperouter -o jsonpath='{.items[0].metadata.name}')
echo "Found CSV: $CSV_NAME"

mkdir -p /tmp/kind_logs/clusterserviceversions
CSV_FILE=/tmp/kind_logs/clusterserviceversions/csv.yaml
oc get csv "$CSV_NAME" -n openshift-openperouter -o yaml > "$CSV_FILE"
cp "$CSV_FILE" /tmp/kind_logs/clusterserviceversions/original.yaml

sed -i '/name: GROUT_TEST_MODE/{n;s|value: ".*"|value: "'"$GROUT_TEST_MODE"'"|}' "$CSV_FILE"
sed -i '/name: GROUT_TAP_UNDERLAY/{n;s|value: ".*"|value: "'"$GROUT_TAP_UNDERLAY"'"|}' "$CSV_FILE"
sed -i '/name: GROUT_MAX_MTU/{n;s|value: "0"|value: "9500"|}' "$CSV_FILE"

oc replace -f "$CSV_FILE"

# Create OpenPERouter CR
cat <<EOF | oc apply -f -
apiVersion: network.openperouter.io/v1alpha1
kind: OpenPERouter
metadata:
  name: openperouter
  namespace: openshift-openperouter
spec:
  logLevel: debug
  datapath: $OPENPEROUTER_DATAPATH
  routerMACPrefix: 02:00:00:00:00:00/32
$(hugepage_grout_spec)
EOF

# Wait for controller and router daemonsets to be created and rolled out
for ds in controller router; do
  echo "Waiting for daemonset $ds to be created..."
  oc wait --for=create daemonset/"$ds" -n openshift-openperouter --timeout=300s
  oc rollout status daemonset/"$ds" -n openshift-openperouter --timeout=300s
done

echo "=== Deploy verification ==="
oc get pods -n openshift-openperouter -o wide
oc get daemonset -n openshift-openperouter

# Verify all pods are Running and Ready
NOT_READY=$(oc get pods -n openshift-openperouter --no-headers | grep -v "Completed" | grep -v "1/1\|2/2\|3/3\|4/4\|5/5" || true)
if [ -n "$NOT_READY" ]; then
  echo "ERROR: Some pods are not fully ready:"
  echo "$NOT_READY"
  exit 1
fi

echo "All openperouter pods are running and ready"
