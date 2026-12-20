package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

func hostCAStatefulSet(name string, mountsHostCA bool) *appsv1.StatefulSet {
	volumes := []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	if mountsHostCA {
		volumes = append(volumes, corev1.Volume{Name: "host-ca", VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "s5n-host-ca"}},
		}})
	}
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "seedbox"},
		Spec:       appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Volumes: volumes}}},
	}
}

func ownerPod(name string, uid types.UID, owner string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "seedbox", UID: uid,
			OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: owner}},
		},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
}

func TestRestartHostCAWorkloadsRollsOnlyPodsMountingTheAnchor(t *testing.T) {
	cs := k8sfake.NewClientset(
		hostCAStatefulSet("qui", true),
		hostCAStatefulSet("sonarr", false),
		ownerPod("qui-0", "old-qui", "qui"),
		ownerPod("sonarr-0", "old-sonarr", "sonarr"),
	)
	var deleted []string
	cs.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		del := action.(k8stesting.DeleteAction)
		deleted = append(deleted, del.GetName())
		// StatefulSet controller recreation: the same pod returns with a new UID.
		if del.GetName() == "qui-0" {
			if err := cs.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "seedbox", "qui-0"); err != nil {
				return true, nil, err
			}
			if err := cs.Tracker().Add(ownerPod("qui-0", "new-qui", "qui")); err != nil {
				return true, nil, err
			}
		}
		return true, nil, nil
	})
	if err := restartHostCAWorkloads(context.Background(), cs, "seedbox", &say.Plain{W: io.Discard}); err != nil {
		t.Fatalf("restartHostCAWorkloads: %v", err)
	}
	if len(deleted) != 1 || deleted[0] != "qui-0" {
		t.Fatalf("deleted pods = %v, want only qui-0", deleted)
	}
	if _, err := cs.CoreV1().Pods("seedbox").Get(context.Background(), "sonarr-0", metav1.GetOptions{}); err != nil {
		t.Fatalf("sonarr-0 was touched: %v", err)
	}
}

func TestHostCAEnsureRollsPodsOnlyWhenTheAnchorChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  platform.HostCAResult
		roll bool
	}{
		{"unchanged", platform.HostCAResult{Namespace: "seedbox"}, false},
		{"written", platform.HostCAResult{Namespace: "seedbox", Wrote: true}, true},
		{"replaced", platform.HostCAResult{Namespace: "seedbox", Wrote: true, Source: "root"}, true},
		{"removed", platform.HostCAResult{Namespace: "seedbox", Wrote: true, Removed: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			a := hostCAStep{
				out: &say.Plain{W: io.Discard},
				applyAnchor: func(context.Context, release.AnchorPlan) (platform.HostCAResult, error) {
					events = append(events, "anchor")
					return tc.res, nil
				},
				rollout: func(_ context.Context, namespace string, _ say.Reporter) error {
					events = append(events, "rollout:"+namespace)
					return nil
				},
			}
			if err := a.Ensure(context.Background(), release.AnchorPlan{Namespace: "seedbox", Domain: "box.example.test"}); err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			if tc.roll {
				if got := strings.Join(events, ","); got != "anchor,rollout:seedbox" {
					t.Fatalf("events = %s, want the anchor written before the pod rollout", got)
				}
				return
			}
			if got := strings.Join(events, ","); got != "anchor" {
				t.Fatalf("events = %s, want no rollout", got)
			}
		})
	}
}

// A stuck replacement names its pod and the init container holding it, and the
// wait is bounded and announced instead of silently polling the health budget.
func TestRestartHostCAWorkloadsReportsTheStuckPodAndInitContainer(t *testing.T) {
	cs := k8sfake.NewClientset(
		hostCAStatefulSet("filebrowser", true),
		ownerPod("filebrowser-0", "old-filebrowser", "filebrowser"),
	)
	cs.PrependReactor("delete", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		del := action.(k8stesting.DeleteAction)
		if del.GetName() != "filebrowser-0" {
			return true, nil, nil
		}
		if err := cs.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "seedbox", "filebrowser-0"); err != nil {
			return true, nil, err
		}
		stuck := ownerPod("filebrowser-0", "new-filebrowser", "filebrowser")
		stuck.Status = corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{{
				Name:  "wait-for-login",
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		}
		if err := cs.Tracker().Add(stuck); err != nil {
			return true, nil, err
		}
		return true, nil, nil
	})
	var out strings.Builder
	err := restartHostCAWorkloadsFor(context.Background(), cs, "seedbox", &say.Plain{W: &out, Err: &out}, 40*time.Millisecond, 5*time.Millisecond)
	if err == nil {
		t.Fatal("restartHostCAWorkloads succeeded with a replacement stuck in wait-for-login")
	}
	for _, want := range []string{"statefulset/filebrowser", "filebrowser-0", "init container wait-for-login is running", "after 40ms"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	for _, want := range []string{"waiting up to 40ms", "filebrowser"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("wait output = %q, want it to contain %q", out.String(), want)
		}
	}
}

// A terminating pod keeps its workload in the wait and its UID in the count,
// as the host-CA rollout did before sharing the helper; it is not deleted
// again, and a workload with only a terminating pod still waits for its
// replacement.
func TestRestartHostCAWorkloadsKeepsATerminatingPodInTheWait(t *testing.T) {
	terminating := ownerPod("filebrowser-0", "old-filebrowser", "filebrowser")
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	cs := k8sfake.NewClientset(hostCAStatefulSet("filebrowser", true), terminating)
	var out strings.Builder
	err := restartHostCAWorkloadsFor(context.Background(), cs, "seedbox", &say.Plain{W: &out, Err: &out}, 40*time.Millisecond, 5*time.Millisecond)
	if err == nil {
		t.Fatal("restartHostCAWorkloads returned with only a terminating pod and no replacement")
	}
	for _, want := range []string{"statefulset/filebrowser", "after 40ms"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to contain %q", err, want)
		}
	}
	if !strings.Contains(out.String(), "filebrowser") {
		t.Errorf("wait output = %q, want the terminating pod's workload named", out.String())
	}
}

// Removing the anchor is not a rollout: a pod that waits for the login over a
// private ACME root would never become Ready once that root is gone, and box
// would poll restarts for the whole health budget before the caller returned.
func TestHostCAEnsureDoesNotWaitOnARemovedAnchor(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var rolled bool
	a := hostCAStep{
		out: &say.Plain{W: io.Discard},
		applyAnchor: func(context.Context, release.AnchorPlan) (platform.HostCAResult, error) {
			return platform.HostCAResult{Namespace: "seedbox", Wrote: true, Removed: true}, nil
		},
		rollout: func(ctx context.Context, _ string, _ say.Reporter) error {
			rolled = true
			<-ctx.Done()
			return ctx.Err()
		},
	}
	if err := a.Ensure(ctx, release.AnchorPlan{Namespace: "seedbox", Domain: "box.example.test"}); err != nil {
		t.Fatalf("Ensure waited on a removed anchor: %v", err)
	}
	if rolled {
		t.Fatal("removing the anchor rolled pods")
	}
}
