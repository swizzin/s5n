package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/say"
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
	targets, err := hostCAWorkloadTargets(ctx, cs, namespace)
	if err != nil || len(targets) == 0 {
		return err
	}
	old, names, err := deletePodsForTargets(ctx, cs, namespace, targets)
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
	waited, stuck, err := waitForReplacements(ctx, cs, namespace, old, timeout, poll, func(not []string) {
		mu.Lock()
		waiting = not
		mu.Unlock()
	})
	if err != nil {
		handle.Failed(err)
		return fmt.Errorf("restarting pods that mount %s: %w", platform.HostCAName, err)
	}
	if !waited.Done {
		timeoutErr := fmt.Errorf("restarting pods that mount %s: %s not Ready after %s", platform.HostCAName, strings.Join(stuck, ", "), timeout)
		handle.Failed(timeoutErr)
		return timeoutErr
	}
	handle.Done("host CA: restarted " + strings.Join(names, ", "))
	return nil
}
