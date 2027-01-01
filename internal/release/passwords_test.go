package release

// The chart generates each media server's own account password and preserves it by
// lookup; box's only job is to show it on the run that made it, so it reads each
// key before (absent) and after (present) and never prints a later run's.

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/seedbox"
)

// chartSecret generates the keys on the first cast and preserves them after.
type chartSecret struct {
	data      map[string]string
	installed *fakeRelease
	generate  map[string]string
}

func (s *chartSecret) Get(_ context.Context, key string) (string, error) {
	if s.installed.upgrades > 0 {
		if v, ok := s.generate[key]; ok && s.data[key] == "" {
			s.data[key] = v
		}
	}
	return s.data[key], nil
}

func (s *chartSecret) Set(_ context.Context, key, value string) error {
	s.data[key] = value
	return nil
}

// passwordBox has the named apps on and no release yet.
func passwordBox(t *testing.T, apps ...string) (*fakes, *chartSecret) {
	t.Helper()
	f := newFakes(t)
	chart := realChart(t)
	f.chart = &chart
	f.rel.chartVersion = chart.Version
	generate := map[string]string{}
	for _, app := range apps {
		f.writeValues(t, "apps:\n  "+app+":\n    enabled: true\n")
		switch app {
		case "jellyfin":
			generate["jellyfin-user-password"] = "generated-jellyfin-password"
		case "emby":
			generate["emby-user-password"] = "generated-emby-password"
		case "calibre-web":
			generate["calibre-web-user-password"] = "generated-calibre-web-password"
		case "navidrome":
			generate["navidrome-user-password"] = "generated-navidrome-password"
		}
	}
	appendFile(t, f.grantPath)
	secret := &chartSecret{data: map[string]string{}, installed: f.rel, generate: generate}
	f.secret = secret
	return f, secret
}

func TestEachGeneratedPasswordIsShownByTheApplyThatMakesIt(t *testing.T) {
	f, _ := passwordBox(t, "jellyfin", "emby", "calibre-web", "navidrome")
	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !res.FirstInstall {
		t.Fatal("the fixture's first apply was not an install")
	}
	want := []AppPassword{
		{App: "jellyfin", Name: "Jellyfin", Login: "alice", Password: "generated-jellyfin-password"},
		{App: "emby", Name: "Emby", Login: "alice", Password: "generated-emby-password"},
		{App: "calibre-web", Name: "Calibre-Web", Login: "alice", Password: "generated-calibre-web-password"},
		{App: "navidrome", Name: "Navidrome", Login: "alice", Password: "generated-navidrome-password"},
	}
	if !reflect.DeepEqual(res.Passwords, want) {
		t.Errorf("Passwords = %+v, want %+v", res.Passwords, want)
	}
}

// TestOnlyTheAppThatIsOnHasAPassword: a box without Emby generates none for it.
func TestOnlyTheAppThatIsOnHasAPassword(t *testing.T) {
	f, _ := passwordBox(t, "emby")
	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	want := []AppPassword{{App: "emby", Name: "Emby", Login: "alice", Password: "generated-emby-password"}}
	if !reflect.DeepEqual(res.Passwords, want) {
		t.Errorf("Passwords = %+v, want %+v", res.Passwords, want)
	}
}

func TestALaterApplyNeverShowsAStoredPassword(t *testing.T) {
	f, secret := passwordBox(t, "jellyfin", "emby")
	if _, err := f.apply(t); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	// The second run is the same box with unchanged values.
	f.rel.exists = true
	f.store.nsExists = true
	f.store.nsEnforce = podSecurityRestricted
	for _, claim := range []string{"testbox-s5n-data", "testbox-s5n-config"} {
		f.store.existing[claim] = true
	}
	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if len(res.Passwords) != 0 {
		t.Errorf("a later apply showed %+v again; each password is the Secret's and the person already has it", res.Passwords)
	}
	if len(res.Changes) != 0 {
		t.Errorf("the second apply changed %s", strings.Join(changePaths(res.Changes), ", "))
	}
	for key, want := range secret.generate {
		if secret.data[key] != want {
			t.Errorf("the Secret's %s moved to %q: a re-run rewrote the person's password", key, secret.data[key])
		}
	}
}

// changePaths is a diff's paths, for a failure message.
func changePaths(changes []seedbox.Change) []string {
	out := make([]string, len(changes))
	for i, c := range changes {
		out[i] = c.Path
	}
	return out
}

// TestTheThinClientPasswordOnlyExistsWithTheSwitchOn: Deluge's desktop-client account is
// generated with the switch, and a box that never opened the daemon's port is shown
// nothing it has no account for. The port is the grant's and the switch is the user's.
func TestTheThinClientPasswordOnlyExistsWithTheSwitchOn(t *testing.T) {
	for _, on := range []bool{true, false} {
		f := newFakes(t)
		// The app switch and the desktop client's are both the values': the grant
		// reserves the daemon's port whether the switch is on or off.
		rewrite(t, f.values, map[string]string{
			"  sonarr:\n    enabled: true": "  sonarr:\n    enabled: true\n  deluge:\n    enabled: true\n    thinClient:\n      enabled: " + map[bool]string{true: "true", false: "false"}[on],
		})
		secret := &chartSecret{data: map[string]string{}, installed: f.rel,
			generate: map[string]string{"deluge-thin-client-password": "generated-thin-password"}}
		f.secret = secret
		res, err := f.apply(t)
		if err != nil {
			t.Fatalf("apply with the thin client %v: %v", on, err)
		}
		if on {
			want := []AppPassword{{App: "deluge", Name: "Deluge (desktop client)", Login: "alice", Password: "generated-thin-password"}}
			if !reflect.DeepEqual(res.Passwords, want) {
				t.Fatalf("Passwords = %+v, want %+v", res.Passwords, want)
			}
			continue
		}
		if len(res.Passwords) != 0 {
			t.Fatalf("a box with the thin client off was shown %+v", res.Passwords)
		}
	}
}

func TestAMigratedAccountsPasswordIsNotPrinted(t *testing.T) {
	const hash = "scrypt:32768:8:1$a$b"
	for _, c := range []struct {
		name, marker, accounts, login string
	}{
		{name: "an account the migration brought", marker: CarriedPassword + "\n"},
		{name: "another account on the default password", marker: CarriedPassword + "\n", accounts: `["admin"]`, login: "admin"},
		{name: "both on the default password", marker: hash, accounts: `["alice","bob"]`, login: "alice and bob"},
		{name: "a password changed in the app since", marker: hash, accounts: `[]`},
		{name: "a name a terminal would act on", accounts: `["bob\u001b[2J\nroot"]`, login: "bob[2J root"},
		{name: "a broken list", marker: hash, accounts: `{`, login: "alice"},
		{name: "an account box made", marker: hash, login: "alice"},
		{name: "no marker", login: "alice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := passwordBox(t, "calibre-web")
			rewrite(t, f.grantPath, map[string]string{"puid: 1000": "puid: " + strconv.Itoa(os.Getuid())})
			dir := filepath.Join(f.configPath, "calibre-web")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for file, text := range map[string]string{PasswordMarker: c.marker, AccountsFile: c.accounts} {
				if text == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			res, err := f.apply(t)
			if err != nil {
				t.Fatalf("apply: %v", err)
			}
			var logins []string
			for _, p := range res.Passwords {
				logins = append(logins, p.Login)
			}
			if got := strings.Join(logins, ","); got != c.login {
				t.Errorf("a password was printed for %q, want %q", got, c.login)
			}
		})
	}
}

func TestOnlyAChartThatResetsPasswordsSaysSo(t *testing.T) {
	if chart := realChart(t); !chart.ResetsPasswords() {
		t.Error("this chart's init doesn't replace the password a migration resets")
	}
	if chart := testChart(t); chart.ResetsPasswords() {
		t.Error("a chart without the init says it resets passwords")
	}
}

func (s *chartSecret) Change(_ context.Context, set map[string]string, drop ...string) error {
	maps.Copy(s.data, set)
	for _, key := range drop {
		delete(s.data, key)
	}
	return nil
}
