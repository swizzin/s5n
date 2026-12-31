package platform

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/kube"
)

type hostNet struct {
	held   []string
	uplink bootstrap.Uplink
}

func (h hostNet) Uplink() (bootstrap.Uplink, error) { return h.uplink, nil }

func (h hostNet) InterfaceFor(addr string) (bootstrap.Link, bool) {
	return bootstrap.Link{Name: "eth0", Addrs: []netip.Addr{netip.MustParseAddr(addr)}}, slices.Contains(h.held, addr)
}

func dualStackFixture() *fixture {
	f := newFixture()
	f.cl.ipv6 = "2600:1f18::10"
	f.d.Net = hostNet{held: []string{"192.0.2.10", "2600:1f18::10"}}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	f.rel.versions = map[string]string{
		EnvoyGatewayNamespace + "/" + EnvoyGatewayRelease: pins.EnvoyGateway,
		MetalLBNamespace + "/" + MetalLBRelease:           pins.MetalLB,
		CertManagerNamespace + "/" + CertManagerRelease:   pins.CertManager,
	}
	return f
}

func TestADualStackGatewayGetsItsPoolFirst(t *testing.T) {
	f := dualStackFixture()
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	proxy := slices.IndexFunc(f.cl.writes, func(docs []map[string]any) bool {
		kind, _, _ := objectMeta(docs[0])
		return kind == "EnvoyProxy"
	})
	if proxy < 1 {
		t.Fatalf("no EnvoyProxy was applied: %v", f.cl.writes)
	}
	pool := f.cl.writes[proxy-1][0]
	if got, want := fmt.Sprint(pool["spec"]), "map[addresses:[192.0.2.10/32 2600:1f18::10/128]]"; got != want {
		t.Errorf("the write before the EnvoyProxy is %s, want the pool %s", got, want)
	}
	if got := fmt.Sprint(f.cl.writes[proxy][0]["spec"]); got != "map[ipFamily:DualStack]" {
		t.Errorf("the EnvoyProxy is %s", got)
	}
	if !slices.Equal(f.cl.managers, []string{kube.IPv6Manager}) {
		t.Errorf("managers = %v, want the IPv6 half under its own", f.cl.managers)
	}
	if got, want := f.probe.asked, []string{"192.0.2.10", "2600:1f18::10", "192.0.2.10"}; !slices.Equal(got, want) {
		t.Errorf("asked %v, want %v", got, want)
	}
}

func TestTheGatewayStaysIPv4(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"on an IPv4 cluster":          func(f *fixture) { f.cl.ipv6 = "" },
		"with someone else's MetalLB": func(f *fixture) { delete(f.rel.versions, MetalLBNamespace+"/"+MetalLBRelease) },
		"with someone else's Envoy": func(f *fixture) {
			f.rel.unowned = map[string]bool{EnvoyGatewayNamespace + "/" + EnvoyGatewayRelease: true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := dualStackFixture()
			change(f)
			if _, err := f.d.gatewayIPv6(context.Background(), f.cl); err != nil {
				t.Fatal(err)
			}
			if len(f.cl.writes) != 0 {
				t.Errorf("box wrote %v", f.cl.writes)
			}
		})
	}
}

func TestThePoolFollowsTheHostsIPv6Address(t *testing.T) {
	const now = "2600:1f18::99"
	for _, tc := range []struct {
		name string
		net  hostNet
		want string
	}{
		{"unchanged", hostNet{held: []string{"192.0.2.10", "2600:1f18::10"}, uplink: bootstrap.Uplink{Address6: now}}, "2600:1f18::10"},
		{"changed", hostNet{held: []string{"192.0.2.10"}, uplink: bootstrap.Uplink{Address6: now}}, now},
		{"gone", hostNet{held: []string{"192.0.2.10"}}, "2600:1f18::10"},
		{"another host", hostNet{uplink: bootstrap.Uplink{Address6: now}}, "2600:1f18::10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := dualStackFixture()
			f.d.Net = tc.net
			got, err := f.d.nodeAddresses(context.Background(), f.cl)
			if err != nil || !slices.Equal(got, []string{"192.0.2.10", tc.want}) {
				t.Errorf("addresses = %v (%v), want 192.0.2.10 and %s", got, err, tc.want)
			}
		})
	}
}

func TestThePoolKeepsItsIPv6AddressWhenTheNodeNamesNone(t *testing.T) {
	f := dualStackFixture()
	f.cl.ipv6 = ""
	f.cl.objects["IPAddressPool/"+MetalLBNamespace+"/"+MetalLBPoolName] = map[string]any{
		"spec": map[string]any{"addresses": []any{"192.0.2.9/32", "2600:1f18::10/128"}},
	}
	if err := f.d.applyPool(context.Background(), f.cl); err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(f.cl.writes[0][0]["spec"]), "map[addresses:[192.0.2.10/32 2600:1f18::10/128]]"; got != want {
		t.Errorf("pool = %s, want %s", got, want)
	}
}

func TestASilentIPv6AddressIsAWarning(t *testing.T) {
	f := dualStackFixture()
	f.probe.reachErr = errors.New("connection refused")
	f.d.reachableIPv6(context.Background(), "2600:1f18::10")
	if want := "nothing answers on 2600:1f18::10, so your apps only open over IPv4: connection refused"; !strings.Contains(f.log.String(), want) {
		t.Errorf("box said %q, want %q", f.log, want)
	}
}

func TestNodeIPv6NeedsAnIPv6PodNetwork(t *testing.T) {
	addresses := corev1.NodeStatus{Addresses: []corev1.NodeAddress{
		{Type: corev1.NodeInternalIP, Address: "192.0.2.10"},
		{Type: corev1.NodeInternalIP, Address: "2600:1f18::10"},
	}}
	for cidrs, want := range map[string]string{"10.244.0.0/24": "", "10.244.0.0/24 fd5a:5a5a::/117": "2600:1f18::10"} {
		k := &Kubernetes{cs: fake.NewSimpleClientset(&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "a"},
			Spec:       corev1.NodeSpec{PodCIDRs: strings.Fields(cidrs)},
			Status:     addresses,
		})}
		if got, err := k.NodeIPv6(context.Background()); err != nil || got != want {
			t.Errorf("with %s: %q (%v), want %q", cidrs, got, err, want)
		}
	}
}

func TestTheGatewaysAddressIsItsIPv4One(t *testing.T) {
	for want, addresses := range map[string][]string{
		"192.0.2.10":    {"2600:1f18::10", "192.0.2.10"},
		"2600:1f18::10": {"2600:1f18::10"},
	} {
		if got := answerOf(gatewayObject(addresses)).Address; got != want {
			t.Errorf("address of %v = %q, want %q", addresses, got, want)
		}
	}
}
