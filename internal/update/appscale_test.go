package update

// appscale_test.go is the read-and-prove half of a scale: the replicas and image an app
// asks for, its pods, and the dry run that refuses before anything stops.

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/swizzin/s5n/internal/snapshot"
)

// appSet is one StatefulSet of an app, with the image its app container asks for.
func appSet(name, app string, replicas int32, image string) *appsv1.StatefulSet {
	count := replicas
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "testbox",
			Labels:    map[string]string{instanceLabel: "s5n", nameLabel: name},
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &count,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
					instanceLabel: "s5n", nameLabel: name, appLabel: app,
				}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: app, Image: image}}},
			},
		},
	}
}

func scaleReactor(t *testing.T, cs *k8sfake.Clientset) *[]metav1.UpdateOptions {
	t.Helper()
	updates := &[]metav1.UpdateOptions{}
	cs.PrependReactor("get", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "scale" {
			return false, nil, nil
		}
		named := action.(interface{ GetName() string })
		obj, err := cs.Tracker().Get(appsv1.SchemeGroupVersion.WithResource("statefulsets"), "testbox", named.GetName())
		if err != nil {
			return true, nil, err
		}
		set := obj.(*appsv1.StatefulSet)
		replicas := int32(1)
		if set.Spec.Replicas != nil {
			replicas = *set.Spec.Replicas
		}
		return true, &autoscalingv1.Scale{
			ObjectMeta: metav1.ObjectMeta{Name: set.Name, Namespace: set.Namespace},
			Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
		}, nil
	})
	cs.PrependReactor("update", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		update := action.(k8stesting.UpdateAction)
		if update.GetSubresource() != "scale" {
			return false, nil, nil
		}
		impl := action.(k8stesting.UpdateActionImpl)
		*updates = append(*updates, impl.GetUpdateOptions())
		// The API server's dry run changes nothing, so neither does the fake.
		return true, update.GetObject(), nil
	})
	return updates
}

// Every instance counts, and the app's image is the libtorrent line a preset reads.
func TestWorkloadReadsReplicasAndImage(t *testing.T) {
	one, zero := int32(1), int32(0)
	sets := []runtime.Object{
		appSet("qbittorrent", "qbittorrent", one, "ghcr.io/example/qbittorrent:5.3.1-lt2.1"),
		appSet("qbittorrent-2", "qbittorrent", zero, "ghcr.io/example/qbittorrent:5.3.1-lt2.1"),
		appSet("sonarr", "sonarr", one, "ghcr.io/example/sonarr:4"),
	}
	w := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(sets...))
	got, err := w.Workload(context.Background(), "qbittorrent")
	if err != nil {
		t.Fatalf("Workload: %v", err)
	}
	if got.Replicas != 1 {
		t.Errorf("replicas = %d, want 1 across both instances", got.Replicas)
	}
	if got.Image.Tag != "5.3.1-lt2.1" || got.Image.Repository != "ghcr.io/example/qbittorrent" {
		t.Errorf("image = %+v, want the container's own reference", got.Image)
	}
}

func TestWorkloadRefusesAnAppWithNoStatefulSet(t *testing.T) {
	w := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(appSet("sonarr", "sonarr", 1, "x:1")))
	_, err := w.Workload(context.Background(), "qbittorrent")
	if err == nil {
		t.Fatal("an app with no StatefulSet was read as a workload")
	}
	if !strings.Contains(err.Error(), "box apply") {
		t.Errorf("the refusal does not say what to do: %v", err)
	}
}

// The dry run is the API server's: every scale update asks for it, so a refused scale has
// stopped nothing.
func TestDryRunScaleAsksTheServer(t *testing.T) {
	cs := k8sfake.NewClientset(appSet("qbittorrent", "qbittorrent", 1, "x:1"))
	updates := scaleReactor(t, cs)
	w := NewWorkloadsFor("testbox", "s5n", cs)
	if err := w.DryRunScale(context.Background(), "qbittorrent", 0); err != nil {
		t.Fatalf("DryRunScale: %v", err)
	}
	if len(*updates) != 1 {
		t.Fatalf("the dry run sent %d updates, want one", len(*updates))
	}
	opts := (*updates)[0]
	if len(opts.DryRun) != 1 || opts.DryRun[0] != metav1.DryRunAll {
		t.Fatalf("DryRun = %v, want [all]: the change was not proved by the server", opts.DryRun)
	}
	set, err := cs.AppsV1().StatefulSets("testbox").Get(context.Background(), "qbittorrent", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if set.Spec.Replicas == nil || *set.Spec.Replicas != 1 {
		t.Fatalf("replicas = %v after a dry run, want 1", set.Spec.Replicas)
	}
}

func TestAppPodsListsOnlyTheAppsPods(t *testing.T) {
	cs := k8sfake.NewClientset()
	for _, p := range []struct{ name, app string }{
		{"qbittorrent-0", "qbittorrent"},
		{"sonarr-0", "sonarr"},
		{"wiring-abc", ""},
	} {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: p.name, Namespace: "testbox",
			Labels: map[string]string{instanceLabel: "s5n", appLabel: p.app},
		}}
		if _, err := cs.CoreV1().Pods("testbox").Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	w := NewWorkloadsFor("testbox", "s5n", cs)
	got, err := w.AppPods(context.Background(), "qbittorrent")
	if err != nil {
		t.Fatalf("AppPods: %v", err)
	}
	if len(got) != 1 || got[0] != "qbittorrent-0" {
		t.Fatalf("AppPods = %v, want the app's one pod", got)
	}
}

// The image the plan reads is what the pod template asks for; a StatefulSet with no
// container is a reference with nothing in it, never a panic.
func TestWorkloadWithNoContainerIsEmpty(t *testing.T) {
	set := appSet("qbittorrent", "qbittorrent", 1, "")
	set.Spec.Template.Spec.Containers = nil
	w := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(set))
	got, err := w.Workload(context.Background(), "qbittorrent")
	if err != nil {
		t.Fatal(err)
	}
	if got.Image != (snapshot.ImageRef{}) {
		t.Fatalf("image = %+v, want nothing", got.Image)
	}
}
