package hostguard

import (
	"net/netip"
	"strings"
	"testing"
)

// conntrackFile is what /proc/net/nf_conntrack holds: one line per connection, the
// original tuple's four fields first and the reply's after them.
const conntrackFile = `ipv4 2 tcp 6 431999 ESTABLISHED src=10.244.0.1 dst=10.96.66.125 sport=51234 dport=18000 src=10.244.0.88 dst=10.244.0.1 sport=18000 dport=51234 [ASSURED] mark=0 use=1
ipv4 2 tcp 6 431999 ESTABLISHED src=10.244.0.1 dst=10.244.0.88 sport=51235 dport=18000 src=10.244.0.88 dst=10.244.0.1 sport=18000 dport=51235 [ASSURED] mark=0 use=1
ipv4 2 udp 17 29 src=10.244.0.10 dst=10.96.0.10 sport=5353 dport=53 [UNREPLIED] src=10.96.0.10 dst=10.244.0.10 sport=53 dport=5353 mark=0 use=1
`

// The entry a proof logs is the one for the tuple it dialled, not the reply's and not
// another connection's.
func TestConntrackLineFindsTheOriginalTuple(t *testing.T) {
	src := netip.MustParseAddrPort("10.244.0.1:51234")
	dst := netip.MustParseAddrPort("10.96.66.125:18000")
	line := ConntrackLine(strings.NewReader(conntrackFile), "tcp", src, dst)
	if line == "" {
		t.Fatal("no line for a tuple the file holds")
	}
	if !strings.Contains(line, "dport=18000") || !strings.Contains(line, "sport=51234") {
		t.Errorf("line = %q, want the tuple's own entry", line)
	}
	// The same connection read from its reply end is not the original tuple.
	if got := ConntrackLine(strings.NewReader(conntrackFile), "tcp", netip.MustParseAddrPort("10.244.0.88:18000"), netip.MustParseAddrPort("10.244.0.1:51234")); got != "" {
		t.Errorf("the reply tuple matched %q, want no entry", got)
	}
	// Neither is a different source port, nor another protocol.
	if got := ConntrackLine(strings.NewReader(conntrackFile), "tcp", netip.MustParseAddrPort("10.244.0.1:51236"), dst); got != "" {
		t.Errorf("another port matched %q, want no entry", got)
	}
	if got := ConntrackLine(strings.NewReader(conntrackFile), "tcp", netip.MustParseAddrPort("10.244.0.10:5353"), netip.MustParseAddrPort("10.96.0.10:53")); got != "" {
		t.Errorf("a UDP connection matched %q, want no entry", got)
	}
}

// A host without the file, or a file without the tuple, is no evidence either way.
func TestConntrackLineWithoutTheEntry(t *testing.T) {
	dst := netip.MustParseAddrPort("10.96.66.125:18000")
	if got := ConntrackLine(strings.NewReader(""), "tcp", netip.MustParseAddrPort("10.244.0.1:1"), dst); got != "" {
		t.Errorf("an empty file answered %q", got)
	}
	if got := ConntrackLine(strings.NewReader(conntrackFile), "tcp", netip.MustParseAddrPort("10.244.0.1:1"), dst); got != "" {
		t.Errorf("an unrelated tuple answered %q", got)
	}
}
