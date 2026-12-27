package main

import (
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/update"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func TestStatusReportsWorkloadBoxStoppedForCopy(t *testing.T) {
	const namespace, release, app = "testbox", "s5n", "sonarr"
	for _, c := range []struct {
		name      string
		mark      string
		restoring string
		replicas  int32
		wantCode  int
		wantFact  string
	}{
		{name: "manually stopped", wantFact: "scaled to zero"},
		{name: "box stopped for copy", mark: "9", wantCode: 1, wantFact: "stopped: the update didn't finish"},
		{name: "box stopped for a rollback", restoring: "9 0.4.0-0.5.0-20260102T030405Z rollback", wantCode: 1, wantFact: "stopped: the rollback didn't finish"},
		{name: "stale rollback", restoring: "8 0.4.0-0.5.0-20260102T030405Z rollback", wantFact: "scaled to zero"},
		{name: "stale generation", mark: "8", wantFact: "scaled to zero"},
		{name: "future generation", mark: "10", wantFact: "scaled to zero"},
		{name: "malformed generation", mark: "invalid", wantFact: "scaled to zero"},
		{name: "running with mark", mark: "9", replicas: 1, wantFact: "ready"},
	} {
		t.Run(c.name, func(t *testing.T) {
			labels := map[string]string{"app.kubernetes.io/instance": release, "app.kubernetes.io/name": app}
			set := &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: app, Namespace: namespace, Generation: 9, Labels: labels},
				Spec:       appsv1.StatefulSetSpec{Replicas: &c.replicas},
			}
			if c.mark != "" {
				set.Annotations = map[string]string{"box.s5n/stopped-to-copy": c.mark}
			}
			if c.restoring != "" {
				set.Annotations = map[string]string{"box.s5n/restoring": c.restoring}
			}
			objects := []runtime.Object{set}
			if c.replicas > 0 {
				objects = append(objects, &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Name: app + "-0", Namespace: namespace, Labels: labels},
					Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
						{Type: corev1.PodReady, Status: corev1.ConditionTrue},
					}},
				})
			}
			client := fake.NewClientset(objects...)
			apps, err := update.NewWorkloadsFor(namespace, release, client).Instances(t.Context())
			if err != nil || len(apps) != 1 {
				t.Fatalf("Instances() = %v, %v; want one workload", apps, err)
			}
			f := statusTest()
			f.Apps = apps
			screen := statusScreenText(f)
			if !strings.Contains(screen, c.wantFact) || statusCode(f) != c.wantCode {
				t.Fatalf("status code %d, want %d with %q:\n%s", statusCode(f), c.wantCode, c.wantFact, screen)
			}
			if got := strings.Contains(screen, "$ sudo box apply"); got != (c.wantCode == 1) {
				t.Errorf("recovery command shown = %v:\n%s", got, screen)
			}
			if got := strings.Contains(screen, "● 1 problem"); got != (c.wantCode == 1) {
				t.Errorf("problem summary shown = %v:\n%s", got, screen)
			}
			for _, action := range client.Actions() {
				if action.GetVerb() != "list" {
					t.Fatalf("status must be read-only, got %v", action)
				}
			}
		})
	}
}

func TestStatusShowsAnAppBoxIsUpdating(t *testing.T) {
	f := statusTest()
	f.Apps = []update.Instance{{App: "sonarr", Name: "sonarr", Ready: true, Scaled: true, StoppedToCopy: true, Updating: true}}
	screen := statusScreenText(f)
	if statusCode(f) != 0 || !strings.Contains(screen, "updating") || strings.Contains(screen, "box apply") {
		t.Errorf("status = %d, want 0:\n%s", statusCode(f), screen)
	}
}
