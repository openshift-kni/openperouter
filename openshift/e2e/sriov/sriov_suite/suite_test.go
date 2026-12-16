// SPDX-License-Identifier:Apache-2.0

package sriov_e2e

import (
	"context"
	"flag"
	"os"
	"testing"
	"time"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/config"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/frrk8s"
	"github.com/openperouter/openperouter/e2etests/pkg/k8sclient"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
)

func handleFlags() {
	flag.StringVar(&executor.Kubectl, "kubectl", "kubectl", "the path for the kubectl (or oc) binary")
	flag.StringVar(&ReportPath, "reporterpath", "/tmp", "the path for the reporter")
	flag.StringVar(&openperouter.Namespace, "openperouter-namespace", "openshift-openperouter",
		"namespace where the OpenPERouter pods run")
	flag.StringVar(&sriovNamespace, "sriov-namespace", "openshift-sriov-network-operator",
		"namespace where the SR-IOV network operator runs")
	flag.StringVar(&testNamespace, "test-namespace", "vf2vf-test",
		"namespace where the test pods run")
	flag.StringVar(&nicPairFlag, "nic-pair", "",
		"NIC pair to use, <node>/<pf>,<node>/<pf>; when empty the pair is discovered automatically")
	flag.Parse()
}

func TestMain(m *testing.M) {
	handleFlags()
	if testing.Short() {
		return
	}
	os.Exit(m.Run())
}

func TestSriovE2E(t *testing.T) {
	if testing.Short() {
		return
	}
	RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "OpenShift SR-IOV E2E Suite")
}

var _ = ginkgo.BeforeSuite(func() {
	clientconfig, err := k8sclient.RestConfig()
	Expect(err).NotTo(HaveOccurred(), "failed to load the kubeconfig (KUBECONFIG=%s)", os.Getenv("KUBECONFIG"))

	Updater, err = config.UpdaterForCRs(clientconfig, openperouter.Namespace, frrk8s.Namespace)
	Expect(err).NotTo(HaveOccurred(), "creating the CR updater")
	// The cluster has no FRR-K8s: the frrk8s namespace is only used when
	// FRRConfigurations are created, and this suite never creates any.

	sriovClient, err = dynamic.NewForConfig(clientconfig)
	Expect(err).NotTo(HaveOccurred(), "creating the dynamic client")

	// The operators are installed by an actor outside the suite: openperouter
	// is only waited for below, and the SR-IOV operator is proven installed by
	// its API answering. A failed listing means it is missing: fail, do not
	// skip.
	ginkgo.By("Checking that the SR-IOV network operator is installed")
	_, err = sriovClient.Resource(nodePolicyGVR).Namespace(sriovNamespace).
		List(context.Background(), metav1.ListOptions{})
	Expect(err).NotTo(HaveOccurred(),
		"listing the SriovNetworkNodePolicies in %s: is the SR-IOV network operator installed?",
		sriovNamespace)

	cs = k8sclient.New()

	// The node executors run in the openperouter namespace, which deploy.sh
	// labels privileged: there is no FRR-K8s namespace to borrow.
	Expect(executor.SetupNodeExec(cs, openperouter.Namespace, "busybox:1.36")).To(Succeed(),
		"setting up node-exec-helper")

	ginkgo.By("Waiting for the router pods to be ready")
	Eventually(func() error {
		routers, err := openperouter.Get(cs, false)
		if err != nil {
			return err
		}
		return openperouter.AreReady(routers)
	}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
})

var _ = ginkgo.AfterSuite(func() {
	// Errors are reported but do not fail the run: an early failure must not
	// turn the teardown into a second one.
	if err := executor.TeardownNodeExec(); err != nil {
		ginkgo.GinkgoWriter.Printf("teardown of node-exec-helper failed: %v\n", err)
	}
})
