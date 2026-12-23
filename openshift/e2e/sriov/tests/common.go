// SPDX-License-Identifier:Apache-2.0

package tests

import (
	"fmt"

	"github.com/onsi/ginkgo/v2"
	"github.com/openperouter/openperouter/e2etests/pkg/config"
	"github.com/openperouter/openperouter/e2etests/pkg/k8s"
	"github.com/openperouter/openperouter/e2etests/pkg/triage"
	"github.com/openshift-kni/openperouter/openshift/e2e/pkg/sriov"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	clientset "k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	Updater     *config.Updater
	SriovClient client.Client
	ReportPath  string
	NICPair     string
)

const Established = true

// CleanAll deletes all the openperouter resources. The cluster has no FRR-K8s,
// so the updater fails on the FRRConfigurations, which it deletes last.
func CleanAll() error {
	err := Updater.CleanAll()
	if apimeta.IsNoMatchError(err) {
		return nil
	}
	return err
}

// RecreateNamespace creates an empty namespace, deleting first the one that an
// interrupted run left behind: its pods would clash with the new ones.
func RecreateNamespace(cs clientset.Interface, name string) error {
	if err := k8s.DeleteNamespace(cs, name); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting the leftover namespace: %w", err)
	}
	_, err := k8s.CreateNamespace(cs, name)
	return err
}

func dumpIfFails(cs clientset.Interface, additionalNamespaces ...string) {
	if !ginkgo.CurrentSpecReport().Failed() {
		return
	}
	triage.DumpIfFails(cs, triage.Config{
		ReportPath:           ReportPath,
		GroutMode:            true,
		AdditionalNamespaces: additionalNamespaces,
		CollectNodePCIInfo:   true,
	})
	sriov.Dump(SriovClient)
}
