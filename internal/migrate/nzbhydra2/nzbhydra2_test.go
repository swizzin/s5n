package nzbhydra2

// nzbhydra2_test.go drives the rewriter over the file the pinned image writes: a
// full nzbhydra.yml with four-space indentation, the obfuscated API key, a user
// list and one configured indexer.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/nzhconf"
)

const sourceConfig = `---
auth:
    authType: "FORM"
    rememberUsers: true
    users:
        -   username: "seedbox"
indexers:
    -   allCapsChecked: true
        apiKey: "{OBF}2sBpQBXulFmc8c4kQTLQHw=="
        backend: "NEWZNAB"
        host: "http://indexer.example.test:8080"
        name: "Mock1"
        searchModuleType: "NEWZNAB"
main:
    configVersion: 28
    apiKey: "{OBF}jno6/ulYBgtDfo1UTtw/fQ=="
    port: 8081
    updateCheckEnabled: true
    urlBase: "/old"
    xmx: 256
notificationConfig:
    appriseType: "NONE"
`

func input(t *testing.T) rewrite.Input {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nzbhydra.yml"), []byte(sourceConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	return rewrite.Input{
		App: "nzbhydra2",
		Dir: dir,
		Targets: map[string]rewrite.Endpoint{
			"nzbhydra2": {Host: "nzbhydra2", Port: 5076, URLBase: "/nzbhydra2"},
		},
	}
}

func TestCheckReportsTheChartsKeysAndWritesNothing(t *testing.T) {
	in := input(t)
	before, err := os.ReadFile(filepath.Join(in.Dir, "nzbhydra.yml"))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(in.Dir, "nzbhydra.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("Check wrote the file")
	}
	want := map[string]string{
		"main.urlBase":            "url base",
		"main.port":               "port",
		"main.updateCheckEnabled": "update check",
		"auth.authType":           "own login",
	}
	got := map[string]string{}
	for _, c := range rep.Changes {
		if c.File != "nzbhydra.yml" {
			t.Errorf("change in %s, want the settings file", c.File)
		}
		got[c.Where] = c.What
	}
	for where, what := range want {
		if got[where] != what {
			t.Errorf("%s: reported %q, want %q", where, got[where], what)
		}
	}
	if len(got) != len(want) {
		t.Errorf("reported %v, want exactly %v", got, want)
	}
	if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "1 indexer") || !strings.Contains(rep.Notes[0], "API key") {
		t.Errorf("notes = %v, want one naming the key and the indexer", rep.Notes)
	}
}

func TestWriteResetsTheChartsKeysAndKeepsTheRest(t *testing.T) {
	in := input(t)
	if _, err := rewriter.Write(context.Background(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(in.Dir, "nzbhydra.yml"))
	if err != nil {
		t.Fatal(err)
	}
	out := string(raw)
	for _, want := range []string{
		`    urlBase: "/nzbhydra2"`,
		`    port: 5076`,
		`    updateCheckEnabled: false`,
		`    authType: "NONE"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%s is not in the file:\n%s", want, out)
		}
	}
	for _, keep := range []string{
		`    apiKey: "{OBF}jno6/ulYBgtDfo1UTtw/fQ=="`,
		`        apiKey: "{OBF}2sBpQBXulFmc8c4kQTLQHw=="`,
		`        name: "Mock1"`,
		`        -   username: "seedbox"`,
		`    xmx: 256`,
	} {
		if !strings.Contains(out, keep) {
			t.Errorf("the rewriter changed a key it does not own: %q is gone\n%s", keep, out)
		}
	}
	rep, err := rewriter.Write(context.Background(), in)
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if len(rep.Changes) != 0 {
		t.Errorf("the second pass reported %v, want nothing", rep.Changes)
	}
}

func TestAMissingFileIsANote(t *testing.T) {
	in := rewrite.Input{App: "nzbhydra2", Dir: t.TempDir(), Targets: map[string]rewrite.Endpoint{"nzbhydra2": {Port: 5076}}}
	rep, err := rewriter.Write(context.Background(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "nzbhydra.yml") {
		t.Errorf("notes = %v, want one naming the file the app writes at first start", rep.Notes)
	}
}

func TestAnUnknownPortIsRefused(t *testing.T) {
	in := input(t)
	in.Targets = nil
	if _, err := rewriter.Write(context.Background(), in); err == nil {
		t.Fatal("the rewriter wrote a file without knowing the chart's port")
	}
}

func TestAFileThatIsNotTheAppsIsRefused(t *testing.T) {
	in := input(t)
	if err := os.WriteFile(filepath.Join(in.Dir, "nzbhydra.yml"), []byte("something: else\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rewriter.Write(context.Background(), in); err == nil {
		t.Fatal("the rewriter accepted a file without the app's main block")
	}
}

func TestTheAppListensForTheOtherPods(t *testing.T) {
	in := input(t)
	file := filepath.Join(in.Dir, configName)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(raw), "main:\n", "main:\n    host: \"127.0.0.1\"\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := rewriter(t.Context(), in, true); err != nil {
		t.Fatal(err)
	}
	if raw, err = os.ReadFile(file); err != nil || nzhconf.Host(raw) != "0.0.0.0" {
		t.Fatalf("host = %q, err %v; want 0.0.0.0", nzhconf.Host(raw), err)
	}
}
