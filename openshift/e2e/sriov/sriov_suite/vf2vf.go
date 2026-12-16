// SPDX-License-Identifier:Apache-2.0

package sriov_e2e

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/api/v1alpha1"
	"github.com/openperouter/openperouter/e2etests/pkg/config"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/grout"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	"github.com/openperouter/openperouter/e2etests/pkg/triage"
	"github.com/openperouter/openperouter/e2etests/pkg/validate"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var _ = Describe("SR-IOV VF-to-VF over grout", Ordered, func() {
	BeforeAll(func() {
		By("Finding the workers and the connected NIC pair")
		var err error
		nodes, err = workers(cs)
		Expect(err).To(Succeed())
		pair, err = discoverNICPair(nodes, nicPairFlag)
		Expect(err).To(Succeed())
		GinkgoWriter.Printf("using %s/%s (%s) <-> %s/%s (%s)\n",
			pair.A.NodeName, pair.A.NICName, pair.A.Model,
			pair.B.NodeName, pair.B.NICName, pair.B.Model)

		// The PF-side facts are read before anything is created: the trunk
		// and the underlay move the devices out of the host.
		for _, node := range nodes {
			label, ok := node.Labels["kubernetes.io/hostname"]
			Expect(ok).To(BeTrue(), "node %s has no kubernetes.io/hostname label", node.Name)
			hostnameLabel[node.Name] = label

			nodeExec := executor.ForNode(node.Name)
			pf := pfOf(node.Name)
			dev, err := vf1Netdev(nodeExec, pf)
			Expect(err).To(Succeed(), "node %s", node.Name)
			Expect(dev).NotTo(BeEmpty(), "VF1 of %s has no netdev on node %s", pf, node.Name)
			underlayNetdevs[node.Name] = dev

			pci, err := vf0PCIAddress(nodeExec, pf)
			Expect(err).To(Succeed(), "node %s", node.Name)
			trunkPCIAddress[node.Name] = pci
		}

		By("Creating the SriovNetworkNodePolicies")
		// The API rejects the policies until the operator webhook runs and
		// the NICs are discovered, so creation is retried.
		for i := range nodes {
			policy := crName(i)
			Eventually(func(g Gomega) {
				g.Expect(createNodePolicy(sriovClient, sriovNamespace, policy,
					hostnameOf(i), pfOf(nodeName(i)))).To(Succeed())
			}).WithTimeout(10*time.Minute).WithPolling(5*time.Second).Should(Succeed(), policy)
		}

		By("Waiting for the VFs")
		// syncStatus is already Succeeded before any policy exists, so the
		// VF count is waited for first.
		for i := range nodes {
			pf := pfOf(nodeName(i))
			Eventually(func(g Gomega) {
				count, err := nodeStateVFCount(sriovClient, sriovNamespace, nodeName(i), pf)
				g.Expect(err).To(Succeed())
				g.Expect(count).To(Equal(int64(numVFs)))
			}).WithTimeout(15*time.Minute).WithPolling(5*time.Second).
				Should(Succeed(), "node %s", nodeName(i))
		}
		for i := range nodes {
			Eventually(func(g Gomega) {
				sync, err := nodeStateSyncStatus(sriovClient, sriovNamespace, nodeName(i))
				g.Expect(err).To(Succeed())
				g.Expect(sync).To(Equal("Succeeded"))
			}).WithTimeout(15*time.Minute).WithPolling(5*time.Second).
				Should(Succeed(), "node %s", nodeName(i))
		}

		By("Preparing VF0 and VF1 on the hosts")
		for i := range nodes {
			err := prepareGroutVfs(executor.ForNode(nodeName(i)), pfOf(nodeName(i)),
				underlayIPs[i], underlayNetdevs[nodeName(i)])
			Expect(err).To(Succeed(), "node %s", nodeName(i))
		}

		By("Making sure the routers see all the VFs")
		routers, err = openperouter.Get(cs, false)
		Expect(err).To(Succeed())
		routers, err = ensureRoutersSeeVFs(cs, routers)
		Expect(err).To(Succeed())

		By("Creating the underlays, trunks and L2VNIs")
		Expect(Updater.Update(openperouterResources())).To(Succeed())
		openperouter.AssertNodesStatusReady(Updater.Client())

		By("Creating the SriovNetwork and the test pods")
		Expect(ensureNamespace(cs, testNamespace)).To(Succeed())
		Expect(createSriovNetwork(sriovClient, sriovNamespace, testNamespace)).To(Succeed())
		Eventually(func(g Gomega) {
			g.Expect(nadExists(sriovClient, testNamespace, resourceName)).To(Succeed())
		}).WithTimeout(2 * time.Minute).WithPolling(3 * time.Second).Should(Succeed())

		for i := range nodes {
			_, err := createTestPod(cs, podName(i), hostnameOf(i), podIPs[i])
			Expect(err).To(Succeed())
			Eventually(func(g Gomega) {
				ready, err := podIsReadyByName(cs, podName(i))
				g.Expect(err).To(Succeed())
				g.Expect(ready).To(BeTrue())
			}).WithTimeout(3*time.Minute).WithPolling(2*time.Second).Should(Succeed(), podName(i))
			podExecs[i] = executor.ForPod(testNamespace, podName(i), "agnhost")
		}
	})

	AfterAll(func() {
		if cs == nil {
			return
		}
		// The order matters: pods and SriovNetwork first, then the
		// openperouter objects, and the policies only after grout gave the
		// VFs back.
		By("Deleting the test namespace and the SriovNetwork")
		cleanupStep("the test namespace", func() error {
			return deleteNamespaceIfExists(cs, testNamespace)
		})
		cleanupStep("the SriovNetwork", func() error {
			return deleteResource(sriovClient, sriovNetworkGVR, sriovNamespace, resourceName)
		})

		By("Deleting the L2VNIs, trunks and underlays")
		for i := range nodes {
			cleanupStep("the L2VNI "+crName(i), func() error {
				return deleteCR(&v1alpha1.L2VNI{}, crName(i))
			})
			cleanupStep("the L2Trunk "+crName(i), func() error {
				return deleteCR(&v1alpha1.L2Trunk{}, crName(i))
			})
			cleanupStep("the Underlay "+crName(i), func() error {
				return deleteCR(&v1alpha1.Underlay{}, crName(i))
			})
		}

		// When discovery never found a pair there is no VF to release, and
		// the node executors would fail on the unknown PF.
		if pair.A.NICName == "" {
			return
		}

		By("Waiting for grout to release VF0 and VF1")
		Eventually(func(g Gomega) {
			for i := range nodes {
				g.Expect(vfsBackOnHost(executor.ForNode(nodeName(i)), pfOf(nodeName(i)))).
					To(BeTrue(), "node %s", nodeName(i))
			}
		}).WithTimeout(3 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())

		By("Deleting the SriovNetworkNodePolicies")
		for i := range nodes {
			cleanupStep("the SriovNetworkNodePolicy "+crName(i), func() error {
				return deleteResource(sriovClient, nodePolicyGVR, sriovNamespace, crName(i))
			})
		}

		By("Waiting for the VFs to be removed")
		Eventually(func(g Gomega) {
			for i := range nodes {
				count, err := numVFsOnPF(executor.ForNode(nodeName(i)), pfOf(nodeName(i)))
				g.Expect(err).To(Succeed())
				g.Expect(count).To(BeZero(), "node %s", nodeName(i))
			}
		}).WithTimeout(10 * time.Minute).WithPolling(10 * time.Second).Should(Succeed())
	})

	AfterEach(func() {
		triage.DumpIfFails(cs, triage.Config{
			ReportPath:           ReportPath,
			GroutMode:            true,
			AdditionalNamespaces: []string{testNamespace},
			CollectNodePCIInfo:   true,
		})
		dumpSriovState(sriovClient, sriovNamespace)
	})

	It("should carry the trunk VF in grout", func() {
		for i := range nodes {
			pf := pfOf(nodeName(i))
			portName := grout.TrunkPortName(pf, trunkVFIndex)
			vlanName := grout.TrunkVLANName(pf, trunkVFIndex, vlan)
			Eventually(func(g Gomega) {
				g.Expect(grout.InterfaceForName(g, routerForNode(nodeName(i)), portName)).To(And(
					HaveField("Type", "port"),
					HaveField("Devargs", trunkPCIAddress[nodeName(i)]),
					HaveField("Flags", ContainElement("up")),
				))
				g.Expect(grout.InterfaceForName(g, routerForNode(nodeName(i)), vlanName)).To(And(
					HaveField("VLANParent", portName),
					HaveField("VLANID", vlan),
				))
			}).WithTimeout(2*time.Minute).WithPolling(time.Second).
				Should(Succeed(), "router %s", nodeName(i))
		}
		openperouter.AssertNodesStatusReady(Updater.Client())
	})

	It("should establish the underlay BGP session", func() {
		// BM-F01: the two routers peer directly over VF1.
		validate.SessionWithNeighbor(routerForNode(nodeName(0)), validate.SessionParameters{
			FromName:    nodeName(0),
			ToName:      nodeName(1),
			NeighborIP:  underlayIPs[1],
			Established: true,
		})
		validate.SessionWithNeighbor(routerForNode(nodeName(1)), validate.SessionParameters{
			FromName:    nodeName(1),
			ToName:      nodeName(0),
			NeighborIP:  underlayIPs[0],
			Established: true,
		})
	})

	It("should connect the two pods over the L2VNI", func() {
		// BM-F02: cross-node L2 through both trunks and VXLAN.
		canPingFromPod(podExecs[0], podIPs[1], 0)
		canPingFromPod(podExecs[1], podIPs[0], 0)
		canPingFromPod(podExecs[0], podIPs[1], bigPingPayload)
		canPingFromPod(podExecs[1], podIPs[0], bigPingPayload)
		httpCheck(podExecs[0], podIPs[1])
		httpCheck(podExecs[1], podIPs[0])
		openperouter.AssertNodesStatusReady(Updater.Client())
	})

	It("should learn the remote pod MAC via EVPN", func() {
		macs := make([]string, len(nodes))
		for i := range nodes {
			var err error
			macs[i], err = podMAC(podExecs[i])
			Expect(err).To(Succeed(), podName(i))
		}
		// Each router must know the other pod's MAC as remote, learned over
		// the EVPN session.
		Eventually(func(g Gomega) {
			for i := range nodes {
				table, err := evpnMACs(routerForNode(nodeName(i)), vni)
				g.Expect(err).To(Succeed(), "router %s", nodeName(i))
				remoteMAC := macs[1-i]
				g.Expect(table[remoteMAC]).To(HaveField("Type", "remote"),
					"router %s, mac %s", nodeName(i), remoteMAC)
			}
		}).WithTimeout(2 * time.Minute).WithPolling(2 * time.Second).Should(Succeed())
	})

	It("should isolate the pods when the L2VNIs are removed", func() {
		// Path control: a switch that carries VLAN 100 between the two ports
		// would let the pods talk without grout, and every other check would
		// still pass. Removing the L2VNIs must break the connectivity.
		By("Deleting the L2VNIs")
		for i := range nodes {
			Expect(deleteCR(&v1alpha1.L2VNI{}, crName(i))).To(Succeed())
		}

		By("Waiting for the VLAN interfaces to be gone from grout")
		for i := range nodes {
			vlanName := grout.TrunkVLANName(pfOf(nodeName(i)), trunkVFIndex, vlan)
			Eventually(func(g Gomega) {
				g.Expect(grout.Interfaces(g, routerForNode(nodeName(i)))).
					NotTo(ContainElement(HaveField("Name", vlanName)))
			}).WithTimeout(2*time.Minute).WithPolling(time.Second).
				Should(Succeed(), "router %s", nodeName(i))
		}

		By("Checking the pods cannot reach each other")
		pingIsLost(podExecs[0], podIPs[1])
		pingIsLost(podExecs[1], podIPs[0])

		By("Recreating the L2VNIs")
		Expect(Updater.Update(config.Resources{
			L2VNIs: []v1alpha1.L2VNI{l2vniFor(0), l2vniFor(1)},
		})).To(Succeed())
		for i := range nodes {
			vlanName := grout.TrunkVLANName(pfOf(nodeName(i)), trunkVFIndex, vlan)
			portName := grout.TrunkPortName(pfOf(nodeName(i)), trunkVFIndex)
			Eventually(func(g Gomega) {
				g.Expect(grout.InterfaceForName(g, routerForNode(nodeName(i)), vlanName)).To(And(
					HaveField("VLANParent", portName),
					HaveField("VLANID", vlan),
				))
			}).WithTimeout(2*time.Minute).WithPolling(time.Second).
				Should(Succeed(), "router %s", nodeName(i))
		}
		openperouter.AssertNodesStatusReady(Updater.Client())

		By("Checking the pods reach each other again")
		canPingFromPod(podExecs[0], podIPs[1], 0)
		canPingFromPod(podExecs[1], podIPs[0], 0)
	})
})

func openperouterResources() config.Resources {
	var resources config.Resources
	for i := range nodes {
		resources.Underlays = append(resources.Underlays, underlayFor(i))
		resources.L2Trunks = append(resources.L2Trunks, trunkFor(i))
		resources.L2VNIs = append(resources.L2VNIs, l2vniFor(i))
	}
	return resources
}

func underlayFor(i int) v1alpha1.Underlay {
	return v1alpha1.Underlay{
		ObjectMeta: metav1.ObjectMeta{Name: crName(i), Namespace: openperouter.Namespace},
		Spec: v1alpha1.UnderlaySpec{
			NodeSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/hostname": hostnameOf(i)},
			},
			ASN: asn,
			Interfaces: []v1alpha1.UnderlayInterface{{
				Type: v1alpha1.UnderlayInterfaceTypeNetworkDevice,
				NetworkDevice: &v1alpha1.NetworkDevice{
					InterfaceName: underlayNetdevs[nodeName(i)],
				},
			}},
			Neighbors: []v1alpha1.Neighbor{{
				ASN:                new(int64(asn)),
				Address:            new(underlayIPs[1-i]),
				ConnectTimeSeconds: new(int64(5)),
			}},
			TunnelEndpoint: &v1alpha1.TunnelEndpointConfig{CIDRs: []string{vtepCIDR}},
		},
	}
}

func trunkFor(i int) v1alpha1.L2Trunk {
	return v1alpha1.L2Trunk{
		ObjectMeta: metav1.ObjectMeta{Name: crName(i), Namespace: openperouter.Namespace},
		Spec: v1alpha1.L2TrunkSpec{
			NodeSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/hostname": hostnameOf(i)},
			},
			Type:  v1alpha1.L2TrunkTypeSRIOV,
			SRIOV: &v1alpha1.SRIOVTrunkConfig{PFName: pfOf(nodeName(i)), VFIndex: new(trunkVFIndex)},
		},
	}
}

func l2vniFor(i int) v1alpha1.L2VNI {
	return v1alpha1.L2VNI{
		ObjectMeta: metav1.ObjectMeta{Name: crName(i), Namespace: openperouter.Namespace},
		Spec: v1alpha1.L2VNISpec{
			NodeSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{"kubernetes.io/hostname": hostnameOf(i)},
			},
			VNI:   vni,
			Trunk: &v1alpha1.L2TrunkReference{Name: crName(i), VLAN: v1alpha1.VLANConfig{Tag: vlan}},
		},
	}
}
