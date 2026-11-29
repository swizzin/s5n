package platform

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/swizzin/s5n/internal/hostguard"
)

func guardCluster(cs *fake.Clientset) *guardKubernetes { return &guardKubernetes{cs: cs} }

func TestGuardNetworksReadsNodesAndServiceCIDRs(t *testing.T) {
	cs := fake.NewClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: corev1.NodeSpec{PodCIDRs: []string{"10.244.0.0/24", "fd00::/64"}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "b"}, Spec: corev1.NodeSpec{PodCIDR: "10.245.0.0/24"}},
		&networkingv1.ServiceCIDR{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes"}, Spec: networkingv1.ServiceCIDRSpec{CIDRs: []string{"10.96.0.0/12"}}},
	)
	spec, err := guardCluster(cs).Networks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(spec.V4, " "), "10.96.0.0/12 10.244.0.0/24 10.245.0.0/24"; got != want {
		t.Errorf("V4 = %q, want %q", got, want)
	}
	if got, want := strings.Join(spec.V6, " "), "fd00::/64"; got != want {
		t.Errorf("V6 = %q, want %q", got, want)
	}
}

func TestGuardNetworksFallsBackToTheRefusalOfADryRunService(t *testing.T) {
	cs := fake.NewClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: corev1.NodeSpec{PodCIDR: "10.244.0.0/24"}},
	)
	cs.PrependReactor("list", "servicecidrs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(networkingv1.Resource("servicecidrs"), "")
	})
	cs.PrependReactor("create", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewBadRequest(`Service "s5n-guard-range-probe" is invalid: spec.clusterIPs[0]: Invalid value: []string{"240.0.0.1"}: failed to allocate IP 240.0.0.1: provided IP is not in the valid range. The range of valid IPs is 10.96.0.0/12`)
	})
	spec, err := guardCluster(cs).Networks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(spec.V4, " "), "10.96.0.0/12 10.244.0.0/24"; got != want {
		t.Errorf("V4 = %q, want %q", got, want)
	}
}

func TestValidRangeReadsTheAPIsWording(t *testing.T) {
	msg := `Service "x" is invalid: spec.clusterIPs[0]: Invalid value: []string{"240.0.0.1"}: failed to allocate IP 240.0.0.1: provided IP is not in the valid range. The range of valid IPs is 10.96.0.0/12`
	if got, ok := validRange(msg); !ok || got != "10.96.0.0/12" {
		t.Fatalf("validRange = %q, %v", got, ok)
	}
	if _, ok := validRange("something else"); ok {
		t.Error("validRange found a range in a message without one")
	}
}

func TestGuardExemptionsAreTheAPIServerAndDNS(t *testing.T) {
	cs := fake.NewClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: "default"}, Spec: corev1.ServiceSpec{ClusterIP: "10.96.0.1", Ports: []corev1.ServicePort{{Port: 443}}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kube-dns", Namespace: "kube-system"}, Spec: corev1.ServiceSpec{ClusterIP: "10.96.0.10", Ports: []corev1.ServicePort{{Port: 53, Protocol: corev1.ProtocolTCP}, {Port: 53, Protocol: corev1.ProtocolUDP}}}},
	)
	got, err := guardCluster(cs).Exemptions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []hostguard.Exempt{
		{Addr: "10.96.0.1", Port: 443},
		{Addr: "10.96.0.10", Port: 53},
		{Addr: "10.96.0.10", Port: 53, UDP: true},
	}
	if len(got) != len(want) {
		t.Fatalf("Exemptions = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Exemptions[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestGuardOutsideNamesTheObjectThatIsNotCovered(t *testing.T) {
	spec, err := hostguard.Normalize(hostguard.Spec{V4: []string{"10.244.0.0/16", "10.96.0.0/12"}})
	if err != nil {
		t.Fatal(err)
	}
	cs := fake.NewClientset(
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "inside", Namespace: "ns"}, Status: corev1.PodStatus{PodIP: "10.244.1.5"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hostnet", Namespace: "ns"}, Spec: corev1.PodSpec{HostNetwork: true}, Status: corev1.PodStatus{PodIP: "192.0.2.10"}},
	)
	outside, err := guardCluster(cs).Outside(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if outside != "" {
		t.Fatalf("Outside = %q, want every address inside", outside)
	}

	cs = fake.NewClientset(
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "headless", Namespace: "ns"}, Spec: corev1.ServiceSpec{ClusterIP: "None"}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "outside", Namespace: "ns"}, Spec: corev1.ServiceSpec{ClusterIP: "10.200.0.1"}},
	)
	outside, err = guardCluster(cs).Outside(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outside, "Service ns/outside") || !strings.Contains(outside, "10.200.0.1") {
		t.Errorf("Outside = %q, want the Service and its address", outside)
	}
}

func TestGuardTargetsAreTheProxyPodAndItsService(t *testing.T) {
	cs := fake.NewClientset(
		// A Service that sorts first by namespace, to prove the Gateway's proxy
		// is what the proof dials.
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "webhook", Namespace: "cert-manager"},
			Spec: corev1.ServiceSpec{
				ClusterIP: "10.96.40.1",
				Selector:  map[string]string{"app": "webhook"},
				Ports:     []corev1.ServicePort{{Port: 443, TargetPort: intstr.FromString("https")}},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "envoy-s5n-gateway", Namespace: "envoy-gateway-system"},
			Spec: corev1.ServiceSpec{
				ClusterIP: "10.96.50.1",
				Selector:  map[string]string{"app": "envoy"},
				Ports:     []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromString("http")}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "envoy-1", Namespace: "envoy-gateway-system", Labels: map[string]string{"app": "envoy"}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 10000}},
			}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.0.7"},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "webhook-1", Namespace: "cert-manager", Labels: map[string]string{"app": "webhook"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.244.0.8"},
		},
	)
	got, err := guardCluster(cs).Targets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "10.96.50.1:80" || got[1] != "10.244.0.7:10000" {
		t.Fatalf("Targets = %v, want the Service on 80 and the pod on 10000", got)
	}
}
