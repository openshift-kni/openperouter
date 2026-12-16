#!/usr/bin/env bash
#
# Remove what deploy.sh installed: both operators, the objects they own and
# their namespaces. The test suite cleans its own objects (pods, policies,
# trunks, underlays, VNIs); the deletes below are a safety net for a suite run
# that crashed half-way. The hugepages stay allocated until the workers reboot.
#
# Usage: KUBECONFIG=<path> ./undeploy.sh
#
# Safe to re-run.

set -euo pipefail

OPE_NS=openshift-openperouter
SRIOV_NS=openshift-sriov-network-operator

log()  { printf '[%(%H:%M:%S)T] %s\n' -1 "$*"; }

has_crd() { oc get crd "$1" >/dev/null 2>&1; }

csv_name() { oc get csv -n "$1" -l "operators.coreos.com/$2.$1=" -o name; }

[[ -n ${KUBECONFIG:-} ]] || { echo "set KUBECONFIG to the cluster to clean up" >&2; exit 1; }
for tool in oc operator-sdk; do
    command -v "$tool" >/dev/null || { echo "$tool not found" >&2; exit 1; }
done
oc get nodes >/dev/null

# The L2VNIs and trunks go first: the router releases VF0 and VF1 only when
# they are gone, and the VFs must be back on the host before the SR-IOV
# policies (removed with the operator) destroy them.
if has_crd l2trunks.network.openperouter.io; then
    oc delete l2vni,l2trunk -n "$OPE_NS" --all --timeout=300s
fi
if has_crd openperouters.network.openperouter.io; then
    oc delete underlay,openperouter -n "$OPE_NS" --all --timeout=300s
fi
if [[ -n $(csv_name "$OPE_NS" openperouter-operator) ]]; then
    operator-sdk cleanup openperouter-operator --namespace "$OPE_NS" --delete-all --timeout 5m
fi
oc delete namespace "$OPE_NS" --ignore-not-found --timeout=300s

if has_crd sriovnetworknodepolicies.sriovnetwork.openshift.io; then
    oc delete sriovnetwork,sriovnetworknodepolicy -n "$SRIOV_NS" --all --timeout=300s
fi
if has_crd sriovoperatorconfigs.sriovnetwork.openshift.io; then
    oc delete sriovoperatorconfig -n "$SRIOV_NS" --all --timeout=180s
fi
if [[ -n $(csv_name "$SRIOV_NS" sriov-network-operator) ]]; then
    operator-sdk cleanup sriov-network-operator --namespace "$SRIOV_NS" --delete-all --timeout 5m
fi
oc delete namespace "$SRIOV_NS" --ignore-not-found --timeout=300s

log "the hugepages stay allocated until the workers reboot"
