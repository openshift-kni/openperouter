// SPDX-License-Identifier:Apache-2.0

package tests

import (
	"context"
	"fmt"
	"time"

	nadv1 "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	sriovv1 "github.com/k8snetworkplumbingwg/sriov-network-operator/api/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/api/v1alpha1"
	"github.com/openperouter/openperouter/e2etests/pkg/config"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/grout"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	"github.com/openperouter/openperouter/e2etests/pkg/k8sclient"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	"github.com/openperouter/openperouter/e2etests/pkg/validate"
	"github.com/openperouter/openperouter/e2etests/pkg/workloads"
	"github.com/openshift-kni/openperouter/openshift/e2e/pkg/sriov"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientset "k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The VFs of each PF: one for the trunk, one for the underlay, the others for
// the pods.
const (
	trunkVFIndex    = int32(0)
	underlayVFIndex = int32(1)
	firstPodVFIndex = 2
	numVFs          = 4
)

// The two workers peer directly over their underlay VFs, with no leaf between
// them. Their pods sit on VLAN 100 of the same PFs, which the trunk VFs bridge
// into VNI 10100: two L2VNIs with the same VNI form one L2 network.
var _ = Describe("SR-IOV VF-to-VF over grout", Ordered, func() {
	const (
		testNamespace = "vf2vf-test"
		// first and second name the resources of each node.
		first            = "vf2vf-first"
		second           = "vf2vf-second"
		firstUnderlayIP  = "192.0.2.1"
		secondUnderlayIP = "192.0.2.2"
		firstPodIP       = "10.110.0.10"
		secondPodIP      = "10.110.0.11"
		// podMTU lets the VXLAN packets fit in the 1500 MTU of the link.
		podMTU = 1450
	)

	var (
		cs      clientset.Interface
		routers openperouter.Routers
		nodes   []connectedNode
		l2VNIs  []v1alpha1.L2VNI
		// trunkVFPCIAddress maps each node to the PCI address of its trunk VF.
		trunkVFPCIAddress = map[string]string{}
		firstPod          *corev1.Pod
		secondPod         *corev1.Pod
	)

	underlay := v1alpha1.Underlay{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: openperouter.Namespace,
		},
		Spec: v1alpha1.UnderlaySpec{
			ASN: 64514,
			TunnelEndpoint: &v1alpha1.TunnelEndpointConfig{
				CIDRs: []string{"100.65.0.0/24"},
			},
		},
	}

	trunk := v1alpha1.L2Trunk{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: openperouter.Namespace,
		},
		Spec: v1alpha1.L2TrunkSpec{
			Type: v1alpha1.L2TrunkTypeSRIOV,
			SRIOV: &v1alpha1.SRIOVTrunkConfig{
				VFIndex: new(trunkVFIndex),
			},
		},
	}

	l2vni := v1alpha1.L2VNI{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: openperouter.Namespace,
		},
		Spec: v1alpha1.L2VNISpec{
			VNI: 10100,
			Trunk: &v1alpha1.L2TrunkReference{
				VLAN: v1alpha1.VLANConfig{Tag: 100},
			},
		},
	}

	// Only the pod VFs are pooled: when a netdevice policy covers a VF that grout
	// bound, the SR-IOV daemon takes the VF back.
	nodePolicy := sriovv1.SriovNetworkNodePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: sriov.Namespace,
		},
		Spec: sriovv1.SriovNetworkNodePolicySpec{
			ResourceName: "vf2vf",
			NumVfs:       numVFs,
			DeviceType:   "netdevice",
		},
	}

	network := sriovv1.SriovNetwork{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "vf2vf",
			Namespace: sriov.Namespace,
		},
		Spec: sriovv1.SriovNetworkSpec{
			NetworkNamespace:  testNamespace,
			ResourceName:      nodePolicy.Spec.ResourceName,
			Vlan:              int(l2vni.Spec.Trunk.VLAN.Tag),
			Capabilities:      `{"ips": true}`,
			IPAM:              `{"type": "static"}`,
			MetaPluginsConfig: fmt.Sprintf(`{"type": "tuning", "mtu": %d}`, podMTU),
		},
	}

	BeforeAll(func() {
		Expect(CleanAll()).To(Succeed())
		cs = k8sclient.New()
		Expect(k8s.CreateNamespace(cs, testNamespace)).Error().To(Succeed())

		By("Finding the connected NIC pair")
		nodes = connectedNodes(cs)

		By("Creating the VFs")
		firstPolicy := nodePolicyForNode(nodePolicy, first, nodes[0])
		secondPolicy := nodePolicyForNode(nodePolicy, second, nodes[1])
		DeferCleanup(func() {
			removeVFs(nodes, firstPolicy, secondPolicy)
		})
		createVFs(nodes[0], firstPolicy)
		createVFs(nodes[1], secondPolicy)

		By("Preparing the trunk and underlay VFs")
		// Creating the trunk and the underlay moves the VFs out of the host, so
		// their addresses and names are read before.
		for _, node := range nodes {
			pciAddr, err := sriov.VFPCIAddress(executor.ForNode(node.Name), node.PF, trunkVFIndex)
			Expect(err).To(Succeed(), "node %s", node.Name)
			trunkVFPCIAddress[node.Name] = pciAddr
			Expect(sriov.SetVF(executor.ForNode(node.Name), node.PF, trunkVFIndex,
				"vlan", "0", "spoofchk", "off", "trust", "on")).To(Succeed(), "node %s", node.Name)
		}
		firstUnderlayNetdev := prepareUnderlayVF(nodes[0], firstUnderlayIP)
		secondUnderlayNetdev := prepareUnderlayVF(nodes[1], secondUnderlayIP)

		By("Making sure the routers see the VFs")
		routers = ensureRoutersSeeVFs(cs)
		routers.Dump(GinkgoWriter)

		By("Creating the underlays, trunks and L2VNIs")
		l2VNIs = []v1alpha1.L2VNI{
			l2VNIForNode(l2vni, first, nodes[0]),
			l2VNIForNode(l2vni, second, nodes[1]),
		}
		Expect(Updater.Update(config.Resources{
			Underlays: []v1alpha1.Underlay{
				underlayForNode(underlay, first, nodes[0], firstUnderlayNetdev, secondUnderlayIP),
				underlayForNode(underlay, second, nodes[1], secondUnderlayNetdev, firstUnderlayIP),
			},
			L2Trunks: []v1alpha1.L2Trunk{
				trunkForNode(trunk, first, nodes[0]),
				trunkForNode(trunk, second, nodes[1]),
			},
			L2VNIs: l2VNIs,
		})).To(Succeed())
		openperouter.AssertNodesStatusReady(Updater.Client())

		By("Creating one pod per node")
		DeferCleanup(func() {
			Expect(deleteIfExists(&network)).To(Succeed())
		})
		createNetwork(network)

		var err error
		firstPod, err = k8s.CreateAgnhostPod(cs, "pod1", testNamespace,
			k8s.WithNad(network.Name, testNamespace, []string{firstPodIP + "/24"}),
			k8s.WithCapabilities("NET_RAW"),
			sriov.WithVF(network.Spec.ResourceName),
			scheduledOn(nodes[0]))
		Expect(err).To(Succeed())
		secondPod, err = k8s.CreateAgnhostPod(cs, "pod2", testNamespace,
			k8s.WithNad(network.Name, testNamespace, []string{secondPodIP + "/24"}),
			k8s.WithCapabilities("NET_RAW"),
			sriov.WithVF(network.Spec.ResourceName),
			scheduledOn(nodes[1]))
		Expect(err).To(Succeed())
	})

	AfterAll(func() {
		Expect(k8s.DeleteNamespace(cs, testNamespace)).To(Succeed())
		Expect(CleanAll()).To(Succeed())
		Eventually(func() error {
			routers, err := openperouter.Get(cs, false)
			if err != nil {
				return err
			}
			return openperouter.AreReady(routers)
		}, 2*time.Minute, time.Second).Should(Succeed())
	})

	AfterEach(func() {
		dumpIfFails(cs, testNamespace)
	})

	It("should carry the trunk VF in grout", func() {
		for _, node := range nodes {
			router, err := routers.ExecutorForNode(node.Name)
			Expect(err).To(Succeed())
			Eventually(func(g Gomega) {
				g.Expect(grout.InterfaceForName(g, router, grout.TrunkPortName(node.PF, trunkVFIndex))).To(And(
					HaveField("Type", "port"),
					HaveField("Devargs", trunkVFPCIAddress[node.Name]),
					HaveField("Flags", ContainElement("up")),
				))
				expectTrunkVLAN(g, router, node.PF, l2vni.Spec.Trunk.VLAN.Tag)
			}, 2*time.Minute, time.Second).Should(Succeed(), "router %s", router.Name())
		}
		openperouter.AssertNodesStatusReady(Updater.Client())
	})

	// BM-F01
	It("should establish the underlay BGP session", func() {
		validateUnderlaySession(routers, nodes[0], nodes[1], secondUnderlayIP)
		validateUnderlaySession(routers, nodes[1], nodes[0], firstUnderlayIP)
	})

	// BM-F02
	It("should connect the two pods over the L2VNI", func() {
		firstPodExecutor := executor.ForPod(firstPod.Namespace, firstPod.Name, "agnhost")
		secondPodExecutor := executor.ForPod(secondPod.Namespace, secondPod.Name, "agnhost")

		By("checking bidirectional L2 reachability")
		workloads.CanPingFromPod(firstPodExecutor, secondPodIP)
		workloads.CanPingFromPod(secondPodExecutor, firstPodIP)

		By("checking that packets of the maximum size go through")
		pingWithMaximumMTU(firstPodExecutor, secondPodIP, podMTU)
		pingWithMaximumMTU(secondPodExecutor, firstPodIP, podMTU)

		By("checking HTTP between the pods")
		checkPodIsReachable(firstPodExecutor, firstPodIP, secondPodIP)
		checkPodIsReachable(secondPodExecutor, secondPodIP, firstPodIP)

		openperouter.AssertNodesStatusReady(Updater.Client())
	})

	It("should learn the remote pod MAC via EVPN", func() {
		firstRouter, err := routers.ExecutorForNode(nodes[0].Name)
		Expect(err).To(Succeed())
		secondRouter, err := routers.ExecutorForNode(nodes[1].Name)
		Expect(err).To(Succeed())

		checkPodMACIsRemote(firstRouter, l2vni.Spec.VNI, secondPod)
		checkPodMACIsRemote(secondRouter, l2vni.Spec.VNI, firstPod)
	})

	// A switch that carries the VLAN between the two PFs would let the pods talk
	// without grout, and every other check would still pass. Removing the L2VNIs
	// must break the connectivity.
	It("should isolate the pods when the L2VNIs are removed", func() {
		firstPodExecutor := executor.ForPod(firstPod.Namespace, firstPod.Name, "agnhost")
		secondPodExecutor := executor.ForPod(secondPod.Namespace, secondPod.Name, "agnhost")
		vlan := l2vni.Spec.Trunk.VLAN.Tag

		By("deleting the L2VNIs")
		Expect(Updater.Client().DeleteAllOf(context.Background(), &v1alpha1.L2VNI{},
			client.InNamespace(openperouter.Namespace))).To(Succeed())
		for _, node := range nodes {
			router, err := routers.ExecutorForNode(node.Name)
			Expect(err).To(Succeed())
			vlanName := grout.TrunkVLANName(node.PF, trunkVFIndex, vlan)
			Eventually(func(g Gomega) {
				g.Expect(grout.Interfaces(g, router)).NotTo(ContainElement(HaveField("Name", vlanName)))
			}, 2*time.Minute, time.Second).Should(Succeed(), "router %s", router.Name())
		}

		By("checking the pods cannot reach each other")
		cannotPingFromPod(firstPodExecutor, secondPodIP)
		cannotPingFromPod(secondPodExecutor, firstPodIP)

		By("recreating the L2VNIs")
		Expect(Updater.Update(config.Resources{L2VNIs: l2VNIs})).To(Succeed())
		for _, node := range nodes {
			router, err := routers.ExecutorForNode(node.Name)
			Expect(err).To(Succeed())
			Eventually(func(g Gomega) {
				expectTrunkVLAN(g, router, node.PF, vlan)
			}, 2*time.Minute, time.Second).Should(Succeed(), "router %s", router.Name())
		}
		openperouter.AssertNodesStatusReady(Updater.Client())

		By("checking the pods reach each other again")
		workloads.CanPingFromPod(firstPodExecutor, secondPodIP)
		workloads.CanPingFromPod(secondPodExecutor, firstPodIP)
	})
})

// createVFs creates the VFs on the PF of the node and waits for them.
func createVFs(node connectedNode, policy sriovv1.SriovNetworkNodePolicy) {
	GinkgoHelper()
	// The API rejects the policies until the operator webhook runs and the NICs
	// are discovered, so the creation is retried.
	Eventually(func() error {
		return createIfMissing(&policy)
	}, 10*time.Minute, 5*time.Second).Should(Succeed(), "node %s", node.Name)

	// The sync status is already Succeeded before any policy exists, so it means
	// nothing until the VFs are there.
	Eventually(func(g Gomega) {
		var state sriovv1.SriovNetworkNodeState
		key := client.ObjectKey{Namespace: sriov.Namespace, Name: node.Name}
		g.Expect(SriovClient.Get(context.Background(), key, &state)).To(Succeed())
		g.Expect(state.Status.Interfaces).To(ContainElement(And(
			HaveField("Name", node.PF),
			HaveField("NumVfs", numVFs),
		)))
		g.Expect(state.Status.SyncStatus).To(Equal("Succeeded"), state.Status.LastSyncError)
	}, 15*time.Minute, 5*time.Second).Should(Succeed(), "node %s", node.Name)
}

// removeVFs deletes the node policies, and with them the VFs, once grout gave
// its VFs back to the host.
func removeVFs(nodes []connectedNode, policies ...sriovv1.SriovNetworkNodePolicy) {
	GinkgoHelper()
	By("Waiting for grout to release its VFs")
	for _, node := range nodes {
		for _, vfIndex := range []int32{trunkVFIndex, underlayVFIndex} {
			Eventually(sriov.VFReleased).WithArguments(executor.ForNode(node.Name), node.PF, vfIndex).
				WithTimeout(3*time.Minute).WithPolling(5*time.Second).
				Should(BeTrue(), "node %s, VF%d", node.Name, vfIndex)
		}
	}

	By("Removing the VFs")
	for _, policy := range policies {
		Expect(deleteIfExists(&policy)).To(Succeed())
	}
	for _, node := range nodes {
		Eventually(sriov.VFCount).WithArguments(executor.ForNode(node.Name), node.PF).
			WithTimeout(10*time.Minute).WithPolling(10*time.Second).Should(BeZero(), "node %s", node.Name)
	}
}

// createNetwork creates the network and waits until pods can attach to it: the
// operator turns it into a NetworkAttachmentDefinition of the same name.
func createNetwork(network sriovv1.SriovNetwork) {
	GinkgoHelper()
	Expect(createIfMissing(&network)).To(Succeed())
	Eventually(func() error {
		key := client.ObjectKey{Namespace: network.Spec.NetworkNamespace, Name: network.Name}
		return SriovClient.Get(context.Background(), key, &nadv1.NetworkAttachmentDefinition{})
	}, 2*time.Minute, time.Second).Should(Succeed())
}

// createIfMissing tolerates the objects that an interrupted run left behind.
func createIfMissing(obj client.Object) error {
	return client.IgnoreAlreadyExists(SriovClient.Create(context.Background(), obj))
}

func deleteIfExists(obj client.Object) error {
	return client.IgnoreNotFound(SriovClient.Delete(context.Background(), obj))
}

// prepareUnderlayVF assigns the address to the underlay VF, which no operator
// does, and returns the name of its netdev.
func prepareUnderlayVF(node connectedNode, ip string) string {
	GinkgoHelper()
	nodeExec := executor.ForNode(node.Name)
	Expect(sriov.SetVF(nodeExec, node.PF, underlayVFIndex, "vlan", "0")).To(Succeed(), "node %s", node.Name)
	netdev, err := sriov.VFNetdev(nodeExec, node.PF, underlayVFIndex)
	Expect(err).To(Succeed(), "node %s", node.Name)

	// NetworkManager would fight over the device the router is about to own.
	if out, err := nodeExec.Exec("nmcli", "device", "set", netdev, "managed", "no"); err != nil {
		GinkgoWriter.Printf("NetworkManager could not release %s on %s: %v: %s\n", netdev, node.Name, err, out)
	}
	Expect(nodeExec.Exec("ip", "addr", "replace", ip+"/24", "dev", netdev)).Error().To(Succeed(), "node %s", node.Name)
	Expect(nodeExec.Exec("ip", "link", "set", netdev, "up")).Error().To(Succeed(), "node %s", node.Name)
	return netdev
}

func nodePolicyForNode(policy sriovv1.SriovNetworkNodePolicy, name string,
	node connectedNode) sriovv1.SriovNetworkNodePolicy {
	configured := policy.DeepCopy()
	configured.Name = name
	configured.Spec.NodeSelector = nodeSelectorFor(node).MatchLabels
	configured.Spec.NicSelector.PfNames = []string{
		fmt.Sprintf("%s#%d-%d", node.PF, firstPodVFIndex, numVFs-1),
	}
	return *configured
}

func underlayForNode(underlay v1alpha1.Underlay, name string, node connectedNode,
	netdev, neighborIP string) v1alpha1.Underlay {
	configured := underlay.DeepCopy()
	configured.Name = name
	configured.Spec.NodeSelector = nodeSelectorFor(node)
	configured.Spec.Interfaces = []v1alpha1.UnderlayInterface{{
		Type:          v1alpha1.UnderlayInterfaceTypeNetworkDevice,
		NetworkDevice: &v1alpha1.NetworkDevice{InterfaceName: netdev},
	}}
	configured.Spec.Neighbors = []v1alpha1.Neighbor{{
		ASN:                new(underlay.Spec.ASN),
		Address:            new(neighborIP),
		ConnectTimeSeconds: new(int64(5)),
	}}
	return *configured
}

func trunkForNode(trunk v1alpha1.L2Trunk, name string, node connectedNode) v1alpha1.L2Trunk {
	configured := trunk.DeepCopy()
	configured.Name = name
	configured.Spec.NodeSelector = nodeSelectorFor(node)
	configured.Spec.SRIOV.PFName = node.PF
	return *configured
}

// l2VNIForNode attaches the L2VNI to the trunk of the same name.
func l2VNIForNode(l2vni v1alpha1.L2VNI, name string, node connectedNode) v1alpha1.L2VNI {
	configured := l2vni.DeepCopy()
	configured.Name = name
	configured.Spec.NodeSelector = nodeSelectorFor(node)
	configured.Spec.Trunk.Name = name
	return *configured
}

// nodeSelectorFor reads the hostname label, unlike k8s.NodeSelectorForNode: on
// OpenShift it may differ from the node name.
func nodeSelectorFor(node connectedNode) *metav1.LabelSelector {
	return &metav1.LabelSelector{
		MatchLabels: map[string]string{corev1.LabelHostname: node.Labels[corev1.LabelHostname]},
	}
}

func scheduledOn(node connectedNode) k8s.PodModifier {
	return func(pod *corev1.Pod) {
		pod.Spec.NodeSelector = nodeSelectorFor(node).MatchLabels
	}
}

func validateUnderlaySession(routers openperouter.Routers, from, to connectedNode, neighborIP string) {
	GinkgoHelper()
	router, err := routers.ExecutorForNode(from.Name)
	Expect(err).To(Succeed())
	validate.SessionWithNeighbor(router, validate.SessionParameters{
		FromName:    from.Name,
		ToName:      to.Name,
		NeighborIP:  neighborIP,
		Established: Established,
	})
}

// expectTrunkVLAN checks that the trunk port carries the VLAN.
func expectTrunkVLAN(g Gomega, router openperouter.RouterExecutor, pf string, vlan int32) {
	g.Expect(grout.InterfaceForName(g, router, grout.TrunkVLANName(pf, trunkVFIndex, vlan))).To(And(
		HaveField("VLANParent", grout.TrunkPortName(pf, trunkVFIndex)),
		HaveField("VLANID", vlan),
	))
}
