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
	var err error
	if out.V4, err = normalizeFamily("v4", s.V4, true, "IPv4"); err != nil {
		return Spec{}, err
	}
	if out.V6, err = normalizeFamily("v6", s.V6, false, "IPv6"); err != nil {
		return Spec{}, err
	}
	if out.Trusted, err = normalizeUIDs(s.Trusted); err != nil {
		return Spec{}, err
	}
	if out.Exempt, err = normalizeExempt(s.Exempt); err != nil {
		return Spec{}, err
	}
	return out, nil
}

// normalizeFamily is one family's networks: masked, deduplicated, then in
// address order (`10.244.0.0/16` before `10.96.0.0/12`, which text order gets
// wrong).
func normalizeFamily(name string, in []string, v4 bool, want string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, raw := range in {
		p, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("%s network %q: %w", name, raw, err)
		}
		if p.Addr().Is4() != v4 {
			return nil, fmt.Errorf("%s network %q is not an %s prefix", name, raw, want)
		}
		p = p.Masked()
		if p.Bits() == 0 {
			// An interval needs a first address after its range.
			return nil, fmt.Errorf("%s network %q covers every address", name, raw)
		}
		if !seen[p.String()] {
			seen[p.String()] = true
			out = append(out, p.String())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, _ := netip.ParsePrefix(out[i])
		b, _ := netip.ParsePrefix(out[j])
		return a.Addr().Less(b.Addr())
	})
	return out, nil
}

// normalizeUIDs puts root in the list and drops every repeat: the table's set is
// a set, and root is always trusted.
func normalizeUIDs(in []int) ([]int, error) {
	seen := map[int]bool{}
	var out []int
	for _, uid := range append([]int{0}, in...) {
		if uid < 0 {
			return nil, fmt.Errorf("uid %d is negative", uid)
		}
		if !seen[uid] {
			seen[uid] = true
			out = append(out, uid)
		}
	}
	sort.Ints(out)
	return out, nil
}

// normalizeExempt validates each exemption and sorts them by address, port and
// protocol, so the rule's order is the record's.
func normalizeExempt(in []Exempt) ([]Exempt, error) {
	seen := map[string]bool{}
	var out []Exempt
	for _, e := range in {
		addr, err := netip.ParseAddr(strings.TrimSpace(e.Addr))
		if err != nil {
			return nil, fmt.Errorf("exempt address %q: %w", e.Addr, err)
		}
		if e.Port < 1 || e.Port > 65535 {
			return nil, fmt.Errorf("exempt %s: port %d is not 1-65535", addr, e.Port)
		}
		e.Addr = addr.Unmap().String()
		proto := "tcp"
		if e.UDP {
			proto = "udp"
		}
		key := e.Addr + "/" + strconv.Itoa(e.Port) + "/" + proto
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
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
