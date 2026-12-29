package update

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/swizzin/s5n/internal/snapshot"
)

// statefulSet has the chart's labels: release and instance, app on the template.
func statefulSet(name, app string, generation, observed int64, ready, updated int32) *appsv1.StatefulSet {
	one := int32(1)
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  "testbox",
			Generation: generation,
			Labels: map[string]string{
				instanceLabel: "s5n",
				nameLabel:     name,
			},
		},
		Spec: appsv1.StatefulSetSpec{
			Replicas: &one,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
					instanceLabel: "s5n",
					nameLabel:     name,
					appLabel:      app,
				}},
			},
		},
		Status: appsv1.StatefulSetStatus{
			ObservedGeneration: observed,
			Replicas:           one,
			ReadyReplicas:      ready,
			UpdatedReplicas:    updated,
		},
	}
}

func TestScaleCoversEveryInstanceOfOneApp(t *testing.T) {
	cs := k8sfake.NewClientset(
		statefulSet("sonarr", "sonarr", 1, 1, 1, 1),
		statefulSet("sonarr-4k", "sonarr", 1, 1, 1, 1),
		statefulSet("radarr", "radarr", 1, 1, 1, 1),
	)
	var scaled []string
	// The fake client serves scale from the StatefulSet, as the API server does.
	cs.PrependReactor("get", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "scale" {
			return false, nil, nil
		}
		named, _ := action.(interface{ GetName() string })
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
		scale := update.GetObject().(*autoscalingv1.Scale)
		scaled = append(scaled, fmt.Sprintf("%s=%d", scale.Name, scale.Spec.Replicas))
		return true, scale, nil
	})
	w := NewWorkloadsFor("testbox", "s5n", cs)
	if err := w.Scale(context.Background(), "sonarr", 0); err != nil {
		t.Fatalf("Scale: %v", err)
	}
	want := []string{"sonarr=0", "sonarr-4k=0"}
	if !reflect.DeepEqual(scaled, want) {
		t.Fatalf("scaled = %v, want %v through the scale subresource", scaled, want)
	}

	// An app with no StatefulSet is nothing to stop.
	if err := w.Scale(context.Background(), "plex", 0); err != nil {
		t.Fatalf("Scale of an app with no workload: %v", err)
	}
}

func TestGoneWaitsForEveryPod(t *testing.T) {
	cs := k8sfake.NewClientset()
	pod := func(name, app string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "testbox",
			Labels:    map[string]string{instanceLabel: "s5n", appLabel: app},
		}}
	}
	if _, err := cs.CoreV1().Pods("testbox").Create(context.Background(), pod("sonarr-0", "sonarr"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	w := NewWorkloadsFor("testbox", "s5n", cs)
	gone, err := w.Gone(context.Background(), "sonarr")
	if err != nil {
		t.Fatalf("Gone: %v", err)
	}
	if gone {
		t.Fatal("a running pod counts as gone")
	}
	if gone, err := w.Gone(context.Background(), "radarr"); err != nil || !gone {
		t.Fatalf("Gone(radarr) = %v, %v; want true, nil", gone, err)
	}
}

// containerRestarts is one container and its exits since the step.
type containerRestarts struct {
	name     string
	restarts int32
}

// appPod is one pod with the chart's labels and a container per name.
func appPod(name, app string, containers ...containerRestarts) *corev1.Pod {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name:      name,
		Namespace: "testbox",
		Labels:    map[string]string{instanceLabel: "s5n", appLabel: app},
	}}
	for _, container := range containers {
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: container.name})
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
			Name:         container.name,
			RestartCount: container.restarts,
		})
	}
	return pod
}

func TestHealthIsPerGenerationAndReady(t *testing.T) {
	cases := []struct {
		name string
		sets []*appsv1.StatefulSet
		want bool
	}{
		{"all ready", []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 2, 2, 1, 1)}, true},
		{"nothing to run", nil, true},
		{"a pod not ready", []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 2, 2, 0, 1)}, false},
		{"old generation still ready", []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 2, 1, 1, 1)}, false},
		{"not rolled out", []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 2, 2, 1, 0)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := k8sfake.NewClientset()
			for _, set := range tc.sets {
				if _, err := cs.AppsV1().StatefulSets("testbox").Create(context.Background(), set, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := NewWorkloadsFor("testbox", "s5n", cs).Health(context.Background(), nil)
			if err != nil {
				t.Fatalf("Health: %v", err)
			}
			if got.Ready != tc.want {
				t.Fatalf("Ready = %v, want %v", got.Ready, tc.want)
			}
			if len(got.Exiting) != 0 {
				t.Fatalf("Exiting = %+v on a read that was asked about no app", got.Exiting)
			}
		})
	}
}

// The reading names the moved apps that are not ready, so a failure can say which
// one a rollback puts back. An app the step did not move is not this step's.
func TestHealthNamesTheMovedAppsThatAreNotReady(t *testing.T) {
	cs := k8sfake.NewClientset(
		statefulSet("sonarr", "sonarr", 2, 2, 1, 1),
		statefulSet("radarr", "radarr", 2, 2, 0, 1),
		statefulSet("lidarr", "lidarr", 2, 2, 0, 1),
	)
	got, err := NewWorkloadsFor("testbox", "s5n", cs).Health(context.Background(), []string{"sonarr", "radarr"})
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if want := []string{"radarr"}; !reflect.DeepEqual(got.NotReady, want) {
		t.Fatalf("NotReady = %v, want %v", got.NotReady, want)
	}
}

func TestHealthListsOnlyAnAppThatKeepsExiting(t *testing.T) {
	cases := []struct {
		name     string
		restarts int32
		want     []Exiting
	}{
		{"one exit", 1, nil},
		{"two exits", 2, nil},
		{"three exits", 3, []Exiting{{App: "sonarr", Restarts: 3}}},
		{"eight exits", 8, []Exiting{{App: "sonarr", Restarts: 8}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := k8sfake.NewClientset(appPod("sonarr-0", "sonarr", containerRestarts{"sonarr", tc.restarts}))
			got, err := NewWorkloadsFor("testbox", "s5n", cs).Health(context.Background(), []string{"sonarr"})
			if err != nil {
				t.Fatalf("Health: %v", err)
			}
			if !reflect.DeepEqual(got.Exiting, tc.want) {
				t.Fatalf("Exiting = %+v, want %+v", got.Exiting, tc.want)
			}
			// One exit distinguishes a broken image from another failure, so the
			// count is reported whatever the crashloop threshold.
			if got.Restarts["sonarr"] != tc.restarts {
				t.Fatalf("Restarts = %+v, want sonarr at %d", got.Restarts, tc.restarts)
			}
		})
	}
}

func TestHealthIgnoresAnAppTheStepDidNotMove(t *testing.T) {
	cs := k8sfake.NewClientset(
		appPod("sonarr-0", "sonarr", containerRestarts{"sonarr", 0}),
		appPod("radarr-0", "radarr", containerRestarts{"radarr", 5}),
	)
	got, err := NewWorkloadsFor("testbox", "s5n", cs).Health(context.Background(), []string{"sonarr"})
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if len(got.Exiting) != 0 {
		t.Fatalf("Exiting = %+v, want nothing: only sonarr moved", got.Exiting)
	}
}

func TestHealthCountsAnAppOnceAcrossItsInstances(t *testing.T) {
	cs := k8sfake.NewClientset(
		appPod("sonarr-0", "sonarr", containerRestarts{"sonarr", 4}),
		appPod("sonarr-4k-0", "sonarr", containerRestarts{"sonarr", 7}),
	)
	got, err := NewWorkloadsFor("testbox", "s5n", cs).Health(context.Background(), []string{"sonarr"})
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	want := []Exiting{{App: "sonarr", Restarts: 7}}
	if !reflect.DeepEqual(got.Exiting, want) {
		t.Fatalf("Exiting = %+v, want %+v", got.Exiting, want)
	}
}

func TestHealthIgnoresInitContainers(t *testing.T) {
	pod := appPod("sonarr-0", "sonarr", containerRestarts{"sonarr", 0})
	pod.Spec.InitContainers = []corev1.Container{{Name: "permissions"}, {Name: "wiring"}}
	pod.Status.InitContainerStatuses = []corev1.ContainerStatus{
		{Name: "permissions", RestartCount: 9},
		{Name: "wiring", RestartCount: 9},
	}
	cs := k8sfake.NewClientset(pod)
	got, err := NewWorkloadsFor("testbox", "s5n", cs).Health(context.Background(), []string{"sonarr"})
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if len(got.Exiting) != 0 {
		t.Fatalf("Exiting = %+v, want nothing: init containers are the chart's", got.Exiting)
	}
}

func TestHealthFallsBackToTheFirstContainer(t *testing.T) {
	cs := k8sfake.NewClientset(
		appPod("sonarr-0", "sonarr",
			containerRestarts{"server", 3},
			containerRestarts{"sidecar", 9},
		),
		appPod("radarr-0", "radarr",
			containerRestarts{"server", 9},
			containerRestarts{"sidecar", 1},
		),
	)
	w := NewWorkloadsFor("testbox", "s5n", cs)
	got, err := w.Health(context.Background(), []string{"sonarr"})
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if want := []Exiting{{App: "sonarr", Restarts: 3}}; !reflect.DeepEqual(got.Exiting, want) {
		t.Fatalf("Exiting = %+v, want %+v: the first container is the app's", got.Exiting, want)
	}
	// The same pod shape with the first container over the line.
	got, err = w.Health(context.Background(), []string{"radarr"})
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if want := []Exiting{{App: "radarr", Restarts: 9}}; !reflect.DeepEqual(got.Exiting, want) {
		t.Fatalf("Exiting = %+v, want %+v", got.Exiting, want)
	}
}

// An image the kubelet cannot pull never runs: the reading names it with the
// kubelet's own reason, so the gate can tell it from an app that is starting.
func TestHealthNamesAnAppWhoseImageCannotBePulled(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		want   []Waiting
	}{
		{"retrying the pull", "ImagePullBackOff", []Waiting{{App: "sonarr", Reason: "ImagePullBackOff"}}},
		{"the first pull", "ErrImagePull", []Waiting{{App: "sonarr", Reason: "ErrImagePull"}}},
		{"a name no registry can resolve", "InvalidImageName", []Waiting{{App: "sonarr", Reason: "InvalidImageName"}}},
		{"a container that keeps exiting", "CrashLoopBackOff", nil},
		{"a container that starts", "ContainerCreating", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pod := appPod("sonarr-0", "sonarr", containerRestarts{"sonarr", 0})
			pod.Status.ContainerStatuses[0].State = corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: tc.reason},
			}
			got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(pod)).
				Health(context.Background(), []string{"sonarr"})
			if err != nil {
				t.Fatalf("Health: %v", err)
			}
			if !reflect.DeepEqual(got.Waiting, tc.want) {
				t.Fatalf("Waiting = %+v, want %+v", got.Waiting, tc.want)
			}
		})
	}
}

// A chart step moves the init containers' and the sidecars' images as well as the
// app's. One the kubelet cannot pull keeps the pod from running just the same, and an
// init container that never pulled ran nothing, so the reading names the app.
func TestHealthNamesAnAppWhoseInitOrSidecarImageCannotBePulled(t *testing.T) {
	waitingOn := func(name, reason string) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: name, State: corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}
	}
	cases := []struct {
		name  string
		setUp func(*corev1.Pod)
		want  []Waiting
	}{
		{"an init container", func(pod *corev1.Pod) {
			pod.Status.InitContainerStatuses = []corev1.ContainerStatus{waitingOn("init", "ImagePullBackOff")}
			pod.Status.ContainerStatuses[0].State = corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}
		}, []Waiting{{App: "rtorrent", Reason: "ImagePullBackOff"}}},
		{"a sidecar", func(pod *corev1.Pod) {
			pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, waitingOn("rutorrent", "ErrImagePull"))
		}, []Waiting{{App: "rtorrent", Reason: "ErrImagePull"}}},
		{"an init container that is still starting", func(pod *corev1.Pod) {
			pod.Status.InitContainerStatuses = []corev1.ContainerStatus{waitingOn("init", "PodInitializing")}
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pod := appPod("rtorrent-0", "rtorrent", containerRestarts{"rtorrent", 0})
			tc.setUp(pod)
			got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(pod)).
				Health(context.Background(), []string{"rtorrent"})
			if err != nil {
				t.Fatalf("Health: %v", err)
			}
			if !reflect.DeepEqual(got.Waiting, tc.want) {
				t.Fatalf("Waiting = %+v, want %+v", got.Waiting, tc.want)
			}
		})
	}
}

func TestHealthSortsTheAppsItNames(t *testing.T) {
	cs := k8sfake.NewClientset(
		appPod("sonarr-0", "sonarr", containerRestarts{"sonarr", 3}),
		appPod("radarr-0", "radarr", containerRestarts{"radarr", 5}),
	)
	got, err := NewWorkloadsFor("testbox", "s5n", cs).Health(context.Background(), []string{"sonarr", "radarr"})
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	want := []Exiting{{App: "radarr", Restarts: 5}, {App: "sonarr", Restarts: 3}}
	if !reflect.DeepEqual(got.Exiting, want) {
		t.Fatalf("Exiting = %+v, want %+v", got.Exiting, want)
	}
}

// runningSet is an app's StatefulSet with its image as the values left it.
func runningSet(name, app, image string) *appsv1.StatefulSet {
	set := statefulSet(name, app, 1, 1, 1, 1)
	set.Spec.Template.Spec.Containers = []corev1.Container{{Name: app, Image: image}}
	return set
}

// runningPod carries the kubelet's imageID, with its repository in front.
func runningPod(name, instance, app, imageID string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "testbox",
			Labels: map[string]string{
				instanceLabel: "s5n",
				nameLabel:     instance,
				appLabel:      app,
			},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: app, Image: "ignored"}}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{Name: app, ImageID: "registry.example.com/seedbox/" + app + "@" + imageID},
		}},
	}
}

// readyPod is appPod with the Ready condition; a closed port has none.
func readyPod(name, app string, ready bool, restarts int32) *corev1.Pod {
	pod := appPod(name, app, containerRestarts{name: app, restarts: restarts})
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: status}}
	return pod
}

func TestReadinessIsEveryAppNotOnlyTheMovedOnes(t *testing.T) {
	cs := k8sfake.NewClientset(
		statefulSet("sonarr", "sonarr", 1, 1, 1, 1),
		statefulSet("radarr", "radarr", 1, 1, 1, 1),
		readyPod("sonarr-0", "sonarr", true, 0),
		readyPod("radarr-0", "radarr", false, 4),
	)
	w, err := NewWorkloadsFor("testbox", "s5n", cs).Readiness(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("Readiness: %v", err)
	}
	want := map[string]AppHealth{
		"sonarr": {Ready: true},
		"radarr": {Ready: false, Reason: "restarting, 4 restarts"},
	}
	if !reflect.DeepEqual(w, want) {
		t.Fatalf("Readiness = %+v, want %+v", w, want)
	}
}

func TestReadinessSaysWhyAnAppIsNotReady(t *testing.T) {
	for _, c := range []struct {
		name string
		sets []*appsv1.StatefulSet
		pods []*corev1.Pod
		want AppHealth
	}{
		{
			name: "ready",
			sets: []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 1, 1, 1, 1)},
			pods: []*corev1.Pod{readyPod("sonarr-0", "sonarr", true, 0)},
			want: AppHealth{Ready: true},
		},
		{
			name: "running but not ready",
			sets: []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 1, 1, 1, 1)},
			pods: []*corev1.Pod{readyPod("sonarr-0", "sonarr", false, 0)},
			want: AppHealth{Ready: false},
		},
		{
			name: "restarting",
			sets: []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 1, 1, 1, 1)},
			pods: []*corev1.Pod{readyPod("sonarr-0", "sonarr", false, 7)},
			want: AppHealth{Ready: false, Reason: "restarting, 7 restarts"},
		},
		{
			name: "one restart is named in the singular",
			sets: []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 1, 1, 0, 1)},
			pods: []*corev1.Pod{readyPod("sonarr-0", "sonarr", false, 1)},
			want: AppHealth{Ready: false, Reason: "restarting, 1 restart"},
		},
		{
			name: "no pod yet",
			sets: []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 1, 1, 0, 1)},
			want: AppHealth{Ready: false},
		},
		{
			name: "a rollout that has not finished is not up",
			sets: []*appsv1.StatefulSet{statefulSet("sonarr", "sonarr", 2, 1, 1, 0)},
			pods: []*corev1.Pod{readyPod("sonarr-0", "sonarr", true, 0)},
			want: AppHealth{Ready: false},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			objs := make([]runtime.Object, 0, len(c.sets)+len(c.pods))
			for _, s := range c.sets {
				objs = append(objs, s)
			}
			for _, p := range c.pods {
				objs = append(objs, p)
			}
			got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(objs...)).Readiness(context.Background(), time.Time{})
			if err != nil {
				t.Fatalf("Readiness: %v", err)
			}
			if !reflect.DeepEqual(got["sonarr"], c.want) {
				t.Fatalf("sonarr = %+v, want %+v", got["sonarr"], c.want)
			}
		})
	}
}

func TestReadinessKeepsASecondInstanceWithItsApp(t *testing.T) {
	cs := k8sfake.NewClientset(
		statefulSet("radarr", "radarr", 1, 1, 1, 1),
		statefulSet("radarr-4k", "radarr", 1, 1, 1, 1),
		readyPod("radarr-0", "radarr", true, 0),
		readyPod("radarr-4k-0", "radarr", false, 2),
	)
	got, err := NewWorkloadsFor("testbox", "s5n", cs).Readiness(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("Readiness: %v", err)
	}
	if h := got["radarr"]; h.Ready || h.Reason != "restarting, 2 restarts" {
		t.Fatalf("radarr = %+v, want not ready across both instances", h)
	}
}

// exitedPod is a not-ready pod whose app container exited at ended, having started at
// started; waiting names the container's waiting reason, empty while it runs.
func exitedPod(name, app string, restarts int32, started, ended time.Time, waiting string) *corev1.Pod {
	pod := appPod(name, app, containerRestarts{name: app, restarts: restarts})
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	pod.Status.ContainerStatuses[0].LastTerminationState = corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{
			StartedAt:  metav1.NewTime(started),
			FinishedAt: metav1.NewTime(ended),
		},
	}
	if waiting != "" {
		pod.Status.ContainerStatuses[0].State = corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Reason: waiting},
		}
	}
	return pod
}

func TestReadinessDoesNotCountTheHostsRebootAsAnAppRestart(t *testing.T) {
	booted := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	before, since := booted.Add(-time.Hour), booted.Add(30*time.Second)
	oneSet := func(name string) []*appsv1.StatefulSet {
		return []*appsv1.StatefulSet{statefulSet(name, "sonarr", 1, 1, 1, 1)}
	}
	for _, c := range []struct {
		name string
		sets []*appsv1.StatefulSet
		pods []*corev1.Pod
		boot time.Time
		want map[string]AppHealth
	}{
		{
			name: "the reboot alone is starting, not restarting",
			sets: oneSet("sonarr"),
			pods: []*corev1.Pod{exitedPod("sonarr-0", "sonarr", 4, before, booted.Add(19*time.Second), "")},
			boot: booted,
			want: map[string]AppHealth{"sonarr": {Reason: "starting"}},
		},
		{
			name: "a crash since the boot is restarting",
			sets: oneSet("sonarr"),
			pods: []*corev1.Pod{exitedPod("sonarr-0", "sonarr", 2, since, since.Add(time.Minute), "")},
			boot: booted,
			want: map[string]AppHealth{"sonarr": {Reason: "restarting, 2 restarts"}},
		},
		{
			name: "a crash loop is restarting whatever its last run's start",
			sets: oneSet("sonarr"),
			pods: []*corev1.Pod{exitedPod("sonarr-0", "sonarr", 5, before, booted.Add(19*time.Second), "CrashLoopBackOff")},
			boot: booted,
			want: map[string]AppHealth{"sonarr": {Reason: "restarting, 5 restarts"}},
		},
		{
			name: "an unknown boot time reads as it did before",
			sets: oneSet("sonarr"),
			pods: []*corev1.Pod{exitedPod("sonarr-0", "sonarr", 1, before, booted.Add(19*time.Second), "")},
			want: map[string]AppHealth{"sonarr": {Reason: "restarting, 1 restart"}},
		},
		{
			name: "one instance rebooted, another crashed: the crash is the reason",
			sets: []*appsv1.StatefulSet{
				statefulSet("radarr", "radarr", 1, 1, 1, 1),
				statefulSet("radarr-4k", "radarr", 1, 1, 1, 1),
			},
			pods: []*corev1.Pod{
				exitedPod("radarr-0", "radarr", 4, before, booted.Add(19*time.Second), ""),
				exitedPod("radarr-4k-0", "radarr", 2, since, since.Add(time.Minute), ""),
			},
			boot: booted,
			want: map[string]AppHealth{"radarr": {Reason: "restarting, 2 restarts"}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			objs := make([]runtime.Object, 0, len(c.sets)+len(c.pods))
			for _, s := range c.sets {
				objs = append(objs, s)
			}
			for _, p := range c.pods {
				objs = append(objs, p)
			}
			got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(objs...)).Readiness(context.Background(), c.boot)
			if err != nil {
				t.Fatalf("Readiness: %v", err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Readiness = %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestReadinessAcceptsAnAppScaledToZero(t *testing.T) {
	set := statefulSet("sonarr", "sonarr", 1, 1, 0, 0)
	zero := int32(0)
	set.Spec.Replicas = &zero
	got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(set)).Readiness(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("Readiness: %v", err)
	}
	if h := got["sonarr"]; !h.Ready {
		t.Fatalf("a stopped app reads as %+v, want ready", h)
	}
}

func TestReadinessIsEmptyOnAReleaseWithNoWorkloads(t *testing.T) {
	got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset()).Readiness(context.Background(), time.Time{})
	if err != nil {
		t.Fatalf("Readiness: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("Readiness = %+v, want nothing", got)
	}
}

func TestRunningReadsEachInstanceImageAndPodDigest(t *testing.T) {
	cs := k8sfake.NewClientset(
		runningSet("sonarr", "sonarr", "registry.example.com/seedbox/sonarr:4.9.0"),
		runningSet("sonarr-4k", "sonarr", "registry.example.com/seedbox/sonarr:4.9.0"),
		runningSet("radarr", "radarr", "registry.example.com/seedbox/radarr:6.1.0@"+digestA),
		runningPod("sonarr-0", "sonarr", "sonarr", digestB),
		runningPod("sonarr-4k-0", "sonarr-4k", "sonarr", digestB),
		runningPod("radarr-0", "radarr", "radarr", digestA),
		// The wiring Job carries the release label and no app key, and a pod
		// of an app whose StatefulSet is gone is not one this release runs.
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: "s5n-wiring-x", Namespace: "testbox",
			Labels: map[string]string{instanceLabel: "s5n"},
		}},
	)
	got, err := NewWorkloadsFor("testbox", "s5n", cs).Running(context.Background())
	if err != nil {
		t.Fatalf("Running: %v", err)
	}
	sonarr := got["sonarr"]
	wantSonarr := parseImage("registry.example.com/seedbox/sonarr:4.9.0")
	for instance, want := range map[string]snapshot.ImageRef{"sonarr": wantSonarr, "sonarr-4k": wantSonarr} {
		if sonarr.Images[instance] != want {
			t.Fatalf("sonarr.Images[%s] = %+v, want %+v", instance, sonarr.Images[instance], want)
		}
		if ds := sonarr.Digests[instance]; !reflect.DeepEqual(ds, []string{digestB}) {
			t.Fatalf("sonarr.Digests[%s] = %v, want %s", instance, ds, digestB)
		}
	}
	radarr := got["radarr"]
	if radarr.Images["radarr"].Digest != digestA || radarr.Images["radarr"].Tag != "6.1.0" {
		t.Fatalf("radarr image = %+v, want the pinned tag and digest", radarr.Images["radarr"])
	}
	if len(got) != 2 {
		t.Fatalf("Running reported %d apps, want sonarr and radarr: %+v", len(got), got)
	}
}

func TestParseImageSplitsARegistryReference(t *testing.T) {
	cases := []struct {
		ref  string
		want snapshot.ImageRef
	}{
		{"registry.example.com/seedbox/sonarr:4.9.0", snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "4.9.0"}},
		{"registry.example.com:5000/seedbox/sonarr:4.9.0", snapshot.ImageRef{Repository: "registry.example.com:5000/seedbox/sonarr", Tag: "4.9.0"}},
		{"registry.example.com/seedbox/sonarr:4.9.0@" + digestA, snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "4.9.0", Digest: digestA}},
		{"registry.example.com/seedbox/sonarr@" + digestA, snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Digest: digestA}},
		{"registry.example.com:5000/sonarr", snapshot.ImageRef{Repository: "registry.example.com:5000/sonarr"}},
		{"sonarr", snapshot.ImageRef{Repository: "sonarr"}},
		{"", snapshot.ImageRef{}},
	}
	for _, tc := range cases {
		if got := parseImage(tc.ref); got != tc.want {
			t.Fatalf("parseImage(%q) = %+v, want %+v", tc.ref, got, tc.want)
		}
	}
}

func TestPodDigestAcceptsARuntimeScheme(t *testing.T) {
	pod := runningPod("sonarr-0", "sonarr", "sonarr", digestC)
	pod.Status.ContainerStatuses[0].ImageID = "docker-pullable://registry.example.com/seedbox/sonarr@" + digestC
	if got := podDigest(pod, "sonarr"); got != digestC {
		t.Fatalf("podDigest = %q, want %q", got, digestC)
	}
	// A container that has not started reports no imageID at all.
	pod.Status.ContainerStatuses[0].ImageID = ""
	if got := podDigest(pod, "sonarr"); got != "" {
		t.Fatalf("podDigest on a container that never started = %q, want empty", got)
	}
}

// instancePod is one instance's pod: its name label is the instance, its
// container is the app, and the kubelet's Ready condition says since when it was
// ready.
func instancePod(instance, app string, ready bool, since time.Time, restarts int32, lastRestart time.Time, waiting string) *corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	container := corev1.ContainerStatus{Name: app, RestartCount: restarts}
	if waiting != "" {
		container.State.Waiting = &corev1.ContainerStateWaiting{Reason: waiting}
	}
	if !lastRestart.IsZero() {
		container.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{
			StartedAt: metav1.NewTime(lastRestart.Add(-time.Minute)), FinishedAt: metav1.NewTime(lastRestart)}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      instance + "-0",
			Namespace: "testbox",
			Labels: map[string]string{
				instanceLabel: "s5n",
				nameLabel:     instance,
				appLabel:      app,
			},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: app}}},
		Status: corev1.PodStatus{
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: status, LastTransitionTime: metav1.NewTime(since)}},
			ContainerStatuses: []corev1.ContainerStatus{container},
		},
	}
}

// Instances is the status screen's read: every instance, ready ones included, with
// the age of its readiness and its container's exits.
func TestInstancesReadsEveryInstanceReadyOrNot(t *testing.T) {
	readyAt := time.Date(2026, 11, 14, 21, 0, 0, 0, time.UTC)
	restartedAt := time.Date(2026, 11, 29, 8, 56, 0, 0, time.UTC)
	cs := k8sfake.NewClientset(
		statefulSet("sonarr", "sonarr", 1, 1, 1, 1),
		statefulSet("radarr", "radarr", 1, 1, 0, 1),
		statefulSet("qbittorrent", "qbittorrent", 1, 1, 0, 1),
		instancePod("sonarr", "sonarr", true, readyAt, 0, time.Time{}, ""),
		instancePod("radarr", "radarr", false, readyAt, 3, restartedAt, "CrashLoopBackOff"),
		// The wiring Job's pod carries the release label and no instance: it is
		// not an app.
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "s5n-wiring-x", Namespace: "testbox",
			Labels: map[string]string{instanceLabel: "s5n"}}},
	)
	got, err := NewWorkloadsFor("testbox", "s5n", cs).Instances(context.Background())
	if err != nil {
		t.Fatalf("Instances: %v", err)
	}
	want := []Instance{
		{App: "qbittorrent", Name: "qbittorrent", NoPod: true},
		{App: "radarr", Name: "radarr", Reason: "CrashLoopBackOff", Restarts: 3,
			LastRestart: restartedAt, LastRunStarted: restartedAt.Add(-time.Minute)},
		{App: "sonarr", Name: "sonarr", Ready: true, Since: readyAt},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Instances = %+v, want %+v", got, want)
	}
}

func TestInstancesSaysAnAppIsStartingWhileItsRolloutGoesOn(t *testing.T) {
	ago := func(d time.Duration) metav1.Time { return metav1.NewTime(time.Now().Add(-d)) }
	for _, c := range []struct {
		name string
		set  func(*appsv1.StatefulSet)
		pod  func(*corev1.Pod)
		none bool
		want bool
	}{
		{name: "the new pod is starting", want: true},
		{name: "its container is being made", pod: func(p *corev1.Pod) {
			p.Status.ContainerStatuses[0].State.Waiting = &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}
		}, want: true},
		{name: "the old pod is stopping", pod: func(p *corev1.Pod) {
			until := metav1.NewTime(time.Now().Add(20 * time.Second))
			p.DeletionTimestamp, p.Finalizers = &until, []string{"test/keep"}
		}, want: true},
		{name: "the old pod never went away", pod: func(p *corev1.Pod) {
			until := ago(5 * time.Minute)
			p.DeletionTimestamp, p.Finalizers = &until, []string{"test/keep"}
		}},
		{name: "no pod at all", none: true},
		{name: "no rollout", set: func(s *appsv1.StatefulSet) { s.Status.CurrentRevision = "new" }},
		{name: "past box's own wait", pod: func(p *corev1.Pod) { p.CreationTimestamp = ago(DefaultHealthWait + time.Minute) }},
		{name: "it crashed", pod: func(p *corev1.Pod) { p.Status.ContainerStatuses[0].RestartCount = 1 }},
		{name: "its settings step crashed", pod: func(p *corev1.Pod) {
			p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "config", RestartCount: 1}}
		}},
		{name: "its image can't be pulled", pod: func(p *corev1.Pod) {
			p.Status.ContainerStatuses[0].State.Waiting = &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}
		}},
		{name: "its container can't be made", pod: func(p *corev1.Pod) {
			p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "config", State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError"}}}}
		}},
		{name: "no server can run it", pod: func(p *corev1.Pod) {
			p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse})
		}},
		{name: "ready", pod: func(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionTrue }},
	} {
		t.Run(c.name, func(t *testing.T) {
			set := statefulSet("sonarr", "sonarr", 2, 2, 0, 1)
			set.Status.CurrentRevision, set.Status.UpdateRevision = "old", "new"
			if c.set != nil {
				c.set(set)
			}
			objs := []runtime.Object{set}
			if !c.none {
				pod := instancePod("sonarr", "sonarr", false, time.Now(), 0, time.Time{}, "")
				pod.CreationTimestamp = ago(time.Minute)
				if c.pod != nil {
					c.pod(pod)
				}
				objs = append(objs, pod)
			}
			got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(objs...)).Instances(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Starting != c.want {
				t.Errorf("Instances = %+v, want starting %v", got, c.want)
			}
		})
	}
}

// TestInstancesReadsTheImageEachInstanceRuns: the tag a status row shows is the
// image the pod's spec names, whatever the runtime reports for it, and an instance with no pod yet names what its
// StatefulSet asks for.
func TestInstancesReadsTheImageEachInstanceRuns(t *testing.T) {
	sonarr := statefulSet("sonarr", "sonarr", 1, 1, 1, 1)
	sonarr.Spec.Template.Spec.Containers = []corev1.Container{{Name: "sonarr", Image: "ghcr.io/example/sonarr:4.0.14"}}
	pod := instancePod("sonarr", "sonarr", true, time.Now(), 0, time.Time{}, "")
	pod.Spec.Containers = []corev1.Container{{Name: "sonarr", Image: "ghcr.io/example/sonarr:4.0.15@sha256:abcdef"}}
	// What containerd reports for an image pulled by digest: its config's ID.
	pod.Status.ContainerStatuses[0].Image = "sha256:b59416ac98d4ea1b31ddf3359ef405663c8989abe5e4553d04e1f770eafc73f0"

	// No pod: the StatefulSet's own image is the one that would run.
	qbt := statefulSet("qbittorrent", "qbittorrent", 1, 1, 0, 1)
	qbt.Spec.Template.Spec.Containers = []corev1.Container{
		{Name: "qbittorrent", Image: "ghcr.io/example/qbittorrent:5.3.1-lt2.1@sha256:abcdef"},
	}
	got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(sonarr, qbt, pod)).Instances(context.Background())
	if err != nil {
		t.Fatalf("Instances: %v", err)
	}
	want := map[string]snapshot.ImageRef{
		"sonarr":      {Repository: "ghcr.io/example/sonarr", Tag: "4.0.15", Digest: "sha256:abcdef"},
		"qbittorrent": {Repository: "ghcr.io/example/qbittorrent", Tag: "5.3.1-lt2.1", Digest: "sha256:abcdef"},
	}
	for _, inst := range got {
		if inst.Image != want[inst.Name] {
			t.Errorf("%s's image = %+v, want %+v", inst.Name, inst.Image, want[inst.Name])
		}
	}
}

// TestInstancesReadsTheWaitForTheLogin: an app whose pod waits for the box's login says so,
// from the chart's own init container: still waiting, or the line it left when it stopped
// waiting and the app started anyway. A ready pod has nothing to say about it.
func TestInstancesReadsTheWaitForTheLogin(t *testing.T) {
	running := &corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	gaveUp := &corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: "" +
		"the login at https://box.example.com/auth did not answer in 3m0s: status 503\n"}}
	for _, c := range []struct {
		name  string
		ready bool
		init  *corev1.ContainerStatus
		want  string
		waits bool
	}{
		{
			name:  "still waiting",
			init:  &corev1.ContainerStatus{Name: loginWaitContainer, State: *running},
			want:  "waiting for the login",
			waits: true,
		},
		{
			name: "gave up and the app started",
			init: &corev1.ContainerStatus{Name: loginWaitContainer, State: *gaveUp},
			want: "the login at https://box.example.com/auth did not answer in 3m0s: status 503",
		},
		{
			name: "another init container says nothing about the login",
			init: &corev1.ContainerStatus{Name: "config", State: *running},
			want: "",
		},
		{
			name:  "a ready pod waits for nothing",
			ready: true,
			init:  &corev1.ContainerStatus{Name: loginWaitContainer, State: *gaveUp},
			want:  "",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			pod := instancePod("filebrowser", "filebrowser", c.ready, time.Now(), 0, time.Time{}, "PodInitializing")
			pod.Status.InitContainerStatuses = []corev1.ContainerStatus{*c.init}
			got, err := NewWorkloadsFor("testbox", "s5n",
				k8sfake.NewClientset(statefulSet("filebrowser", "filebrowser", 1, 1, 1, 1), pod)).Instances(context.Background())
			if err != nil {
				t.Fatalf("Instances: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("Instances = %+v, want one instance", got)
			}
			if got[0].LoginWait != c.want {
				t.Fatalf("LoginWait = %q, want %q", got[0].LoginWait, c.want)
			}
			if got[0].LoginWaiting != c.waits {
				t.Fatalf("LoginWaiting = %v, want %v", got[0].LoginWaiting, c.waits)
			}
		})
	}
}

func TestInstancesAcceptsAScaledToZeroInstance(t *testing.T) {
	set := statefulSet("sonarr", "sonarr", 1, 1, 0, 0)
	zero := int32(0)
	set.Spec.Replicas = &zero
	got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset(set)).Instances(context.Background())
	if err != nil {
		t.Fatalf("Instances: %v", err)
	}
	want := []Instance{{App: "sonarr", Name: "sonarr", Ready: true, Scaled: true, NoPod: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Instances = %+v, want %+v", got, want)
	}
}

func TestInstancesIsEmptyOnAReleaseWithNoWorkloads(t *testing.T) {
	got, err := NewWorkloadsFor("testbox", "s5n", k8sfake.NewClientset()).Instances(context.Background())
	if err != nil {
		t.Fatalf("Instances: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("Instances = %+v, want nothing", got)
	}
}
