package k8sdriver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// A Pending pod that hasn't been scheduled has no ContainerStatuses. It must
// still come back with containers (from the spec) and never as JSON null, or
// the project page's runtime panel crashes on containers.map (#2).
func TestProjectPodsPendingPod(t *testing.T) {
	pending := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-new", Namespace: "proj-demo"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}, {Name: "litestream"}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable",
		}}},
	}
	d := &Deployer{cs: fake.NewSimpleClientset(pending)}

	pods, err := d.ProjectPods(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(pods) != 1 {
		t.Fatalf("got %d pods, want 1", len(pods))
	}
	b, err := json.Marshal(pods[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"containers":null`) {
		t.Fatalf("containers serialised as null: %s", b)
	}
	got := pods[0].Containers
	if len(got) != 2 || got[0].Name != "app" || got[1].Name != "litestream" {
		t.Fatalf("containers = %+v, want app and litestream from the spec", got)
	}
	for _, c := range got {
		if c.State != "pending" || c.Ready {
			t.Errorf("container %s: state %q ready %v, want pending / not ready", c.Name, c.State, c.Ready)
		}
	}
}
