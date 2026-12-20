package main

import (
	"context"
	"io"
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

func ownerPod(name string, uid types.UID, kind, owner string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "seedbox", UID: uid,
			OwnerReferences: []metav1.OwnerReference{{Kind: kind, Name: owner}},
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
		ownerPod("qui-0", "old-qui", "StatefulSet", "qui"),
		ownerPod("sonarr-0", "old-sonarr", "StatefulSet", "sonarr"),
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
			if err := cs.Tracker().Add(ownerPod("qui-0", "new-qui", "StatefulSet", "qui")); err != nil {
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
			var rolled []string
			a := hostCAStep{
				out: &say.Plain{W: io.Discard},
				applyAnchor: func(context.Context, release.AnchorPlan) (platform.HostCAResult, error) {
					return tc.res, nil
				},
				rollout: func(_ context.Context, namespace string, _ say.Reporter) error {
					rolled = append(rolled, namespace)
					return nil
				},
			}
			if err := a.Ensure(context.Background(), release.AnchorPlan{Namespace: "seedbox", Domain: "box.example.test"}); err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			if tc.roll && (len(rolled) != 1 || rolled[0] != "seedbox") {
				t.Fatalf("rolled = %v, want the seedbox pods", rolled)
			}
			if !tc.roll && len(rolled) != 0 {
				t.Fatalf("rolled = %v, want no rollout", rolled)
			}
		})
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
