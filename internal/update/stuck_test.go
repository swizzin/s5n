package update

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

// A StatefulSet never replaces a pod the runtime refused, so a corrected template
// alone leaves it down. Only that pod is deleted: one that ran may hold a database.
func TestReplaceStuckDeletesOnlyRefusedPodsOnAnOldRevision(t *testing.T) {
	refused := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CreateContainerError"}}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	for name, tc := range map[string]struct {
		revision   string
		generation int64
		init, main corev1.ContainerState
		deleted    bool
	}{
		"refused on the old revision":        {revision: "old", generation: 1, main: refused, deleted: true},
		"refused in an init container":       {revision: "old", generation: 1, init: refused, deleted: true},
		"refused on the new revision":        {revision: "new", generation: 1, main: refused},
		"running on the old revision":        {revision: "old", generation: 1, main: running},
		"one container refused, one running": {revision: "old", generation: 1, init: running, main: refused},
		"crashlooping on the old revision": {revision: "old", generation: 1,
			main: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}},
		"the new template is not observed yet": {revision: "old", generation: 2, main: refused},
	} {
		t.Run(name, func(t *testing.T) {
			set := appSet("sonarr", "sonarr", 1, "x:1")
			set.UID, set.Generation = "set", tc.generation
			set.Status = appsv1.StatefulSetStatus{ObservedGeneration: 1, UpdateRevision: "new"}
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: "sonarr-0", Namespace: "testbox", UID: "pod",
					Labels: map[string]string{instanceLabel: "s5n", appsv1.ControllerRevisionHashLabelKey: tc.revision},
					OwnerReferences: []metav1.OwnerReference{
						*metav1.NewControllerRef(set, appsv1.SchemeGroupVersion.WithKind("StatefulSet")),
					},
				},
				Status: corev1.PodStatus{
					InitContainerStatuses: []corev1.ContainerStatus{{State: tc.init}},
					ContainerStatuses:     []corev1.ContainerStatus{{State: tc.main}},
				},
			}
			w := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(set, pod))
			if err := w.ReplaceStuck(context.Background()); err != nil {
				t.Fatal(err)
			}
			left, err := w.pods(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if deleted := len(left) == 0; deleted != tc.deleted {
				t.Fatalf("deleted = %v, want %v", deleted, tc.deleted)
			}
		})
	}
}
