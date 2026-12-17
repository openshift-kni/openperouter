// SPDX-License-Identifier:Apache-2.0

package tests

import (
	"fmt"
	"net"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/url"
)

// icmpOverhead is the size of the IPv4 and ICMP headers.
const icmpOverhead = 28

func checkPodIsReachable(exec executor.Executor, from, to string) {
	GinkgoHelper()
	hostPort := net.JoinHostPort(to, "8090")
	Eventually(func(g Gomega) string {
		By(fmt.Sprintf("trying to hit %s from %s", to, from))
		res, err := exec.Exec("curl", "-sS", "--noproxy", "*", "--max-time", "5",
			url.Format("http://%s/clientip", hostPort))
		g.Expect(err).To(Succeed(), "curl %s failed: %s", hostPort, res)
		clientIP, _, err := net.SplitHostPort(res)
		g.Expect(err).To(Succeed())
		return clientIP
	}).
		WithTimeout(time.Minute).
		WithPolling(time.Second).
		Should(Equal(from), "curl should return the expected clientip")
}

// pingWithMaximumMTU fills the MTU exactly. The ping of the agnhost image
// cannot forbid fragmentation, but a payload of this size does not need it.
func pingWithMaximumMTU(exec executor.Executor, ip string, mtu int) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		By(fmt.Sprintf("pinging %s via net1 with the maximum payload for MTU %d", ip, mtu))
		out, err := exec.Exec("ping", "-c", "1", "-W", "2", "-I", "net1", "-s", fmt.Sprint(mtu-icmpOverhead), ip)
		g.Expect(err).To(Succeed(), "ping to %s failed: %s", ip, out)
	}).
		WithTimeout(time.Minute).
		WithPolling(time.Second).
		Should(Succeed())
}

// cannotPingFromPod requires the ping to report total loss. Its exit code is
// ignored on purpose: a failing exec must not count as "no traffic".
func cannotPingFromPod(exec executor.Executor, ip string) {
	GinkgoHelper()
	Eventually(func() string {
		By(fmt.Sprintf("pinging %s via net1 and expecting no reply", ip))
		out, _ := exec.Exec("ping", "-c", "5", "-W", "2", "-I", "net1", ip)
		return out
	}).
		WithTimeout(2 * time.Minute).
		WithPolling(5 * time.Second).
		Should(ContainSubstring("100% packet loss"))
}
