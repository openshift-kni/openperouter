#!/usr/bin/env bash
#
# Run the bare-metal SR-IOV VF-to-VF Ginkgo suite against an OpenShift cluster
# that meets the requirements of the README. Run it twice in a row: the second
# run proves that the suite cleans up after itself.
#
# Environment:
#   KUBECONFIG    cluster to test (the suite resolves it the standard way:
#                 $KUBECONFIG first, then ~/.kube/config)
#   OC_BIN        kubectl-compatible binary to drive the cluster with
#                 (default: oc, then kubectl)
#   NIC_PAIR      optional, skips NIC discovery: "<node>/<pf>,<node>/<pf>"
#   REPORT_PATH   where failure dumps land (default: /tmp)
#   GINKGO_ARGS   extra arguments for ginkgo, e.g. "--dry-run"

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

KUBECTL_BIN=${OC_BIN:-}
if [[ -z $KUBECTL_BIN ]]; then
    KUBECTL_BIN=$(command -v oc || command -v kubectl)
fi
[[ -n $KUBECTL_BIN ]] || { echo "oc or kubectl not found" >&2; exit 1; }

if [[ -z ${KUBECONFIG:-} ]] && [[ ! -f $HOME/.kube/config ]]; then
    echo "KUBECONFIG is not set and ~/.kube/config does not exist" >&2
    exit 1
fi

REPORT_PATH=${REPORT_PATH:-/tmp}

# ginkgo from PATH when installed, otherwise the version of the module's
# dependency set (no install and no network needed).
run_ginkgo() {
    if command -v ginkgo >/dev/null 2>&1; then
        ginkgo "$@"
    else
        go run github.com/onsi/ginkgo/v2/ginkgo "$@"
    fi
}

read -ra ginkgo_extra <<< "${GINKGO_ARGS:-}"

test_flags=(
    "--kubectl=$KUBECTL_BIN"
    "--reporterpath=$REPORT_PATH"
    --openperouter-namespace=openshift-openperouter
    --sriov-namespace=openshift-sriov-network-operator
    "--instrumented-nodes-label=node-role.kubernetes.io/worker-cnf="
)
if [[ -n ${NIC_PAIR:-} ]]; then
    test_flags+=("--nic-pair=$NIC_PAIR")
fi

cd "$SCRIPT_DIR"
# The SR-IOV operator may reboot the nodes: the default timeout of 1h is too short.
run_ginkgo \
    --timeout=2h \
    --junit-report=junit_sriov.xml \
    --output-dir="$REPORT_PATH" \
    "${ginkgo_extra[@]}" \
    ./suite -- "${test_flags[@]}"
