package nft

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"syscall"
	"testing"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"

	"github.com/swizzin/s5n/internal/hostguard"
)

func testSpec(t *testing.T) hostguard.Spec {
	t.Helper()
	spec, err := hostguard.Normalize(hostguard.Spec{
		V4:      []string{"10.244.0.0/16", "10.96.0.0/12"},
		V6:      []string{"fd00::/64"},
		Trusted: []int{972, 973},
		Exempt: []hostguard.Exempt{
			{Addr: "10.96.0.1", Port: 443},
			{Addr: "10.96.0.10", Port: 53, UDP: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestSetsAreIntervalsOfTheFamily(t *testing.T) {
	sets := Sets(testSpec(t))
	if len(sets) != 3 {
		t.Fatalf("Sets = %d, want 3", len(sets))
	}
	if sets[0].Name != SetV4 || sets[0].KeyType != nftables.TypeIPAddr || !sets[0].Interval {
		t.Fatalf("v4 set = %+v", sets[0])
	}
	// 10.96.0.0/12 then 10.244.0.0/16: a start and an exclusive end each.
	want := [][4]byte{
		{10, 96, 0, 0}, {10, 112, 0, 0},
		{10, 244, 0, 0}, {10, 245, 0, 0},
	}
	if len(sets[0].Elements) != len(want) {
		t.Fatalf("v4 elements = %d, want %d", len(sets[0].Elements), len(want))
	}
	for i, w := range want {
		if got := sets[0].Elements[i].Key; !bytes.Equal(got, w[:]) {
			t.Errorf("element %d = %v, want %v", i, got, w)
		}
		if wantEnd := i%2 == 1; sets[0].Elements[i].IntervalEnd != wantEnd {
			t.Errorf("element %d IntervalEnd = %v, want %v", i, sets[0].Elements[i].IntervalEnd, wantEnd)
		}
	}
	if sets[1].Name != SetV6 || sets[1].KeyType != nftables.TypeIP6Addr {
		t.Fatalf("v6 set = %+v", sets[1])
	}
	if got, want := netip.AddrFrom16([16]byte(sets[1].Elements[1].Key)), netip.MustParseAddr("fd00:0:0:1::"); got != want {
		t.Errorf("v6 interval end = %s, want %s", got, want)
	}
	if sets[2].Name != SetUID || sets[2].Interval {
		t.Fatalf("uid set = %+v", sets[2])
	}
	if len(sets[2].Elements) != 3 {
		t.Errorf("uid elements = %d, want 3 (root and two control plane uids)", len(sets[2].Elements))
	}
	// meta skuid is a host-order integer; without the hint nft lists uid 972 as
	// 3422748672.
	if sets[2].ByteOrder != binaryutil.NativeEndian {
		t.Errorf("uid set byte order = %v, want host order", sets[2].ByteOrder)
	}
}

// The chain runs after conntrack, so ct state is known, and before the NAT that
// rewrites a ClusterIP or the Gateway's node address into a pod's: the
// destination it reads is the one the socket dialled.
func TestTheChainRunsBetweenConntrackAndNAT(t *testing.T) {
	if p := *Priority; p <= *nftables.ChainPriorityConntrack || p >= *nftables.ChainPriorityNATDest {
		t.Fatalf("chain priority = %d, want between conntrack (%d) and NAT (%d)", p, *nftables.ChainPriorityConntrack, *nftables.ChainPriorityNATDest)
	}
}

func TestRulesRejectDialledClusterAddressesAndExemptTheAPIServer(t *testing.T) {
	rules := Rules(testSpec(t))
	if len(rules) != 4 {
		t.Fatalf("Rules = %d, want 4: two exemptions and a reject per family", len(rules))
	}
	// The exemptions come first, and each ends in an accept.
	if _, ok := rules[0][len(rules[0])-1].(*expr.Verdict); !ok {
		t.Fatalf("the first rule does not end in a verdict: %T", rules[0][len(rules[0])-1])
	}
	if v := rules[0][len(rules[0])-1].(*expr.Verdict); v.Kind != expr.VerdictAccept {
		t.Errorf("exemption verdict = %v, want accept", v.Kind)
	}
	// The API server's first exemption is its ClusterIP on 443; the second is DNS
	// over UDP, chosen by the protocol meta expression.
	if got := cmpData(t, rules[0], 0); !bytes.Equal(got, []byte{unix.NFPROTO_IPV4}) {
		t.Errorf("exemption family = %v", got)
	}
	if got := portOf(t, rules[0]); got != 443 {
		t.Errorf("first exemption port = %d, want 443", got)
	}
	if got := portOf(t, rules[1]); got != 53 {
		t.Errorf("second exemption port = %d, want 53", got)
	}
	if got := l4proto(t, rules[1]); got != unix.IPPROTO_UDP {
		t.Errorf("second exemption protocol = %d, want UDP", got)
	}

	for i, v4 := range []bool{true, false} {
		checkReject(t, 2+i, rules[2+i], v4)
	}
}

// checkReject is one family's reject rule: ct state new, the family, the
// destination the socket dialled, the set, and a uid outside the trusted one.
func checkReject(t *testing.T, n int, rule []expr.Any, v4 bool) {
	t.Helper()
	if _, ok := rule[len(rule)-1].(*expr.Reject); !ok {
		t.Fatalf("rule %d does not end in a reject", n)
	}
	reject := rule[len(rule)-1].(*expr.Reject)
	if reject.Type != unix.NFT_REJECT_ICMPX_UNREACH || reject.Code != unix.NFT_REJECT_ICMPX_PORT_UNREACH {
		t.Errorf("reject = %+v, want port-unreachable", reject)
	}
	// ct state new is the first test, then the family, then the destination
	// as the packet carries it. The chain runs before NAT (Priority), so that
	// is the address the socket dialled. No ct address key: the kernel
	// refuses one without a direction, which this library does not send for
	// it, and nft cannot list the plain one in an inet table.
	ct := rule[0].(*expr.Ct)
	if ct.Key != expr.CtKeySTATE {
		t.Errorf("rule %d starts with ct key %v, want state", n, ct.Key)
	}
	for _, e := range rule[1:] {
		if c, ok := e.(*expr.Ct); ok {
			t.Errorf("rule %d reads ct key %v; only the state is read from conntrack", n, c.Key)
		}
	}
	offset, size := uint32(16), uint32(4)
	if !v4 {
		offset, size = 24, 16
	}
	if !readsDest(rule, offset, size) {
		t.Errorf("rule %d does not read the destination address from the network header", n)
	}
	lookup := firstLookup(rule, SetUID)
	if lookup == nil || !lookup.Invert {
		t.Errorf("rule %d does not test the uid outside the trusted set", n)
	}
	if lookup := firstLookup(rule, SetV4); lookup == nil && v4 {
		t.Errorf("rule %d does not match cluster4", n)
	}
	if lookup := firstLookup(rule, SetV6); lookup == nil && !v4 {
		t.Errorf("rule %d does not match cluster6", n)
	}
}

func TestLoadWritesOneTableThroughTheTestDial(t *testing.T) {
	var seen []netlink.Message
	w := Writer{
		Dial: func() (*nftables.Conn, error) {
			return nftables.New(nftables.WithTestDial(func(req []netlink.Message) ([]netlink.Message, error) {
				seen = append(seen, req...)
				return req, nil
			}))
		},
		List: func(*nftables.Conn) ([]*nftables.Table, error) { return nil, nil },
	}
	if err := w.Load(context.Background(), testSpec(t)); err != nil {
		t.Fatal(err)
	}
	counts := map[uint16]int{}
	var added []byte
	for _, m := range seen {
		kind, ok := nftKind(m)
		if !ok {
			continue
		}
		counts[kind]++
		if kind == uint16(unix.NFT_MSG_NEWTABLE) {
			added = append(added, m.Data...)
		}
	}
	for _, kind := range []uint16{unix.NFT_MSG_NEWTABLE, unix.NFT_MSG_NEWSET, unix.NFT_MSG_NEWSETELEM, unix.NFT_MSG_NEWCHAIN, unix.NFT_MSG_NEWRULE} {
		if counts[kind] == 0 {
			t.Errorf("no %v message was sent", kind)
		}
	}
	if !bytes.Contains(added, []byte(hostguard.TableName+"\x00")) {
		t.Errorf("the table added is not %s: %q", hostguard.TableName, added)
	}
	// The whole table travels in one batch, so nothing is left half written.
	if counts[unix.NFT_MSG_DELTABLE] != 0 {
		t.Errorf("a missing table was still deleted")
	}
}

func TestLoadReplacesAnExistingTable(t *testing.T) {
	var kinds []uint16
	w := Writer{
		Dial: func() (*nftables.Conn, error) {
			return nftables.New(nftables.WithTestDial(func(req []netlink.Message) ([]netlink.Message, error) {
				for _, m := range req {
					if kind, ok := nftKind(m); ok {
						kinds = append(kinds, kind)
					}
				}
				return req, nil
			}))
		},
		List: func(*nftables.Conn) ([]*nftables.Table, error) {
			return []*nftables.Table{{Family: nftables.TableFamilyINet, Name: hostguard.TableName}}, nil
		},
	}
	if err := w.Load(context.Background(), testSpec(t)); err != nil {
		t.Fatal(err)
	}
	if len(kinds) == 0 || kinds[0] != unix.NFT_MSG_DELTABLE {
		t.Fatalf("first message = %v, want the delete", kinds)
	}
}

// A kernel with no nf_tables answers with an errno of its own, and a container's
// root without CAP_NET_ADMIN answers EPERM exactly as a refused write does. Both
// are the host's to fix, never box's to retry, so both carry ErrNoPacketFilter.
func TestNetlinkErrorsNameAHostThatCannotFilterPackets(t *testing.T) {
	for _, tc := range []struct {
		name   string
		errno  error
		rights func() (int, bool)
		want   bool
	}{
		{"no nf_tables subsystem", syscall.EOPNOTSUPP, func() (int, bool) { return 0, true }, true},
		{"no subsystem registered", syscall.EINVAL, func() (int, bool) { return 0, true }, true},
		{"no inet family", syscall.EAFNOSUPPORT, func() (int, bool) { return 0, true }, true},
		{"no netfilter netlink protocol", syscall.EPROTONOSUPPORT, func() (int, bool) { return 0, true }, true},
		{"no subsystem to load", syscall.ENOENT, func() (int, bool) { return 0, true }, true},
		{"root without NET_ADMIN", syscall.EPERM, func() (int, bool) { return 0, false }, true},
		{"root with NET_ADMIN", syscall.EPERM, func() (int, bool) { return 0, true }, false},
		{"not root", syscall.EPERM, func() (int, bool) { return 1000, false }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := processRights
			processRights = tc.rights
			t.Cleanup(func() { processRights = old })
			w := Writer{
				Dial: func() (*nftables.Conn, error) {
					return nftables.New(nftables.WithTestDial(func([]netlink.Message) ([]netlink.Message, error) {
						return nil, tc.errno
					}))
				},
			}
			err := w.Load(context.Background(), testSpec(t))
			if err == nil {
				t.Fatal("Load succeeded on a host that cannot filter packets")
			}
			if got := errors.Is(err, hostguard.ErrNoPacketFilter); got != tc.want {
				t.Errorf("errors.Is(ErrNoPacketFilter) = %v, want %v: %v", got, tc.want, err)
			}
		})
	}
}

// A socket the kernel will not open at all is the same answer as a refused
// batch: the host cannot filter packets.
func TestADialThatCannotOpenNetlinkIsAHostThatCannotFilter(t *testing.T) {
	w := Writer{Dial: func() (*nftables.Conn, error) { return nil, syscall.EPROTONOSUPPORT }}
	if err := w.Load(context.Background(), testSpec(t)); !errors.Is(err, hostguard.ErrNoPacketFilter) {
		t.Errorf("Load = %v, want ErrNoPacketFilter", err)
	}
	if err := w.Remove(context.Background()); !errors.Is(err, hostguard.ErrNoPacketFilter) {
		t.Errorf("Remove = %v, want ErrNoPacketFilter", err)
	}
}

// EINVAL on a write is a malformed rule, not a host that cannot filter: only
// the first read reads it as the kernel's missing subsystem.
func TestAnInvalidWriteIsNotAHostThatCannotFilter(t *testing.T) {
	w := Writer{
		Dial: func() (*nftables.Conn, error) {
			return nftables.New(nftables.WithTestDial(func([]netlink.Message) ([]netlink.Message, error) {
				return nil, syscall.EINVAL
			}))
		},
		List: func(*nftables.Conn) ([]*nftables.Table, error) { return nil, nil },
	}
	err := w.Load(context.Background(), testSpec(t))
	if err == nil {
		t.Fatal("Load succeeded with a rule the kernel refused")
	}
	if errors.Is(err, hostguard.ErrNoPacketFilter) {
		t.Errorf("Load = %v, want a plain failure, not ErrNoPacketFilter", err)
	}
}

func TestPlanOnlyNeverOpensASocket(t *testing.T) {
	w := Writer{
		PlanOnly: true,
		Dial: func() (*nftables.Conn, error) {
			t.Error("plan-only opened a netlink socket")
			return nil, errors.New("no")
		},
	}
	if err := w.Load(context.Background(), testSpec(t)); !errors.Is(err, ErrPlanOnly) {
		t.Errorf("Load = %v, want ErrPlanOnly", err)
	}
	if err := w.Remove(context.Background()); !errors.Is(err, ErrPlanOnly) {
		t.Errorf("Remove = %v, want ErrPlanOnly", err)
	}
	if _, err := w.Present(context.Background()); !errors.Is(err, ErrPlanOnly) {
		t.Errorf("Present = %v, want ErrPlanOnly", err)
	}
}

func TestRemoveDeletesOnlyBoxsTable(t *testing.T) {
	var kinds []uint16
	connect := func() (*nftables.Conn, error) {
		return nftables.New(nftables.WithTestDial(func(req []netlink.Message) ([]netlink.Message, error) {
			for _, m := range req {
				if kind, ok := nftKind(m); ok {
					kinds = append(kinds, kind)
				}
			}
			return req, nil
		}))
	}
	w := Writer{
		Dial: connect,
		List: func(*nftables.Conn) ([]*nftables.Table, error) { return nil, nil },
	}
	if err := w.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 0 {
		t.Errorf("Remove on a host with no table sent %v", kinds)
	}
	w.List = func(*nftables.Conn) ([]*nftables.Table, error) {
		return []*nftables.Table{{Family: nftables.TableFamilyINet, Name: hostguard.TableName}}, nil
	}
	if err := w.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 1 || kinds[0] != unix.NFT_MSG_DELTABLE {
		t.Errorf("Remove sent %v, want one delete", kinds)
	}
}

// nftKind is the nftables message an nftables netlink message carries, and false
// for the batch's own begin and end.
func nftKind(m netlink.Message) (uint16, bool) {
	kind := uint16(m.Header.Type)
	if kind < uint16(unix.NFNL_SUBSYS_NFTABLES)<<8 {
		return 0, false
	}
	return kind & 0xff, true
}

func cmpData(t *testing.T, exprs []expr.Any, n int) []byte {
	t.Helper()
	i := 0
	for _, e := range exprs {
		if c, ok := e.(*expr.Cmp); ok {
			if i == n {
				return c.Data
			}
			i++
		}
	}
	t.Fatalf("no comparison %d in %v", n, exprs)
	return nil
}

func portOf(t *testing.T, exprs []expr.Any) int {
	t.Helper()
	for i, e := range exprs {
		if p, ok := e.(*expr.Payload); ok && p.Base == expr.PayloadBaseTransportHeader && i+1 < len(exprs) {
			if c, ok := exprs[i+1].(*expr.Cmp); ok && len(c.Data) == 2 {
				return int(c.Data[0])<<8 | int(c.Data[1])
			}
		}
	}
	t.Fatalf("no transport port in %v", exprs)
	return 0
}

func l4proto(t *testing.T, exprs []expr.Any) byte {
	t.Helper()
	for i, e := range exprs {
		if m, ok := e.(*expr.Meta); ok && m.Key == expr.MetaKeyL4PROTO && i+1 < len(exprs) {
			if c, ok := exprs[i+1].(*expr.Cmp); ok && len(c.Data) == 1 {
				return c.Data[0]
			}
		}
	}
	t.Fatalf("no l4 protocol in %v", exprs)
	return 0
}

func readsDest(exprs []expr.Any, offset, size uint32) bool {
	for _, e := range exprs {
		if p, ok := e.(*expr.Payload); ok && p.Base == expr.PayloadBaseNetworkHeader && p.Offset == offset && p.Len == size {
			return true
		}
	}
	return false
}

func firstLookup(exprs []expr.Any, set string) *expr.Lookup {
	for _, e := range exprs {
		if l, ok := e.(*expr.Lookup); ok && l.SetName == set {
			return l
		}
	}
	return nil
}
