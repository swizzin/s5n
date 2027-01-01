package platform

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/kube"
)

var _ bootstrap.IPv6Cluster = (*Kubernetes)(nil)

const (
	systemNamespace = "kube-system"
	appLabel        = "k8s-app"
	// k0s's own labels for its router and its DNS:
	// https://github.com/k0sproject/k0s/blob/v1.37.4%2Bk0s.0/pkg/component/controller/kuberouter.go
	// https://github.com/k0sproject/k0s/blob/v1.37.4%2Bk0s.0/pkg/component/controller/coredns.go
	routerApp = "kube-router"
	dnsApp    = "kube-dns"
)

func (k *Kubernetes) AnyIPv6(ctx context.Context) (bool, error) {
	nodes, err := k.cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	for _, node := range nodes.Items {
		networks := slices.Clone(node.Spec.PodCIDRs)
		for _, a := range node.Status.Addresses {
			if a.Type == corev1.NodeInternalIP {
				networks = append(networks, a.Address)
			}
		}
		if slices.ContainsFunc(networks, func(network string) bool { return strings.Contains(network, ":") }) {
			return true, nil
		}
	}
	return false, nil
}

func (k *Kubernetes) DeleteNodes(ctx context.Context) error {
	nodes, err := k.cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, node := range nodes.Items {
		if err := k.cs.CoreV1().Nodes().Delete(ctx, node.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func (k *Kubernetes) RestartRouter(ctx context.Context) error {
	return k.restartPods(ctx, systemNamespace, func(pod corev1.Pod) bool { return pod.Labels[appLabel] == routerApp })
}

func (k *Kubernetes) RestartPods(ctx context.Context, withoutIPv6 bool) error {
	return k.restartPods(ctx, metav1.NamespaceAll, func(pod corev1.Pod) bool {
		return !pod.Spec.HostNetwork && !finished(pod) && (!withoutIPv6 || !podHasIPv6(pod))
	})
}

func (k *Kubernetes) restartPods(ctx context.Context, namespace string, restart func(corev1.Pod) bool) error {
	pods, err := k.cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list pods: %w", err)
	}
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp != nil || metav1.GetControllerOf(&pod) == nil || !restart(pod) {
			continue
		}
		uid := pod.UID
		err := k.cs.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return fmt.Errorf("%s/%s: %w", pod.Namespace, pod.Name, err)
		}
	}
	return nil
}

// Kubernetes never adds a family to a Service by itself, also when the Service prefers both:
// https://github.com/kubernetes/kubernetes/blob/v1.37.4/pkg/registry/core/service/storage/alloc.go#L112
func (k *Kubernetes) AddIPv6ToServices(ctx context.Context) error {
	services, err := k.cs.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, service := range services.Items {
		policy := service.Spec.IPFamilyPolicy
		if policy == nil || *policy != corev1.IPFamilyPolicyPreferDualStack || !slices.Equal(service.Spec.IPFamilies, []corev1.IPFamily{corev1.IPv4Protocol}) {
			continue
		}
		_, err := k.cs.CoreV1().Services(service.Namespace).Patch(ctx, service.Name, types.MergePatchType,
			[]byte(`{"spec":{"ipFamilies":["IPv4","IPv6"]}}`), metav1.PatchOptions{FieldManager: kube.IPv6Manager})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("%s/%s: %w", service.Namespace, service.Name, err)
		}
	}
	return nil
}

func (k *Kubernetes) SystemReady(ctx context.Context) (bool, error) {
	pods, err := k.cs.CoreV1().Pods(systemNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, fmt.Errorf("list pods: %w", err)
	}
	seen := map[string]bool{}
	for _, pod := range pods.Items {
		if finished(pod) {
			continue
		}
		if pod.DeletionTimestamp != nil || !podIsReady(pod) {
			return false, nil
		}
		seen[pod.Labels[appLabel]] = true
	}
	return seen[routerApp] && seen[dnsApp], nil
}

func finished(pod corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

func podHasIPv6(pod corev1.Pod) bool {
	for _, ip := range pod.Status.PodIPs {
		if strings.Contains(ip.IP, ":") {
			return true
		}
	}
	return false
}

func podIsReady(pod corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
