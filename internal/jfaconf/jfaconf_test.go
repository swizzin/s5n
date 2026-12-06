package jfaconf

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// existing is a config.ini a jfa-go 0.6.0 wrote: the generator's comments and
// spacing, the source's own Jellyfin address, and settings the chart does not own.
const existing = `[ui]
; The subfolder jfa-go is reached at.
url_base = /jfa
port = 9999
theme = Jellyfin (Dark)
help_message = Ask me on IRC.

[jellyfin]
server = http://jellyfin.local:8096
public_server = https://media.example.com:443
username = admin
password = hunter2
type = jellyfin

[email]
enabled = true
smtp_host = mail.example.com
`

func chartSettings() Settings {
	return Settings{
		URLBase:          "/jfa-go",
		Port:             8056,
		PublicURL:        "https://box.example.com/jfa-go",
		JellyfinServer:   "http://jellyfin:8096",
		JellyfinPublic:   "https://jellyfin.box.example.com",
		JellyfinUser:     "s5n",
		JellyfinPassword: "boxpassword1",
	}
}

// The chart owns the prefix, the port, the two Jellyfin addresses and the account
// it signs in with; everything else in the file is the person's and survives.
func TestSealWritesOnlyTheKeysTheChartOwns(t *testing.T) {
	out, changes := Seal([]byte(existing), chartSettings())
	if len(changes) == 0 {
		t.Fatal("Seal reported no change over a source's config.ini")
	}
	doc := parse(out)
	for _, want := range []struct{ section, key, value string }{
		{"ui", "url_base", "/jfa-go"},
		{"ui", "port", "8056"},
		{"ui", "jfa_url", "https://box.example.com/jfa-go"},
		{"ui", "redirect_url", "https://jellyfin.box.example.com"},
		{"jellyfin", "server", "http://jellyfin:8096"},
		{"jellyfin", "public_server", "https://jellyfin.box.example.com"},
		{"jellyfin", "username", "s5n"},
		{"jellyfin", "password", "boxpassword1"},
		{"jellyfin", "type", "jellyfin"},
		{"jellyfin", "client", "jfa-go"},
		{"ui", "jellyfin_login", "true"},
		{"ui", "admin_only", "true"},
	} {
		if got := doc.get(want.section, want.key); got != want.value {
			t.Errorf("[%s] %s = %q, want %q", want.section, want.key, got, want.value)
		}
	}
	for _, kept := range []struct{ section, key, value string }{
		{"ui", "theme", "Jellyfin (Dark)"},
		{"ui", "help_message", "Ask me on IRC."},
		{"email", "enabled", "true"},
		{"email", "smtp_host", "mail.example.com"},
	} {
		if got := doc.get(kept.section, kept.key); got != kept.value {
			t.Errorf("[%s] %s = %q, want the source's %q", kept.section, kept.key, got, kept.value)
		}
	}
	if strings.Contains(string(out), "hunter2") {
		t.Error("the source's Jellyfin password survived: the chart signs in with its own account")
	}
	if !strings.Contains(string(out), "; The subfolder jfa-go is reached at.") {
		t.Error("Seal dropped a comment the file's writer made")
	}

	again, changes := Seal(out, chartSettings())
	if len(changes) != 0 {
		t.Errorf("Seal reported a change over its own output: %v", changes)
	}
	if string(again) != string(out) {
		t.Error("Seal rewrote a file it had already sealed")
	}
}

// A first start has no config.ini: jfa-go would put its setup wizard on the port
// instead, so the seeder writes every section it needs.
func TestSealWritesASectionThatIsNotThere(t *testing.T) {
	out, changes := Seal(nil, chartSettings())
	if len(changes) == 0 {
		t.Fatal("Seal reported no change over an empty file")
	}
	doc := parse(out)
	if got := doc.get("jellyfin", "server"); got != "http://jellyfin:8096" {
		t.Fatalf("[jellyfin] server = %q", got)
	}
	if got := doc.get("ui", "port"); got != "8056" {
		t.Fatalf("[ui] port = %q", got)
	}
}

// A value ini cannot hold on one line is a password the app would read as a
// different, shorter one: the seeder refuses instead.
func TestSealRefusesAValueAcrossLines(t *testing.T) {
	s := chartSettings()
	s.JellyfinPassword = "two\nlines"
	if err := s.Validate(); !errors.Is(err, ErrValue) {
		t.Fatalf("Validate = %v, want ErrValue", err)
	}
}

// A plain install may name no host: the file keeps what it had rather than an
// address with an empty name.
func TestSealSkipsThePublicURLsWhenTheBoxHasNoName(t *testing.T) {
	s := chartSettings()
	s.PublicURL = ""
	s.JellyfinPublic = ""
	out, _ := Seal([]byte(existing), s)
	doc := parse(out)
	if got := doc.get("ui", "jfa_url"); got != "" {
		t.Errorf("[ui] jfa_url = %q, want the key unwritten", got)
	}
	if got := doc.get("ui", "redirect_url"); got != "" {
		t.Errorf("[ui] redirect_url = %q, want the key unwritten", got)
	}
	if got := doc.get("jellyfin", "public_server"); got != "https://media.example.com:443" {
		t.Errorf("[jellyfin] public_server = %q, want the source's value left alone", got)
	}
}

// fakeJellyfin is the account API jfa-go's seeder needs, without a server.
type fakeJellyfin struct {
	users    map[string]apps.User
	password map[string]string
	admin    map[string]bool
	token    string
}

func newFake(users ...string) *fakeJellyfin {
	f := &fakeJellyfin{users: map[string]apps.User{}, password: map[string]string{}, admin: map[string]bool{}}
	for _, name := range users {
		f.users[name] = apps.User{ID: "id-" + name, Name: name}
	}
	return f
}

func (f *fakeJellyfin) AuthenticateByName(_ context.Context, username, password string) (string, error) {
	if f.password[username] != password || password == "" {
		return "", &apps.LoginRejectedError{App: "jellyfin", Username: username}
	}
	return "token-" + username, nil
}

func (f *fakeJellyfin) SetToken(token string) { f.token = token }
func (f *fakeJellyfin) HasToken() bool        { return f.token != "" }

func (f *fakeJellyfin) FindUser(_ context.Context, name string) (apps.User, bool, error) {
	u, ok := f.users[name]
	return u, ok, nil
}

func (f *fakeJellyfin) CreateUser(_ context.Context, name, password string) (apps.User, error) {
	u := apps.User{ID: "id-" + name, Name: name}
	f.users[name] = u
	f.password[name] = password
	return u, nil
}

func (f *fakeJellyfin) SetPassword(_ context.Context, id, password string) error {
	for name, u := range f.users {
		if u.ID == id {
			f.password[name] = password
		}
	}
	return nil
}

func (f *fakeJellyfin) SetAdministrator(_ context.Context, id string) (apps.Change, error) {
	for name, u := range f.users {
		if u.ID == id {
			if f.admin[name] {
				return apps.Unchanged, nil
			}
			f.admin[name] = true
		}
	}
	return apps.Updated, nil
}

// A fresh box has no automation account yet: the seeder signs in as the person the
// wizard made, creates it, and gives it the release Secret's password.
func TestEnsureAccountCreatesTheMissingAutomationAccount(t *testing.T) {
	f := newFake("example")
	f.password["example"] = "person-password"
	change, err := EnsureAccount(context.Background(), f, Account{
		User: "s5n", Password: "boxpassword1", PersonUser: "example", PersonPassword: "person-password",
	})
	if err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	if change != apps.Created {
		t.Errorf("change = %v, want Created", change)
	}
	if f.password["s5n"] != "boxpassword1" {
		t.Errorf("the automation account's password is %q", f.password["s5n"])
	}
	if !f.admin["s5n"] {
		t.Error("the automation account is not an administrator: it could not create users")
	}
	if f.token != "token-s5n" {
		t.Errorf("the seeder left the session as %q, want the automation account's", f.token)
	}
}

// An existing box has the account already: one sign-in, nothing written.
func TestEnsureAccountUsesTheAccountTheJobMade(t *testing.T) {
	f := newFake("example", "s5n")
	f.password["example"] = "person-password"
	f.password["s5n"] = "boxpassword1"
	f.admin["s5n"] = true
	change, err := EnsureAccount(context.Background(), f, Account{
		User: "s5n", Password: "boxpassword1", PersonUser: "example", PersonPassword: "person-password",
	})
	if err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	if change != apps.Unchanged {
		t.Errorf("change = %v, want Unchanged", change)
	}
	if f.token != "token-s5n" {
		t.Errorf("the seeder signed in as %q, want the automation account", f.token)
	}
}

// A migrated server keeps its own password for the automation account: the person
// signs in as an administrator, and the Secret's password goes back on the account.
func TestEnsureAccountPutsTheSecretsPasswordBack(t *testing.T) {
	f := newFake("example", "s5n")
	f.password["example"] = "person-password"
	f.password["s5n"] = "the-source-password"
	change, err := EnsureAccount(context.Background(), f, Account{
		User: "s5n", Password: "boxpassword1", PersonUser: "example", PersonPassword: "person-password",
	})
	if err != nil {
		t.Fatalf("EnsureAccount: %v", err)
	}
	if change != apps.Updated {
		t.Errorf("change = %v, want Updated", change)
	}
	if f.password["s5n"] != "boxpassword1" {
		t.Errorf("the automation account's password is %q, want the release Secret's", f.password["s5n"])
	}
	if f.token != "token-s5n" {
		t.Errorf("the seeder left the session as %q, want the automation account's", f.token)
	}
}

// Neither credential opens the server: the account is the one thing this seeder
// cannot invent, and it says so instead of writing a file jfa-go would crash on.
func TestEnsureAccountRefusesWhenNeitherSignsIn(t *testing.T) {
	f := newFake("example")
	f.password["example"] = "the-source-password"
	_, err := EnsureAccount(context.Background(), f, Account{
		User: "s5n", Password: "boxpassword1", PersonUser: "example", PersonPassword: "stale",
	})
	if err == nil {
		t.Fatal("EnsureAccount accepted a server neither credential opens")
	}
	for _, want := range []string{"s5n", "example", "jellyfin-box-password"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
}
