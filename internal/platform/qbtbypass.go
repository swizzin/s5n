package platform

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/swizzin/s5n/internal/qbtconf"
)

// qbtSourceAddr is the address a socket to target would carry. A UDP connect
// sends no packet, so asking the kernel costs nothing; tests replace it, because
// the answer is this host's routing table.
var qbtSourceAddr = func(target netip.Addr) (netip.Addr, bool) {
	conn, err := net.Dial("udp", net.JoinHostPort(target.String(), "9"))
	if err != nil {
		return netip.Addr{}, false
	}
	defer conn.Close()
	local, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return netip.Addr{}, false
	}
	addr, ok := netip.AddrFromSlice(local.IP)
	if !ok {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// QbtBypass is qBittorrent's login-skip list for this host: the cluster's pod
// network with the address its own sockets carry carved out of every block that
// holds it. Empty when the cluster names no pod network, which leaves the
// chart's default list.
func QbtBypass(ctx context.Context, kubeconfig string) ([]string, error) {
	k, err := NewCluster(kubeconfig)
	if err != nil {
		return nil, err
	}
	return k.qbtBypass(ctx)
}

func (k *Kubernetes) qbtBypass(ctx context.Context) ([]string, error) {
	cidrs, err := k.allPodCIDRs(ctx)
	if err != nil {
		return nil, err
	}
	if len(cidrs) == 0 {
		return nil, nil
	}
	var hosts []string
	for _, raw := range cidrs {
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			return nil, fmt.Errorf("pod network %q: %w", raw, err)
		}
		if addr, ok := qbtSourceAddr(probeAddr(p)); ok {
			hosts = append(hosts, addr.String())
		}
	}
	return qbtconf.BypassSubnets(cidrs, hosts)
}

// allPodCIDRs is every block a node owns, both families: spec.podCIDR is the
// primary and spec.podCIDRs the dual-stack list.
func (k *Kubernetes) allPodCIDRs(ctx context.Context) ([]string, error) {
	nodes, err := k.cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Nodes to read the pod network: %w", err)
	}
	seen := map[string]bool{}
	var out []string
	for _, node := range nodes.Items {
		for _, cidr := range append([]string{node.Spec.PodCIDR}, node.Spec.PodCIDRs...) {
			if cidr == "" || seen[cidr] {
				continue
			}
			seen[cidr] = true
			out = append(out, cidr)
		}
	}
	sort.Strings(out)
	return out, nil
}

// probeAddr is an address inside p a socket can be aimed at: the block's first
// host, or the block itself when it holds one address.
func probeAddr(p netip.Prefix) netip.Addr {
	if first := p.Addr().Next(); first.IsValid() && p.Contains(first) {
		return first
	}
	return p.Addr()
}
