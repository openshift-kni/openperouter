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
   | VF2 or VF3, VLAN 100                                        | VF2 or VF3, VLAN 100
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
- The `mellanox` plugin of the SR-IOV operator must be disabled
  (`disablePlugins: [mellanox]` in the `SriovOperatorConfig`): it rewrites the
  NIC firmware and reboots the node when the number of VFs differs.
- An OpenShift cluster with **two bare-metal workers** whose cluster network
  does not use the test NICs. The cluster must be dedicated to testing: like the
  other e2e suites, this one deletes **all** the openperouter resources
  (underlays, trunks, VNIs, ...) before and after the tests.
- One SR-IOV PF per worker, connected to each other (direct link or a switch),
  allowing at least 4 VFs. A `mlx5_core` pair with the same model on both ends
  is preferred: the suite picks it automatically. Any other NIC also needs the
  IOMMU to be on, because grout drives its trunk VF through `vfio-pci`. The
  suite checks neither the number of VFs nor the IOMMU.
- Tools on the machine running the suite: `oc` (or `kubectl`), Go, and `ginkgo`
  (optional: `run_tests.sh` falls back to the module's version via `go run`).

The suite discovers the connected NIC pair by itself, or takes it from
`NIC_PAIR="<node>/<pf>,<node>/<pf>"`. It **fails rather than skips** when it
finds no usable pair: whoever runs it expects the test to run.

## How to run

```bash
export KUBECONFIG=<path>

# Twice in a row: the second run proves that the cleanup works.
openshift/e2e/sriov/run_tests.sh
openshift/e2e/sriov/run_tests.sh
```

On failure the suite dumps cluster state (openperouter and SR-IOV objects,
grout and FRR output, pod logs, node PCI info) under `REPORT_PATH`
(default `/tmp`).

## What the suite checks

1. **Trunk**: on both nodes the grout trunk port is `up`, its devargs is the
   PCI address of VF0, and the VLAN 100 sub-interface has it as parent.
2. **Underlay (BM-F01)**: the iBGP EVPN session between the two routers is
   Established, seen from both sides.
3. **L2 connectivity (BM-F02)**: ping in both directions, small and full size
   (1422 bytes of payload fill the 1450 pod MTU exactly), and an HTTP request
   between the pods.
4. **EVPN**: each router knows the MAC of the other pod as a `remote` MAC in
   VNI 10100.
5. **Path control**: delete both L2VNIs, wait until the VLAN ports are gone
   from grout, and the ping must fail (100% packet loss). Create them again
   and it must work. Without this, a switch that carries VLAN 100 between the
   two ports would let the pods talk without grout and the test would pass for
   the wrong reason.

## Known limits

- Standard MTU (1450) only: jumbo frames, L3VNI and gateways (BM-F03) and
  DPDK pods are out of scope.
- E810 (non-mlx5) trunk pairs are untested.
- The `SriovNetworkNodePolicy` uses `deviceType: netdevice`.
