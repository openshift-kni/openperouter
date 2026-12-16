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

## Requirements

- Both operators must already be installed, by whatever actor owns the
  cluster setup: the suite assumes openperouter is running and fails right
  away, with an explicit error, if the SR-IOV operator's API does not answer
  (it lists an `SriovNetworkNodePolicy`). `deploy.sh` is one way to get
  there; it is not run by the suite.
- An OpenShift cluster with **two bare-metal workers** whose cluster network
  does not use the test NICs.
- One SR-IOV PF per worker, connected to each other (direct link or a switch),
  allowing at least 4 VFs. A `mlx5_core` pair with the same model on both ends
  is preferred: the suite picks it automatically. NICs bound to `vfio-pci`
  (anything that is not `mlx5_core`) also need the IOMMU to be on.
- Tools on the machine running the scripts: `oc`, `jq`, `skopeo`,
  `operator-sdk`, `tar`, `shellcheck` (for development), and `ginkgo`
  (optional: `run_tests.sh` falls back to the module's version via `go run`).
- An openperouter **bundle that matches the OCP version**. On OCP 5.1
  (RHCOS 10) the grout of the 5-0 bundle crashes: its router mounts the host
  `nsenter`, which needs a newer glibc than the RHEL 9 image has. The 5-1
  bundle works, e.g.
  `quay.io/redhat-user-workloads/telco-5g-tenant/openperouter-operator-bundle-5-1:test-latest`.

The suite discovers the connected NIC pair by itself, or takes it from
`NIC_PAIR="<node>/<pf>,<node>/<pf>"`. It **fails rather than skips** when it
finds no usable pair: whoever runs it expects the test to run.

## How to run

```bash
export KUBECONFIG=<path>

# 1. Install openperouter and the SR-IOV operator (idempotent):
OPENPEROUTER_BUNDLE_IMAGE=<bundle> openshift/e2e/sriov/deploy.sh

# 2. Run the suite, twice in a row: the second run proves the cleanup works:
openshift/e2e/baremetal/run_tests.sh
openshift/e2e/baremetal/run_tests.sh

# 3. Remove both operators:
openshift/e2e/sriov/undeploy.sh
```

`deploy.sh` allocates 4096 x 2MiB hugepages on the workers and restarts the
kubelet (no reboot) because grout needs them and no operator sets them up.
It also patches the webhook of bundles that start it without
`--datapath=grout` (it would reject every `L2Trunk`), printing a warning:
that is a bundle bug worth its own fix, admission only.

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
- The hugepages, the PF-side VF settings and the underlay address of VF1 are
  lost when a worker reboots: re-run `deploy.sh` (the suite recreates its own
  objects on every run).
- The `SriovNetworkNodePolicy` uses `deviceType: netdevice`; the mellanox
  firmware plugin of the SR-IOV operator is disabled because it rewrites the
  NIC firmware and reboots the node when the number of VFs differs.
