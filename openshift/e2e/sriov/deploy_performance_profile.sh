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
#
# Everything the pool needs -- the pool itself, the vfio-pci MachineConfig and
# the PerformanceProfile -- is created BEFORE labeling the nodes: nodes that
# join a pool whose rendered config is not final reboot once per render, and
# the performance operator generates the profile's MachineConfigs
# asynchronously. Waiting for the render (below) keeps the rollout to a single
# reboot per node.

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

# Load vfio_pci on the worker-cnf nodes: the underlay reconcile binds the VFs
# to vfio-pci, but the sriov-network-operator only loads the module for
# deviceType: vfio-pci VfGroups and our policies use netdevice.
oc apply -f - <<EOF
apiVersion: machineconfiguration.openshift.io/v1
kind: MachineConfig
metadata:
  name: 50-worker-cnf-vfio-pci
  labels:
    machineconfiguration.openshift.io/role: worker-cnf
spec:
  config:
    ignition:
      version: 3.2.0
    storage:
      files:
      - path: /etc/modules-load.d/vfio-pci.conf
        mode: 420
        overwrite: true
        contents:
          source: data:,vfio_pci%0A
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

# The render is final once it carries both the vfio-pci dropin and the
# hugepages kernel args. Falls through on timeout: the waits below still
# guarantee the final state, at the cost of an extra reboot cycle.
rendered_config=""
rendered_yaml=""
for _ in $(seq 1 60); do
  rendered_config=$(oc get machineconfigpool/worker-cnf -o jsonpath='{.status.configuration.name}')
  if [[ -n "$rendered_config" ]] \
     && rendered_yaml=$(oc get "machineconfig/$rendered_config" -o yaml) \
     && grep -q vfio-pci.conf <<< "$rendered_yaml" \
     && grep -q hugepagesz <<< "$rendered_yaml"; then
    break
  fi
  sleep 5
done

if ! grep -q vfio-pci.conf <<< "$rendered_yaml"; then
  echo "WARNING: ${rendered_config:-no rendered config} lacks the vfio-pci dropin; nodes may reboot twice" >&2
fi

echo "Moving the baremetal workers to the worker-cnf pool:"
sed 's/^/  /' <<< "$BM_WORKERS"

for node in $BM_WORKERS; do
  oc label node "$node" node-role.kubernetes.io/worker-cnf=""
done

# The reboots are the slow part: the pool only reports Updated once every node
# rebooted onto the final rendered config, so wait for the hugepages first,
# with the longer timeout.
oc wait node -l node-role.kubernetes.io/worker-cnf --timeout=45m \
  --for=jsonpath='{.status.allocatable.hugepages-1Gi}'="${HUGEPAGES_1G}Gi"
oc wait machineconfigpool/worker-cnf --for=condition=Updated --timeout=10m
