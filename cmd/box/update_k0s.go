package main

import (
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
