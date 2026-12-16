// SPDX-License-Identifier:Apache-2.0

package sriov_e2e

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/config"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	"github.com/openshift-kni/openperouter/openshift/e2e/sriov/nicdiscovery"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/dynamic"
	clientset "k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Test layout: the two workers peer directly over VF1 (underlay, iBGP ASN
// 64514) and bridge VLAN 100 into VNI 10100 through VF0 (trunk). The pods sit
// on VF2-3 of the same PFs, tagged with VLAN 100. Two L2VNI objects with the
// same VNI form one L2 network.
const (
	asn            = int64(64514)
	vlan           = int32(100)
	vni            = int32(10100)
	vtepCIDR       = "100.65.0.0/24"
	resourceName   = "vf2vf"
	numVFs         = 4
	trunkVFIndex   = int32(0)
	podMTU         = 1450
	bigPingPayload = 1422
	httpPort       = "8090"
	agnhostImage   = "k8s.gcr.io/e2e-test-images/agnhost:2.40"

	// The SR-IOV device plugin exposes the policy's resourceName as an
	// extended resource under the openshift.io domain.
	vfResourceName = "openshift.io/" + resourceName
	// The tenant subnet is a /24 and the static IPAM of the SR-IOV CNI needs
	// the prefix length in the address it is handed.
	podIPPrefixLen = "/24"
)

// Index 0 is the first node of the pair, index 1 the second one.
var (
	suffixes    = []string{"a", "b"}
	underlayIPs = []string{"192.0.2.1", "192.0.2.2"}
	podIPs      = []string{"10.110.0.10", "10.110.0.11"}
)

var (
	cs             clientset.Interface
	sriovClient    dynamic.Interface
	Updater        *config.Updater
	ReportPath     string
	sriovNamespace string
	testNamespace  string
	nicPairFlag    string
)

// State shared by the setup and the specs of the single Ordered Describe.
var (
	pair            nicdiscovery.Pair
	nodes           []corev1.Node
	hostnameLabel   = map[string]string{}
	trunkPCIAddress = map[string]string{}
	underlayNetdevs = map[string]string{}
	routers         openperouter.Routers
	podExecs        [2]executor.Executor
)

func nodeName(i int) string {
	return nodes[i].Name
}

func crName(i int) string {
	return resourceName + "-" + suffixes[i]
}

func podName(i int) string {
	return "pod-" + suffixes[i]
}

func hostnameOf(i int) string {
	return hostnameLabel[nodeName(i)]
}

func pfOf(node string) string {
	if pair.A.NodeName == node {
		return pair.A.NICName
	}
	return pair.B.NICName
}

func routerForNode(name string) openperouter.RouterExecutor {
	router, err := routers.ExecutorForNode(name)
	Expect(err).To(Succeed())
	return router
}

// deleteCR deletes one of the suite's openperouter CRs. The suite never calls
// Updater.CleanAll or CleanButUnderlay: they would also delete
// FRRConfigurations, whose CRD does not exist on this cluster.
func deleteCR(obj client.Object, name string) error {
	obj.SetName(name)
	obj.SetNamespace(openperouter.Namespace)
	err := Updater.Client().Delete(context.Background(), obj)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("deleting the %T %s: %w", obj, name, err)
	}
	return nil
}

// cleanupStep runs a cleanup action and reports, but does not fail: an early
// failure in BeforeAll must not turn the cleanup into a second one.
func cleanupStep(step string, fn func() error) {
	if err := fn(); err != nil {
		GinkgoWriter.Printf("cleanup: %s failed: %v\n", step, err)
		return
	}
	GinkgoWriter.Printf("cleanup: %s done\n", step)
}
