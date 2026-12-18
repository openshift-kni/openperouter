#!/bin/bash
#
# Prepare an OpenShift cluster for the bare-metal SR-IOV suite. The SR-IOV
# network operator and the openperouter operator must already be installed.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

echo "=== Deploy SR-IOV network operator ==="

bash "$SCRIPT_DIR/deploy_sriov_operator.sh"

echo "=== Deploy performance profile ==="

bash "$SCRIPT_DIR/deploy_performance_profile.sh"

echo "=== Deploy OpenPERouter ==="

export OPENPEROUTER_DATAPATH=grout
export GROUT_TEST_MODE=false
export GROUT_TAP_UNDERLAY=false
bash "$SCRIPT_DIR/../deploy_openperouter.sh"

echo "=== Deploy verification ==="

oc get machineconfigpool
oc wait machineconfigpool --all --for=condition=Updated --timeout=600s
oc wait machineconfigpool --all --for=condition=Degraded=False --timeout=60s

oc wait -n openshift-sriov-network-operator --for=condition=Ready --all --timeout 1s SriovNetworkNodeState

echo "=== Deployment complete ==="
