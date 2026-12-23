# Bare-metal SR-IOV L2Trunk e2e (VF-to-VF)

An end-to-end test for the [grout L2Trunk
enhancement](../../../enhancements/grout-l2trunk.md) on real SR-IOV
hardware. Two pods on two OpenShift workers, each holding an SR-IOV VF, talk
to each other through an EVPN/VXLAN L2VNI; grout picks up their traffic
through an SR-IOV `L2Trunk` on each node. It covers the two-server bare-metal
fallback cases **BM-F01** (underlay and BGP) and **BM-F02** (cross-node L2)
of the [grout L2Trunk test
plan](https://github.com/openshift-kni/openperouter/pull/735), at standard
MTU only.

```
 node A                                                        node B
 pod-a 10.110.0.10/24                                          pod-b 10.110.0.11/24
   | VF2 to VF4, VLAN 100                                        | VF2 to VF4, VLAN 100
 [ PF embedded switch ]                                        [ PF embedded switch ]
   | VF0 = L2Trunk                                               | VF0 = L2Trunk
 grout: VLAN 100 <-> VNI 10100                                 grout: VLAN 100 <-> VNI 10100
   | VF1 = Underlay 192.0.2.1/24  <== iBGP EVPN + VXLAN ==>      | VF1 = Underlay 192.0.2.2/24
   +------------------ same PF, physical link or switch --------------+
```

There is no containerlab and no leaf: the two routers peer directly with iBGP
(ASN 64514) over VF1. The pod MTU is 1450, so VXLAN fits in a 1500-byte link.

## Layout

The suite follows the structure of `e2etests`, and reuses its packages:

- `suite/`: the Ginkgo entry point: flags, clients and checks on the cluster.
- `tests/`: the specs and their helpers.
- `../pkg/sriov`: access to the SR-IOV operator and to the VFs of the nodes.
- `../pkg/nicdiscovery`: the discovery of the connected NIC pair.

## Requirements

- The **SR-IOV network operator** must already be installed, in
  `openshift-sriov-network-operator`. The suite does not install it, and fails
  in its `BeforeSuite` when the operator is not running.
- Grout needs hugepages on the workers. `sriov_deploy.sh` allocates them.
- The SR-IOV operator may **reboot the workers** during the suite: its `mellanox`
  plugin does so when the number of VFs in the NIC firmware is not the one the
  suite asks for. The suite waits for the nodes to come back, for up to 45
  minutes.
- An OpenShift cluster with **two bare-metal workers** whose cluster network
  does not use the test NICs. Extra small virtual workers are tolerated:
  `sriov_deploy.sh` moves the bare-metal workers to a dedicated `worker-cnf`
  pool (they keep the worker label, so nothing else changes for them) and
  points the PerformanceProfile at it, leaving the default worker pool, where
  the virtual workers live, untouched.
  The cluster must be dedicated to testing: like the other e2e suites, this one
  deletes **all** the openperouter resources (underlays, trunks, VNIs, ...) before
  and after the tests.
- One SR-IOV PF per worker, connected to each other (direct link or a switch),
  allowing at least 5 VFs. A `mlx5_core` pair with the same model on both ends
  is preferred: the suite picks it automatically. Any other NIC also needs the
  IOMMU to be on, because grout drives its trunk VF through `vfio-pci`. The
  suite checks neither the number of VFs nor the IOMMU.
- Tools on the machine running the suite: `oc` (or `kubectl`), Go, and `ginkgo`
  (optional: `sriov_run_tests.sh` falls back to the module's version via `go run`).
  `sriov_deploy.sh` needs `oc` and `jq`.

The suite runs on the two nodes of the `worker-cnf` pool, which `sriov_deploy.sh`
labels with `node-role.kubernetes.io/worker-cnf`. Between them, it discovers the
connected NIC pair by itself, or takes it from
`NIC_PAIR="<node>/<pf>,<node>/<pf>"`. It **fails rather than skips** when it
finds no usable pair: whoever runs it expects the test to run.

## How to run

```bash
export KUBECONFIG=<path>

# Once per cluster, with the operators installed. It reboots the workers.
openshift/e2e/sriov/sriov_deploy.sh

# Twice in a row: the second run proves that the cleanup works.
openshift/e2e/sriov/sriov_run_tests.sh
openshift/e2e/sriov/sriov_run_tests.sh
```

`sriov_deploy.sh` starts the SR-IOV operator with a `SriovOperatorConfig`, allocates
16 hugepages of 1Gi on each bare-metal worker (`worker-cnf` pool) with a
`PerformanceProfile`, and deploys
openperouter with grout on real ports (no test mode, no TAP underlay).

On failure the suite dumps cluster state (openperouter and SR-IOV objects,
grout and FRR output, pod logs, node PCI info) under `REPORT_PATH`
(default `/tmp`).

## What the suite checks

A single scenario, in this order:

1. **Underlay (BM-F01)**: the iBGP EVPN session between the two routers is
   Established, seen from both sides.
2. **L2 connectivity (BM-F02)**: with the trunks, the L2VNIs and the pods in
   place, an HTTP request in both directions between the pods.
3. **Path control**: delete both L2VNIs, wait until the VLAN ports are gone
   from grout, and the HTTP requests must fail. Without this, a switch that
   carries VLAN 100 between the two ports would let the pods talk without grout
   and the test would pass for the wrong reason.

## Known limits

- Standard MTU (1450) only: jumbo frames, L3VNI and gateways (BM-F03) and
  DPDK pods are out of scope.
- E810 (non-mlx5) trunk pairs are untested.
- The `SriovNetworkNodePolicy` uses `deviceType: netdevice`.
