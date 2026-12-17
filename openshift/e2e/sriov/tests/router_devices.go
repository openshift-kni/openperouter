// SPDX-License-Identifier:Apache-2.0

package tests

import (
	"fmt"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	clientset "k8s.io/client-go/kubernetes"
)

// ensureRoutersSeeVFs restarts the routers if a grout container misses uverbs
// devices that appeared after it started: without them, binding the mlx5 VFs
// fails with ENOMEM. It returns the current routers.
func ensureRoutersSeeVFs(cs clientset.Interface) openperouter.Routers {
	GinkgoHelper()
	routers, err := openperouter.Get(cs, false)
	Expect(err).To(Succeed())
	err = checkGroutSeesUverbs(routers)
	if err == nil {
		return routers
	}

	By(fmt.Sprintf("restarting the routers: %s", err))
	const routerLabel = "app=router"
	oldPods, err := k8s.DeletePodsByLabel(cs, openperouter.Namespace, routerLabel)
	Expect(err).To(Succeed())
	Expect(k8s.WaitPodsRolled(cs, openperouter.Namespace, routerLabel, oldPods)).To(Succeed())

	routers, err = openperouter.Get(cs, false)
	Expect(err).To(Succeed())
	Expect(checkGroutSeesUverbs(routers)).To(Succeed())
	return routers
}

// checkGroutSeesUverbs returns an error when a uverbs device of a node is
// missing from the grout container that runs on it.
func checkGroutSeesUverbs(routers openperouter.Routers) error {
	GinkgoHelper()
	for router := range routers.GetExecutors() {
		onNode := uverbsDevices(executor.ForNode(router.NodeName()))
		inGrout := uverbsDevices(executor.ForPod(openperouter.Namespace, router.Name(), "grout"))
		for _, device := range onNode {
			if !slices.Contains(inGrout, device) {
				return fmt.Errorf("the grout container of %s does not see %s", router.Name(), device)
			}
		}
	}
	return nil
}

// uverbsDevices lists the uverbs devices visible to an executor. The grout
// image has no bash, hence sh.
func uverbsDevices(exec executor.Executor) []string {
	GinkgoHelper()
	out, err := exec.Exec("sh", "-c", `ls /dev/infiniband 2>/dev/null | grep '^uverbs' || true`)
	Expect(err).To(Succeed())
	return strings.Fields(out)
}
