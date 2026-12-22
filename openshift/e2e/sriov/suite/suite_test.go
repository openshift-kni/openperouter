// SPDX-License-Identifier:Apache-2.0

package e2e

import (
	"flag"
	"os"
	"testing"
	"time"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/config"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/frrk8s"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	"github.com/openperouter/openperouter/e2etests/pkg/k8sclient"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	"github.com/openshift-kni/openperouter/openshift/e2e/pkg/sriov"
	"github.com/openshift-kni/openperouter/openshift/e2e/sriov/tests"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func handleFlags() {
	flag.StringVar(&executor.Kubectl, "kubectl", "kubectl", "the path for the kubectl (or oc) binary")
	flag.StringVar(&tests.ReportPath, "reporterpath", "/tmp", "the path for the reporter")
	flag.StringVar(&openperouter.Namespace, "openperouter-namespace", "openshift-openperouter",
		"namespace where OpenPERouter pods run")
	flag.StringVar(&sriov.Namespace, "sriov-namespace", sriov.Namespace,
		"namespace where the SR-IOV network operator runs")
	flag.StringVar(&tests.NICPair, "nic-pair", "",
		"NIC pair to use, <node>/<pf>,<node>/<pf>; when empty the pair is discovered automatically")
	flag.StringVar(&openperouter.InstrumentedNodesLabel, "instrumented-nodes-label", "",
		"label selector (key=value) of the two nodes under test")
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
	log.SetLogger(zap.New(zap.WriteTo(ginkgo.GinkgoWriter), zap.UseDevMode(true)))
	clientconfig, err := k8sclient.RestConfig()
	Expect(err).To(Succeed(), "failed to load kubeconfig (KUBECONFIG=%s)", os.Getenv("KUBECONFIG"))
	tests.Updater, err = config.UpdaterForCRs(clientconfig, openperouter.Namespace, frrk8s.Namespace)
	Expect(err).To(Succeed())
	tests.SriovClient, err = sriov.NewClient(clientconfig)
	Expect(err).To(Succeed())

	// Clusters may have more workers than the two peers, e.g. small virtual ones:
	// the caller names the two.
	Expect(openperouter.InstrumentedNodesLabel).NotTo(BeEmpty(), "--instrumented-nodes-label is required")

	cs := k8sclient.New()
	ginkgo.By("Checking that the SR-IOV network operator is installed")
	Expect(sriov.OperatorInstalled(cs)).To(Succeed())

	// The helper has its own namespace: one of an operator may carry a LimitRange,
	// e.g. the hugepages of grout, that keeps the helper off some nodes.
	const nodeExecNamespace = "vf2vf-node-exec"
	Expect(k8s.CreateNamespace(cs, nodeExecNamespace)).Error().To(Succeed())
	ginkgo.DeferCleanup(k8s.DeleteNamespace, cs, nodeExecNamespace)
	Expect(executor.SetupNodeExec(cs, nodeExecNamespace, "busybox:1.36")).To(Succeed(),
		"failed to setup node-exec-helper")

	ginkgo.By("Waiting for router pods to be ready")
	Eventually(func() error {
		routers, err := openperouter.Get(cs, false)
		if err != nil {
			return err
		}
		return openperouter.AreReady(routers)
	}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
})

var _ = ginkgo.AfterSuite(func() {
	Expect(executor.TeardownNodeExec()).To(Succeed())

	if tests.Updater == nil {
		return
	}
	Expect(tests.CleanAll()).To(Succeed())
})
