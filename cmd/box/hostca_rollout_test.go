package main

import (
	"context"
	"io"
	"testing"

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

func TestHostCAEnsureRollsPodsOnlyWhenTheAnchorChanged(t *testing.T) {
	for _, wrote := range []bool{false, true} {
		var rolled []string
		a := hostCAStep{
			out: &say.Plain{W: io.Discard},
			applyAnchor: func(context.Context, release.AnchorPlan) (platform.HostCAResult, error) {
				return platform.HostCAResult{Namespace: "seedbox", Wrote: wrote}, nil
			},
			rollout: func(_ context.Context, namespace string, _ say.Reporter) error {
				rolled = append(rolled, namespace)
				return nil
			},
		}
		if err := a.Ensure(context.Background(), release.AnchorPlan{Namespace: "seedbox", Domain: "box.example.test"}); err != nil {
			t.Fatalf("Ensure(wrote=%v): %v", wrote, err)
		}
		if wrote && (len(rolled) != 1 || rolled[0] != "seedbox") {
			t.Fatalf("wrote=%v rolled = %v, want the seedbox pods", wrote, rolled)
		}
		if !wrote && len(rolled) != 0 {
			t.Fatalf("no anchor write rolled pods: %v", rolled)
		}
	}
}
