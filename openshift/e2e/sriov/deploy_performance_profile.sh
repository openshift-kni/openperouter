#!/bin/bash
#
# Allocate 8Gi of 1Gi hugepages on each baremetal worker.
# The PerformanceProfile REBOOTS the workers, one at a time.

set -euo pipefail

WORKER_LABEL=node-role.kubernetes.io/worker
RESERVED_CPUS=16
HUGEPAGES_1G=16

# --- Move the baremetal workers to a dedicated pool -------------------------
#
# A PerformanceProfile configures a single MachineConfigPool, so every node in
# it must have the same number of CPUs. The CI baremetal labs mix large
# baremetal workers with small virtual (kcli) ones: label the largest workers
# with the worker-cnf role and point the profile at its pool. The virtual
# workers stay in the default worker pool, untouched: nothing but the
# worker-cnf pool picks up the MachineConfigs that the profile generates.

mapfile -t WORKERS < <(oc get nodes -l "$WORKER_LABEL" \
  -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.status.capacity.cpu}{"\n"}{end}')
((${#WORKERS[@]})) || { echo "ERROR: no worker nodes found" >&2; exit 1; }

MAX_CPUS=$(printf '%s\n' "${WORKERS[@]}" | awk -F'\t' '{print $2}' | sort -n | tail -1)
BM_WORKERS=$(printf '%s\n' "${WORKERS[@]}" | awk -F'\t' -v max="$MAX_CPUS" '$2 == max {print $1}')

# The suite needs two same-sized workers: the SR-IOV peers.
if (( $(wc -l <<< "$BM_WORKERS") < 2 )); then
  echo "ERROR: fewer than two workers share the largest CPU count (${MAX_CPUS})." >&2
  printf '%s\n' "${WORKERS[@]}" | awk -F'\t' '{print "  "$1": "$2" CPUs"}' >&2
  exit 1
fi

echo "Moving the baremetal workers to the worker-cnf pool:"
sed 's/^/  /' <<< "$BM_WORKERS"

for node in $BM_WORKERS; do
  oc label node "$node" node-role.kubernetes.io/worker-cnf=""
done


oc apply -f - <<EOF
apiVersion: machineconfiguration.openshift.io/v1
kind: MachineConfigPool
metadata:
  name: worker-cnf
  labels:
    machineconfiguration.openshift.io/role: worker-cnf
spec:
  maxUnavailable: "100%"
  machineConfigSelector:
    matchExpressions:
    - key: machineconfiguration.openshift.io/role
      operator: In
      values: [worker, worker-cnf]
  nodeSelector:
    matchLabels:
      node-role.kubernetes.io/worker-cnf: ""
EOF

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
    isolated: "$RESERVED_CPUS-$((MAX_CPUS - 1))"
  hugepages:
    defaultHugepagesSize: 1G
    pages:
    - size: 1G
      count: $HUGEPAGES_1G
  nodeSelector:
    node-role.kubernetes.io/worker-cnf: ""
EOF

# The pool still reports Updated until the operator renders the profile, so wait
# for the hugepages first.
oc wait node -l node-role.kubernetes.io/worker-cnf --timeout=45m \
  --for=jsonpath='{.status.allocatable.hugepages-1Gi}'="${HUGEPAGES_1G}Gi"
oc wait machineconfigpool/worker-cnf --for=condition=Updated --timeout=10m
