package platform

// The host guard's read half: which networks the cluster uses, what a non-root
// hostNetwork pod still has to reach, whether every address the cluster hands out
// is inside those networks, and two live addresses the proof dials.
//
// On a cluster box installed the networks are the config box wrote
// (bootstrap's k0sNetworks); on anyone else's they are the API's own answer: the
// ServiceCIDR objects, or a server-side dry run the API refuses with the valid
// range, and every node's podCIDRs. The live check is the one that matters: a set
// that misses one address refuses nothing for it.

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/swizzin/s5n/internal/hostguard"
)

// GuardCluster is what the guard needs from the cluster. Its client-go half is
// guardKubernetes; a test hands it a fake clientset.
type GuardCluster interface {
	// Networks is the pod and service networks, by family, with no uids: those
	// are the host's.
	Networks(ctx context.Context) (hostguard.Spec, error)
	// Exemptions is the API server's and cluster DNS's ClusterIPs and ports.
	Exemptions(ctx context.Context) ([]hostguard.Exempt, error)
	// Outside names the first pod address or Service ClusterIP the spec does not
	// cover, or "" when every one is inside.
	Outside(ctx context.Context, spec hostguard.Spec) (string, error)
	// Targets is one live pod address and one Service ClusterIP the proof dials.
	Targets(ctx context.Context) ([]string, error)
}

// guardKubernetes is GuardCluster over a clientset.
type guardKubernetes struct {
	cs kubernetes.Interface
}

// NewGuardCluster builds the guard's client-go half: the reads detection makes,
// which a plan-only run makes too; nothing here writes.
func NewGuardCluster(kubeconfig string) (GuardCluster, error) {
	k, err := NewCluster(kubeconfig)
	if err != nil {
		return nil, err
	}
	return &guardKubernetes{cs: k.cs}, nil
}

// Networks is every node's pod CIDRs plus the service network.
func (g *guardKubernetes) Networks(ctx context.Context) (hostguard.Spec, error) {
	var spec hostguard.Spec
	nodes, err := g.cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return spec, fmt.Errorf("list Nodes to read the pod network: %w", err)
	}
	pod := map[string]bool{}
	for _, node := range nodes.Items {
		cidrs := node.Spec.PodCIDRs
		if len(cidrs) == 0 && node.Spec.PodCIDR != "" {
			cidrs = []string{node.Spec.PodCIDR}
		}
		for _, cidr := range cidrs {
			pod[cidr] = true
		}
	}
	if len(pod) == 0 {
		return spec, errors.New("no node reports a podCIDR, so box does not know the pod network")
	}
	service, err := g.serviceCIDRs(ctx)
	if err != nil {
		return spec, err
	}
	for _, cidr := range append(sortedKeys(pod), service...) {
		p, err := netip.ParsePrefix(cidr)
		if err != nil {
			return spec, fmt.Errorf("network %q: %w", cidr, err)
		}
		if p.Addr().Is4() {
			spec.V4 = append(spec.V4, cidr)
		} else {
			spec.V6 = append(spec.V6, cidr)
		}
	}
	return hostguard.Normalize(spec)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// serviceCIDRs is the cluster's service network: the ServiceCIDR objects when the
// API serves them, else the valid range in the refusal to a dry-run Service.
func (g *guardKubernetes) serviceCIDRs(ctx context.Context) ([]string, error) {
	list, err := g.cs.NetworkingV1().ServiceCIDRs().List(ctx, metav1.ListOptions{})
	if err == nil {
		var out []string
		for _, s := range list.Items {
			out = append(out, s.Spec.CIDRs...)
		}
		if len(out) > 0 {
			sort.Strings(out)
			return out, nil
		}
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read ServiceCIDRs: %w", err)
	}
	return g.serviceRange(ctx)
}

// serviceRange asks the API to refuse an address it cannot serve: the refusal
// names the range. The address is in 240.0.0.0/4, reserved and never a cluster's
// service network, so the dry run cannot pass.
func (g *guardKubernetes) serviceRange(ctx context.Context) ([]string, error) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "s5n-guard-range-probe", Namespace: metav1.NamespaceDefault},
		Spec: corev1.ServiceSpec{
			ClusterIPs: []string{"240.0.0.1"},
			Ports:      []corev1.ServicePort{{Port: 80}},
		},
	}
	_, err := g.cs.CoreV1().Services(metav1.NamespaceDefault).Create(ctx, svc, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	if err == nil {
		return nil, errors.New("the API accepted an address in 240.0.0.0/4 as a Service ClusterIP, so box could not read the service network")
	}
	cidr, ok := validRange(err.Error())
	if !ok {
		return nil, fmt.Errorf("read the service network: %w", err)
	}
	return []string{cidr}, nil
}

// validRange is the valid range in the API's own refusal. The message is pinned
// by a test: a bump that changes it fails here rather than in a cluster.
var validRangePattern = regexp.MustCompile(`range of valid IPs is ([0-9a-fA-F:.]+/[0-9]+)`)

func validRange(msg string) (string, bool) {
	m := validRangePattern.FindStringSubmatch(msg)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// Exemptions is the API server's Service and cluster DNS: a non-root
// hostNetwork pod dials both, on a cluster box did not install.
func (g *guardKubernetes) Exemptions(ctx context.Context) ([]hostguard.Exempt, error) {
	var out []hostguard.Exempt
	add := func(namespace, name string, udp bool) error {
		svc, err := g.cs.CoreV1().Services(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read Service %s/%s: %w", namespace, name, err)
		}
		for _, addr := range clusterIPs(svc) {
			for _, port := range svc.Spec.Ports {
				if udp && port.Protocol != corev1.ProtocolUDP {
					continue
				}
				if !udp && port.Protocol == corev1.ProtocolUDP {
					continue
				}
				out = append(out, hostguard.Exempt{Addr: addr, Port: int(port.Port), UDP: udp})
			}
		}
		return nil
	}
	if err := add(metav1.NamespaceDefault, "kubernetes", false); err != nil {
		return nil, err
	}
	// The cluster DNS Service has two names in the field, kube-dns and coredns.
	for _, name := range []string{"kube-dns", "coredns"} {
		if err := add(metav1.NamespaceSystem, name, false); err != nil {
			return nil, err
		}
		if err := add(metav1.NamespaceSystem, name, true); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// clusterIPs is every address a Service answers on: ClusterIPs when the API sets
// them, else the one ClusterIP, and never "None".
func clusterIPs(svc *corev1.Service) []string {
	var out []string
	for _, addr := range append(append([]string{}, svc.Spec.ClusterIPs...), svc.Spec.ClusterIP) {
		if addr == "" || addr == corev1.ClusterIPNone || addr == "None" {
			continue
		}
		if !contains(out, addr) {
			out = append(out, addr)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Outside is the live check: every non-hostNetwork pod address and every Service
// ClusterIP must fall in the sets. One that does not is named with its object,
// because a set that misses it refuses nothing for that address.
func (g *guardKubernetes) Outside(ctx context.Context, spec hostguard.Spec) (string, error) {
	pods, err := g.cs.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list Pods: %w", err)
	}
	for _, pod := range pods.Items {
		if pod.Spec.HostNetwork {
			continue
		}
		for _, ip := range podIPs(&pod) {
			addr, err := netip.ParseAddr(ip)
			if err != nil || !spec.In(addr) {
				return fmt.Sprintf("Pod %s/%s has address %s, which is outside the cluster's pod and service networks", pod.Namespace, pod.Name, ip), nil
			}
		}
	}
	services, err := g.cs.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list Services: %w", err)
	}
	for _, svc := range services.Items {
		for _, ip := range clusterIPs(&svc) {
			addr, err := netip.ParseAddr(ip)
			if err != nil || !spec.In(addr) {
				return fmt.Sprintf("Service %s/%s has ClusterIP %s, which is outside the cluster's pod and service networks", svc.Namespace, svc.Name, ip), nil
			}
		}
	}
	return "", nil
}

func podIPs(pod *corev1.Pod) []string {
	var out []string
	for _, ip := range pod.Status.PodIPs {
		if ip.IP != "" {
			out = append(out, ip.IP)
		}
	}
	if pod.Status.PodIP != "" && !contains(out, pod.Status.PodIP) {
		out = append(out, pod.Status.PodIP)
	}
	return out
}

// Targets is the proof's two addresses: one pod and the Service in front of it,
// with the port each answers on. The Gateway's proxy is preferred because every
// box has one after the platform step; any Service with a selector is the
// fallback, and none at all is "could not test".
func (g *guardKubernetes) Targets(ctx context.Context) ([]string, error) {
	services, err := g.cs.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Services: %w", err)
	}
	ordered := append(servicesIn(services.Items, EnvoyGatewayNamespace), servicesNotIn(services.Items, EnvoyGatewayNamespace)...)
	for _, svc := range ordered {
		if len(svc.Spec.Selector) == 0 || len(clusterIPs(&svc)) == 0 || len(svc.Spec.Ports) == 0 {
			continue
		}
		pods, err := g.cs.CoreV1().Pods(svc.Namespace).List(ctx, metav1.ListOptions{LabelSelector: selector(svc.Spec.Selector)})
		if err != nil {
			return nil, fmt.Errorf("list Pods for Service %s/%s: %w", svc.Namespace, svc.Name, err)
		}
		var pod *corev1.Pod
		for i := range pods.Items {
			if pods.Items[i].Spec.HostNetwork || pods.Items[i].Status.Phase != corev1.PodRunning {
				continue
			}
			if len(podIPs(&pods.Items[i])) > 0 {
				pod = &pods.Items[i]
				break
			}
		}
		if pod == nil {
			continue
		}
		port := svc.Spec.Ports[0]
		return []string{
			fmt.Sprintf("%s:%d", clusterIPs(&svc)[0], port.Port),
			fmt.Sprintf("%s:%d", podIPs(pod)[0], containerPort(port, pod)),
		}, nil
	}
	return nil, errors.New("the cluster has no Service with a pod behind it, so box has nothing to dial")
}

// servicesIn is the Services of one namespace, in name order: the Gateway's proxy
// is what the proof dials first, because every box has one.
func servicesIn(items []corev1.Service, namespace string) []corev1.Service {
	var out []corev1.Service
	for _, svc := range items {
		if svc.Namespace == namespace {
			out = append(out, svc)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func servicesNotIn(items []corev1.Service, namespace string) []corev1.Service {
	var out []corev1.Service
	for _, svc := range items {
		if svc.Namespace != namespace {
			out = append(out, svc)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// containerPort is where the pod answers for a Service port: a numeric
// targetPort, else the container port the targetPort names, else the Service's
// own port.
func containerPort(port corev1.ServicePort, pod *corev1.Pod) int {
	if port.TargetPort.IntVal > 0 {
		return int(port.TargetPort.IntVal)
	}
	if name := port.TargetPort.StrVal; name != "" {
		for _, c := range pod.Spec.Containers {
			for _, p := range c.Ports {
				if p.Name == name {
					return int(p.ContainerPort)
				}
			}
		}
	}
	return int(port.Port)
}

// selector is a Service's label selector as a List selector.
func selector(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, ",")
}
