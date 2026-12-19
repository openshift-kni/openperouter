#!/bin/bash
#
# Allocate 8Gi of 1Gi hugepages on each worker.
# The PerformanceProfile REBOOTS the workers, one at a time.

set -euo pipefail

WORKER_LABEL=node-role.kubernetes.io/worker
RESERVED_CPUS=4
HUGEPAGES_1G=8

# One profile configures all the workers, so they must have the same CPU count.
CPUS=$(oc get nodes -l "$WORKER_LABEL" \
  -o jsonpath='{range .items[*]}{.status.capacity.cpu}{"\n"}{end}' | sort -u)
if [[ ! $CPUS =~ ^[0-9]+$ ]]; then
  echo "ERROR: expected workers with the same number of CPUs, found: ${CPUS//$'\n'/, }" >&2
  exit 1
fi
if (( CPUS <= RESERVED_CPUS )); then
  echo "ERROR: the workers need more than $RESERVED_CPUS CPUs, found $CPUS" >&2
  exit 1
fi

# The profile requires the two CPU sets, which together must cover all the CPUs
# of the node.
oc apply -f - <<EOF
apiVersion: performance.openshift.io/v2
kind: PerformanceProfile
metadata:
  name: openperouter-sriov
spec:
  cpu:
    reserved: "0-$((RESERVED_CPUS - 1))"
    isolated: "$RESERVED_CPUS-$((CPUS - 1))"
  hugepages:
    defaultHugepagesSize: 1G
    pages:
    - size: 1G
      count: $HUGEPAGES_1G
  nodeSelector:
    $WORKER_LABEL: ""
EOF

# The pool still reports Updated until the operator renders the profile, so wait
# for the hugepages first.
oc wait node -l "$WORKER_LABEL" --timeout=90m \
  --for=jsonpath='{.status.allocatable.hugepages-1Gi}'="${HUGEPAGES_1G}Gi"
oc wait machineconfigpool/worker --for=condition=Updated --timeout=30m
