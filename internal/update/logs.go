package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// ErrNoApp is an instance the release doesn't run (#576).
var ErrNoApp = errors.New("no app")

// LogOptions is what part of an instance's log to read.
type LogOptions struct {
	// Lines is how many lines from the end.
	Lines int64
	// Follow keeps the stream open for new lines.
	Follow bool
	// Previous reads the run before the current one.
	Previous bool
}

// Logs opens one instance's log. Before its app has started, that is the init container
// the pod is held by.
func (w *Workloads) Logs(ctx context.Context, instance string, o LogOptions) (io.ReadCloser, error) {
	list, err := w.Instances(ctx)
	if err != nil {
		return nil, err
	}
	var inst *Instance
	names := make([]string, 0, len(list))
	for i := range list {
		names = append(names, list[i].Name)
		if list[i].Name == instance {
			inst = &list[i]
		}
	}
	switch {
	case len(list) == 0:
		return nil, fmt.Errorf("%w %q: no apps are installed", ErrNoApp, instance)
	case inst == nil:
		return nil, fmt.Errorf("%w %q: the apps are %s", ErrNoApp, instance, strings.Join(names, ", "))
	case inst.Scaled:
		return nil, fmt.Errorf("%s is scaled to zero, so it has no logs", instance)
	case inst.NoPod:
		return nil, fmt.Errorf("%s has no pod yet, so it has no logs", instance)
	}
	pods, err := w.pods(ctx)
	if err != nil {
		return nil, err
	}
	pod := newestPods(pods)[instance]
	if pod == nil {
		return nil, fmt.Errorf("%s has no pod yet, so it has no logs", instance)
	}
	container := logContainer(pod, inst.App)
	if o.Previous {
		container = appContainer(pod, inst.App)
		if !ranBefore(pod, container) {
			return nil, fmt.Errorf("%s has no earlier run: it has not restarted", instance)
		}
	}
	stream, err := w.cs.CoreV1().Pods(w.namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
		Container: container, Follow: o.Follow, Previous: o.Previous, TailLines: &o.Lines,
	}).Stream(ctx)
	switch {
	case err == nil:
		return stream, nil
	case apierrors.IsForbidden(err):
		return nil, fmt.Errorf("not allowed to read %s's logs", instance)
	case apierrors.IsBadRequest(err) && inst.Reason != "":
		return nil, fmt.Errorf("%s has no logs yet: %s", instance, inst.Reason)
	default:
		return nil, fmt.Errorf("read %s's logs: %w", instance, err)
	}
}

// logContainer is the init container an app that has not started in this pod is held by,
// else the app's own. PodInitializing is the init containers running, after a reboot too;
// any other wait of a container that has run, such as a crash loop, is about its own log.
func logContainer(pod *corev1.Pod, app string) string {
	name := appContainer(pod, app)
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != name {
			continue
		}
		if waiting := status.State.Waiting; waiting != nil && waiting.Reason == "PodInitializing" {
			break
		}
		if status.State.Running != nil || status.State.Terminated != nil ||
			status.LastTerminationState.Terminated != nil || status.RestartCount > 0 {
			return name
		}
	}
	for _, status := range pod.Status.InitContainerStatuses {
		started := status.State.Running != nil || status.State.Terminated != nil || status.LastTerminationState.Terminated != nil
		finished := status.State.Terminated != nil && status.State.Terminated.ExitCode == 0
		if started && !finished {
			return status.Name
		}
	}
	return name
}

// ranBefore says a container has an ended run before the one it is in.
func ranBefore(pod *corev1.Pod, container string) bool {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == container {
			return status.LastTerminationState.Terminated != nil
		}
	}
	return false
}
