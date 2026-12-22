#!/bin/bash
#
# Allocate 8Gi of 1Gi hugepages on each baremetal worker.
# The PerformanceProfile REBOOTS the workers, one at a time.

set -euo pipefail

WORKER_LABEL=node-role.kubernetes.io/worker
VM_LABEL=node-role.kubernetes.io/worker-vm
RESERVED_CPUS=16
HUGEPAGES_1G=8

# --- Quarantine heterogeneous workers --------------------------------------
#
# A single PerformanceProfile configures the entire default worker pool, so
# every node in it must have the same number of CPUs. The CI baremetal labs
# mix large baremetal workers with small virtual (kcli) ones: move every
# worker whose CPU count differs from the largest one into a dedicated
# MachineConfigPool, where it keeps the plain worker configuration and stays
# out of the way of the profile below.

mapfile -t WORKERS < <(oc get nodes -l "$WORKER_LABEL" \
  -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.capacity.cpu}{"\n"}{end}')
((${#WORKERS[@]})) || { echo "ERROR: no worker nodes found" >&2; exit 1; }

MAX_CPUS=$(printf '%s\n' "${WORKERS[@]}" | awk -F'\t' '{print $2}' | sort -n | tail -1)
VM_WORKERS=$(printf '%s\n' "${WORKERS[@]}" | awk -F'\t' -v max="$MAX_CPUS" '$2 != max {print $1}')
BM_WORKERS=$(printf '%s\n' "${WORKERS[@]}" | awk -F'\t' -v max="$MAX_CPUS" '$2 == max {print $1}')

if [[ -n $VM_WORKERS ]]; then
  # The suite needs two same-sized workers: the SR-IOV peers. Refuse to
  # quarantine when that would leave fewer than two behind.
  if (( $(wc -l <<< "$BM_WORKERS") < 2 )); then
    echo "ERROR: fewer than two workers share the largest CPU count (${MAX_CPUS})." >&2
    printf '%s\n' "${WORKERS[@]}" | awk -F'\t' '{print "  "$1": "$2" CPUs"}' >&2
    exit 1
  fi

  echo "Quarantining virtual workers into the ${VM_LABEL} pool:"
  sed 's/^/  /' <<< "$VM_WORKERS"

  for node in $VM_WORKERS; do
    oc label node "$node" "$WORKER_LABEL-" "$VM_LABEL"=""
  done

  oc apply -f - <<EOF
apiVersion: machineconfiguration.openshift.io/v1
kind: MachineConfigPool
metadata:
  name: worker-vm
spec:
  machineConfigSelector:
    matchExpressions:
    - key: machineconfiguration.openshift.io/role
      operator: In
      values: [worker-vm]
  nodeSelector:
    matchLabels:
      $VM_LABEL: ""
EOF

  # Best-effort hygiene: let the quarantined nodes settle in their new pool
  # (MCO may reboot them) before the profile starts reconfiguring the
  # remaining ones. Correctness does not depend on this: the moment the
  # label changes, the node's MCD stops tracking the default worker pool.
  oc wait machineconfigpool/worker-vm --for=condition=Updated --timeout=30m
fi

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
oc wait node -l "$WORKER_LABEL" --timeout=30m \
  --for=jsonpath='{.status.allocatable.hugepages-1Gi}'="${HUGEPAGES_1G}Gi"
oc wait machineconfigpool/worker --for=condition=Updated --timeout=10m
