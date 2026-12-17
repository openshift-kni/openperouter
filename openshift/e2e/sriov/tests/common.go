// SPDX-License-Identifier:Apache-2.0

package tests

import (
	"github.com/onsi/ginkgo/v2"
	"github.com/openperouter/openperouter/e2etests/pkg/config"
	"github.com/openperouter/openperouter/e2etests/pkg/triage"
	"github.com/openshift-kni/openperouter/openshift/e2e/pkg/sriov"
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
