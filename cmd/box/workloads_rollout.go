package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/swizzin/s5n/internal/wait"
)

const (
	kindDeployment      = "deployment"
	kindStatefulSet     = "statefulset"
	ownerKindDeployment = "Deployment"
)

type workloadTarget struct {
	kind string
	name string
}

type stackedPod struct {
	name string
	uid  types.UID
}

// workloadReplicaOwners maps ReplicaSet names to their Deployment when a target
// is a Deployment; StatefulSet-only namespaces need no ReplicaSet read.
func workloadReplicaOwners(ctx context.Context, cs kubernetes.Interface, namespace string, targets map[workloadTarget]bool) (map[string]string, error) {
	needDeployments := false
	for target := range targets {
		if target.kind == kindDeployment {
			needDeployments = true
			break
		}
	}
	if !needDeployments {
		return nil, nil
	}
	sets, err := cs.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list ReplicaSets in %s: %w", namespace, err)
	}
	owners := map[string]string{}
	for i := range sets.Items {
		rs := &sets.Items[i]
		for _, ref := range rs.OwnerReferences {
			if ref.Kind == ownerKindDeployment {
				owners[rs.Name] = ref.Name
				break
			}
		}
	}
	return owners, nil
}

// deleteReplacementPod deletes one pod with its UID as a precondition; a pod
// already gone is not an error. The caller decides whether to skip a pod
// already terminating and how to word the failure.
func deleteReplacementPod(ctx context.Context, cs kubernetes.Interface, namespace, name string, uid types.UID) error {
	err := cs.CoreV1().Pods(namespace).Delete(ctx, name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// deletePodsForTargets deletes the pods owned by the named workloads and
// returns the deleted UIDs per workload plus the sorted workload names. A pod
// already terminating is left to its controller.
func deletePodsForTargets(ctx context.Context, cs kubernetes.Interface, namespace string, targets map[workloadTarget]bool) (map[workloadTarget]map[types.UID]bool, []string, error) {
	if len(targets) == 0 {
		return nil, nil, nil
	}
	replicaOwners, err := workloadReplicaOwners(ctx, cs, namespace, targets)
	if err != nil {
		return nil, nil, err
	}
	pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("list pods in %s: %w", namespace, err)
	}
	old := map[workloadTarget]map[types.UID]bool{}
	names := map[string]bool{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		target, ok := podWorkloadTarget(pod, replicaOwners)
		if !ok || !targets[target] {
			continue
		}
		if pod.DeletionTimestamp == nil {
			if err := deleteReplacementPod(ctx, cs, namespace, pod.Name, pod.UID); err != nil {
				return nil, nil, fmt.Errorf("delete pod %s in %s: %w", pod.Name, namespace, err)
			}
		}
		if old[target] == nil {
			old[target] = map[types.UID]bool{}
		}
		old[target][pod.UID] = true
		names[target.name] = true
	}
	if len(old) == 0 {
		return nil, nil, nil
	}
	list := make([]string, 0, len(names))
	for name := range names {
		list = append(list, name)
	}
	sort.Strings(list)
	return old, list, nil
}

// waitForReplacements polls until every target has a Ready replacement with a
// new UID or the budget expires. onWaiting, when set, receives the latest
// unready target descriptions after each poll.
func waitForReplacements(ctx context.Context, cs kubernetes.Interface, namespace string, old map[workloadTarget]map[types.UID]bool, timeout, poll time.Duration, onWaiting func([]string)) (wait.Waited, []string, error) {
	var notReady []string
	waited, err := wait.Until(ctx, timeout, poll, func(ctx context.Context) (bool, error) {
		ready, not, err := replacementsReady(ctx, cs, namespace, old)
		if err != nil {
			if onWaiting != nil {
				onWaiting(not)
			}
			return false, err
		}
		notReady = not
		if onWaiting != nil {
			onWaiting(not)
		}
		return ready, nil
	})
	return waited, notReady, err
}

// replacementsReady reports whether every target has at least as many Ready
// pods with new UIDs as pods deleted for it. A target still waiting names the
// replacement pod and the init or app container keeping it from Ready.
func replacementsReady(ctx context.Context, cs kubernetes.Interface, namespace string, old map[workloadTarget]map[types.UID]bool) (bool, []string, error) {
	pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, nil, fmt.Errorf("list pods in %s: %w", namespace, err)
	}
	targets := make(map[workloadTarget]bool, len(old))
	for target := range old {
		targets[target] = true
	}
	replicaOwners, err := workloadReplicaOwners(ctx, cs, namespace, targets)
	if err != nil {
		return false, nil, err
	}
	ready := map[workloadTarget]int{}
	pending := map[workloadTarget][]*corev1.Pod{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		target, ok := podWorkloadTarget(pod, replicaOwners)
		if !ok {
			continue
		}
		oldUIDs, tracked := old[target]
		if !tracked {
			continue
		}
		if pod.DeletionTimestamp == nil && podRunningAndReady(pod) && !oldUIDs[pod.UID] {
			ready[target]++
			continue
		}
		pending[target] = append(pending[target], pod)
	}
	keys := make([]workloadTarget, 0, len(old))
	for target := range old {
		keys = append(keys, target)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].kind+"/"+keys[i].name < keys[j].kind+"/"+keys[j].name
	})
	var notReady []string
	for _, target := range keys {
		if ready[target] < len(old[target]) {
			entry := target.kind + "/" + target.name
			if detail := waitingReplacement(pending[target], old[target]); detail != "" {
				entry += " (" + detail + ")"
			}
			notReady = append(notReady, entry)
		}
	}
	return len(notReady) == 0, notReady, nil
}

// waitingReplacement names the replacement pod a target is waiting on, never
// an old pod being deleted; the kubelet's init or app container state is what
// says why the pod is not Ready yet.
func waitingReplacement(pods []*corev1.Pod, old map[types.UID]bool) string {
	var best *corev1.Pod
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil || old[pod.UID] {
			continue
		}
		if best == nil || pod.Name < best.Name {
			best = pod
		}
	}
	if best == nil {
		return ""
	}
	return podWaitDetail(best)
}

// podWaitDetail names the container holding a pod before Ready: a running or
// waiting init container (for example wait-for-login), then the app container,
// then the pod's own phase or Ready condition.
func podWaitDetail(pod *corev1.Pod) string {
	for _, st := range pod.Status.InitContainerStatuses {
		if detail := containerWaitDetail(st, "init container"); detail != "" {
			return pod.Name + ": " + detail
		}
	}
	for _, st := range pod.Status.ContainerStatuses {
		if detail := containerWaitDetail(st, "container"); detail != "" {
			return pod.Name + ": " + detail
		}
	}
	if pod.Status.Phase != "" && pod.Status.Phase != corev1.PodRunning {
		return pod.Name + ": pod is " + strings.ToLower(string(pod.Status.Phase))
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status != corev1.ConditionTrue && cond.Reason != "" {
			return pod.Name + ": pod is not Ready (" + cond.Reason + ")"
		}
	}
	return pod.Name + ": not Ready"
}

// containerWaitDetail describes a container that has not finished its job: a
// waiting reason, a non-zero exit, or a container still running before Ready.
func containerWaitDetail(st corev1.ContainerStatus, role string) string {
	switch {
	case st.State.Waiting != nil:
		reason := strings.TrimSpace(st.State.Waiting.Reason)
		if reason == "" {
			reason = "waiting"
		}
		return role + " " + st.Name + " is waiting (" + reason + ")"
	case st.State.Terminated != nil && st.State.Terminated.ExitCode != 0:
		line := fmt.Sprintf("%s %s exited %d", role, st.Name, st.State.Terminated.ExitCode)
		if reason := strings.TrimSpace(st.State.Terminated.Reason); reason != "" {
			line += " (" + reason + ")"
		}
		return line
	case st.State.Running != nil:
		if role == "init container" {
			return role + " " + st.Name + " is running"
		}
		return role + " " + st.Name + " is running, not Ready"
	}
	return ""
}

// podWorkloadTarget maps a live pod to its Deployment or StatefulSet through
// its owner references; replicaOwners maps ReplicaSet names to their Deployment.
func podWorkloadTarget(pod *corev1.Pod, replicaOwners map[string]string) (workloadTarget, bool) {
	for _, ref := range pod.OwnerReferences {
		switch ref.Kind {
		case "StatefulSet":
			return workloadTarget{kind: kindStatefulSet, name: ref.Name}, true
		case ownerKindDeployment:
			return workloadTarget{kind: kindDeployment, name: ref.Name}, true
		case "ReplicaSet":
			if name, ok := replicaOwners[ref.Name]; ok {
				return workloadTarget{kind: kindDeployment, name: name}, true
			}
		}
	}
	return workloadTarget{}, false
}

// podRunningAndReady reports whether the kubelet has the pod Running with its
// Ready condition true.
func podRunningAndReady(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}
