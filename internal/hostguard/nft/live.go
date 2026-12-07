package nft

// What the host was running when the proof saw a connection: the table as the kernel
// holds it, not as box wrote it. A rule that is there and a rule that matched look
// alike on paper; the counter and the sets are what tell them apart, so a failed
// proof logs this.

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"strings"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"

	"github.com/swizzin/s5n/internal/hostguard"
)

// LiveTable is the guard's table as a reader found it: its sets with their elements,
// and its chains with their rules. Text renders it for the log.
type LiveTable struct {
	Sets   []LiveSet
	Chains []LiveChain
}

// LiveSet is one set of the table: a name and the elements the kernel holds.
type LiveSet struct {
	Name     string
	Type     nftables.SetDatatype
	Interval bool
	Elements []nftables.SetElement
}

// LiveChain is one chain: where it is hooked and what its rules are.
type LiveChain struct {
	Name     string
	Hook     *nftables.ChainHook
	Priority *nftables.ChainPriority
	Policy   *nftables.ChainPolicy
	Rules    [][]expr.Any
}

// Text is the table as the log reads it: one line per set element and per rule, so a
// run log's own paging keeps the lines together.
func (t LiveTable) Text() string {
	var b strings.Builder
	for _, s := range t.Sets {
		fmt.Fprintf(&b, "set %s %s interval=%t elements=%d\n", s.Name, typeText(s.Type), s.Interval, len(s.Elements))
		for _, e := range s.Elements {
			fmt.Fprintf(&b, "  %s%s\n", elementText(s.Type, e.Key), endText(e.IntervalEnd))
		}
	}
	for _, c := range t.Chains {
		fmt.Fprintf(&b, "chain %s hook=%s priority=%s policy=%s rules=%d\n",
			c.Name, hookText(c.Hook), priorityText(c.Priority), policyText(c.Policy), len(c.Rules))
		for _, rule := range c.Rules {
			fmt.Fprintf(&b, "  %s\n", expressionsText(rule))
		}
	}
	return b.String()
}

// noneText is a chain field the kernel did not set.
const noneText = "none"

func endText(end bool) string {
	if end {
		return " (interval end)"
	}
	return ""
}

// typeText is a set's key type as the log reads it.
func typeText(typ nftables.SetDatatype) string {
	switch typ {
	case nftables.TypeIPAddr:
		return "ipv4_addr"
	case nftables.TypeIP6Addr:
		return "ipv6_addr"
	case nftables.TypeUID:
		return "uid"
	}
	return fmt.Sprint(typ)
}

// elementText is one key as the set's own type reads it: an address, a uid, else hex.
func elementText(typ nftables.SetDatatype, key []byte) string {
	switch typ {
	case nftables.TypeIPAddr:
		if len(key) == 4 {
			return netip.AddrFrom4([4]byte(key)).String()
		}
	case nftables.TypeIP6Addr:
		if len(key) == 16 {
			return netip.AddrFrom16([16]byte(key)).String()
		}
	case nftables.TypeUID:
		if len(key) == 4 {
			return fmt.Sprint(binary.NativeEndian.Uint32(key))
		}
	}
	return fmt.Sprintf("%x", key)
}

func hookText(hook *nftables.ChainHook) string {
	if hook == nil {
		return noneText
	}
	switch *hook {
	case *nftables.ChainHookPrerouting:
		return "prerouting"
	case *nftables.ChainHookInput:
		return "input"
	case *nftables.ChainHookForward:
		return "forward"
	case *nftables.ChainHookOutput:
		return "output"
	case *nftables.ChainHookPostrouting:
		return "postrouting"
	}
	return fmt.Sprint(*hook)
}

func priorityText(p *nftables.ChainPriority) string {
	if p == nil {
		return noneText
	}
	return fmt.Sprint(*p)
}

func policyText(p *nftables.ChainPolicy) string {
	if p == nil {
		return noneText
	}
	if *p == nftables.ChainPolicyAccept {
		return "accept"
	}
	return "drop"
}

// expressionsText is one rule as its tests read: the conntrack key, the uids and
// addresses it looks up, the verdict, and the counter that says it ran.
func expressionsText(rule []expr.Any) string {
	parts := make([]string, 0, len(rule))
	for _, e := range rule {
		switch v := e.(type) {
		case *expr.Ct:
			parts = append(parts, "ct."+ctKeyText(v.Key))
		case *expr.Bitwise:
			parts = append(parts, "and "+fmt.Sprintf("%x", v.Mask))
		case *expr.Cmp:
			parts = append(parts, "cmp "+fmt.Sprintf("%x", v.Data))
		case *expr.Meta:
			parts = append(parts, "meta."+metaKeyText(v.Key))
		case *expr.Lookup:
			if v.Invert {
				parts = append(parts, "not@"+v.SetName)
				continue
			}
			parts = append(parts, "@"+v.SetName)
		case *expr.Payload:
			parts = append(parts, fmt.Sprintf("payload(%d+%d,%d)", v.Base, v.Offset, v.Len))
		case *expr.Counter:
			parts = append(parts, fmt.Sprintf("counter %d packets %d bytes", v.Packets, v.Bytes))
		case *expr.Reject:
			parts = append(parts, fmt.Sprintf("reject %d/%d", v.Type, v.Code))
		case *expr.Verdict:
			parts = append(parts, "verdict "+verdictText(v.Kind))
		default:
			parts = append(parts, fmt.Sprintf("%T", e))
		}
	}
	return strings.Join(parts, " ")
}

func ctKeyText(key expr.CtKey) string {
	if key == expr.CtKeySTATE {
		return "state"
	}
	return fmt.Sprint(key)
}

func verdictText(kind expr.VerdictKind) string {
	switch kind {
	case expr.VerdictAccept:
		return "accept"
	case expr.VerdictDrop:
		return "drop"
	case expr.VerdictReturn:
		return "return"
	case expr.VerdictJump:
		return "jump"
	case expr.VerdictGoto:
		return "goto"
	}
	return fmt.Sprint(kind)
}

func metaKeyText(key expr.MetaKey) string {
	switch key {
	case expr.MetaKeyNFPROTO:
		return "nfproto"
	case expr.MetaKeySKUID:
		return "skuid"
	case expr.MetaKeyL4PROTO:
		return "l4proto"
	}
	return fmt.Sprint(key)
}

// Live reads the guard's table as this host holds it: no element of it is guessed.
// A host without the table is an empty table, not an error: that is the answer the
// log needs most.
func (w Writer) Live(_ context.Context) (LiveTable, error) {
	conn, err := w.dial()
	if err != nil {
		return LiveTable{}, netlinkErr(fmt.Errorf("host guard: open netlink: %w", err))
	}
	tables, err := w.list(conn)
	if err != nil {
		return LiveTable{}, listErr(fmt.Errorf("host guard: read tables: %w", err))
	}
	var table *nftables.Table
	for _, t := range tables {
		if t.Name == hostguard.TableName {
			table = t
			break
		}
	}
	if table == nil {
		return LiveTable{}, nil
	}
	var out LiveTable
	chains, err := conn.ListChainsOfTableFamily(nftables.TableFamilyINet)
	if err != nil {
		return out, fmt.Errorf("host guard: read chains: %w", err)
	}
	for _, c := range chains {
		if c.Table == nil || c.Table.Name != hostguard.TableName {
			continue
		}
		rules, err := conn.GetRules(table, c)
		if err != nil {
			return out, fmt.Errorf("host guard: read rules of %s: %w", c.Name, err)
		}
		exprs := make([][]expr.Any, 0, len(rules))
		for _, r := range rules {
			exprs = append(exprs, r.Exprs)
		}
		out.Chains = append(out.Chains, LiveChain{
			Name: c.Name, Hook: c.Hooknum, Priority: c.Priority, Policy: c.Policy, Rules: exprs,
		})
	}
	sets, err := conn.GetSets(table)
	if err != nil {
		return out, fmt.Errorf("host guard: read sets: %w", err)
	}
	for _, s := range sets {
		elements, err := conn.GetSetElements(s)
		if err != nil {
			return out, fmt.Errorf("host guard: read set %s: %w", s.Name, err)
		}
		out.Sets = append(out.Sets, LiveSet{Name: s.Name, Type: s.KeyType, Interval: s.Interval, Elements: elements})
	}
	return out, nil
}

// LiveText is Live's table as the log reads it.
func (w Writer) LiveText(ctx context.Context) (string, error) {
	table, err := w.Live(ctx)
	if err != nil {
		return "", err
	}
	return textOrNothing(table), nil
}

// textOrNothing is a table as text, or the one line that says there is none.
func textOrNothing(table LiveTable) string {
	if len(table.Sets) == 0 && len(table.Chains) == 0 {
		return "the host has no inet " + hostguard.TableName + " table"
	}
	return strings.TrimRight(table.Text(), "\n")
}
