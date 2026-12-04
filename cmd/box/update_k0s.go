package main

import (
	"context"
	"strings"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/say"
)

// k0sRowName is k0s's name in every row the update prints about trimming it.
const k0sRowName = "k0s"

// sudoUpdate is the command that retries a trim that could not finish: root's,
// because k0s's unit and its state are root's.
const sudoUpdate = "sudo box update"

// k0sDisabledPhrase is the component list as a sentence: the row says what is off.
func k0sDisabledPhrase() string {
	components := bootstrap.K0sDisabledComponents
	switch len(components) {
	case 0:
		return "no components"
	case 1:
		return components[0]
	}
	return strings.Join(components[:len(components)-1], ", ") + " and " + components[len(components)-1]
}

// trimOnUpdate turns off the k0s components box never uses on a box box installed.
// Every other box is left alone, because its k0s is not box's to change.
type trimOnUpdate struct {
	record string
	out    say.Reporter
	// Trim is the host's half; nil trims this host. A test replaces it.
	Trim func(ctx context.Context) (bootstrap.K0sTrimResult, error)
}

// run trims k0s, or says once why it could not. It returns nothing: the chart work
// runs either way, because the apps are unaffected by a component box does not use.
func (t trimOnUpdate) run(ctx context.Context) {
	rec, err := bootstrap.FilesystemRecords{Path: t.record}.Load()
	if err != nil {
		t.warn("the cluster record cannot be read: " + err.Error())
		return
	}
	if rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return
	}
	trim := t.Trim
	if trim == nil {
		trim = func(ctx context.Context) (bootstrap.K0sTrimResult, error) {
			return bootstrap.K0sTrim{}.Trim(ctx)
		}
	}
	res, err := trim(ctx)
	if err != nil {
		t.warn(err.Error())
		return
	}
	if res.ConfigEdit != "" {
		say.Or(t.out, nil).Rows([]say.Row{{
			Mark:  say.MarkNeeds,
			Name:  k0sRowName,
			Facts: []string{res.ConfigEdit},
		}})
	}
	if !res.Changed {
		return
	}
	var facts []string
	if res.Components {
		facts = append(facts, k0sDisabledPhrase()+" off")
	}
	if res.Config {
		facts = append(facts, "kube-router and kube-proxy metrics closed")
	}
	say.Or(t.out, nil).Rows([]say.Row{{
		Mark:  say.MarkDone,
		Name:  k0sRowName,
		Facts: facts,
	}})
}

// warn is one row: what is still on, why the run could not turn it off, and the one
// command that tries again.
func (t trimOnUpdate) warn(reason string) {
	say.Or(t.out, nil).Rows([]say.Row{{
		Mark:    say.MarkNeeds,
		Name:    k0sRowName,
		Facts:   []string{"unused components are still on"},
		Why:     reason,
		Command: sudoUpdate,
	}})
}

// trimCheck is what `box update --check` says about k0s: the row the real run would
// plan, and nothing at all when it would do nothing.
type trimCheck struct {
	record string
	out    say.Reporter
	// Needed reports what a run would find; nil reads this host's unit.
	Needed func() (bool, error)
}

// run prints the row a real run would print, and changes nothing.
func (c trimCheck) run() {
	if row, ok := c.row(); ok {
		say.Or(c.out, nil).Rows([]say.Row{row})
	}
}

// row is decided from the record and the unit alone: a check reads no cluster.
func (c trimCheck) row() (say.Row, bool) {
	rec, err := bootstrap.FilesystemRecords{Path: c.record}.Load()
	if err != nil || rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return say.Row{}, false
	}
	needed := c.Needed
	if needed == nil {
		needed = func() (bool, error) { return bootstrap.K0sTrimNeeded("", "") }
	}
	trim, err := needed()
	if err != nil || !trim {
		return say.Row{}, false
	}
	return say.Row{
		Mark:  string(say.Install),
		Name:  k0sRowName,
		Facts: []string{"this update would turn off " + k0sDisabledPhrase(), "and close the kube-router and kube-proxy metrics"},
	}, true
}
