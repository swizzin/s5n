package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/update"
	"github.com/swizzin/s5n/internal/wiring"
)

// pendingSignInDetail is the Job's sentence for a server box holds no password for.
const pendingSignInDetail = `neither the box's account "s5n" nor "alice" signs in, so this server holds a password box does not: sign in to Jellyfin as one of its administrators and set "s5n"'s password to the release Secret's jellyfin-box-password, or create that account there as an administrator, then apply again`

// statusTestWithPendingSignIn is a box whose receipt says Jellyfin's sign-in is
// pending: the state a migrated server leaves.
func statusTestWithPendingSignIn() statusFacts {
	f := statusTest()
	f.Wiring = wiring.Result{Status: "ok", Steps: []wiring.Step{
		{Name: "jellyfin/login", Result: "pending", Detail: pendingSignInDetail},
	}}
	return f
}

// An app that keeps no accounts of its own and cannot sign in is not a crash to read
// the log for: its row names the receipt's pending row, the receipt's own steps, and
// the command that finishes the run once they are followed.
func TestStatusNamesAnAppsPendingSignIn(t *testing.T) {
	for _, c := range []struct {
		name  string
		ready bool
		want  []string
	}{
		{
			name: "an app the sign-in keeps down",
			want: []string{"jfa-go", "not ready: jellyfin/login is pending", pendingSignInDetail, "$ sudo box apply"},
		},
		{
			name:  "an app whose sign-in works whatever the receipt says",
			ready: true,
			want:  []string{"jfa-go", "ready"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := statusTestWithPendingSignIn()
			f.Granted = []string{"jfa-go"}
			f.Apps = append([]update.Instance{{
				App: "jfa-go", Name: "jfa-go",
				Image: imageRef("ghcr.io/example/jfa-go", "0.6.0", ""),
				Ready: c.ready, Reason: "Init:Error",
			}}, f.Apps[:1]...)

			got := statusScreenText(f)
			for _, want := range c.want {
				if !strings.Contains(got, want) {
					t.Fatalf("the screen does not have %q:\n%s", want, got)
				}
			}
			if c.ready && strings.Contains(got, pendingSignInDetail) {
				t.Fatalf("a ready app still carries the receipt's pending steps:\n%s", got)
			}
		})
	}
}

// An app the grant switches on that the release does not run is the one box holds off:
// the screen says so with the same steps, and counts it as a problem.
func TestStatusNamesAnAppHeldOffForItsSignIn(t *testing.T) {
	f := statusTestWithPendingSignIn()
	f.Granted = []string{"jfa-go", "sonarr"}
	f.Apps = f.Apps[:1] // the release runs qbittorrent alone

	got := statusScreenText(f)
	for _, want := range []string{"! jfa-go", "waiting", "jellyfin/login is pending", pendingSignInDetail, "$ sudo box apply"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the screen does not have %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "sonarr") {
		t.Fatalf("an app with no sign-in row was reported as waiting:\n%s", got)
	}
	if statusProblemCount(f) != 1 {
		t.Fatalf("the waiting app is not the problem it is: %d", statusProblemCount(f))
	}
}

// The row is the mark that needs a person, not a failed app: nothing broke, and the
// steps are theirs.
func TestStatusPendingSignInIsNotAFailedRow(t *testing.T) {
	f := statusTestWithPendingSignIn()
	f.Apps = []update.Instance{{App: "jfa-go", Name: "jfa-go", Image: imageRef("ghcr.io/example/jfa-go", "0.6.0", ""), Reason: "Init:Error"}}
	for _, row := range statusAppRows(f) {
		if row.Name != "jfa-go" {
			continue
		}
		if row.Mark != say.MarkNeeds {
			t.Fatalf("jfa-go's row mark = %q, want %q", row.Mark, say.MarkNeeds)
		}
		if row.Why != pendingSignInDetail {
			t.Fatalf("jfa-go's row reason = %q, want the receipt's sentence", row.Why)
		}
		return
	}
	t.Fatal("no row for jfa-go")
}

// The values are where a person turned an app on, including one box holds off: status
// reads them, so an app the release does not run is still the person's.
func TestSwitchedOnApps(t *testing.T) {
	dir := t.TempDir()
	grant := filepath.Join(dir, "grant.yaml")
	doc := "namespace: testbox\n" +
		"gateway:\n  host: box.example.com\n" +
		"storage:\n  data:\n    path: " + filepath.Join(dir, "data") + "\n  config:\n    path: " + filepath.Join(dir, "config") + "\n" +
		"allow: [all]\n"
	if err := os.WriteFile(grant, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	values := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(values, []byte("apps:\n  jfa-go:\n    enabled: true\n  radarr:\n    enabled: false\n  sonarr:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sb, err := seedbox.Load(grant, values)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(switchedOnApps(sb), ","); got != "jfa-go,sonarr" {
		t.Fatalf("switchedOnApps = %q, want the values' switched-on apps", got)
	}
}
