package main

// The app credentials box prints: each media server's own account password, and
// only on the run that generated it. They are shown on screen and kept out of the
// run log, like the login's own.

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/runlog"
	"github.com/swizzin/s5n/internal/say"
)

func TestEachPasswordIsShownOnceAndNeverLogged(t *testing.T) {
	dir := t.TempDir()
	lg, err := runlog.OpenAt(dir, "init")
	if err != nil {
		t.Fatal(err)
	}
	old := runLog
	runLog = lg
	defer func() { runLog = old }()

	var screen bytes.Buffer
	out := &say.Plain{W: &screen, Log: lg}
	showAppPasswords(out, release.Result{Passwords: []release.AppPassword{
		{App: "jellyfin", Name: "Jellyfin", Login: "alice", Password: "generated-jellyfin-password"},
		{App: "emby", Name: "Emby", Login: "alice", Password: "generated-emby-password"},
	}})
	// A later run has nothing: each key is the Secret's and the person has it.
	showAppPasswords(out, release.Result{})
	if err := lg.Close(); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(screen.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("the screen carries %d lines, want each password once:\n%s", len(lines), screen.String())
	}
	for i, want := range []struct{ app, password string }{
		{"jellyfin", "generated-jellyfin-password"},
		{"emby", "generated-emby-password"},
	} {
		if !strings.Contains(lines[i], want.password) || !strings.Contains(lines[i], "as alice") ||
			!strings.HasPrefix(lines[i], want.app+" password: ") {
			t.Errorf("line %d does not name %s, its password and its account: %q", i, want.app, lines[i])
		}
	}
	body, err := os.ReadFile(lg.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"generated-jellyfin-password", "generated-emby-password"} {
		if strings.Contains(string(body), secret) {
			t.Errorf("the run log carries %s:\n%s", secret, body)
		}
	}
	if !strings.Contains(string(body), runlog.Redacted) {
		t.Errorf("the run log did not record that a password was shown:\n%s", body)
	}
}

func TestTheAppPasswordIsPrintedOnceWithTheAppsThatTakeIt(t *testing.T) {
	shared := func(name, login string, known bool) release.AppPassword {
		return release.AppPassword{App: strings.ToLower(name), Name: name, Login: login, Password: "the-app-password", Shared: true, Known: known}
	}
	for _, c := range []struct {
		name string
		in   []release.AppPassword
		want string
	}{
		{"one login", []release.AppPassword{shared("Jellyfin", "alice", false), shared("Emby", "alice", false), shared("Navidrome", "alice", false)},
			"app password: the-app-password  (shown once, for Jellyfin, Emby and Navidrome as alice)\n"},
		{"two logins", []release.AppPassword{shared("Jellyfin", "alice", false), shared("Calibre-Web", "admin and alice", false)},
			"app password: the-app-password  (shown once, for Jellyfin as alice, Calibre-Web as admin and alice)\n"},
		{"a later app", []release.AppPassword{shared("Navidrome", "alice", true)},
			"app password: unchanged  (for Navidrome as alice)\n"},
	} {
		var screen bytes.Buffer
		showAppPasswords(&say.Plain{W: &screen}, release.Result{Passwords: c.in})
		if screen.String() != c.want {
			t.Errorf("%s: printed %q, want %q", c.name, screen.String(), c.want)
		}
	}
}
