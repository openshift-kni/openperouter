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
	numVFs          = 5
)

// sriovTimeout is enough for the SR-IOV operator to reboot the two bare-metal
// nodes, one after the other.
const sriovTimeout = 45 * time.Minute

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
		cs = k8sclient.New()
		Expect(RecreateNamespace(cs, testNamespace)).To(Succeed())
		Expect(CleanAll()).To(Succeed())

		By("Finding the connected NIC pair")
		nodes = connectedNodes(cs)
		// After an interrupted run, grout may still hold the VFs of the resources
		// just deleted.
		waitForReleasedVFs(nodes)

		By("Creating the VFs")
		firstPolicy := nodePolicyForNode(nodePolicy, first, nodes[0])
		secondPolicy := nodePolicyForNode(nodePolicy, second, nodes[1])
		DeferCleanup(func() {
			removeVFs(cs, nodes, firstPolicy, secondPolicy)
		})
		createNodePolicies(firstPolicy, secondPolicy)
		waitForVFs(cs, nodes, numVFs)
		// A reboot of the nodes restarts the routers too.
		waitForRouters(cs)

		By("Preparing the trunk and underlay VFs")
		for _, node := range nodes {
			Expect(sriov.SetVF(executor.ForNode(node.Name), node.PF, trunkVFIndex,
				"vlan", "0", "spoofchk", "off", "trust", "on")).To(Succeed(), "node %s", node.Name)
		}
		firstUnderlayNetdev := prepareUnderlayVF(nodes[0], firstUnderlayIP)
		secondUnderlayNetdev := prepareUnderlayVF(nodes[1], secondUnderlayIP)

		By("Making sure the routers see the VFs")
		routers = ensureRoutersSeeVFs(cs)
		routers.Dump(GinkgoWriter)

		By("Creating the underlays")
		Expect(Updater.Update(config.Resources{
			Underlays: []v1alpha1.Underlay{
				underlayForNode(underlay, first, nodes[0], firstUnderlayNetdev, secondUnderlayIP),
				underlayForNode(underlay, second, nodes[1], secondUnderlayNetdev, firstUnderlayIP),
			},
		})).To(Succeed())
		openperouter.AssertNodesStatusReady(Updater.Client(), coreNodes(nodes))
	})

	AfterAll(func() {
		Expect(k8s.DeleteNamespace(cs, testNamespace)).To(Succeed())
		Expect(CleanAll()).To(Succeed())
		waitForRouters(cs)
	})

	AfterEach(func() {
		dumpIfFails(cs, testNamespace)
	})

	// BM-F01 and BM-F02
	It("should connect two pods on different nodes through their trunk VFs", func() {
		By("checking the underlay BGP session")
		validateUnderlaySession(routers, nodes[0], nodes[1], secondUnderlayIP)
		validateUnderlaySession(routers, nodes[1], nodes[0], firstUnderlayIP)

		By("creating the trunks and the L2VNIs")
		Expect(Updater.Update(config.Resources{
			L2Trunks: []v1alpha1.L2Trunk{
				trunkForNode(trunk, first, nodes[0]),
				trunkForNode(trunk, second, nodes[1]),
			},
			L2VNIs: []v1alpha1.L2VNI{
				l2VNIForNode(l2vni, first, nodes[0]),
				l2VNIForNode(l2vni, second, nodes[1]),
			},
		})).To(Succeed())
		openperouter.AssertNodesStatusReady(Updater.Client(), coreNodes(nodes))

		By("creating one pod per node")
		DeferCleanup(func() {
			Expect(deleteIfExists(&network)).To(Succeed())
		})
		createNetwork(network)
		firstPod, err := k8s.CreateAgnhostPod(cs, "pod1", testNamespace,
			k8s.WithNad(network.Name, testNamespace, []string{firstPodIP + "/24"}),
			sriov.WithVF(network.Spec.ResourceName),
			scheduledOn(nodes[0]))
		Expect(err).To(Succeed())
		secondPod, err := k8s.CreateAgnhostPod(cs, "pod2", testNamespace,
			k8s.WithNad(network.Name, testNamespace, []string{secondPodIP + "/24"}),
			sriov.WithVF(network.Spec.ResourceName),
			scheduledOn(nodes[1]))
		Expect(err).To(Succeed())
		firstPodExecutor := executor.ForPod(firstPod.Namespace, firstPod.Name, "agnhost")
		secondPodExecutor := executor.ForPod(secondPod.Namespace, secondPod.Name, "agnhost")

		By("checking HTTP between the pods")
		checkPodIsReachable(firstPodExecutor, firstPodIP, secondPodIP)
		checkPodIsReachable(secondPodExecutor, secondPodIP, firstPodIP)
		openperouter.AssertNodesStatusReady(Updater.Client(), coreNodes(nodes))

		// A switch that carries the VLAN between the two PFs would let the pods talk
		// without grout, and the checks above would still pass. Removing the L2VNIs
		// must break the connectivity.
		By("deleting the L2VNIs")
		Expect(Updater.Client().DeleteAllOf(context.Background(), &v1alpha1.L2VNI{},
			client.InNamespace(openperouter.Namespace))).To(Succeed())
		for _, node := range nodes {
			router, err := routers.ExecutorForNode(node.Name)
			Expect(err).To(Succeed())
			vlanName := grout.TrunkVLANName(node.PF, trunkVFIndex, l2vni.Spec.Trunk.VLAN.Tag)
			Eventually(func(g Gomega) {
				g.Expect(grout.Interfaces(g, router)).NotTo(ContainElement(HaveField("Name", vlanName)))
			}, 2*time.Minute, time.Second).Should(Succeed(), "router %s", router.Name())
		}

		By("checking the pods cannot reach each other")
		checkPodIsNotReachable(firstPodExecutor, secondPodIP)
		checkPodIsNotReachable(secondPodExecutor, firstPodIP)
	})
})

// createNodePolicies creates the policies without waiting for their VFs, so that
// the operator configures the nodes at the same time.
func createNodePolicies(policies ...sriovv1.SriovNetworkNodePolicy) {
	GinkgoHelper()
	// The API rejects the policies until the operator webhook runs and the NICs
	// are discovered, so the creation is retried.
	for _, policy := range policies {
		Eventually(func() error {
			return createIfMissing(&policy)
		}, 10*time.Minute, 5*time.Second).Should(Succeed(), "policy %s", policy.Name)
	}
}

// waitForVFs waits until the PFs of the nodes have the given number of VFs and
// the operator is done with the nodes, which it may drain and reboot.
func waitForVFs(cs clientset.Interface, nodes []connectedNode, count int) {
	GinkgoHelper()
	// Right after a policy changes, the operator still reports the success of the
	// previous sync: it means nothing until the number of VFs is the new one.
	for _, node := range nodes {
		Eventually(sriov.VFCount).WithArguments(executor.ForNode(node.Name), node.PF).
			WithTimeout(sriovTimeout).WithPolling(5*time.Second).
			Should(Equal(count), "node %s", node.Name)
	}
	Eventually(sriov.Stable).WithArguments(cs, SriovClient).
		WithTimeout(sriovTimeout).WithPolling(5 * time.Second).Should(Succeed())
}

// removeVFs deletes the node policies, and with them the VFs, once grout gave
// its VFs back to the host.
func removeVFs(cs clientset.Interface, nodes []connectedNode, policies ...sriovv1.SriovNetworkNodePolicy) {
	GinkgoHelper()
	waitForReleasedVFs(nodes)

	By("Removing the VFs")
	for _, policy := range policies {
		Expect(deleteIfExists(&policy)).To(Succeed())
	}
	waitForVFs(cs, nodes, 0)
}

// waitForReleasedVFs waits until grout holds neither the trunk nor the underlay
// VFs. VFs that do not exist count as released.
func waitForReleasedVFs(nodes []connectedNode) {
	GinkgoHelper()
	By("Waiting for grout to release its VFs")
	for _, node := range nodes {
		for _, vfIndex := range []int32{trunkVFIndex, underlayVFIndex} {
			Eventually(sriov.VFReleased).WithArguments(executor.ForNode(node.Name), node.PF, vfIndex).
				WithTimeout(3*time.Minute).WithPolling(5*time.Second).
				Should(BeTrue(), "node %s, VF%d", node.Name, vfIndex)
		}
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

func waitForRouters(cs clientset.Interface) {
	GinkgoHelper()
	Eventually(func() error {
		routers, err := openperouter.Get(cs, false)
		if err != nil {
			return err
		}
		return openperouter.AreReady(routers)
	}, 5*time.Minute, time.Second).Should(Succeed())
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
