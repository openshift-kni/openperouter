// SPDX-License-Identifier:Apache-2.0

package tests

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	corev1 "k8s.io/api/core/v1"
)

// checkPodMACIsRemote checks that the router learned the MAC of the pod's net1
// over EVPN. It looks at the MAC only, and not at the MAC/IP type-2 routes as
// frr.EVPNInfo does: grout does not learn the IPv4 neighbors of an L2VNI that
// has no gateway IP, see https://github.com/openperouter/openperouter/issues/940.
func checkPodMACIsRemote(router executor.Executor, vni int32, pod *corev1.Pod) {
	GinkgoHelper()
	podExec := executor.ForPod(pod.Namespace, pod.Name, "agnhost")
	out, err := podExec.Exec("cat", "/sys/class/net/net1/address")
	Expect(err).To(Succeed(), out)
	mac := strings.TrimSpace(out)

	Eventually(func(g Gomega) {
		out, err := router.Exec("vtysh", "-c", fmt.Sprintf("show evpn mac vni %d json", vni))
		g.Expect(err).To(Succeed(), out)
		var table struct {
			MACs map[string]struct {
				Type string `json:"type"`
			} `json:"macs"`
		}
		g.Expect(json.Unmarshal([]byte(out), &table)).To(Succeed(), out)
		g.Expect(table.MACs).To(HaveKeyWithValue(mac, HaveField("Type", "remote")))
	}).
		WithTimeout(2 * time.Minute).
		WithPolling(time.Second).
		Should(Succeed())
}
