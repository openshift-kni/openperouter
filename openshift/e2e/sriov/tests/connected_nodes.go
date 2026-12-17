// SPDX-License-Identifier:Apache-2.0

package tests

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	"github.com/openshift-kni/openperouter/openshift/e2e/pkg/nicdiscovery"
	corev1 "k8s.io/api/core/v1"
	clientset "k8s.io/client-go/kubernetes"
)

// connectedNode is a worker whose PF is connected to the PF of the other one.
type connectedNode struct {
	corev1.Node
	PF string
}

// connectedNodes returns the two workers with the PFs that connect them,
// discovered or named by NICPair.
func connectedNodes(cs clientset.Interface) []connectedNode {
	GinkgoHelper()
	nodes, err := k8s.GetNodes(cs)
	Expect(err).To(Succeed())
	workers, err := k8s.NodesWithLabel(nodes, "node-role.kubernetes.io/worker")
	Expect(err).To(Succeed())
	Expect(workers).To(HaveLen(2), "the two routers peer directly, so the cluster must have exactly two workers")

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
