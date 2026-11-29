// Package hostguard is the rule that keeps a host's own processes out of the
// cluster's pod and service networks: a new connection from any uid but root and
// the control plane's is refused, so reaching an app through the login is the
// only way in. NetworkPolicy cannot do this: the spec always admits a pod's own
// node, and kubelet's probes come from the same address as a user's curl. The
// module that writes the table is internal/hostguard/nft, which only cmd/box
// links.
package hostguard

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// TableName is the one nftables table box owns, in the inet family.
const TableName = "s5n-host"

// Spec is one host guard table's inputs, as the record file keeps them: the
// networks no host process may connect into, the uids that may, and the
// addresses a non-root hostNetwork pod still has to reach.
type Spec struct {
	// V4 and V6 are the pod and service networks, one family per field: an
	// address in neither is not the rule's business.
	V4 []string
	V6 []string
	// Trusted are the uids allowed into them: root, and the cluster's own
	// control plane, which dials webhooks and metrics in the pod network.
	Trusted []int
	// Exempt are accepted before the reject: the API server and cluster DNS,
	// which a non-root hostNetwork pod needs on a cluster box did not install.
	Exempt []Exempt
}

// Exempt is one address and port the rule accepts before it rejects.
type Exempt struct {
	Addr string
	Port int
	// UDP says the exemption is UDP (cluster DNS); false is TCP.
	UDP bool
}

// Empty reports a spec with no networks: no rule, whatever else it carries.
func (s Spec) Empty() bool { return len(s.V4) == 0 && len(s.V6) == 0 }

// Networks is every network, v4 then v6, as the record spells them.
func (s Spec) Networks() []string {
	out := make([]string, 0, len(s.V4)+len(s.V6))
	out = append(out, s.V4...)
	out = append(out, s.V6...)
	return out
}

// Prefixes is Networks parsed, for a membership test.
func (s Spec) Prefixes() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(s.V4)+len(s.V6))
	for _, raw := range s.Networks() {
		if p, err := netip.ParsePrefix(raw); err == nil {
			out = append(out, p.Masked())
		}
	}
	return out
}

// In reports whether addr is inside one of the networks, by family.
func (s Spec) In(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, p := range s.Prefixes() {
		if p.Addr().Is4() == addr.Is4() && p.Contains(addr) {
			return true
		}
	}
	return false
}

// UIDsText is the trusted list as the plan and the record print it.
func (s Spec) UIDsText() string {
	ids := make([]string, 0, len(s.Trusted))
	for _, uid := range s.Trusted {
		ids = append(ids, strconv.Itoa(uid))
	}
	return strings.Join(ids, ", ")
}

// String is the spec as one line: the networks, then the uids.
func (s Spec) String() string {
	return strings.Join(s.Networks(), ", ") + "; uids " + s.UIDsText()
}

// Normalize validates a spec and puts it in the one order the table is written
// in: prefixes masked, deduplicated and sorted, root in the trusted list, and
// the exemptions sorted. A v4 network in V6 (or the reverse) is refused by
// name, because the table has one set per family and would silently not match.
func Normalize(s Spec) (Spec, error) {
	var out Spec
	for _, family := range []struct {
		name  string
		in    []string
		v4    bool
		field *[]string
	}{
		{"v4", s.V4, true, &out.V4},
		{"v6", s.V6, false, &out.V6},
	} {
		seen := map[string]bool{}
		for _, raw := range family.in {
			p, err := netip.ParsePrefix(strings.TrimSpace(raw))
			if err != nil {
				return Spec{}, fmt.Errorf("%s network %q: %w", family.name, raw, err)
			}
			if p.Addr().Is4() != family.v4 {
				want := "IPv6"
				if family.v4 {
					want = "IPv4"
				}
				return Spec{}, fmt.Errorf("%s network %q is not an %s prefix", family.name, raw, want)
			}
			p = p.Masked()
			if p.Bits() == 0 {
				// An interval needs a first address after its range.
				return Spec{}, fmt.Errorf("%s network %q covers every address", family.name, raw)
			}
			if !seen[p.String()] {
				seen[p.String()] = true
				*family.field = append(*family.field, p.String())
			}
		}
		// Numeric order, not text: 10.244.0.0/16 is a lower network than
		// 10.96.0.0/12 even though its text sorts after.
		sort.Slice(*family.field, func(i, j int) bool {
			a, _ := netip.ParsePrefix((*family.field)[i])
			b, _ := netip.ParsePrefix((*family.field)[j])
			return a.Addr().Less(b.Addr())
		})
	}
	seen := map[int]bool{}
	for _, uid := range append([]int{0}, s.Trusted...) {
		if uid < 0 {
			return Spec{}, fmt.Errorf("uid %d is negative", uid)
		}
		if !seen[uid] {
			seen[uid] = true
			out.Trusted = append(out.Trusted, uid)
		}
	}
	sort.Ints(out.Trusted)
	exemptSeen := map[string]bool{}
	for _, e := range s.Exempt {
		addr, err := netip.ParseAddr(strings.TrimSpace(e.Addr))
		if err != nil {
			return Spec{}, fmt.Errorf("exempt address %q: %w", e.Addr, err)
		}
		if e.Port < 1 || e.Port > 65535 {
			return Spec{}, fmt.Errorf("exempt %s: port %d is not 1-65535", addr, e.Port)
		}
		e.Addr = addr.Unmap().String()
		proto := "tcp"
		if e.UDP {
			proto = "udp"
		}
		key := e.Addr + "/" + strconv.Itoa(e.Port) + "/" + proto
		if exemptSeen[key] {
			continue
		}
		exemptSeen[key] = true
		out.Exempt = append(out.Exempt, e)
	}
	sort.Slice(out.Exempt, func(i, j int) bool {
		a, b := out.Exempt[i], out.Exempt[j]
		if a.Addr != b.Addr {
			return a.Addr < b.Addr
		}
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		return !a.UDP && b.UDP
	})
	return out, nil
}

// Path is the guard's inputs for a box whose cluster record is at recordPath:
// beside it, the same rule hostconf.Path follows.
func Path(recordPath string) string {
	return filepath.Join(filepath.Dir(recordPath), "guard.conf")
}
