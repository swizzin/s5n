package hostguard

// Conntrack's own answer for one tuple. A proof that saw an unprivileged connection
// logs it: a rule that tests `ct state new` lets a packet through when conntrack did
// not call it new, and an entry older than the dial that matched it is how that would
// read.

import (
	"bufio"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// ConntrackPath is where the kernel lists tracked connections, one per line.
const ConntrackPath = "/proc/net/nf_conntrack"

// ConntrackEntry is the kernel's line for one original tuple, "" when the host has
// none or cannot be read: no entry is no evidence either way, not a failure.
func ConntrackEntry(proto string, src, dst netip.AddrPort) string {
	f, err := os.Open(ConntrackPath)
	if err != nil {
		return ""
	}
	defer f.Close() //nolint:errcheck // a read-only handle on the kernel's file
	return ConntrackLine(f, proto, src, dst)
}

// ConntrackLine finds the line for one original tuple. The line carries the original
// tuple and the reply's, so only the four fields before the second "src=" are the
// ones to compare.
func ConntrackLine(r io.Reader, proto string, src, dst netip.AddrPort) string {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if conntrackMatches(line, proto, src, dst) {
			return line
		}
	}
	return ""
}

func conntrackMatches(line, proto string, src, dst netip.AddrPort) bool {
	fields := strings.Fields(line)
	if len(fields) < 8 || fields[2] != proto {
		return false
	}
	tuple := map[string]string{}
	for _, field := range fields[6:] {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch key {
		case "src", "dst", "sport", "dport":
			// The original tuple's four fields come first; the reply's repeat the
			// names and belong to the other direction.
			if _, seen := tuple[key]; seen {
				continue
			}
			tuple[key] = value
		}
	}
	return tuple["src"] == src.Addr().String() &&
		tuple["sport"] == strconv.Itoa(int(src.Port())) &&
		tuple["dst"] == dst.Addr().String() &&
		tuple["dport"] == strconv.Itoa(int(dst.Port()))
}
