package update

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// logRequest is what one read asked the API server for.
type logRequest struct {
	container string
	lines     int64
	follow    bool
	previous  bool
}

// logsReactor answers a log read with text and records what was asked.
func logsReactor(cs *k8sfake.Clientset, text string, requests *[]logRequest) {
	cs.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		opts := action.(k8stesting.GenericAction).GetValue().(*corev1.PodLogOptions)
		request := logRequest{
			container: opts.Container,
			follow:    opts.Follow,
			previous:  opts.Previous,
		}
		if opts.TailLines != nil {
			request.lines = *opts.TailLines
		}
		*requests = append(*requests, request)
		return true, &runtime.Unknown{Raw: []byte(text)}, nil
	})
}

// logsErrorReactor answers a log read with err.
func logsErrorReactor(cs *k8sfake.Clientset, err error) {
	cs.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, nil, err
	})
}

// readLogs reads a stream to its end, as printLogs does.
func readLogs(t *testing.T, stream io.ReadCloser) string {
	t.Helper()
	defer stream.Close()
	raw, err := io.ReadAll(stream)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestLogsAsksForTheInstanceContainerAndOptions: the app's own container, the pod's
// newest, and the lines, follow and previous the caller asked for.
func TestLogsAsksForTheInstanceContainerAndOptions(t *testing.T) {
	pod := instancePod("sonarr", "sonarr", true, time.Now(), 6, time.Now().Add(-time.Minute), "")

	var requests []logRequest
	cs := k8sfake.NewClientset(statefulSet("sonarr", "sonarr", 1, 1, 1, 1), pod)
	logsReactor(cs, "one\ntwo\n", &requests)
	w := NewWorkloadsFor("testbox", "s5n", cs)

	stream, err := w.Logs(context.Background(), "sonarr", LogOptions{Lines: 7, Follow: true})
	if err != nil {
		t.Fatalf("Logs: %v", err)
	}
	if got := readLogs(t, stream); got != "one\ntwo\n" {
		t.Fatalf("Logs read %q, want the stream's text", got)
	}
	want := []logRequest{{container: "sonarr", lines: 7, follow: true}}
	if len(requests) != 1 || requests[0] != want[0] {
		t.Fatalf("requests = %+v, want %+v", requests, want)
	}
}

// TestLogsPreviousAsksForTheEndedRun: --previous is the app's container with
// Previous set, and an app that never restarted is refused before any read.
func TestLogsPreviousAsksForTheEndedRun(t *testing.T) {
	restarted := instancePod("sonarr", "sonarr", true, time.Now(), 2, time.Now().Add(-time.Minute), "")
	restarted.Status.ContainerStatuses[0].State.Running = &corev1.ContainerStateRunning{}

	var requests []logRequest
	cs := k8sfake.NewClientset(statefulSet("sonarr", "sonarr", 1, 1, 1, 1), restarted)
	logsReactor(cs, "the run before\n", &requests)
	stream, err := NewWorkloadsFor("testbox", "s5n", cs).Logs(context.Background(), "sonarr", LogOptions{Lines: 5, Previous: true})
	if err != nil {
		t.Fatalf("Logs --previous: %v", err)
	}
	readLogs(t, stream)
	want := logRequest{container: "sonarr", lines: 5, previous: true}
	if len(requests) != 1 || requests[0] != want {
		t.Fatalf("requests = %+v, want %+v", requests, want)
	}

	never := instancePod("radarr", "radarr", true, time.Now(), 0, time.Time{}, "")
	never.Status.ContainerStatuses[0].State.Running = &corev1.ContainerStateRunning{}
	cs = k8sfake.NewClientset(statefulSet("radarr", "radarr", 1, 1, 1, 1), never)
	logsReactor(cs, "unused", &requests)
	requests = nil
	_, err = NewWorkloadsFor("testbox", "s5n", cs).Logs(context.Background(), "radarr", LogOptions{Previous: true})
	if err == nil || !strings.Contains(err.Error(), "has no earlier run") {
		t.Fatalf("Logs --previous on a first run = %v, want the refusal", err)
	}
	if len(requests) != 0 {
		t.Fatalf("a refused read asked for %+v", requests)
	}
}

// TestLogContainer: an app that has run keeps its own log while it waits, and an app
// that has not started reads the init container holding it.
func TestLogContainer(t *testing.T) {
	waiting := func(reason string) corev1.ContainerState {
		return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}
	}
	ended := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}
	failed := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	lastRun := corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: metav1.NewTime(time.Now())}

	for _, c := range []struct {
		name string
		app  corev1.ContainerStatus
		init []corev1.ContainerStatus
		want string
	}{
		{
			name: "running",
			app:  corev1.ContainerStatus{Name: "sonarr", State: running},
			want: "sonarr",
		},
		{
			name: "a terminated app",
			app:  corev1.ContainerStatus{Name: "sonarr", State: ended},
			want: "sonarr",
		},
		{
			name: "a crash loop keeps its own log",
			app:  corev1.ContainerStatus{Name: "sonarr", State: waiting("CrashLoopBackOff"), RestartCount: 3, LastTerminationState: corev1.ContainerState{Terminated: &lastRun}},
			init: []corev1.ContainerStatus{{Name: "config", State: failed}},
			want: "sonarr",
		},
		{
			name: "after a reboot a stale init status is not picked",
			app:  corev1.ContainerStatus{Name: "sonarr", State: waiting("ContainerCreating"), RestartCount: 2, LastTerminationState: corev1.ContainerState{Terminated: &lastRun}},
			init: []corev1.ContainerStatus{{Name: "config", State: waiting("CrashLoopBackOff"), LastTerminationState: corev1.ContainerState{Terminated: &lastRun}}},
			want: "sonarr",
		},
		{
			name: "after a reboot the init container holding it",
			app:  corev1.ContainerStatus{Name: "sonarr", State: waiting("PodInitializing"), RestartCount: 2, LastTerminationState: corev1.ContainerState{Terminated: &lastRun}},
			init: []corev1.ContainerStatus{{Name: "config", State: ended}, {Name: "login", State: running}},
			want: "login",
		},
		{
			name: "init containers all succeeded",
			app:  corev1.ContainerStatus{Name: "sonarr", State: waiting("PodInitializing")},
			init: []corev1.ContainerStatus{{Name: "config", State: ended}, {Name: "login", State: ended}},
			want: "sonarr",
		},
		{
			name: "an init container still running",
			app:  corev1.ContainerStatus{Name: "sonarr", State: waiting("PodInitializing")},
			init: []corev1.ContainerStatus{{Name: "config", State: ended}, {Name: "login", State: running}},
			want: "login",
		},
		{
			name: "an init container that keeps failing",
			app:  corev1.ContainerStatus{Name: "sonarr", State: waiting("PodInitializing")},
			init: []corev1.ContainerStatus{{Name: "config", State: waiting("CrashLoopBackOff"), LastTerminationState: corev1.ContainerState{Terminated: &lastRun}}},
			want: "config",
		},
		{
			name: "an init container that failed once",
			app:  corev1.ContainerStatus{Name: "sonarr", State: waiting("PodInitializing")},
			init: []corev1.ContainerStatus{{Name: "config", State: failed}},
			want: "config",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			pod := instancePod("sonarr", "sonarr", false, time.Time{}, 0, time.Time{}, "")
			pod.Spec.InitContainers = nil
			pod.Status.InitContainerStatuses = c.init
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{c.app}
			if got := logContainer(pod, "sonarr"); got != c.want {
				t.Fatalf("logContainer = %q, want %q", got, c.want)
			}
		})
	}
}

// TestLogsNamesWhatItCannotRead: an unknown app lists the installed ones; a scaled or
// absent pod says so.
func TestLogsNamesWhatItCannotRead(t *testing.T) {
	zero := int32(0)
	scaled := statefulSet("scaled", "scaled", 1, 1, 0, 0)
	scaled.Spec.Replicas = &zero

	for _, c := range []struct {
		name string
		obj  []runtime.Object
		app  string
		want string
	}{
		{
			name: "no apps at all",
			app:  "sonarr",
			want: `no app "sonarr": no apps are installed`,
		},
		{
			name: "an unknown app lists the installed ones",
			obj:  []runtime.Object{statefulSet("sonarr", "sonarr", 1, 1, 1, 1)},
			app:  "radarr",
			want: `no app "radarr": the apps are sonarr`,
		},
		{
			name: "scaled to zero",
			obj:  []runtime.Object{scaled},
			app:  "scaled",
			want: "scaled is scaled to zero, so it has no logs",
		},
		{
			name: "scaled to zero with its pod still going",
			obj:  []runtime.Object{scaled, instancePod("scaled", "scaled", true, time.Now(), 0, time.Time{}, "")},
			app:  "scaled",
			want: "scaled is scaled to zero, so it has no logs",
		},
		{
			name: "no pod yet",
			obj:  []runtime.Object{statefulSet("sonarr", "sonarr", 1, 1, 0, 1)},
			app:  "sonarr",
			want: "sonarr has no pod yet, so it has no logs",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var requests []logRequest
			cs := k8sfake.NewClientset(c.obj...)
			logsReactor(cs, "unused", &requests)
			_, err := NewWorkloadsFor("testbox", "s5n", cs).Logs(context.Background(), c.app, LogOptions{Lines: 5})
			if err == nil || err.Error() != c.want {
				t.Fatalf("Logs(%q) = %v, want %q", c.app, err, c.want)
			}
			if len(requests) != 0 {
				t.Fatalf("a refused read asked for %+v", requests)
			}
		})
	}
}

// TestLogsMapsReadErrors: a forbidden read is box's sentence; a bad request on an app
// that has not logged yet names its waiting reason.
func TestLogsMapsReadErrors(t *testing.T) {
	app := instancePod("sonarr", "sonarr", false, time.Time{}, 0, time.Time{}, "CrashLoopBackOff")
	app.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{ExitCode: 1}

	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{
			name: "forbidden",
			err:  apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "sonarr-0", errors.New("no")),
			want: "not allowed to read sonarr's logs",
		},
		{
			name: "no log yet",
			err:  apierrors.NewBadRequest("no log"),
			want: "sonarr has no logs yet: CrashLoopBackOff",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs := k8sfake.NewClientset(statefulSet("sonarr", "sonarr", 1, 1, 0, 1), app)
			logsErrorReactor(cs, c.err)
			_, err := NewWorkloadsFor("testbox", "s5n", cs).Logs(context.Background(), "sonarr", LogOptions{})
			if err == nil || err.Error() != c.want {
				t.Fatalf("Logs = %v, want %q", err, c.want)
			}
		})
	}
}
