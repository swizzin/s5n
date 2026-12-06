package release

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// receiptWith is the receipt a run reads: this run's, with the rows the test names.
func receiptWith(steps ...Step) Receipt {
	return Receipt{Status: "ok", StartedAt: time.Now().Add(time.Minute), Steps: steps}
}

// pendingJellyfinLogin is the row a migrated server gets: box holds no password for
// it, and the Job's sentence is the fix.
const pendingJellyfinLogin = `neither the box's account "s5n" nor "alice" signs in, so this server holds a password box does not: sign in to Jellyfin as one of its administrators and set "s5n"'s password to the release Secret's jellyfin-box-password, or create that account there as an administrator, then apply again`

// editGrant turns an app on where a person edits the grant by hand: one more entry
// under apps, which the merge carries into the release's values.
func (f *fakes) editGrant(t *testing.T, app string) {
	t.Helper()
	data, err := os.ReadFile(f.grantPath)
	if err != nil {
		t.Fatal(err)
	}
	entry := "  " + app + ":\n    enabled: true\n"
	if err := os.WriteFile(f.grantPath, append(data, entry...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// enabledIn is whether the values an apply rendered switch app on.
func enabledIn(values map[string]any, app string) bool {
	apps, _ := values["apps"].(map[string]any)
	entry, _ := apps[app].(map[string]any)
	on, _ := entry["enabled"].(bool)
	return on
}

// jfa-go keeps no accounts of its own: its admin page signs in to Jellyfin's, so a run
// that would switch it on while that sign-in is unproved leaves it off, says why with
// the receipt's own steps, and the run after the wiring answers switches it on.
func TestJfaGoWaitsForJellyfinsSignIn(t *testing.T) {
	for _, c := range []struct {
		name string
		// jellyfin runs in the release before this apply, or starts with it.
		jellyfin, jellyfinNow bool
		receipt               Receipt
		// receiptErr is what reading the receipt answers; nil is the receipt above.
		receiptErr error
		// want says whether the run renders jfa-go on, and what it must print.
		on   bool
		want []string
	}{
		{
			name:     "a pending sign-in holds it off with the receipt's steps",
			jellyfin: true,
			receipt:  receiptWith(Step{Name: "jellyfin/login", Result: statePending, Detail: pendingJellyfinLogin}),
			want:     []string{"jfa-go", "waiting", "jellyfin/login is pending", pendingJellyfinLogin},
		},
		{
			name:        "Jellyfin starting in this run holds it off until one has signed in",
			jellyfinNow: true,
			receipt:     receiptWith(Step{Name: "sonarr/ready", Result: "ok"}),
			want:        []string{"jfa-go", "waiting", "no jellyfin/login row yet"},
		},
		{
			name:     "a sign-in that works switches it on",
			jellyfin: true,
			receipt:  receiptWith(Step{Name: "jellyfin/login", Result: "ok"}),
			on:       true,
		},
		{
			name:       "a receipt that cannot be read stops the run",
			jellyfin:   true,
			receiptErr: errors.New("the API server did not answer"),
			want:       []string{"the API server did not answer"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			checkJfaGoHeld(t, c.jellyfin, c.jellyfinNow, c.receipt, c.receiptErr, c.on, c.want)
		})
	}
}

// checkJfaGoHeld runs a box whose release already runs, then switches jfa-go on in the
// grant: what the release renders and what the run says are the plan's answer.
func checkJfaGoHeld(t *testing.T, jellyfin, jellyfinNow bool, rec Receipt, recErr error, on bool, want []string) {
	t.Helper()
	f := newFakes(t)
	if jellyfin {
		f.editGrant(t, "jellyfin")
	}
	if _, err := f.apply(t); err != nil {
		t.Fatalf("first apply: %v\n%s", err, f.out)
	}
	upgrades := f.rel.upgrades
	f.rel.receipt, f.rel.receiptErr = rec, recErr
	if jellyfinNow {
		f.editGrant(t, "jellyfin")
	}
	f.editGrant(t, "jfa-go")

	res, err := f.apply(t)
	if recErr != nil {
		if err == nil || !strings.Contains(err.Error(), recErr.Error()) {
			t.Fatalf("apply = %v, want the receipt's read error", err)
		}
		if f.rel.upgrades != upgrades {
			t.Fatalf("the failed read made %d Helm write(s)", f.rel.upgrades-upgrades)
		}
		return
	}
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if f.rel.upgrades == upgrades {
		t.Fatalf("the run made no Helm write, so the wiring Job never ran\n%s", f.out)
	}
	if got := enabledIn(f.rel.upgraded[len(f.rel.upgraded)-1], "jfa-go"); got != on {
		t.Fatalf("the release rendered apps.jfa-go.enabled = %v, want %v\n%s", got, on, f.out)
	}
	for _, text := range want {
		if !strings.Contains(f.out.String(), text) {
			t.Fatalf("the run does not say %q:\n%s", text, f.out)
		}
	}
	// A held app is no change at all: the plan shows the wait, and the files keep
	// saying what the person asked for.
	if !on {
		for _, change := range res.Changes {
			if strings.HasPrefix(change.Path, "apps.jfa-go") {
				t.Fatalf("the plan shows apps.jfa-go as a change the run does not make: %+v", change)
			}
		}
	}
}

// An app the release already runs is never switched off behind a person: whether its
// sign-in works is info and status's to report.
func TestAnAppAlreadyRunningIsNotHeldOff(t *testing.T) {
	f := newFakes(t)
	f.editGrant(t, "jellyfin")
	f.editGrant(t, "jfa-go")
	if _, err := f.apply(t); err != nil {
		t.Fatalf("first apply: %v\n%s", err, f.out)
	}
	f.rel.receipt = receiptWith(Step{Name: "jellyfin/login", Result: statePending, Detail: pendingJellyfinLogin})
	upgrades := f.rel.upgrades

	if _, err := f.apply(t); err != nil {
		t.Fatalf("re-apply: %v\n%s", err, f.out)
	}
	if f.rel.upgrades != upgrades {
		t.Fatalf("an unchanged re-apply wrote the release again")
	}
	if strings.Contains(f.out.String(), "waiting") {
		t.Fatalf("a running app was reported as waiting:\n%s", f.out)
	}
}

// The run whose own wiring signs in is the one that says the next apply switches the
// app on, and that apply does.
func TestTheRunAfterTheSignInSwitchesJfaGoOn(t *testing.T) {
	f := newFakes(t)
	f.editGrant(t, "jellyfin")
	if _, err := f.apply(t); err != nil {
		t.Fatalf("first apply: %v\n%s", err, f.out)
	}
	f.rel.receipt = receiptWith(Step{Name: "jellyfin/login", Result: statePending, Detail: pendingJellyfinLogin})
	f.editGrant(t, "jfa-go")
	// The run the login is pending at holds it off and runs the wiring.
	proved := receiptWith(Step{Name: "jellyfin/login", Result: "ok"})
	f.rel.receiptAfterUpgrade = &proved
	if _, err := f.apply(t); err != nil {
		t.Fatalf("the run that proves the sign-in: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "ready to switch on") {
		t.Fatalf("the run that proved the sign-in did not say the next apply switches jfa-go on:\n%s", f.out)
	}

	f.rel.receiptAfterUpgrade = nil
	if _, err := f.apply(t); err != nil {
		t.Fatalf("the run after the sign-in: %v\n%s", err, f.out)
	}
	if !enabledIn(f.rel.upgraded[len(f.rel.upgraded)-1], "jfa-go") {
		t.Fatalf("jfa-go is still off after its sign-in was proved\n%s", f.out)
	}
}
