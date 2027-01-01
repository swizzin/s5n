package platform

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func ipv6Pod(namespace, name, app string, change func(*corev1.Pod), ips ...string) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: name, Labels: map[string]string{appLabel: app},
			OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: name, Controller: new(true)}},
		},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
	for _, ip := range ips {
		pod.Status.PodIPs = append(pod.Status.PodIPs, corev1.PodIP{IP: ip})
	}
	if change != nil {
		change(pod)
	}
	return pod
}

func podNames(t *testing.T, k *Kubernetes) []string {
	t.Helper()
	pods, err := k.cs.CoreV1().Pods("").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, pod := range pods.Items {
		names = append(names, pod.Name)
	}
	slices.Sort(names)
	return names
}

func TestOnlyThePodsThatNeedItRestart(t *testing.T) {
	pods := func() *Kubernetes {
		onHost := func(p *corev1.Pod) { p.Spec.HostNetwork = true }
		done := func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }
		return &Kubernetes{cs: fake.NewClientset([]runtime.Object{
			ipv6Pod("kube-system", "router", routerApp, onHost, "192.0.2.10"),
			ipv6Pod("kube-system", "dns", dnsApp, nil, "10.244.0.2"),
			ipv6Pod("s5n-root", "both", "", nil, "10.244.0.3", "fd5a:5a5a::3"),
			ipv6Pod("s5n-root", "ipv4", "", nil, "10.244.0.4"),
			ipv6Pod("s5n-root", "shell", "", func(p *corev1.Pod) { p.OwnerReferences = nil }, "10.244.0.6"),
			ipv6Pod("s5n-root", "job", "", done, "10.244.0.5"),
		}...)}
	}
	for name, c := range map[string]struct {
		restart func(*Kubernetes) error
		left    []string
	}{
		"without IPv6": {func(k *Kubernetes) error { return k.RestartPods(t.Context(), true) }, []string{"both", "job", "router", "shell"}},
		"all":          {func(k *Kubernetes) error { return k.RestartPods(t.Context(), false) }, []string{"job", "router", "shell"}},
		"the router":   {func(k *Kubernetes) error { return k.RestartRouter(t.Context()) }, []string{"both", "dns", "ipv4", "job", "shell"}},
	} {
		t.Run(name, func(t *testing.T) {
			k := pods()
			if err := c.restart(k); err != nil {
				t.Fatal(err)
			}
			if got := podNames(t, k); !slices.Equal(got, c.left) {
				t.Errorf("left %v, want %v", got, c.left)
			}
		})
	}
}

func TestSystemReady(t *testing.T) {
	leaving := func(p *corev1.Pod) { p.DeletionTimestamp = &metav1.Time{}; p.Finalizers = []string{"test/keep"} }
	starting := func(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionFalse }
	router := ipv6Pod("kube-system", "router", routerApp, nil)
	dns := ipv6Pod("kube-system", "dns", dnsApp, nil)
	for name, c := range map[string]struct {
		pods []runtime.Object
		want bool
	}{
		"both run":                    {[]runtime.Object{router, dns}, true},
		"a broken app elsewhere":      {[]runtime.Object{router, dns, ipv6Pod("s5n-root", "app", "", starting)}, true},
		"no DNS yet":                  {[]runtime.Object{router}, false},
		"no router yet":               {[]runtime.Object{dns}, false},
		"DNS starts":                  {[]runtime.Object{router, ipv6Pod("kube-system", "dns", dnsApp, starting)}, false},
		"the old router still leaves": {[]runtime.Object{router, dns, ipv6Pod("kube-system", "old", routerApp, leaving)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := (&Kubernetes{cs: fake.NewClientset(c.pods...)}).SystemReady(t.Context())
			if err != nil || got != c.want {
				t.Errorf("SystemReady() = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

func TestEveryNodeIsDeleted(t *testing.T) {
	k := &Kubernetes{cs: fake.NewClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "box"}})}
	if err := k.DeleteNodes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if nodes, _ := k.cs.CoreV1().Nodes().List(t.Context(), metav1.ListOptions{}); len(nodes.Items) != 0 {
		t.Errorf("%d nodes are left", len(nodes.Items))
	}
}

func TestAnyIPv6SeesANodeThatLostItsAddress(t *testing.T) {
	for name, c := range map[string]struct {
		node corev1.Node
		want bool
	}{
		"IPv4 only":         {corev1.Node{Spec: corev1.NodeSpec{PodCIDRs: []string{"10.244.0.0/24"}}}, false},
		"only the network":  {corev1.Node{Spec: corev1.NodeSpec{PodCIDRs: []string{"10.244.0.0/24", "fd5a:5a5a::/117"}}}, true},
		"only the address":  {corev1.Node{Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "2001:db8::10"}}}}, true},
		"an IPv6-like name": {corev1.Node{Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: "a:b"}}}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := (&Kubernetes{cs: fake.NewClientset(&c.node)}).AnyIPv6(t.Context())
			if err != nil || got != c.want {
				t.Errorf("AnyIPv6() = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

func TestOnlyServicesThatPreferBothGetIPv6(t *testing.T) {
	service := func(name string, policy corev1.IPFamilyPolicy, families ...corev1.IPFamily) *corev1.Service {
		return &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Namespace: "s5n-root", Name: name},
			Spec:       corev1.ServiceSpec{IPFamilyPolicy: &policy, IPFamilies: families},
		}
	}
	k := &Kubernetes{cs: fake.NewClientset(
		service("peers", corev1.IPFamilyPolicyPreferDualStack, corev1.IPv4Protocol),
		service("both", corev1.IPFamilyPolicyPreferDualStack, corev1.IPv6Protocol, corev1.IPv4Protocol),
		service("web", corev1.IPFamilyPolicySingleStack, corev1.IPv4Protocol),
	)}
	if err := k.AddIPv6ToServices(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]corev1.IPFamily{
		"peers": {corev1.IPv4Protocol, corev1.IPv6Protocol},
		"both":  {corev1.IPv6Protocol, corev1.IPv4Protocol},
		"web":   {corev1.IPv4Protocol},
	} {
		got, err := k.cs.CoreV1().Services("s5n-root").Get(t.Context(), name, metav1.GetOptions{})
		if err != nil || !slices.Equal(got.Spec.IPFamilies, want) {
			t.Errorf("%s has %v, %v; want %v", name, got.Spec.IPFamilies, err, want)
		}
	}
}
