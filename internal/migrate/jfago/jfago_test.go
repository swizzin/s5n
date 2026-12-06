package jfago

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/jfaconf"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

// source is a config.ini jfa-go 0.6.0 wrote on a seedbox: its own prefix and port,
// the source's Jellyfin and the public name it handed out, and a setting the chart
// never touches.
const source = `[ui]
url_base = /jfa
port = 9999
jfa_url = https://seed.example.com/jfa
theme = Jellyfin (Dark)

[jellyfin]
server = http://jellyfin.local:8096
public_server = https://media.seed.example.com
username = admin
password = thesourcepassword
type = jellyfin

[email]
enabled = true
smtp_host = mail.example.com
`

// oneJellyfin is the plan a box with a Jellyfin and this app produces: the
// rewriter gets endpoints by instance name and the catalog's runs.
func oneJellyfin(domain string) rewrite.Input {
	return rewrite.Input{
		App: "jfa-go",
		Plan: &plan.Plan{
			Domain: domain,
			Apps:   map[string]plan.App{"jfa-go": {}, "jellyfin": {}},
		},
		Targets: map[string]rewrite.Endpoint{
			"jfa-go":   {Host: "jfa-go", Port: 8056, URLBase: "/jfa-go"},
			"jellyfin": {Host: "jellyfin", Port: 8096},
		},
		Runs: map[string][]string{"jfa-go": {"jfa-go"}, "jellyfin": {"jellyfin"}},
	}
}

func writeSource(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.ini"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Check names the Jellyfin address the box will have and writes nothing.
func TestCheckNamesTheBoxsJellyfinAndWritesNothing(t *testing.T) {
	dir := writeSource(t, source)
	in := oneJellyfin("box.example.com")
	in.Dir = dir
	before, err := os.ReadFile(filepath.Join(dir, "config.ini"))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(dir, "config.ini"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("Check wrote the staged config")
	}
	where := map[string]string{}
	for _, c := range rep.Changes {
		where[c.File+":"+c.Where] = c.What
	}
	for _, want := range []string{"config.ini:jellyfin/server", "config.ini:ui/url_base", "config.ini:ui/port", "config.ini:ui/jfa_url"} {
		if _, ok := where[want]; !ok {
			t.Errorf("Check missed %s: %v", want, where)
		}
	}
	if rep.Blocked() {
		t.Errorf("Check blocked the run: %+v", rep)
	}
	if !strings.Contains(strings.Join(rep.Notes, " "), "invite codes") {
		t.Errorf("the report says nothing about the invites the snapshot carried: %v", rep.Notes)
	}
}

// Write makes what Check reported: the box's Jellyfin and prefix, and the source's
// own settings left where they were.
func TestWriteRepointsTheFileAndKeepsThePersonsSettings(t *testing.T) {
	dir := writeSource(t, source)
	in := oneJellyfin("box.example.com")
	in.Dir = dir
	rep, err := rewriter{}.Write(context.Background(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.ini"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ section, key, value string }{
		{"jellyfin", "server", "http://jellyfin:8096"},
		{"jellyfin", "public_server", "https://jellyfin.box.example.com"},
		{"ui", "url_base", "/jfa-go"},
		{"ui", "port", "8056"},
		{"ui", "jfa_url", "https://box.example.com/jfa-go"},
		{"ui", "redirect_url", "https://jellyfin.box.example.com"},
		{"email", "smtp_host", "mail.example.com"},
		{"ui", "theme", "Jellyfin (Dark)"},
	} {
		if got := jfaconf.Get(raw, want.section, want.key); got != want.value {
			t.Errorf("[%s] %s = %q, want %q", want.section, want.key, got, want.value)
		}
	}
	// The credential is the chart's, written by the init container from the release
	// Secret; a rewriter that copied the source's would hand the app a login that
	// does not exist on the box.
	if got := jfaconf.Get(raw, "jellyfin", "username"); got != "admin" {
		t.Errorf("[jellyfin] username = %q: the rewriter wrote a credential it does not have", got)
	}
	if len(rep.Changes) == 0 {
		t.Error("Write reported no changes")
	}

	again, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check over the written file: %v", err)
	}
	if len(again.Changes) != 0 {
		t.Errorf("a second pass found work: %v", again.Changes)
	}
}

// A source that invited people onto Emby is not silently pointed at Jellyfin
// without the report saying so.
func TestAnEmbySourceIsReported(t *testing.T) {
	dir := writeSource(t, strings.Replace(source, "type = jellyfin", "type = emby", 1))
	in := oneJellyfin("box.example.com")
	in.Dir = dir
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !strings.Contains(strings.Join(rep.Notes, " "), "Emby") {
		t.Errorf("the report does not name the Emby server the source used: %v", rep.Notes)
	}
}

// A box that runs no Jellyfin cannot be what this app invites people onto.
func TestAPlanWithoutJellyfinIsRefused(t *testing.T) {
	dir := writeSource(t, source)
	in := oneJellyfin("box.example.com")
	in.Dir = dir
	delete(in.Targets, "jellyfin")
	delete(in.Runs, "jellyfin")
	_, err := rewriter{}.Check(context.Background(), in)
	if err == nil {
		t.Fatal("Check accepted a box with no Jellyfin")
	}
	if !strings.Contains(err.Error(), "Jellyfin") {
		t.Errorf("the refusal does not name Jellyfin: %v", err)
	}
}

// A source that never started has no config.ini: the app makes one at its first
// start and the chart's init container sets it, so this is a note, not a gap.
func TestAMissingConfigIsANote(t *testing.T) {
	in := oneJellyfin("box.example.com")
	in.Dir = t.TempDir()
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Changes) != 0 || rep.Blocked() {
		t.Errorf("a missing config.ini produced %+v", rep)
	}
	if len(rep.Notes) == 0 {
		t.Error("a missing config.ini is reported as nothing at all")
	}
}
