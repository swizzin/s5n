package release

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/wiring"
)

// applyCommand is what a row about a held app tells a person to run once its steps are
// followed.
const applyCommand = "sudo box apply"

// signInHold is an app this run leaves off because box has not proved its sign-in.
type signInHold struct {
	app  string
	step string
	// detail is the receipt's own sentence, the steps that fix a pending row.
	detail string
	// unproven says the receipt has no row for the app yet: the app it signs in to
	// has not run in this release, and this run is where it starts.
	unproven bool
}

// deferSignIn keeps an app off for a run whose sign-in box cannot prove, and reports
// it with the steps that fix it. jfa-go's admin page is Jellyfin's accounts, and a
// migrated server keeps its own: box holds no password for it, so the app would fail
// its start and Helm would wait out the whole release
// (internal/wiring/jellyfin.go:90).
//
// This is not a refusal of the run. The wiring Job is what proves a sign-in, and it
// is a hook of the release this run installs: a run that stopped here could never
// clear the row. So the rest applies, the Job runs, and the next apply switches the
// app on.
//
// An app the release already runs is not this run's to switch off: status reports it
// with the receipt's own sentence instead.
func deferSignIn(ctx context.Context, client ReleaseClient, deployed, values map[string]any, exists bool, r say.Reporter) ([]signInHold, error) {
	if !exists {
		// A first install makes the accounts it needs: the chart's wizard names
		// Jellyfin's person, and every other app signs in with a Secret box writes.
		return nil, nil
	}
	running := make(map[string]bool)
	for _, app := range EnabledApps(deployed) {
		running[app] = true
	}
	var added []string
	for _, app := range EnabledApps(values) {
		if running[app] {
			continue
		}
		if _, ok := wiring.SignInRow(app); ok {
			added = append(added, app)
		}
	}
	if len(added) == 0 {
		return nil, nil
	}
	rec, err := client.Receipt(ctx)
	if err != nil && !errors.Is(err, ErrNoReceipt) {
		return nil, fmt.Errorf("read the wiring receipt for %s's sign-in: %w", strings.Join(added, ", "), err)
	}
	var holds []signInHold
	for _, app := range added {
		step, detail, pending := wiring.SignInPending(rec.Steps, app)
		row, _ := wiring.SignInRow(app)
		provider, _ := wiring.SignInProvider(app)
		switch {
		case pending:
			holds = append(holds, signInHold{app: app, step: step, detail: detail})
		case !running[provider]:
			// The app it signs in to has never run in this release, so no run could
			// have signed in yet: a migrated server is the case, and the release this
			// run installs is where it starts.
			holds = append(holds, signInHold{app: app, step: row, unproven: true})
		default:
			continue
		}
	}
	for _, hold := range holds {
		keepAppOff(values, hold.app)
		r.Rows([]say.Row{hold.row()})
	}
	return holds, nil
}

// row is the plan's line for a held app: what box is waiting for, and the fix.
func (h signInHold) row() say.Row {
	row := say.Row{Mark: say.MarkNeeds, Name: h.app, State: "waiting"}
	if h.unproven {
		row.Facts = []string{"no " + h.step + " row yet"}
		row.Why = h.app + " keeps no accounts of its own, and this release has not run the app it signs in to: it is switched on once a run's wiring has signed in, and this run's wiring runs after the release"
		row.Command = applyCommand
		return row
	}
	row.Facts = []string{h.step + " is pending"}
	row.Why = h.detail
	row.Command = applyCommand
	return row
}

// proved is what a run says once its own wiring signed in to an app it held off: the
// next apply is what switches it on.
func (h signInHold) proved(rec Receipt) bool {
	_, _, pending := wiring.SignInPending(rec.Steps, h.app)
	return !pending
}

// keepAppOff leaves an app out of the release this run renders. The values are box's
// to overlay before the diff, so the plan shows a row for the wait rather than a
// change it does not write.
func keepAppOff(values map[string]any, app string) {
	apps, ok := values["apps"].(map[string]any)
	if !ok {
		apps = map[string]any{}
		values["apps"] = apps
	}
	entry, _ := apps[app].(map[string]any)
	if entry == nil {
		entry = map[string]any{}
		apps[app] = entry
	}
	entry["enabled"] = false
}
