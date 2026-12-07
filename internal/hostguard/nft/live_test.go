package nft

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"

	"github.com/swizzin/s5n/internal/hostguard"
)

// The table a failed proof logs is the one the kernel holds: its addresses, its
// uids, where the chain is hooked, and the counter that says the rule ran.
func TestLiveTableTextSaysWhatTheKernelHolds(t *testing.T) {
	hook := nftables.ChainHookOutput
	priority := *Priority
	policy := nftables.ChainPolicyAccept
	table := LiveTable{
		Sets: []LiveSet{
			{
				Name: SetV4, Type: nftables.TypeIPAddr, Interval: true,
				Elements: []nftables.SetElement{
					{Key: netip.MustParseAddr("10.96.0.0").AsSlice()},
					{Key: netip.MustParseAddr("10.112.0.0").AsSlice(), IntervalEnd: true},
				},
			},
			{
				Name: SetUID, Type: nftables.TypeUID,
				Elements: []nftables.SetElement{{Key: binaryutil.NativeEndian.PutUint32(994)}},
			},
		},
		Chains: []LiveChain{{
			Name: ChainOut, Hook: hook, Priority: &priority, Policy: &policy,
			Rules: [][]expr.Any{rejectRule(SetV4, true)},
		}},
	}
	text := table.Text()
	for _, want := range []string{
		"set cluster4 ipv4_addr interval=true elements=2",
		"10.96.0.0",
		"10.112.0.0 (interval end)",
		"set trusted uid",
		"994",
		"chain output hook=output priority=-150 policy=accept rules=1",
		"ct.state",
		"meta.nfproto",
		"payload(1+16,4)",
		"@cluster4",
		"meta.skuid",
		"not@trusted",
		"counter 0 packets 0 bytes",
		"reject 2/1",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the table's text has no %q:\n%s", want, text)
		}
	}
}

// A host with no table says so: that is the answer a failed proof needs most.
func TestAnAbsentTableSaysSo(t *testing.T) {
	if got := textOrNothing(LiveTable{}); !strings.Contains(got, "no inet "+hostguard.TableName+" table") {
		t.Errorf("an absent table reads %q", got)
	}
	if got := textOrNothing(LiveTable{Sets: []LiveSet{{Name: SetV4}}}); strings.TrimSpace(got) == "" {
		t.Error("a table with a set reads as absent")
	}
}
