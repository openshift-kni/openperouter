// SPDX-License-Identifier:Apache-2.0

package sriov_e2e

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/onsi/ginkgo/v2"
	"github.com/openperouter/openperouter/e2etests/pkg/executor"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"
)

// The SR-IOV operator API is driven as unstructured objects: importing its Go
// types would drag about 35 indirect dependencies into the module.
var (
	sriovGroupVersion = schema.GroupVersion{Group: "sriovnetwork.openshift.io", Version: "v1"}
	nodePolicyGVR     = sriovGroupVersion.WithResource("sriovnetworknodepolicies")
	sriovNetworkGVR   = sriovGroupVersion.WithResource("sriovnetworks")
	nodeStateGVR      = sriovGroupVersion.WithResource("sriovnetworknodestates")
	nadGVR            = schema.GroupVersionResource{
		Group:    "k8s.cni.cncf.io",
		Version:  "v1",
		Resource: "network-attachment-definitions",
	}
)

// createNodePolicy creates one SriovNetworkNodePolicy for a node. The policy
// covers VF2-3 only: VF0 (trunk) and VF1 (underlay) belong to grout, and when
// a netdevice policy covers a VF that grout bound, the SR-IOV daemon takes
// the VF back.
func createNodePolicy(cli dynamic.Interface, namespace, name, hostname, pf string) error {
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sriovGroupVersion.String(),
		"kind":       "SriovNetworkNodePolicy",
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"spec": map[string]any{
			"resourceName": resourceName,
			"nodeSelector": map[string]any{"kubernetes.io/hostname": hostname},
			"numVfs":       numVFs,
			"nicSelector":  map[string]any{"pfNames": []any{fmt.Sprintf("%s#2-%d", pf, numVFs-1)}},
			"deviceType":   "netdevice",
			"isRdma":       false,
		},
	}}
	_, err := cli.Resource(nodePolicyGVR).Namespace(namespace).
		Create(context.Background(), policy, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("creating the SriovNetworkNodePolicy %s: %w", name, err)
	}
	return nil
}

// createSriovNetwork creates the network the test pods attach to: VF2-3 of
// the chosen PFs, VLAN-tagged, with the pod MTU lowered to 1450 so VXLAN fits
// in the 1500 MTU of the physical link.
func createSriovNetwork(cli dynamic.Interface, namespace, podNamespace string) error {
	network := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sriovGroupVersion.String(),
		"kind":       "SriovNetwork",
		"metadata":   map[string]any{"name": resourceName, "namespace": namespace},
		"spec": map[string]any{
			"networkNamespace": podNamespace,
			"resourceName":     resourceName,
			"vlan":             vlan,
			"capabilities":     `{"ips": true}`,
			"ipam":             `{"type": "static"}`,
			"metaPlugins":      fmt.Sprintf(`{"type": "tuning", "mtu": %d}`, podMTU),
		},
	}}
	_, err := cli.Resource(sriovNetworkGVR).Namespace(namespace).
		Create(context.Background(), network, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("creating the SriovNetwork %s: %w", resourceName, err)
	}
	return nil
}

func deleteResource(cli dynamic.Interface, gvr schema.GroupVersionResource, namespace, name string) error {
	err := cli.Resource(gvr).Namespace(namespace).Delete(context.Background(), name, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("deleting the %s %s: %w", gvr.Resource, name, err)
	}
	return nil
}

// nodeStateVFCount returns how many VFs the SR-IOV daemon configured on the
// given PF of a node.
func nodeStateVFCount(cli dynamic.Interface, namespace, node, pf string) (int64, error) {
	state, err := cli.Resource(nodeStateGVR).Namespace(namespace).
		Get(context.Background(), node, metav1.GetOptions{})
	if err != nil {
		return 0, fmt.Errorf("reading the SriovNetworkNodeState of node %s: %w", node, err)
	}
	interfaces, found, err := unstructured.NestedSlice(state.Object, "status", "interfaces")
	if err != nil || !found {
		return 0, fmt.Errorf("the SriovNetworkNodeState of node %s has no status.interfaces: %v", node, err)
	}
	for _, i := range interfaces {
		iface, ok := i.(map[string]any)
		if !ok {
			continue
		}
		if iface["name"] != pf {
			continue
		}
		count, ok := iface["numVfs"].(int64)
		if !ok {
			return 0, fmt.Errorf("interface %s of node %s has no numeric numVfs", pf, node)
		}
		return count, nil
	}
	return 0, fmt.Errorf("the SriovNetworkNodeState of node %s has no interface %s", node, pf)
}

func nodeStateSyncStatus(cli dynamic.Interface, namespace, node string) (string, error) {
	state, err := cli.Resource(nodeStateGVR).Namespace(namespace).
		Get(context.Background(), node, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading the SriovNetworkNodeState of node %s: %w", node, err)
	}
	sync, found, err := unstructured.NestedString(state.Object, "status", "syncStatus")
	if err != nil || !found {
		return "", fmt.Errorf("the SriovNetworkNodeState of node %s has no status.syncStatus: %v", node, err)
	}
	return sync, nil
}

func nadExists(cli dynamic.Interface, namespace, name string) error {
	_, err := cli.Resource(nadGVR).Namespace(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading the NetworkAttachmentDefinition %s: %w", name, err)
	}
	return nil
}

// prepareGroutVfs configures the PF side of VF0 and the address of VF1: no
// operator does it. vf1Dev must be read before the Underlay is created,
// because the router then moves the netdev into its network namespace.
func prepareGroutVfs(nodeExec executor.Executor, pf, underlayIP, vf1Dev string) error {
	if vf1Dev == "" {
		return fmt.Errorf("VF1 of %s has no netdev on the host", pf)
	}
	if err := runHostCmd(nodeExec, "ip", "link", "set", pf, "vf", "0", "vlan", "0",
		"spoofchk", "off", "trust", "on"); err != nil {
		return err
	}
	if err := runHostCmd(nodeExec, "ip", "link", "set", pf, "vf", "1", "vlan", "0"); err != nil {
		return err
	}
	// NetworkManager would fight over the device the router is about to own.
	if _, err := nodeExec.Exec("nmcli", "device", "set", vf1Dev, "managed", "no"); err != nil {
		ginkgo.GinkgoWriter.Printf("nmcli could not release %s: %v\n", vf1Dev, err)
	}
	if err := runHostCmd(nodeExec, "ip", "addr", "replace", underlayIP+"/24", "dev", vf1Dev); err != nil {
		return err
	}
	return runHostCmd(nodeExec, "ip", "link", "set", vf1Dev, "up")
}

func runHostCmd(nodeExec executor.Executor, cmd string, args ...string) error {
	out, err := nodeExec.Exec(cmd, args...)
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", cmd, strings.Join(args, " "), err, out)
	}
	return nil
}

// vfsBackOnHost reports whether grout released VF0 and VF1: either the VFs
// are gone entirely, or both netdevs are back on the host. The script exits
// nonzero while they are still gone; that is a "not yet", not an error.
func vfsBackOnHost(nodeExec executor.Executor, pf string) bool {
	_, err := nodeExec.Exec("bash", "-c", fmt.Sprintf(`
numvfs=$(cat /sys/class/net/%[1]s/device/sriov_numvfs 2>/dev/null || echo 0)
[ "$numvfs" = 0 ] && exit 0
[ -n "$(ls /sys/class/net/%[1]s/device/virtfn0/net 2>/dev/null)" ] || exit 1
[ -n "$(ls /sys/class/net/%[1]s/device/virtfn1/net 2>/dev/null)" ] || exit 1
`, pf))
	return err == nil
}

func numVFsOnPF(nodeExec executor.Executor, pf string) (int, error) {
	out, err := nodeExec.Exec("bash", "-c",
		fmt.Sprintf(`cat /sys/class/net/%s/device/sriov_numvfs 2>/dev/null`, pf))
	if err != nil {
		return 0, fmt.Errorf("reading sriov_numvfs of %s: %w", pf, err)
	}
	count, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("parsing sriov_numvfs of %s: %w", pf, err)
	}
	return count, nil
}

// dumpSriovState writes the SR-IOV objects to the GinkgoWriter when a spec
// fails.
func dumpSriovState(cli dynamic.Interface, namespace string) {
	if !ginkgo.CurrentSpecReport().Failed() {
		return
	}
	lists := []struct {
		desc string
		gvr  schema.GroupVersionResource
	}{
		{"SriovNetworkNodePolicies", nodePolicyGVR},
		{"SriovNetworks", sriovNetworkGVR},
		{"SriovNetworkNodeStates", nodeStateGVR},
	}
	for _, l := range lists {
		list, err := cli.Resource(l.gvr).Namespace(namespace).List(context.Background(), metav1.ListOptions{})
		if err != nil {
			ginkgo.GinkgoWriter.Printf("dumpSriovState: listing %s failed: %v\n", l.desc, err)
			continue
		}
		out, err := yaml.Marshal(list.Items)
		if err != nil {
			ginkgo.GinkgoWriter.Printf("dumpSriovState: marshaling %s failed: %v\n", l.desc, err)
			continue
		}
		ginkgo.GinkgoWriter.Printf("======== %s\n%s\n", l.desc, out)
	}
}
