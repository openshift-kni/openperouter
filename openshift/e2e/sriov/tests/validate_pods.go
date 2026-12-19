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

// checkPodIsNotReachable requires curl itself to report that it could not
// connect (7) or timed out (28): a failing exec must not count as "no traffic".
func checkPodIsNotReachable(exec executor.Executor, to string) {
	GinkgoHelper()
	hostPort := net.JoinHostPort(to, "8090")
	Eventually(func() string {
		By(fmt.Sprintf("trying to hit %s and expecting no reply", to))
		// The error is already part of the output, and it is expected here.
		out, _ := exec.Exec("curl", "-sS", "--noproxy", "*", "--max-time", "5",
			url.Format("http://%s/clientip", hostPort))
		return out
	}).
		WithTimeout(2*time.Minute).
		WithPolling(5*time.Second).
		Should(MatchRegexp(`curl: \((7|28)\)`), "%s should not be reachable", hostPort)
}
