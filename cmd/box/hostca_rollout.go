package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/wait"
)

// podSpecUsesConfigMap reports whether a pod template mounts the named
// ConfigMap, directly or through a projected volume.
func podSpecUsesConfigMap(spec corev1.PodSpec, name string) bool {
	for _, volume := range spec.Volumes {
		if volume.ConfigMap != nil && volume.ConfigMap.Name == name {
			return true
		}
		if volume.Projected != nil {
			for _, source := range volume.Projected.Sources {
				if source.ConfigMap != nil && source.ConfigMap.Name == name {
					return true
				}
			}
		}
	}
	return false
}

// hostCAWorkloadTargets lists the Deployments and StatefulSets in namespace
// whose pods mount box's host-CA ConfigMap.
func hostCAWorkloadTargets(ctx context.Context, cs kubernetes.Interface, namespace string) (map[workloadTarget]bool, error) {
	targets := map[workloadTarget]bool{}
	deployments, err := cs.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Deployments in %s: %w", namespace, err)
	}
	for i := range deployments.Items {
		d := &deployments.Items[i]
		if podSpecUsesConfigMap(d.Spec.Template.Spec, platform.HostCAName) {
			targets[workloadTarget{kind: kindDeployment, name: d.Name}] = true
		}
	}
	sets, err := cs.AppsV1().StatefulSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list StatefulSets in %s: %w", namespace, err)
	}
	for i := range sets.Items {
		s := &sets.Items[i]
		if podSpecUsesConfigMap(s.Spec.Template.Spec, platform.HostCAName) {
			targets[workloadTarget{kind: kindStatefulSet, name: s.Name}] = true
		}
	}
	return targets, nil
}

// hostCAReplicaOwners maps ReplicaSet names to their Deployment when a target
// is a Deployment; StatefulSet-only namespaces need no ReplicaSet read.
func hostCAReplicaOwners(ctx context.Context, cs kubernetes.Interface, namespace string, targets map[workloadTarget]bool) (map[string]string, error) {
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

// deleteHostCAPod deletes one pod with its UID as a precondition; a pod already
// terminating or gone is left to its controller.
func deleteHostCAPod(ctx context.Context, cs kubernetes.Interface, namespace string, pod *corev1.Pod) error {
	if pod.DeletionTimestamp != nil {
		return nil
	}
	uid := pod.UID
	err := cs.CoreV1().Pods(namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid},
	})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete pod %s in %s: %w", pod.Name, namespace, err)
	}
	return nil
}

// deleteHostCAPods deletes the pods owned by workloads that mount the host-CA
// ConfigMap and returns the deleted UIDs per workload plus the sorted names.
func deleteHostCAPods(ctx context.Context, cs kubernetes.Interface, namespace string) (map[workloadTarget]map[types.UID]bool, []string, error) {
	targets, err := hostCAWorkloadTargets(ctx, cs, namespace)
	if err != nil || len(targets) == 0 {
		return nil, nil, err
	}
	replicaOwners, err := hostCAReplicaOwners(ctx, cs, namespace, targets)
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
		if err := deleteHostCAPod(ctx, cs, namespace, pod); err != nil {
			return nil, nil, err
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

// hostCARolloutWait bounds the restart of pods that mount box's host CA. They
// are running apps restarted for a written root, not a first install: two
// minutes lets a replacement start and reports a stuck one well before
// configure's own wait would time out.
const hostCARolloutWait = 2 * time.Minute

// restartHostCAWorkloads rolls the pods that keep the host-CA certificate in
// their process trust pool, after the anchor ConfigMap was written or replaced.
func restartHostCAWorkloads(ctx context.Context, cs kubernetes.Interface, namespace string, out say.Reporter) error {
	return restartHostCAWorkloadsFor(ctx, cs, namespace, out, hostCARolloutWait, 2*time.Second)
}

func restartHostCAWorkloadsFor(ctx context.Context, cs kubernetes.Interface, namespace string, out say.Reporter, timeout, poll time.Duration) error {
	old, names, err := deleteHostCAPods(ctx, cs, namespace)
	if err != nil {
		return err
	}
	if len(old) == 0 {
		return nil
	}
	r := say.Or(out, nil)
	var mu sync.Mutex
	var waiting []string
	handle := r.Start(say.Op{
		Label:  "waiting for " + strings.Join(names, ", ") + " to mount " + platform.HostCAName,
		Plain:  fmt.Sprintf("waiting up to %s for pods mounting %s to be Ready: %s", timeout, platform.HostCAName, strings.Join(names, ", ")),
		Budget: timeout,
		Source: func() string {
			mu.Lock()
			defer mu.Unlock()
			if len(waiting) == 0 {
				return ""
			}
			return "waiting for " + strings.Join(waiting, ", ")
		},
	})
	waited, err := wait.Until(ctx, timeout, poll, func(ctx context.Context) (bool, error) {
		ready, not, err := replacementsReady(ctx, cs, namespace, old)
		mu.Lock()
		waiting = not
		mu.Unlock()
		return ready, err
	})
	if err != nil {
		handle.Failed(err)
		return fmt.Errorf("restarting pods that mount %s: %w", platform.HostCAName, err)
	}
	if !waited.Done {
		mu.Lock()
		stuck := append([]string(nil), waiting...)
		mu.Unlock()
		timeoutErr := fmt.Errorf("restarting pods that mount %s: %s not Ready after %s", platform.HostCAName, strings.Join(stuck, ", "), timeout)
		handle.Failed(timeoutErr)
		return timeoutErr
	}
	handle.Done("host CA: restarted " + strings.Join(names, ", "))
	return nil
}
