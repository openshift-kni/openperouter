// SPDX-License-Identifier:Apache-2.0

// Package sriov gives access to the SR-IOV network operator and to the VFs it
// creates.
package sriov

import (
	"context"
	"fmt"

	nadv1 "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	sriovv1 "github.com/k8snetworkplumbingwg/sriov-network-operator/api/v1"
	"github.com/onsi/ginkgo/v2"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	clientset "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// Namespace is where the SR-IOV network operator runs.
var Namespace = "openshift-sriov-network-operator"

// NewClient returns a client for the resources of the operator and for the
// NetworkAttachmentDefinitions it creates.
func NewClient(config *rest.Config) (client.Client, error) {
	scheme := runtime.NewScheme()
	if err := sriovv1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("registering the SR-IOV operator types: %w", err)
	}
	if err := nadv1.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("registering the NetworkAttachmentDefinition types: %w", err)
	}
	return client.New(config, client.Options{Scheme: scheme})
}

// OperatorInstalled returns an error when the operator is not running. Its API
// alone proves nothing: the CRDs outlive the operator when it is removed.
func OperatorInstalled(cs clientset.Interface) error {
	if err := k8s.DeploymentRolledOut(cs, Namespace, "sriov-network-operator"); err != nil {
		return fmt.Errorf("the SR-IOV network operator must be installed in %s: %w", Namespace, err)
	}
	return nil
}

// WithVF makes the pod request one of the VFs pooled as resourceName. The
// device plugin hands out the VF, so the pod must go through the scheduler:
// select the node with a node selector, not with k8s.OnNode.
func WithVF(resourceName string) k8s.PodModifier {
	oneVF := corev1.ResourceList{
		corev1.ResourceName("openshift.io/" + resourceName): resource.MustParse("1"),
	}
	return func(pod *corev1.Pod) {
		pod.Spec.Containers[0].Resources = corev1.ResourceRequirements{Requests: oneVF, Limits: oneVF}
	}
}

// Dump writes the policies, networks and node states of the operator to the
// GinkgoWriter.
func Dump(cli client.Client) {
	for _, list := range []client.ObjectList{
		&sriovv1.SriovNetworkNodePolicyList{},
		&sriovv1.SriovNetworkList{},
		&sriovv1.SriovNetworkNodeStateList{},
	} {
		if err := cli.List(context.Background(), list, client.InNamespace(Namespace)); err != nil {
			ginkgo.GinkgoWriter.Printf("dumping the SR-IOV state: listing %T: %v\n", list, err)
			continue
		}
		dump, err := yaml.Marshal(list)
		if err != nil {
			ginkgo.GinkgoWriter.Printf("dumping the SR-IOV state: marshaling %T: %v\n", list, err)
			continue
		}
		ginkgo.GinkgoWriter.Printf("======== %T\n%s\n", list, dump)
	}
}
