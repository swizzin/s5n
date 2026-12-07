// Package nft writes internal/hostguard's table over netlink. It is separate
// from its parent because its library is a binary's dependency only: platform
// plans the step and cmd/box carries it out, so nothing that is not box links
// netlink.
package nft

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/nftables"

	"github.com/swizzin/s5n/internal/hostguard"
)

// ErrPlanOnly is what a run that must not touch the packet filter gets instead
// of a table: the e2e's guard-plan-only switch relies on it never opening a
// socket.
var ErrPlanOnly = errors.New("host guard: plan only, so box did not open a netlink socket")

// Set and chain names, one spelling for the writer, the reader and the tests.
const (
	SetV4    = "cluster4"
	SetV6    = "cluster6"
	SetUID   = "trusted"
	ChainOut = "output"
)

// Writer is the table as the host keeps it. Dial and List are seams: a test
// reads the rule shape through the library's test dial, never a kernel.
type Writer struct {
	// PlanOnly refuses every write and read before a socket is opened.
	PlanOnly bool
	// Dial opens the netlink connection; nil opens the real one.
	Dial func() (*nftables.Conn, error)
	// List reads the live tables; nil reads the kernel's.
	List func(*nftables.Conn) ([]*nftables.Table, error)
}

func (w Writer) dial() (*nftables.Conn, error) {
	if w.Dial != nil {
		return w.Dial()
	}
	return nftables.New()
}

func (w Writer) list(conn *nftables.Conn) ([]*nftables.Table, error) {
	if w.List != nil {
		return w.List(conn)
	}
	return conn.ListTablesOfFamily(nftables.TableFamilyINet)
}

// Load replaces the whole table with the one spec describes: delete it when it is
// there, then add it, one flush, so an interrupted run never leaves half a rule.
func (w Writer) Load(_ context.Context, spec hostguard.Spec) error {
	if w.PlanOnly {
		return ErrPlanOnly
	}
	norm, err := hostguard.Normalize(spec)
	if err != nil {
		return err
	}
	if norm.Empty() {
		return errors.New("host guard: no networks to keep host processes out of")
	}
	conn, err := w.dial()
	if err != nil {
		return netlinkErr(fmt.Errorf("host guard: open netlink: %w", err))
	}

	tables, err := w.list(conn)
	if err != nil {
		return netlinkErr(fmt.Errorf("host guard: read tables: %w", err))
	}
	for _, t := range tables {
		if t.Name == hostguard.TableName {
			// A batch's delete and add run in order, so the add below lands on
			// an empty name.
			conn.DelTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: hostguard.TableName})
			break
		}
	}
	if err := write(conn, norm); err != nil {
		return err
	}
	if err := conn.Flush(); err != nil {
		return netlinkErr(fmt.Errorf("host guard: %w", err))
	}
	return nil
}

// Remove deletes the table, and nothing when it is not there: off is an answer,
// not a failure.
func (w Writer) Remove(_ context.Context) error {
	if w.PlanOnly {
		return ErrPlanOnly
	}
	conn, err := w.dial()
	if err != nil {
		return netlinkErr(fmt.Errorf("host guard: open netlink: %w", err))
	}
	tables, err := w.list(conn)
	if err != nil {
		return netlinkErr(fmt.Errorf("host guard: read tables: %w", err))
	}
	for _, t := range tables {
		if t.Name == hostguard.TableName {
			conn.DelTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: hostguard.TableName})
			if err := conn.Flush(); err != nil {
				return netlinkErr(fmt.Errorf("host guard: %w", err))
			}
			return nil
		}
	}
	return nil
}

// Present reports whether the table is loaded, for a caller that wants to say
// so; a plan-only run refuses before reading.
func (w Writer) Present(_ context.Context) (bool, error) {
	if w.PlanOnly {
		return false, ErrPlanOnly
	}
	conn, err := w.dial()
	if err != nil {
		return false, netlinkErr(fmt.Errorf("host guard: open netlink: %w", err))
	}
	tables, err := w.list(conn)
	if err != nil {
		return false, netlinkErr(fmt.Errorf("host guard: read tables: %w", err))
	}
	for _, t := range tables {
		if t.Name == hostguard.TableName {
			return true, nil
		}
	}
	return false, nil
}

// write is the table: the sets, then the one chain, then its rules. The rules'
// shape is Rules and Sets, so a test reads it without a socket.
func write(conn *nftables.Conn, spec hostguard.Spec) error {
	table := conn.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: hostguard.TableName})
	for _, s := range Sets(spec) {
		set := &nftables.Set{Table: table, Name: s.Name, KeyType: s.KeyType, Interval: s.Interval, KeyByteOrder: s.ByteOrder}
		// AddSet with no elements, then the elements: an interval set's
		// elements are pairs, and AddSet's own list cannot carry the end
		// marker that closes a range.
		if err := conn.AddSet(set, nil); err != nil {
			return fmt.Errorf("host guard: set %s: %w", s.Name, err)
		}
		if err := conn.SetAddElements(set, s.Elements); err != nil {
			return fmt.Errorf("host guard: set %s: %w", s.Name, err)
		}
	}
	chain := conn.AddChain(&nftables.Chain{
		Name:     ChainOut,
		Table:    table,
		Type:     nftables.ChainTypeFilter,
		Hooknum:  nftables.ChainHookOutput,
		Priority: Priority,
		Policy:   chainPolicyAccept(),
	})
	for _, exprs := range Rules(spec) {
		conn.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}
	return nil
}

// chainPolicyAccept is "policy accept": the table refuses what its rules name,
// never everything else the host sends.
func chainPolicyAccept() *nftables.ChainPolicy {
	p := nftables.ChainPolicyAccept
	return &p
}
