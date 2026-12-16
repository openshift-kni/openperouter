// SPDX-License-Identifier:Apache-2.0

package sriov_e2e

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/onsi/ginkgo/v2"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	"github.com/openperouter/openperouter/e2etests/pkg/openperouter"
	"github.com/openshift-kni/openperouter/openshift/e2e/sriov/nicdiscovery"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientset "k8s.io/client-go/kubernetes"
)

// workers returns the worker nodes, sorted by name. The suite needs exactly
// two: one router per side of the direct underlay link.
func workers(cs clientset.Interface) ([]corev1.Node, error) {
	nodes, err := cs.CoreV1().Nodes().List(context.Background(), metav1.ListOptions{
		LabelSelector: "node-role.kubernetes.io/worker",
	})
	if err != nil {
		return nil, fmt.Errorf("listing the worker nodes: %w", err)
	}
	if len(nodes.Items) != 2 {
		return nil, fmt.Errorf("expected exactly 2 worker nodes, found %d", len(nodes.Items))
	}
	res := nodes.Items
	slices.SortFunc(res, func(a, b corev1.Node) int {
		return strings.Compare(a.Name, b.Name)
	})
	return res, nil
}

func internalIP(node corev1.Node) (string, error) {
	for _, addr := range node.Status.Addresses {
		if addr.Type == corev1.NodeInternalIP {
			return addr.Address, nil
		}
	}
	return "", fmt.Errorf("node %s has no internal IP address", node.Name)
}

// nicProbeScript lists the spare SR-IOV NICs of a node and ARP-probes each of
// them towards the peer worker. It runs as `bash -c <script> <node> <peerIP>`,
// so $0 is the node name and $1 the peer IP, and prints one line per
// candidate: node|nic|mac|driver|totalvfs|model|replymac
//
// Candidates must support SR-IOV, must not be enslaved (the cluster network
// uses the ones that have a master) and must have a link. `arping -D` asks
// from 0.0.0.0, so nothing is configured on the nodes: Linux answers ARP on
// whichever NIC received the request, so the MAC in the reply identifies the
// NIC at the other end. arping -D exits NONZERO when it does get a reply,
// hence the `|| true`.
const nicProbeScript = `
for dev in /sys/class/net/*; do
  [ -e "$dev/device/sriov_totalvfs" ] || continue
  [ -e "$dev/master" ] && continue
  [ "$(cat "$dev/carrier" 2>/dev/null)" = 1 ] || continue
  nic=${dev##*/}
  mac=$(cat "$dev/address")
  driver=$(basename "$(readlink "$dev/device/driver")" 2>/dev/null)
  totalvfs=$(cat "$dev/device/sriov_totalvfs")
  pci=$(basename "$(readlink "$dev/device")")
  model=$(lspci -s "$pci" 2>/dev/null | sed 's/.* controller: //; s/ (rev .*//')
  reply=""
  out=$(arping -D -c 3 -w 3 -I "$nic" "$1" 2>/dev/null) || true
  reply=$(printf '%s' "$out" | grep -oP 'reply from .*\[\K[^]]+' | head -1)
  printf '%s|%s|%s|%s|%s|%s|%s\n' "$0" "$nic" "$mac" "$driver" "$totalvfs" "$model" "$reply"
done
`

// discoverNICPair finds the connected SR-IOV NIC pair to use, either
// automatically or from the --nic-pair flag, and validates it. It fails when
// no usable pair exists: whoever runs the suite expects it to run.
func discoverNICPair(nodes []corev1.Node, flagValue string) (nicdiscovery.Pair, error) {
	var probes []nicdiscovery.Probe
	iommuByNode := map[string]bool{}
	for i, node := range nodes {
		peerIP, err := internalIP(nodes[1-i])
		if err != nil {
			return nicdiscovery.Pair{}, err
		}
		nodeExec := executor.ForNode(node.Name)
		out, err := nodeExec.Exec("bash", "-c", nicProbeScript, node.Name, peerIP)
		if err != nil {
			return nicdiscovery.Pair{}, fmt.Errorf("probing the NICs of node %s: %w", node.Name, err)
		}
		parsed, err := nicdiscovery.ParseProbes(out)
		if err != nil {
			return nicdiscovery.Pair{}, fmt.Errorf("parsing the probe output of node %s: %w", node.Name, err)
		}
		probes = append(probes, parsed...)
		iommu, err := iommuOn(nodeExec)
		if err != nil {
			return nicdiscovery.Pair{}, fmt.Errorf("checking the IOMMU of node %s: %w", node.Name, err)
		}
		iommuByNode[node.Name] = iommu
	}

	pairs := nicdiscovery.Pairs(probes)
	pair, err := selectPair(flagValue, pairs)
	if err != nil {
		return nicdiscovery.Pair{}, err
	}
	if err := nicdiscovery.Validate(pair, iommuByNode); err != nil {
		return nicdiscovery.Pair{}, err
	}
	return pair, nil
}

func selectPair(flagValue string, pairs []nicdiscovery.Pair) (nicdiscovery.Pair, error) {
	if flagValue == "" {
		return nicdiscovery.Select(pairs)
	}
	wanted, err := nicdiscovery.ParseFlag(flagValue)
	if err != nil {
		return nicdiscovery.Pair{}, err
	}
	for _, pair := range pairs {
		if pairMatchesFlag(pair, wanted) {
			return pair, nil
		}
	}
	return nicdiscovery.Pair{}, fmt.Errorf("--nic-pair %q does not match any connected pair, available: %s",
		flagValue, describePairs(pairs))
}

func pairMatchesFlag(pair, wanted nicdiscovery.Pair) bool {
	for _, side := range [][2]nicdiscovery.NICFacts{{pair.A, pair.B}, {pair.B, pair.A}} {
		if side[0].NodeName == wanted.A.NodeName && side[0].NICName == wanted.A.NICName &&
			side[1].NodeName == wanted.B.NodeName && side[1].NICName == wanted.B.NICName {
			return true
		}
	}
	return false
}

func describePairs(pairs []nicdiscovery.Pair) string {
	var res []string
	for _, p := range pairs {
		res = append(res, fmt.Sprintf("%s/%s <-> %s/%s",
			p.A.NodeName, p.A.NICName, p.B.NodeName, p.B.NICName))
	}
	return strings.Join(res, ", ")
}

// iommuOn reports whether the node has IOMMU groups. NICs that are not
// mlx5_core are bound to vfio-pci by the SR-IOV daemon, which needs the
// IOMMU; the operator only enables it for vfio-pci policies, and ours are
// netdevice.
func iommuOn(nodeExec executor.Executor) (bool, error) {
	out, err := nodeExec.Exec("bash", "-c", `ls /sys/class/iommu 2>/dev/null || true`)
	if err != nil {
		return false, fmt.Errorf("listing /sys/class/iommu: %w", err)
	}
	return strings.TrimSpace(out) != "", nil
}

// vf0PCIAddress returns the PCI address of VF0, e.g. "0000:07:00.2". It is
// grout's port identity (devargs) for the trunk, and must be read before the
// trunk exists.
func vf0PCIAddress(nodeExec executor.Executor, pf string) (string, error) {
	out, err := nodeExec.Exec("bash", "-c",
		fmt.Sprintf(`basename "$(readlink -f /sys/class/net/%s/device/virtfn0)"`, pf))
	if err != nil {
		return "", fmt.Errorf("resolving the PCI address of VF0 of %s: %w", pf, err)
	}
	return strings.TrimSpace(out), nil
}

// vf1Netdev returns the kernel interface name of VF1, or "" when the router
// already moved it into its network namespace. It must be read before the
// Underlay is created.
func vf1Netdev(nodeExec executor.Executor, pf string) (string, error) {
	out, err := nodeExec.Exec("bash", "-c",
		fmt.Sprintf(`ls /sys/class/net/%s/device/virtfn1/net 2>/dev/null || true`, pf))
	if err != nil {
		return "", fmt.Errorf("listing the netdev of VF1 of %s: %w", pf, err)
	}
	return strings.TrimSpace(out), nil
}

// uverbsDevices lists the /dev/infiniband uverbs devices visible to an
// executor. The grout container only sees the ones that existed when it
// started, so its list must cover the host's. The grout image has no bash,
// hence sh.
func uverbsDevices(exec executor.Executor) ([]string, error) {
	out, err := exec.Exec("sh", "-c", `ls /dev/infiniband 2>/dev/null | grep '^uverbs' | sort || true`)
	if err != nil {
		return nil, fmt.Errorf("listing the uverbs devices: %w", err)
	}
	var devices []string
	for line := range strings.Lines(strings.TrimSpace(out)) {
		if device := strings.TrimRight(line, "\n"); device != "" {
			devices = append(devices, device)
		}
	}
	return devices, nil
}

// ensureRoutersSeeVFs restarts the routers whose grout container misses
// uverbs devices that appeared after it started: without them, binding the
// mlx5 VFs created later fails with ENOMEM. It returns the current routers.
func ensureRoutersSeeVFs(cs clientset.Interface, routers openperouter.Routers) (openperouter.Routers, error) {
	blind, err := blindRouters(cs, routers)
	if err != nil {
		return nil, err
	}
	if len(blind) == 0 {
		return routers, nil
	}
	for pod, missing := range blind {
		ginkgo.GinkgoWriter.Printf("restarting the routers: the grout container of %s is missing %v\n", pod, missing)
	}
	oldPods, err := k8s.DeletePodsByLabel(cs, openperouter.Namespace, "app=router")
	if err != nil {
		return nil, fmt.Errorf("deleting the router pods: %w", err)
	}
	if err := k8s.WaitPodsRolled(cs, openperouter.Namespace, "app=router", oldPods); err != nil {
		return nil, fmt.Errorf("waiting for the router pods to roll: %w", err)
	}
	refreshed, err := openperouter.Get(cs, false)
	if err != nil {
		return nil, err
	}
	blind, err = blindRouters(cs, refreshed)
	if err != nil {
		return nil, err
	}
	if len(blind) > 0 {
		return nil, fmt.Errorf("the grout containers still do not see all the uverbs devices: %v",
			slices.Sorted(maps.Keys(blind)))
	}
	return refreshed, nil
}

// blindRouters returns the router pods whose grout container is missing
// uverbs devices present on the node, keyed by pod name.
func blindRouters(cs clientset.Interface, routers openperouter.Routers) (map[string][]string, error) {
	res := map[string][]string{}
	for router := range routers.GetExecutors() {
		host, err := uverbsDevices(executor.ForNode(router.NodeName()))
		if err != nil {
			return nil, err
		}
		grout, err := uverbsDevices(executor.ForPod(openperouter.Namespace, router.Name(), "grout"))
		if err != nil {
			return nil, err
		}
		if missing := missingDevices(host, grout); len(missing) > 0 {
			res[router.Name()] = missing
		}
	}
	return res, nil
}

func missingDevices(wanted, present []string) []string {
	var missing []string
	for _, device := range wanted {
		if !slices.Contains(present, device) {
			missing = append(missing, device)
		}
	}
	return missing
}
