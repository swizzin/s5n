package update

// appscale_test.go is the read-and-prove half of a scale: the replicas and image an app
// asks for, its pods, and the dry run that refuses before anything stops.

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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

// version stands in for the resourceVersion the fake clientset doesn't keep.
func version(set *appsv1.StatefulSet) string {
	return fmt.Sprintf("%d %v", set.Generation, set.Annotations)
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
			ObjectMeta: metav1.ObjectMeta{Name: set.Name, Namespace: set.Namespace, ResourceVersion: version(set)},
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
		if len(impl.GetUpdateOptions().DryRun) > 0 {
			return true, update.GetObject(), nil
		}
		scale := update.GetObject().(*autoscalingv1.Scale)
		gvr := appsv1.SchemeGroupVersion.WithResource("statefulsets")
		obj, err := cs.Tracker().Get(gvr, "testbox", scale.Name)
		if err != nil {
			return true, nil, err
		}
		set := obj.(*appsv1.StatefulSet).DeepCopy()
		if scale.ResourceVersion != version(set) {
			return true, nil, apierrors.NewConflict(gvr.GroupResource(), set.Name, errors.New("the object has been modified"))
		}
		if *set.Spec.Replicas != scale.Spec.Replicas {
			set.Generation++
		}
		set.Spec.Replicas = &scale.Spec.Replicas
		return true, scale, cs.Tracker().Update(gvr, set, "testbox")
	})
	cs.PrependReactor("patch", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if patch := string(action.(k8stesting.PatchAction).GetPatch()); strings.Contains(patch, "replicas") {
			return true, nil, fmt.Errorf("patch %s takes .spec.replicas from Helm, whose next upgrade then fails with a conflict: use the scale subresource", patch)
		}
		return false, nil, nil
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

func TestStartStoppedStartsOnlyWhatACopyStopped(t *testing.T) {
	ctx := context.Background()
	cs := k8sfake.NewClientset(
		appSet("sonarr", "sonarr", 1, "x:1"), appSet("radarr", "radarr", 1, "x:1"),
		appSet("plex", "plex", 1, "x:1"), appSet("lidarr", "lidarr", 0, "x:1"),
		appSet("bazarr", "bazarr", 1, "x:1"), appSet("sonarr-4k", "sonarr", 0, "x:1"))
	scaleReactor(t, cs)
	w := NewWorkloadsFor("testbox", "s5n", cs)
	for _, app := range []string{"sonarr", "radarr", "plex"} {
		if err := w.StopToCopy(ctx, app); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Scale(ctx, "radarr", 1); err != nil {
		t.Fatal(err)
	}
	if err := w.Scale(ctx, "plex", 0); err != nil {
		t.Fatal(err)
	}
	// A person stops an app after the update that stopped it to copy has started it.
	if err := w.StopToCopy(ctx, "bazarr"); err != nil {
		t.Fatal(err)
	}
	for _, replicas := range []int32{1, 0} {
		scale, err := cs.AppsV1().StatefulSets("testbox").GetScale(ctx, "bazarr", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		scale.Spec.Replicas = replicas
		if _, err := cs.AppsV1().StatefulSets("testbox").UpdateScale(ctx, "bazarr", scale, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range [][]string{{"sonarr"}, nil} {
		got, err := w.StartStopped(ctx)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("StartStopped = %v, %v, want %v", got, err, want)
		}
	}
	for app, want := range map[string]int32{"sonarr": 1, "sonarr-4k": 0, "radarr": 1, "plex": 0, "lidarr": 0, "bazarr": 0} {
		set, err := cs.AppsV1().StatefulSets("testbox").Get(ctx, app, metav1.GetOptions{})
		if err != nil || *set.Spec.Replicas != want {
			t.Errorf("%s = %d replicas, %v, want %d", app, *set.Spec.Replicas, err, want)
		}
	}
}

func TestAFailedStopNeverStartsAnAppAPersonStopped(t *testing.T) {
	ctx := context.Background()
	cs := k8sfake.NewClientset(appSet("sonarr", "sonarr", 1, "x:1"))
	scaleReactor(t, cs)
	refuse := true
	fail := func(k8stesting.Action) (bool, runtime.Object, error) {
		if !refuse {
			return false, nil, nil
		}
		return true, nil, apierrors.NewInternalError(errors.New("etcd is slow"))
	}
	cs.PrependReactor("update", "statefulsets", fail)
	blips := 0
	cs.PrependReactor("patch", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if !strings.Contains(string(action.(k8stesting.PatchAction).GetPatch()), "resourceVersion") || blips > 0 {
			return false, nil, nil
		}
		blips++
		return true, nil, errors.New("connection refused")
	})
	w := NewWorkloadsFor("testbox", "s5n", cs)
	if err := w.StopToCopy(ctx, "sonarr"); err == nil {
		t.Fatal("a stop the API server refused said it worked")
	}
	refuse = false
	scale, err := cs.AppsV1().StatefulSets("testbox").GetScale(ctx, "sonarr", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	scale.Spec.Replicas = 0
	if _, err := cs.AppsV1().StatefulSets("testbox").UpdateScale(ctx, "sonarr", scale, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, err := w.StartStopped(ctx); err != nil || len(got) != 0 {
		t.Fatalf("StartStopped = %v, %v, want the app left as the person stopped it", got, err)
	}
}

func TestAStopReadsTheAppAgainAfterAConflict(t *testing.T) {
	ctx := context.Background()
	cs := k8sfake.NewClientset(appSet("sonarr", "sonarr", 1, "x:1"))
	scaleReactor(t, cs)
	gvr := appsv1.SchemeGroupVersion.WithResource("statefulsets")
	tries := 0
	cs.PrependReactor("update", "statefulsets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if tries++; tries > 1 {
			return false, nil, nil
		}
		obj, err := cs.Tracker().Get(gvr, "testbox", "sonarr")
		if err != nil {
			return true, nil, err
		}
		changed := obj.(*appsv1.StatefulSet).DeepCopy()
		changed.Generation += 3
		if err := cs.Tracker().Update(gvr, changed, "testbox"); err != nil {
			return true, nil, err
		}
		return true, nil, apierrors.NewConflict(gvr.GroupResource(), "sonarr", errors.New("the object has been modified"))
	})
	w := NewWorkloadsFor("testbox", "s5n", cs)
	if err := w.StopToCopy(ctx, "sonarr"); err != nil {
		t.Fatal(err)
	}
	if got, err := w.StartStopped(ctx); err != nil || !slices.Equal(got, []string{"sonarr"}) || tries < 2 {
		t.Fatalf("StartStopped = %v, %v after %d tries, want the app box stopped", got, err, tries)
	}
}

func TestAStopThatWorkedButAnsweredAnErrorKeepsItsMark(t *testing.T) {
	ctx := context.Background()
	cs := k8sfake.NewClientset(appSet("sonarr", "sonarr", 1, "x:1"))
	scaleReactor(t, cs)
	gvr := appsv1.SchemeGroupVersion.WithResource("statefulsets")
	lost := false
	cs.PrependReactor("update", "statefulsets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if lost {
			return false, nil, nil
		}
		lost = true
		obj, err := cs.Tracker().Get(gvr, "testbox", "sonarr")
		if err != nil {
			return true, nil, err
		}
		stopped := obj.(*appsv1.StatefulSet).DeepCopy()
		stopped.Generation++
		stopped.Spec.Replicas = new(int32)
		if err := cs.Tracker().Update(gvr, stopped, "testbox"); err != nil {
			return true, nil, err
		}
		return true, nil, errors.New("http2: client connection lost")
	})
	w := NewWorkloadsFor("testbox", "s5n", cs)
	if err := w.StopToCopy(ctx, "sonarr"); err == nil {
		t.Fatal("a stop whose answer was lost said it worked")
	}
	if got, err := w.StartStopped(ctx); err != nil || !slices.Equal(got, []string{"sonarr"}) {
		t.Fatalf("StartStopped = %v, %v, want the app box stopped", got, err)
	}
}

func TestLeftStoppedNamesOnlyWhatAKilledRunLeft(t *testing.T) {
	ctx := context.Background()
	cs := k8sfake.NewClientset(
		appSet("sonarr", "sonarr", 1, "x:1"), appSet("sonarr-4k", "sonarr", 1, "x:1"),
		appSet("radarr", "radarr", 1, "x:1"), appSet("plex", "plex", 1, "x:1"), appSet("lidarr", "lidarr", 0, "x:1"))
	scaleReactor(t, cs)
	w := NewWorkloadsFor("testbox", "s5n", cs)
	for _, app := range []string{"sonarr", "radarr"} {
		if err := w.StopToCopy(ctx, app); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"sonarr", "sonarr-4k"} {
		set, err := cs.AppsV1().StatefulSets("testbox").Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		set.Annotations[stoppedByMark] = "boot.1.1"
		if _, err := cs.AppsV1().StatefulSets("testbox").Update(ctx, set, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := w.LeftStopped(ctx); err != nil || !slices.Equal(got, []string{"sonarr"}) {
		t.Fatalf("LeftStopped = %v, %v, want sonarr once, and not radarr, which a running command stopped", got, err)
	}
}

func TestStoppingAStoppedAppKeepsItsMark(t *testing.T) {
	ctx := context.Background()
	cs := k8sfake.NewClientset(appSet("sonarr", "sonarr", 1, "x:1"), appSet("sonarr-4k", "sonarr", 0, "x:1"))
	scaleReactor(t, cs)
	w := NewWorkloadsFor("testbox", "s5n", cs)
	for range 2 {
		if err := w.StopToCopy(ctx, "sonarr"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := w.StartStopped(ctx); err != nil || !slices.Equal(got, []string{"sonarr"}) {
		t.Fatalf("StartStopped = %v, %v, want the app box stopped twice", got, err)
	}
	for name, want := range map[string]int32{"sonarr": 1, "sonarr-4k": 0} {
		set, err := cs.AppsV1().StatefulSets("testbox").Get(ctx, name, metav1.GetOptions{})
		if err != nil || replicasOf(set) != want {
			t.Errorf("%s = %d replicas, %v, want %d", name, replicasOf(set), err, want)
		}
	}
}
