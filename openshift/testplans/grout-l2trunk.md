# Grout L2Trunk SR-IOV test plan

[Epic CNF-28823](https://redhat.atlassian.net/browse/CNF-28823)

## Test environments

| Environment | Test platform | Coverage |
| --- | --- | --- |
| Upstream CI | QEMU VMs in containerlab | Run the emulated connectivity matrix as topology support becomes available. |
| Downstream PR gating | OpenShift on a virtualized cluster with access to the hypervisor | Gate PRs with the lower-cost VM suite. Use hypervisor access to configure the emulated NIC topology and capture traffic on virtual links. |
| Bare-metal validation | Physical OpenShift workers with real SR-IOV NICs connected to the containerlab fabric | Verify SR-IOV Network Operator integration, NIC embedded switching, and jumbo frames on the physical path. |

## Feature context

Verify SR-IOV workload connectivity for the [Grout L2Trunk enhancement](../../enhancements/grout-l2trunk.md).

On the grout data path, an `L2Trunk` with `spec.type: SRIOV` uses the VF
selected by `spec.sriov.pfName` and `spec.sriov.vfIndex` as a shared VLAN
trunk. Each `L2VNI` maps a VLAN to its VXLAN VNI through `spec.trunk.name`
and `spec.trunk.vlan.tag`. Pods attach through SR-IOV
`NetworkAttachmentDefinition` resources using VLAN-configured workload
VFs on the same PF as their local trunk VF. The NIC switches local
same-VLAN traffic between workload VFs, and grout handles traffic to remote
endpoints and the L2 gateway.

## Containerlab topology

Use the containerlab topology for both test environments. Keep the leaf
and routed external HTTP endpoint roles the same. In the QEMU lane,
connect the VMs' virtual NICs to the containerlab fabric. Containerlab
emulates the external network, including the leaf switches and the
routed path to the external HTTP endpoint.
For bare metal, connect the physical OpenShift worker uplinks to the
containerlab test fabric and run the workloads on real SR-IOV NICs.
Connect the external HTTP server on a routed subnet behind the fabric.

Each test ID below represents two runs, one at MTU 1500 and one at MTU
9000. Record the MTU, curl result, and forwarding evidence for each run.

## Common HTTP and MTU checks

Run each supported topology at both MTUs below.

| MTU profile | Endpoint IP MTU | Pass criteria |
| --- | --- | --- |
| Standard | 1500 bytes | Complete the HTTP transfer and verify the expected forwarding path. |
| Jumbo | 9000 bytes | Complete the same transfer and observe HTTP data in IP packets larger than 1500 bytes in both directions on the expected path. |

On bare metal, set the workload VF MTU through the SR-IOV Network
Operator's `SriovNetworkNodePolicy`. In the virtio fixture, configure
the corresponding guest interfaces, TAPs, and bridge for each profile. Verify the effective MTU on the pod VFs and the
external server interface. Provision every link on the path for the chosen
endpoint MTU plus its applicable encapsulation overhead. Account for
802.1Q tags on the trunk and outer Ethernet, IP, UDP, and VXLAN headers
on the cross-node path when checking link frame-size limits. Check the
grout ports and the physical or emulated switches as well.

Bind each HTTP server to its test IP and give it a unique response body.
Run curl inside the client pod, binding to its workload VF IP and using
the destination test IP directly. Bracket IPv6 destination addresses.

```sh
curl --noproxy '*' --interface "$SOURCE_VF_IP" --connect-timeout 5 \
  --max-time 10 --fail --silent --show-error \
  --write-out '\n%{http_code}\n' "http://${DESTINATION_HOST}:8080/"
```

Require curl exit status zero, HTTP 200, and the expected response body.
Check the source IP in the server log. Use captures or port counters to
verify the path, including the expected VNI for cross-node traffic and
routed HTTP on the underlay for external-host traffic.

In both MTU profiles, add a curl POST with a 1 MiB body to an HTTP
endpoint that echoes it back. Verify HTTP 200 and compare the returned
body byte for byte with the upload. In the jumbo run, verify large
packets carrying TCP data from both the upload and response. For VXLAN,
inspect the inner IP packet length. Use a wire capture or hardware frame
size counters on the relevant path so TCP segmentation and receive
offloads cannot make standard frames appear jumbo in a host capture.

## VM testing

VMs are cheaper to provision and run. The VM suite can run in upstream CI
and gate downstream PRs once the emulated topology is available. Captures
and counters observe virtual links and switching. They can verify grout
configuration, VLAN-to-VNI forwarding, and jumbo traffic across the
virtual path. Real NIC embedded switching, driver and firmware behavior,
hardware offloads, and physical frame limits require the
[bare-metal testing](#bare-metal-testing).

Use two Kubernetes nodes with two emulated PFs per node. The current
QEMU virtio setup models workload and trunk ports with a VLAN-filtering
Linux bridge on the hypervisor. It lacks the PF-to-VF sysfs links that
`L2Trunk.spec.sriov` needs. Evaluate an SR-IOV-capable QEMU device such
as `igb` to expose those links before enabling the SR-IOV matrix in CI.

Reserve one trunk VF per workload PF. Use tagged VLAN membership on
the trunk and access VLAN membership on workload ports. Use the
OpenShift SR-IOV Network Operator [bare-metal setup](#sr-iov-network-operator-setup) if the
emulated device supports VF discovery and attachment. If the VM fixture
uses macvlan attachments, record that it exercises virtual forwarding
and leaves the operator, device plugin, and SR-IOV CNI integration to
bare metal.

### Emulated topology matrix

The current virtio fixture has one Kubernetes VM and one emulated PF.
Use its VLAN-filtering bridge to test the modeled forwarding paths.
The direct pod-to-pod case can run on this fixture today. The routed
case requires a working grout trunk and can serve as a forwarding
smoke test if the fixture provisions that port directly. Count a case
as SR-IOV API coverage only when grout selects the VF through
`L2Trunk.spec.sriov`.

| Test | Traffic | Emulated placement | Coverage |
| --- | --- | --- | --- |
| VM-01 | Pod to pod | Same VM, separate workload ports on PF A | Run on the current fixture. Verify same-VLAN switching in the hypervisor bridge and confirm HTTP bypasses grout. |
| VM-02 | Pod to external host | Workload port and underlay on PF A | Run once the trunk is wired into grout. Verify HTTP crosses the virtual trunk, grout gateway, and underlay. |
| VM-03 | Pod to pod | Different VMs, PF A on both | Add a second VM. Verify HTTP over VXLAN through both trunk ports once the fixture supports them. |
| VM-04 | Pod to pod | Different VMs, PF A and PF B | Add a second VM and PF B. Verify the local trunk selection on each VM and HTTP over VXLAN. |
| VM-05 | Pod to external host | Workload port on PF B, underlay on PF A | Add PF B with its own trunk. Verify HTTP enters grout on PF B and leaves through PF A. |
| VM-06 | Pod to pod | Same VM, PF A and PF B | Pending support for two local trunks on one VNI bridge. |
| VM-07 | Pod to pod, L2 → L3 → L2 | Different VMs, distinct L2VNIs sharing one L3VNI | Add a second VM and working trunk attachments. Verify HTTP through the local gateways and capture the shared L3 VNI on the virtual underlay. |

Use the [common HTTP and MTU checks](#common-http-and-mtu-checks) for
each runnable row. Enable SR-IOV API cases for PR gating as their emulated
PF-to-VF topology becomes available.

Use a routed HTTP endpoint outside the pod VLAN and verify the same
HTTP status and payload as on bare metal. Capture at the hypervisor
TAPs or virtual switch ports to verify local switching, the expected
VXLAN VNI, and the routed underlay path. For jumbo runs, verify packets
larger than 1500 bytes in both directions, inspecting the inner IP
packet on VXLAN paths. Use capture points that show actual transmitted
frame sizes after segmentation and before receive coalescing.

## Bare-metal testing

Run on two bare-metal OpenShift nodes with the grout data path enabled.
Use physical SR-IOV NICs and the operator-managed workload VFs described
below. Capture traffic on the physical fabric and use NIC or switch
counters for local VF-to-VF forwarding, which can stay inside the NIC.
These runs exercise real PF/VF drivers, NIC VLAN handling and embedded
switching, and jumbo frames across the physical path.

### SR-IOV Network Operator setup

Use the OpenShift SR-IOV Network Operator to provision and attach the
workload VFs. Create a `SriovNetworkNodePolicy` per workload PF pool,
selecting the test nodes and the PF's workload VF index range. Set
`numVfs` to include the reserved trunk VF index and exclude that index
from every workload pool. Use `netdevice` for the workload VFs so curl
can use their kernel interfaces. Verify that each reserved trunk VF
exists and has no VLAN configured before applying its `L2Trunk`.

Create a `SriovNetwork` for each workload pool and VLAN combination
used in the matrix. Reference the policy's `resourceName` and set
`vlan` to the tag configured on the corresponding `L2VNI`. Attach each
pod to the operator-generated `NetworkAttachmentDefinition` through
Multus and assign its test IP through the network's IPAM configuration.
OpenPERouter selects the reserved VF through `L2Trunk` and binds it to
grout. Before running curl, verify that the intended workload resource
is allocatable and the pod received a VF from that pool.

### Bare-metal topology matrix

Use two Kubernetes nodes with two SR-IOV PFs each, labeled A and B.
Across nodes, matching labels identify corresponding node-local ports.
Use node affinity and the operator-generated network for the intended
PF, then verify each pod's node, PF, VF index, and VLAN before testing.

For pod-to-pod traffic, use the same tenant subnet and VNI at both
endpoints. Map each workload VLAN to that VNI through its local trunk.
Keep the workload VLAN off the underlay fabric so cross-node traffic
must use VXLAN.

| Test | Client VF | Server VF | Expected forwarding |
| --- | --- | --- | --- |
| BM-01 | Node 1, PF A | Node 1, PF A, separate VF | HTTP succeeds through the NIC's embedded switch. Verify the HTTP flow bypasses grout. |
| BM-02 | Node 1, PF A | Node 1, PF B | Pending a design for attaching two local trunks to the same VNI bridge. The proposed L2VNI API references one trunk. Once supported, verify HTTP through both trunks and the local grout bridge. |
| BM-03 | Node 1, PF A | Node 2, PF A | HTTP succeeds through both local trunks and VXLAN. |
| BM-04 | Node 1, PF A | Node 2, PF B | HTTP succeeds through both local trunks and VXLAN. Configure the shared VNI with the appropriate local trunk on each node. |
| BM-07 | Node 1, PF A, source L2VNI | Node 2, PF A, destination L2VNI | HTTP succeeds across distinct subnets through the shared L3VNI. Verify the shared L3 VNI on the physical underlay. |

For VM-07 and BM-07, use the routed setup in
[BM-F03](#two-server-bare-metal-fallback). Use distinct VLANs and subnets,
configure a gateway on each L2VNI, and reference the same L3VNI from both
L2VNIs. Run at MTU 1500 and 9000.

For pod-to-external-host traffic, use an HTTP server on a routed subnet
outside the pod VLAN. Route traffic through the L2VNI gateway and configure
a return route to the pod subnet. Keep the external server, routing, and
underlay on PF A fixed across both cases.

| Test | Client VF | Expected forwarding |
| --- | --- | --- |
| BM-05 | Node 1, PF A | HTTP succeeds through the PF A trunk, grout gateway, and underlay on PF A. |
| BM-06 | Node 1, PF B | HTTP succeeds through the PF B trunk, grout gateway, and underlay on PF A. |

Run each supported row at both MTUs using the
[common HTTP and MTU checks](#common-http-and-mtu-checks).

### Two-server bare-metal fallback

Use two OpenShift servers with one SR-IOV PF per server and a direct link
between the PFs. Reserve a trunk VF on each PF and use the operator-managed
workload VF pools. Carry the underlay over the direct link and keep the
tenant VLANs off that link so tenant traffic crosses the overlay. Configure
underlay reachability between the VTEPs and EVPN peering between the nodes.
Run at MTU 1500 and 9000, including the encapsulation overhead on the link.

| Test | Setup and pass criteria |
| --- | --- |
| BM-F01 | Underlay connectivity. Probe the peer VTEP from each node's underlay context. Verify bidirectional reachability, the configured underlay MTU, and established BGP/EVPN peering before running the pod tests. |
| BM-F02 | Cross-node Layer 2. Place one pod per server on the same L2VNI and subnet. Run the common curl checks and capture VXLAN carrying the L2 VNI on the direct link. |
| BM-F03 | Cross-node Layer 3. Place one pod per server on different L2VNIs with distinct VLANs and non-overlapping subnets. Give each L2VNI a gateway and set both resources' `spec.routingDomain.type` to `L3VNI` and `spec.routingDomain.l3vni.name` to the same L3VNI. Route each pod through its local gateway. Run the common curl checks and verify remote reachability in the shared VRF and VXLAN traffic using the L3 VNI on the direct link. |

The shared L3VNI lets grout route between the two tenant subnets with
the two servers alone. The pod-to-external-host cases still need a
separate routed endpoint.

See the [two L2VNIs with one L3VNI example](../../website/content/docs/examples/evpnexamples/l2vnis-with-same-l3vni.md).
