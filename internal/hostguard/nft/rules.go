package nft

import (
	"encoding/binary"
	"net/netip"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"github.com/swizzin/s5n/internal/hostguard"
)

// Set is one named set as it is written: cluster4 and cluster6 are interval
// sets of networks, trusted a plain set of uids.
type Set struct {
	Name     string
	KeyType  nftables.SetDatatype
	Interval bool
	// ByteOrder is how nft should read the keys back; the kernel compares bytes.
	ByteOrder binaryutil.ByteOrder
	Elements  []nftables.SetElement
}

// Priority is the chain's: after conntrack (-200), so ct state is known, and
// before the NAT that turns a ClusterIP or the node's own address into a pod's
// (-100), so the destination read is the one the socket dialled.
var Priority = nftables.ChainPriorityRef(-150)

// Sets is the table's sets, from the one spec. An empty family is no set, and a
// network with an interval end is the half-open range nf_tables stores.
func Sets(spec hostguard.Spec) []Set {
	var out []Set
	if len(spec.V4) > 0 {
		out = append(out, Set{Name: SetV4, KeyType: nftables.TypeIPAddr, Interval: true, Elements: elements(spec.V4)})
	}
	if len(spec.V6) > 0 {
		out = append(out, Set{Name: SetV6, KeyType: nftables.TypeIP6Addr, Interval: true, Elements: elements(spec.V6)})
	}
	if len(spec.Trusted) > 0 {
		out = append(out, Set{Name: SetUID, KeyType: nftables.TypeUID, ByteOrder: binaryutil.NativeEndian, Elements: uidElements(spec.Trusted)})
	}
	return out
}

// elements is one prefix as the two keys nf_tables keeps for an interval: the
// first address, and the first address after the range, marked as its end.
// Everything in [first, after) is in the set, which is what a CIDR means.
func elements(networks []string) []nftables.SetElement {
	var out []nftables.SetElement
	for _, raw := range networks {
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			continue
		}
		p = p.Masked()
		out = append(out,
			nftables.SetElement{Key: p.Addr().AsSlice()},
			nftables.SetElement{Key: nextPrefix(p).AsSlice(), IntervalEnd: true},
		)
	}
	return out
}

// nextPrefix is the first address after p: add one to the last address of the
// range. Normalize refuses a prefix short enough to overflow.
func nextPrefix(p netip.Prefix) netip.Addr {
	addr := p.Masked().Addr()
	b := addr.AsSlice()
	if addr.Is4() {
		v := binary.BigEndian.Uint32(b)
		v += uint32(1) << (32 - p.Bits())
		var out [4]byte
		binary.BigEndian.PutUint32(out[:], v)
		return netip.AddrFrom4(out)
	}
	// Add the range's size, a single power of two, to the 16-byte address and
	// carry upwards towards the first byte.
	bit := 128 - p.Bits()
	i := 15 - bit/8
	carry := byte(1) << (bit % 8)
	for ; i >= 0; i-- {
		sum := b[i] + carry
		b[i] = sum
		if sum >= carry {
			break
		}
		carry = 1
	}
	var out [16]byte
	copy(out[:], b)
	return netip.AddrFrom16(out)
}

func uidElements(uids []int) []nftables.SetElement {
	out := make([]nftables.SetElement, 0, len(uids))
	for _, uid := range uids {
		out = append(out, nftables.SetElement{Key: binaryutil.NativeEndian.PutUint32(uint32(uid))})
	}
	return out
}

// Rules is the chain's rules in order, with no socket: the exemptions' accepts
// first, then one reject per family. A test reads the exact expressions here.
func Rules(spec hostguard.Spec) [][]expr.Any {
	var out [][]expr.Any
	for _, e := range spec.Exempt {
		out = append(out, exemptRule(e))
	}
	if len(spec.V4) > 0 {
		out = append(out, rejectRule(SetV4, true))
	}
	if len(spec.V6) > 0 {
		out = append(out, rejectRule(SetV6, false))
	}
	return out
}

// exemptRule accepts one address and port whatever the uid: the API server and
// cluster DNS, which a non-root hostNetwork pod on a cluster box did not install
// still has to reach.
func exemptRule(e hostguard.Exempt) []expr.Any {
	addr, err := netip.ParseAddr(e.Addr)
	if err != nil {
		return nil
	}
	addr = addr.Unmap()
	v4 := addr.Is4()
	// The family guard first: in an inet table the payload offsets belong to
	// one family, and a v6 packet read at a v4 offset is a different field.
	exprs := []expr.Any{
		&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{nfproto(v4)}},
	}
	exprs = append(exprs, destination(v4), &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: addr.AsSlice()})
	proto := byte(unix.IPPROTO_TCP)
	if e.UDP {
		proto = unix.IPPROTO_UDP
	}
	exprs = append(exprs,
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{proto}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.BigEndian.PutUint16(uint16(e.Port))},
		&expr.Verdict{Kind: expr.VerdictAccept},
	)
	return exprs
}

// rejectRule is the guard: a new connection to an address in the family's set,
// from a uid outside the trusted one, is refused. The chain runs before NAT
// (Priority), so a connection to the node's own address (the Gateway's, a
// NodePort) is not yet a pod's and still reaches the login.
func rejectRule(set string, v4 bool) []expr.Any {
	return []expr.Any{
		// ct state new: a bitwise AND of the new bit, compared with zero.
		&expr.Ct{Register: 1, Key: expr.CtKeySTATE},
		&expr.Bitwise{
			SourceRegister: 1, DestRegister: 1, Len: 4,
			Mask: binaryutil.NativeEndian.PutUint32(expr.CtStateBitNEW),
			Xor:  binaryutil.NativeEndian.PutUint32(0),
		},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{0, 0, 0, 0}},
		&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{nfproto(v4)}},
		destination(v4),
		&expr.Lookup{SourceRegister: 1, SetName: set},
		&expr.Meta{Key: expr.MetaKeySKUID, Register: 1},
		&expr.Lookup{SourceRegister: 1, SetName: SetUID, Invert: true},
		// A packet with no socket has no uid and fails the lookup: it is not
		// rejected. That is deliberate; a forwarded packet is not a host process.
		&expr.Counter{},
		&expr.Reject{Type: unix.NFT_REJECT_ICMPX_UNREACH, Code: unix.NFT_REJECT_ICMPX_PORT_UNREACH},
	}
}

// destination loads the packet's destination address into register 1.
func destination(v4 bool) *expr.Payload {
	if v4 {
		return &expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4}
	}
	return &expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 24, Len: 16}
}

func nfproto(v4 bool) byte {
	if v4 {
		return unix.NFPROTO_IPV4
	}
	return unix.NFPROTO_IPV6
}
