package nzhconf

// conf_test.go drives the writer over the file the pinned image keeps: a full
// nzbhydra.yml with the app's four-space indentation, the encrypted API key and
// an indexer list. The image's /defaults copy has two-space indentation, so both
// shapes are exercised.

import (
	"strings"
	"testing"
)

// source is the app's own file: YAML written back at the end of
// BaseConfigHandler.init (BaseConfigHandler.java:60-65 at v9.4.0). The indexer
// block comes before main because the app serializes its classes in declaration
// order.
const source = `---
auth:
    authType: "FORM"
    rememberUsers: true
    users:
        -   username: "seedbox"
indexers:
    -   allCapsChecked: true
        apiKey: "{OBF}2sBpQBXulFmc8c4kQTLQHw=="
        backend: "NEWZNAB"
        host: "http://mockserver:5080"
        name: "Mock1"
        searchModuleType: "NEWZNAB"
main:
    configVersion: 28
    apiKey: "{OBF}jno6/ulYBgtDfo1UTtw/fQ=="
    host: "0.0.0.0"
    port: 8081
    updateCheckEnabled: true
    urlBase: "/old"
    xmx: 256
notificationConfig:
    appriseType: "NONE"
`

func TestEnsureOwnsTheChartsKeys(t *testing.T) {
	out, changes, err := Ensure([]byte(source), Settings{Port: 5076, URLBase: "/nzbhydra2"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	want := []Change{
		{Key: "main.urlBase", What: "url base"},
		{Key: "main.port", What: "port"},
		{Key: "main.updateCheckEnabled", What: "update check"},
		{Key: "auth.authType", What: "own login"},
	}
	if len(changes) != len(want) {
		t.Fatalf("changes = %v, want %v", changes, want)
	}
	for i := range want {
		if changes[i] != want[i] {
			t.Errorf("change %d = %v, want %v", i, changes[i], want[i])
		}
	}
	wantLines := map[string]bool{
		`    urlBase: "/nzbhydra2"`:     true,
		`    port: 5076`:                true,
		`    updateCheckEnabled: false`: true,
		`    authType: "NONE"`:          true,
	}
	for _, line := range strings.Split(string(out), "\n") {
		delete(wantLines, line)
	}
	if len(wantLines) > 0 {
		t.Errorf("the output is missing %v\n%s", wantLines, out)
	}
	// Everything the chart does not own is the operator's: the API key, the
	// indexer and its credential, the user list, and the app's other settings.
	for _, keep := range []string{
		`    apiKey: "{OBF}jno6/ulYBgtDfo1UTtw/fQ=="`,
		`        apiKey: "{OBF}2sBpQBXulFmc8c4kQTLQHw=="`,
		`        name: "Mock1"`,
		`        -   username: "seedbox"`,
		`    xmx: 256`,
	} {
		if !strings.Contains(string(out), keep) {
			t.Errorf("the writer changed a key it does not own: %q is gone\n%s", keep, out)
		}
	}
	// Only the four owned lines differ, in place: no reformatting of the app's file.
	before := strings.Split(strings.TrimSuffix(source, "\n"), "\n")
	after := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(before) != len(after) {
		t.Fatalf("the file went from %d lines to %d: the writer reformatted it", len(before), len(after))
	}
	differing := 0
	for i := range before {
		if before[i] != after[i] {
			differing++
		}
	}
	if differing != 4 {
		t.Errorf("%d lines differ, want the four the chart owns", differing)
	}
}

func TestEnsureChangesNothingOnASecondPass(t *testing.T) {
	first, _, err := Ensure([]byte(source), Settings{Port: 5076, URLBase: "/nzbhydra2"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	second, changes, err := Ensure(first, Settings{Port: 5076, URLBase: "/nzbhydra2"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(changes) != 0 {
		t.Errorf("the second pass reported %v, want nothing", changes)
	}
	if string(second) != string(first) {
		t.Errorf("the second pass rewrote the file:\n%s\nwant\n%s", second, first)
	}
}

func TestEnsureHandlesTheImagesDefaultsFile(t *testing.T) {
	// /defaults/nzbhydra.yml is the two-space base config the image ships
	// (apps/nzbhydra2/Dockerfile:29-32 at 9.4.0).
	image := `auth:
  authType: "NONE"
  rememberUsers: true
main:
  configVersion: 28
  apiKey: null
  port: 5076
  updateCheckEnabled: true
  urlBase: "/"
`
	out, changes, err := Ensure([]byte(image), Settings{Port: 5076, URLBase: "/nzbhydra2"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	want := []Change{{Key: "main.urlBase", What: "url base"}, {Key: "main.updateCheckEnabled", What: "update check"}}
	if len(changes) != len(want) {
		t.Fatalf("changes = %v, want %v", changes, want)
	}
	for i := range want {
		if changes[i] != want[i] {
			t.Errorf("change %d = %v, want %v", i, changes[i], want[i])
		}
	}
	if !strings.Contains(string(out), `  urlBase: "/nzbhydra2"`) {
		t.Errorf("the URL base did not reach the two-space file:\n%s", out)
	}
	if !strings.Contains(string(out), "  updateCheckEnabled: false") {
		t.Errorf("the update check did not reach the two-space file:\n%s", out)
	}
	if !strings.Contains(string(out), "  port: 5076") {
		t.Errorf("the writer touched a key that already matched:\n%s", out)
	}
}

func TestEnsureAddsAKeyTheFileLost(t *testing.T) {
	image := `auth:
    authType: "NONE"
main:
    configVersion: 28
    port: 5076
    urlBase: "/nzbhydra2"
notificationConfig:
    appriseType: "NONE"
`
	out, changes, err := Ensure([]byte(image), Settings{Port: 5076, URLBase: "/nzbhydra2"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(changes) != 1 || changes[0].Key != "main.updateCheckEnabled" {
		t.Fatalf("changes = %v, want only the update check", changes)
	}
	if !strings.Contains(string(out), "    updateCheckEnabled: false\nnotificationConfig:") {
		t.Errorf("the missing key was not appended to its block:\n%s", out)
	}
}

func TestEnsureRefusesAFileWithoutItsBlocks(t *testing.T) {
	for _, tc := range []struct{ name, file string }{
		{"auth", "main:\n    configVersion: 28\n    port: 5076\n"},
		{"main", "auth:\n    authType: \"NONE\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := Ensure([]byte(tc.file), Settings{Port: 5076, URLBase: "/nzbhydra2"}); err == nil {
				t.Fatalf("a file without its %s block was accepted", tc.name)
			}
		})
	}
}

func TestEnsureRefusesABadPortOrAnEmptyFile(t *testing.T) {
	for _, s := range []Settings{{Port: 0, URLBase: "/nzbhydra2"}, {Port: 70000, URLBase: "/nzbhydra2"}} {
		if _, _, err := Ensure([]byte(source), s); err == nil {
			t.Errorf("port %d was accepted", s.Port)
		}
	}
	if _, _, err := Ensure(nil, Settings{Port: 5076, URLBase: "/nzbhydra2"}); err == nil {
		t.Error("an empty file was accepted")
	}
}

func TestPortReadsTheAppsOwnPort(t *testing.T) {
	if p, ok := Port([]byte(source)); !ok || p != 8081 {
		t.Errorf("Port = %d, %v, want the source's 8081", p, ok)
	}
	if _, ok := Port([]byte("indexers:\n    -   name: x\n")); ok {
		t.Error("a file without a main block reported a port")
	}
}

func TestIndexersCountsTheConfiguredList(t *testing.T) {
	if n := Indexers([]byte(source)); n != 1 {
		t.Errorf("Indexers = %d, want 1", n)
	}
	if n := Indexers([]byte("auth:\n    authType: \"NONE\"\nindexers: []\nmain:\n    port: 5076\n")); n != 0 {
		t.Errorf("Indexers = %d for an empty list, want 0", n)
	}
}

func TestAPIKeyReportsTheStoredKeyWithoutPrintingIt(t *testing.T) {
	key, ok := APIKey([]byte(source))
	if !ok || key == "" {
		t.Fatal("the source's main.apiKey was not read")
	}
	if !strings.HasPrefix(key, "{OBF}") {
		t.Errorf("APIKey = %q, want the stored value as the file holds it", key)
	}
}

func TestABlankAPIKeyIsLeftToTheApp(t *testing.T) {
	hidden, err := Hide("")
	if err != nil {
		t.Fatal(err)
	}
	const key = `    apiKey: "{OBF}jno6/ulYBgtDfo1UTtw/fQ=="`
	settings := Settings{Port: 5076, URLBase: "/nzbhydra2"}
	for _, blank := range []string{`    apiKey: ""`, `    apiKey: ''`, `    apiKey: " "`, `    apiKey:`, `    apiKey: "` + hidden + `"`} {
		out, _, err := Ensure([]byte(strings.Replace(source, key, blank, 1)), settings)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), "\n    apiKey: null\n") {
			t.Errorf("%s is still in the file:\n%s", blank, out)
		}
		if _, changes, err := Ensure(out, settings); err != nil || len(changes) != 0 {
			t.Errorf("%s: a second pass changed %v (%v)", blank, changes, err)
		}
	}
	out, _, err := Ensure([]byte(source), settings)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), key) {
		t.Errorf("the app's own key is gone:\n%s", out)
	}
}
