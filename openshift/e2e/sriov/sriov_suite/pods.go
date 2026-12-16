// SPDX-License-Identifier:Apache-2.0

package sriov_e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientset "k8s.io/client-go/kubernetes"
)

// ensureNamespace creates the namespace when it does not exist yet.
// k8s.CreateNamespace sets the privileged pod-security labels the
// VF-requesting pods need.
func ensureNamespace(cs clientset.Interface, name string) error {
	_, err := cs.CoreV1().Namespaces().Get(context.Background(), name, metav1.GetOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("reading the namespace %s: %w", name, err)
	}
	if _, err := k8s.CreateNamespace(cs, name); err != nil {
		return fmt.Errorf("creating the namespace %s: %w", name, err)
	}
	return nil
}

// createTestPod creates an agnhost pod on the given node, attached to the
// vf2vf SriovNetwork. The pod must go through the scheduler because it
// requests an SR-IOV VF, so a node selector is used instead of spec.nodeName.
func createTestPod(cs clientset.Interface, name, hostname, ip string) (*corev1.Pod, error) {
	vfResource := corev1.ResourceName(vfResourceName)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: corev1.PodSpec{
			NodeSelector:                  map[string]string{"kubernetes.io/hostname": hostname},
			TerminationGracePeriodSeconds: new(int64(1)),
			Containers: []corev1.Container{{
				Name:    "agnhost",
				Image:   agnhostImage,
				Command: []string{"/agnhost"},
				Args:    []string{"netexec", "--http-port=" + httpPort},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{vfResource: resource.MustParse("1")},
					Limits:   corev1.ResourceList{vfResource: resource.MustParse("1")},
				},
			}},
		},
	}
	// NET_RAW is needed by ping; the SR-IOV CNI names the VF interface net1.
	k8s.WithCapabilities(corev1.Capability("NET_RAW"))(pod)
	k8s.WithNad(resourceName, testNamespace, []string{ip + podIPPrefixLen})(pod)

	created, err := cs.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("creating the pod %s: %w", name, err)
	}
	return created, nil
}

// deleteNamespaceIfExists deletes the namespace when it is still there. It is
// a cleanup step: a missing namespace is fine.
func deleteNamespaceIfExists(cs clientset.Interface, name string) error {
	_, err := cs.CoreV1().Namespaces().Get(context.Background(), name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the namespace %s: %w", name, err)
	}
	return k8s.DeleteNamespace(cs, name)
}

func podIsReadyByName(cs clientset.Interface, name string) (bool, error) {
	pod, err := cs.CoreV1().Pods(testNamespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("reading the pod %s: %w", name, err)
	}
	return k8s.PodIsReady(pod), nil
}

// canPingFromPod pings ip from the pod over its VF (interface net1) until the
// ping succeeds. A packetSize of 0 uses the default payload; otherwise it is
// the payload size in bytes. The agnhost image has BusyBox ping, without
// -M do: 1422 bytes of payload plus 28 bytes of headers fill the 1450 pod
// MTU exactly, so fragmentation is impossible anyway.
func canPingFromPod(exec executor.Executor, ip string, packetSize int) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		g.Expect(pingOnce(exec, ip, packetSize)).To(Succeed())
	}).WithTimeout(2 * time.Minute).WithPolling(3 * time.Second).Should(Succeed())
}

func pingOnce(exec executor.Executor, ip string, packetSize int) error {
	args := []string{"ping", "-I", "net1", "-c", "3", "-W", "2"}
	if packetSize > 0 {
		args = append(args, "-s", strconv.Itoa(packetSize))
	}
	args = append(args, ip)
	out, err := exec.Exec(args[0], args[1:]...)
	if err != nil {
		return fmt.Errorf("pinging %s: %w: %s", ip, err, out)
	}
	return nil
}

// pingIsLost requires the ping to report total loss. The ping's non-zero exit
// code is ignored on purpose: only "100% packet loss" in the output proves
// that no traffic flowed, a failing exec must not count as "no traffic".
func pingIsLost(exec executor.Executor, ip string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		out, _ := exec.Exec("ping", "-I", "net1", "-c", "5", "-W", "2", ip)
		g.Expect(out).To(ContainSubstring("100% packet loss"),
			"the traffic to %s is expected to be blocked, got: %s", ip, out)
	}).WithTimeout(2 * time.Minute).WithPolling(5 * time.Second).Should(Succeed())
}

// httpCheck curls the peer pod's agnhost netexec server until it answers.
func httpCheck(exec executor.Executor, ip string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		out, err := exec.Exec("curl", "--noproxy", "*", "--fail", "--max-time", "5",
			fmt.Sprintf("http://%s:%s/hostname", ip, httpPort))
		g.Expect(err).To(Succeed(), "the http request to %s failed: %s", ip, out)
	}).WithTimeout(1 * time.Minute).WithPolling(3 * time.Second).Should(Succeed())
}

// podMAC returns the MAC address of the pod's VF.
func podMAC(exec executor.Executor) (string, error) {
	out, err := exec.Exec("cat", "/sys/class/net/net1/address")
	if err != nil {
		return "", fmt.Errorf("reading the pod MAC: %w: %s", err, out)
	}
	return strings.TrimSpace(out), nil
}

// evpnMAC is one entry of FRR's "show evpn mac vni" output.
type evpnMAC struct {
	Type string `json:"type"`
}

// evpnMACs returns the MAC table the router maintains for the VNI.
func evpnMACs(router executor.Executor, vni int32) (map[string]evpnMAC, error) {
	out, err := router.Exec("vtysh", "-c", fmt.Sprintf("show evpn mac vni %d json", vni))
	if err != nil {
		return nil, fmt.Errorf("showing the EVPN MAC table of VNI %d: %w", vni, err)
	}
	var table struct {
		MACs map[string]evpnMAC `json:"macs"`
	}
	if err := json.Unmarshal([]byte(out), &table); err != nil {
		return nil, fmt.Errorf("parsing the EVPN MAC table of VNI %d: %w: %s", vni, err, out)
	}
	return table.MACs, nil
}
