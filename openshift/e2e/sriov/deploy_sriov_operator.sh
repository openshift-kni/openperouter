#!/bin/bash
#
# Start the SR-IOV network operator, which must already be installed.

set -euo pipefail

NAMESPACE=openshift-sriov-network-operator
CONFIG_DAEMON=daemonset/sriov-network-config-daemon

oc apply -f - <<EOF
apiVersion: sriovnetwork.openshift.io/v1
kind: SriovOperatorConfig
metadata:
  name: default
  namespace: $NAMESPACE
spec:
  enableInjector: true
  enableOperatorWebhook: true
  logLevel: 2
EOF

# Enable parallel node reboot for the workers.
oc apply -f - <<EOF
apiVersion: sriovnetwork.openshift.io/v1
kind: SriovNetworkPoolConfig
metadata:
  name: workers-parallel
  namespace: openshift-sriov-network-operator
spec:
  maxUnavailable: 100%
  nodeSelector:
    matchLabels:
      node-role.kubernetes.io/worker-cnf: ""
EOF

oc wait --for=create "$CONFIG_DAEMON" -n "$NAMESPACE" --timeout=300s
oc rollout status "$CONFIG_DAEMON" -n "$NAMESPACE" --timeout=300s
