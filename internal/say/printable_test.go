package say

import (
	"strings"
	"testing"
)

func TestPrintableLinesKeepsLineBreaksAndDropsControls(t *testing.T) {
	in := "yaml: unmarshal errors:\n  line 1: \x1b]0;PWNED\x07\x1b[2J\n  line 2: ok\tvalue\n"
	got := PrintableLines(in)
	if strings.Count(got, "\n") != 3 {
		t.Fatalf("line breaks were not kept: %q", got)
	}
	if strings.ContainsAny(got, "\x1b\x07\t") {
		t.Fatalf("control characters survived: %q", got)
	}
	if !strings.Contains(got, "  line 1: ]0;PWNED[2J\n  line 2: ok value\n") {
		t.Fatalf("printable text changed unexpectedly: %q", got)
	}
}
