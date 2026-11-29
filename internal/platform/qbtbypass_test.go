package platform

import (
	"context"
	"net/netip"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// withSourceAddr swaps the routing-table answer for the test's, and restores it
// when the test ends.
func withSourceAddr(t *testing.T, f func(target netip.Addr) (netip.Addr, bool)) {
	t.Helper()
	old := qbtSourceAddr
	qbtSourceAddr = f
	t.Cleanup(func() { qbtSourceAddr = old })
}

// Both node fields are read: a dual-stack cluster names the second family only
// in spec.podCIDRs, and a block named twice is one block.
func TestAllPodCIDRsReadsBothFamilies(t *testing.T) {
	k := &Kubernetes{cs: fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a"},
			Spec: corev1.NodeSpec{PodCIDR: "10.244.0.0/24", PodCIDRs: []string{"10.244.0.0/24"}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "b"},
			Spec: corev1.NodeSpec{PodCIDR: "10.244.1.0/24", PodCIDRs: []string{"10.244.1.0/24", "fd00:10:244:1::/64"}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "c"}},
	)}
	got, err := k.allPodCIDRs(context.Background())
	if err != nil {
		t.Fatalf("all pod CIDRs: %v", err)
	}
	want := []string{"10.244.0.0/24", "10.244.1.0/24", "fd00:10:244:1::/64"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("all pod CIDRs = %v, want %v (both families, one entry per block)", got, want)
	}
}

// The list is the pod network minus the address this host's sockets carry; a
// block the host has no route into is left whole.
func TestQbtBypassCarvesTheHostOutOfEveryBlock(t *testing.T) {
	withSourceAddr(t, func(target netip.Addr) (netip.Addr, bool) {
		if target == netip.MustParseAddr("10.244.0.1") {
			return netip.MustParseAddr("10.244.0.1"), true
		}
		return netip.Addr{}, false
	})
	k := &Kubernetes{cs: fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: corev1.NodeSpec{PodCIDR: "10.244.0.0/24"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "b"}, Spec: corev1.NodeSpec{PodCIDR: "10.244.1.0/24"}},
	)}
	got, err := k.qbtBypass(context.Background())
	if err != nil {
		t.Fatalf("qbt bypass: %v", err)
	}
	want := []string{
		"10.244.0.0/32", "10.244.0.2/31", "10.244.0.4/30", "10.244.0.8/29",
		"10.244.0.16/28", "10.244.0.32/27", "10.244.0.64/26", "10.244.0.128/25",
		"10.244.1.0/24",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("qbt bypass = %v, want %v", got, want)
	}
}

// IPv6 is carved the same way, and the answer stays exact: every other address
// in the block is still covered.
func TestQbtBypassCarvesIPv6(t *testing.T) {
	withSourceAddr(t, func(netip.Addr) (netip.Addr, bool) {
		return netip.MustParseAddr("fd00:10:244:1::1"), true
	})
	k := &Kubernetes{cs: fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a"},
			Spec: corev1.NodeSpec{PodCIDR: "fd00:10:244:1::/64"}},
	)}
	got, err := k.qbtBypass(context.Background())
	if err != nil {
		t.Fatalf("qbt bypass: %v", err)
	}
	// One address removed from a /64 leaves 64 prefixes: 1, 2, 4, ... 2^63.
	if len(got) != 64 {
		t.Fatalf("qbt bypass has %d prefixes, want 64", len(got))
	}
	if got[0] != "fd00:10:244:1::/128" || got[len(got)-1] != "fd00:10:244:1:8000::/65" {
		t.Fatalf("qbt bypass spans %s .. %s, want the block minus ::1", got[0], got[len(got)-1])
	}
	host := netip.MustParseAddr("fd00:10:244:1::1")
	for _, subnet := range got {
		if netip.MustParsePrefix(subnet).Contains(host) {
			t.Fatalf("%s still admits the host's own address", subnet)
		}
	}
}

// A cluster that names no pod network gets the chart's default list: the call
// returns nothing for box to write.
func TestQbtBypassWithoutAPodNetworkIsEmpty(t *testing.T) {
	withSourceAddr(t, func(netip.Addr) (netip.Addr, bool) {
		t.Fatal("asked the routing table with no pod network")
		return netip.Addr{}, false
	})
	k := &Kubernetes{cs: fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a"}},
	)}
	got, err := k.qbtBypass(context.Background())
	if err != nil {
		t.Fatalf("qbt bypass: %v", err)
	}
	if got != nil {
		t.Fatalf("qbt bypass = %v, want none", got)
	}
}
