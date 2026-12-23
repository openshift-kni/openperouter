// SPDX-License-Identifier:Apache-2.0

package tests

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	"github.com/openshift-kni/openperouter/openshift/e2e/pkg/nicdiscovery"
	corev1 "k8s.io/api/core/v1"
	clientset "k8s.io/client-go/kubernetes"
)

// connectedNode is a worker whose PF is connected to the PF of the other one.
type connectedNode struct {
	corev1.Node
	PF string
}

// connectedNodes returns the two nodes selected by the instrumented nodes label,
// with the PFs that connect them, discovered or named by NICPair.
func connectedNodes(cs clientset.Interface) []connectedNode {
	GinkgoHelper()
	nodes, err := k8s.GetNodes(cs)
	Expect(err).To(Succeed())
	workers, err := k8s.NodesWithLabel(nodes, openperouter.InstrumentedNodesLabel)
	Expect(err).To(Succeed())
	Expect(workers).To(HaveLen(2), "the two routers peer directly, so the label %q must select exactly two nodes",
		openperouter.InstrumentedNodesLabel)

	first, second := workers[0], workers[1]

	wanted, err := nicdiscovery.ParseFlag(NICPair, first.Name, second.Name)
	Expect(err).To(Succeed())
	pair, err := nicdiscovery.FindConnectedPair(executor.ForNode(first.Name), executor.ForNode(second.Name), wanted)
	Expect(err).To(Succeed(), "first node %s, second node %s", first.Name, second.Name)
	GinkgoWriter.Printf("using %s/%s (%s) <-> %s/%s (%s)\n",
		first.Name, pair.First.Name, pair.First.Model, second.Name, pair.Second.Name, pair.Second.Model)

	return []connectedNode{
		{Node: first, PF: pair.First.Name},
		{Node: second, PF: pair.Second.Name},
	}
}

// coreNodes strips the discovered PF from each connected node.
func coreNodes(connected []connectedNode) []corev1.Node {
	nodes := make([]corev1.Node, 0, len(connected))
	for _, node := range connected {
		nodes = append(nodes, node.Node)
	}
	return nodes
}
