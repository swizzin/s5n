package hostguard

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// ErrNoPacketFilter is a host that cannot filter packets at all: a kernel with no
// nf_tables, or root in a container without CAP_NET_ADMIN. No retry and no
// operator command changes it, so box says it once and leaves the guard off.
var ErrNoPacketFilter = errors.New("this kernel can't filter packets")

// GuardOff is the one line a run that first finds such a host says; later runs
// leave one log line, and box status leads with the same fact.
const GuardOff = "host guard off: this kernel can't filter packets"

// RecordHeader is the line a record file starts with.
const RecordHeader = "# box's host guard: what box-host-guard.service replays at boot, before the cluster is up.\n" +
	"# Written by box bootstrap; edit box.yaml, not this file.\n"

// Record is the guard's inputs as one root-owned file: the sets, the uids and
// the exemptions, so the boot unit can write the table before the API server
// answers. Strict on the way in: a line box did not write is a message, not a
// setting that quietly did nothing.
func Render(spec Spec) []byte {
	var b strings.Builder
	b.WriteString(RecordHeader)
	fmt.Fprintf(&b, "v4: %s\n", strings.Join(spec.V4, " "))
	fmt.Fprintf(&b, "v6: %s\n", strings.Join(spec.V6, " "))
	b.WriteString("trusted:")
	for _, uid := range spec.Trusted {
		fmt.Fprintf(&b, " %d", uid)
	}
	b.WriteString("\n")
	b.WriteString("exempt:")
	for _, e := range spec.Exempt {
		b.WriteString(" " + exemptText(e))
	}
	b.WriteString("\n")
	return []byte(b.String())
}

// Parse reads a record, naming file, line and key on a bad one. Every key
// appears at most once, and a key box does not know is refused: a typo must not
// turn into a rule that misses a network.
func Parse(path string, data []byte) (Spec, error) {
	var spec Spec
	seen := map[string]bool{}
	for i, raw := range strings.Split(string(data), "\n") {
		n := i + 1
		line := strings.TrimSpace(stripComment(strings.TrimRight(raw, "\r")))
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return Spec{}, fmt.Errorf("%s:%d: malformed line %q", path, n, line)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if seen[key] {
			return Spec{}, fmt.Errorf("%s:%d: %s is set twice", path, n, key)
		}
		seen[key] = true
		if err := spec.set(path, n, key, value); err != nil {
			return Spec{}, err
		}
	}
	for _, key := range []string{"v4", "v6", "trusted", "exempt"} {
		if !seen[key] {
			return Spec{}, fmt.Errorf("%s: no %s line: box bootstrap writes every key", path, key)
		}
	}
	return Normalize(spec)
}

// set is one key's line into the spec being read.
func (s *Spec) set(path string, n int, key, value string) error {
	fields := strings.Fields(value)
	switch key {
	case "v4", "v6":
		for _, f := range fields {
			if _, err := netip.ParsePrefix(f); err != nil {
				return fmt.Errorf("%s:%d: %s: %s is not a network: %w", path, n, key, f, err)
			}
		}
		if key == "v4" {
			s.V4 = fields
		} else {
			s.V6 = fields
		}
		return nil
	case "trusted":
		for _, f := range fields {
			uid, err := strconv.Atoi(f)
			if err != nil || uid < 0 {
				return fmt.Errorf("%s:%d: trusted: %q is not a uid", path, n, f)
			}
			s.Trusted = append(s.Trusted, uid)
		}
		return nil
	case "exempt":
		for _, f := range fields {
			e, err := parseExempt(f)
			if err != nil {
				return fmt.Errorf("%s:%d: exempt: %w", path, n, err)
			}
			s.Exempt = append(s.Exempt, e)
		}
		return nil
	default:
		return fmt.Errorf("%s:%d: unknown key %q", path, n, key)
	}
}

// exemptText is one exemption as the record spells it: <addr>:<port>[/udp].
func exemptText(e Exempt) string {
	out := netip.AddrPortFrom(netip.MustParseAddr(e.Addr), uint16(e.Port)).String()
	if e.UDP {
		out += "/udp"
	}
	return out
}

func parseExempt(raw string) (Exempt, error) {
	var e Exempt
	body := raw
	if strings.HasSuffix(body, "/udp") {
		e.UDP = true
		body = strings.TrimSuffix(body, "/udp")
	}
	addrPort, err := netip.ParseAddrPort(body)
	if err != nil {
		return Exempt{}, fmt.Errorf("%q is not <addr>:<port>", raw)
	}
	e.Addr = addrPort.Addr().Unmap().String()
	e.Port = int(addrPort.Port())
	if e.Port == 0 {
		return Exempt{}, fmt.Errorf("%q has no port", raw)
	}
	return e, nil
}

// stripComment removes a `#` comment, one that starts the line or follows
// whitespace.
func stripComment(line string) string {
	if i := strings.Index(line, "#"); i >= 0 && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
		return line[:i]
	}
	return line
}
