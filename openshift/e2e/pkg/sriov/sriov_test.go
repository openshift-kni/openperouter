// SPDX-License-Identifier:Apache-2.0

package sriov

import (
	"fmt"
	"testing"

	sriovv1 "github.com/k8snetworkplumbingwg/sriov-network-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestStable(t *testing.T) {
	tests := []struct {
		name          string
		syncStatuses  []string
		ready         corev1.ConditionStatus
		unschedulable bool
		wantErr       string
	}{
		{
			name:         "all nodes synced, ready and schedulable",
			syncStatuses: []string{"Succeeded", "Succeeded"},
			ready:        corev1.ConditionTrue,
		},
		{
			name:    "no node states",
			wantErr: "the SR-IOV operator has no node states",
		},
		{
			name:         "second node in progress",
			syncStatuses: []string{"Succeeded", "InProgress"},
			ready:        corev1.ConditionTrue,
			wantErr:      `node node-1: SR-IOV sync status is "InProgress", last error ""`,
		},
		{
			name:         "node rebooting",
			syncStatuses: []string{"Succeeded"},
			ready:        corev1.ConditionUnknown,
			wantErr:      "node node-0 is not ready",
		},
		{
			name:          "node still cordoned",
			syncStatuses:  []string{"Succeeded"},
			ready:         corev1.ConditionTrue,
			unschedulable: true,
			wantErr:       "node node-0 is cordoned",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := sriovv1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			states := fake.NewClientBuilder().WithScheme(scheme)
			nodes := k8sfake.NewClientset()
			for i, syncStatus := range tt.syncStatuses {
				name := fmt.Sprintf("node-%d", i)
				states.WithObjects(&sriovv1.SriovNetworkNodeState{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: Namespace},
					Status:     sriovv1.SriovNetworkNodeStateStatus{SyncStatus: syncStatus},
				})
				if err := nodes.Tracker().Add(&corev1.Node{
					ObjectMeta: metav1.ObjectMeta{Name: name},
					Spec:       corev1.NodeSpec{Unschedulable: tt.unschedulable},
					Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
						{Type: corev1.NodeReady, Status: tt.ready},
					}},
				}); err != nil {
					t.Fatal(err)
				}
			}

			got := ""
			if err := Stable(nodes, states.Build()); err != nil {
				got = err.Error()
			}
			if got != tt.wantErr {
				t.Errorf("Stable() = %q, want %q", got, tt.wantErr)
			}
		})
	}
}
