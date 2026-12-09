package jackett

// jackett_test.go drives the rewriter over the files the pinned image writes: a
// ServerConfig.json (every public property of
// Jackett.Common.Models.Config.ServerConfig, serialized by ConfigurationService.SaveConfig
// at v0.25.97) and one configured indexer under Indexers/, its .bak beside it.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

const sourceConfig = `{
  "Port": 8081,
  "LocalBindAddress": "127.0.0.1",
  "AllowExternal": false,
  "AllowCORS": false,
  "APIKey": "0123456789abcdef0123456789abcdef",
  "AdminPassword": "5c0f0a1e2b",
  "InstanceId": "3b1e8f4a2c",
  "BlackholeDir": "/home/seedbox/downloads/blackhole",
  "UpdateDisabled": false,
  "UpdatePrerelease": false,
  "BasePathOverride": "/jackett-old",
  "BaseUrlOverride": "https://seedbox.example.test:8081",
  "CacheEnabled": true,
  "CacheTtl": 2100,
  "CacheMaxResultsPerIndexer": 1000,
  "FlareSolverrUrl": null,
  "FlareSolverrMaxTimeout": 55000,
  "OmdbApiKey": null,
  "OmdbApiUrl": null,
  "ProxyType": 0,
  "ProxyUrl": null,
  "ProxyPort": null,
  "ProxyUsername": null,
  "ProxyPassword": null
}
`

// {plan: an operator's home tree, moved onto the data contract}
func input(t *testing.T) rewrite.Input {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "Jackett", "Indexers"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Jackett", "ServerConfig.json"), []byte(sourceConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	indexer := `{"id":"1337x","site_link":"https://1337x.to/"}`
	for _, name := range []string{"1337x.json", "1337x.json.bak"} {
		if err := os.WriteFile(filepath.Join(dir, "Jackett", "Indexers", name), []byte(indexer), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return rewrite.Input{
		App:  "jackett",
		Dir:  dir,
		Plan: &plan.Plan{Version: 2, Apps: map[string]plan.App{"jackett": {Paths: []plan.PathRule{{From: "/home/seedbox/downloads", To: "/data/downloads"}}}}},
		Runs: map[string][]string{"jackett": {"jackett"}},
		Targets: map[string]rewrite.Endpoint{
			"jackett": {Host: "jackett", Port: 9117, URLBase: "/jackett"},
		},
	}
}

func readConfig(t *testing.T, in rewrite.Input) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(in.Dir, "Jackett", "ServerConfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the file is not JSON: %v\n%s", err, raw)
	}
	return got
}

func TestCheckReportsTheChartsKeysAndWritesNothing(t *testing.T) {
	in := input(t)
	before, err := os.ReadFile(filepath.Join(in.Dir, "Jackett", "ServerConfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(in.Dir, "Jackett", "ServerConfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("Check wrote the file")
	}
	want := map[string]string{"Port": "port", "BasePathOverride": "url base", "BaseUrlOverride": "url base", "AdminPassword": "own login", "UpdateDisabled": "update check", "BlackholeDir": "path"}
	got := map[string]string{}
	for _, c := range rep.Changes {
		if c.File != "Jackett/ServerConfig.json" {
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
	for _, note := range rep.Notes {
		if strings.Contains(note, "1 indexer") && strings.Contains(note, "by hand") {
			return
		}
	}
	t.Errorf("the report does not say the indexer is carried and added to an Arr by hand: %v", rep.Notes)
}

func TestWriteSetsTheChartsKeysAndKeepsTheOperators(t *testing.T) {
	in := input(t)
	if _, err := (rewriter{}).Write(context.Background(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got := readConfig(t, in)
	for key, want := range map[string]any{
		"Port":             float64(9117),
		"BasePathOverride": "/jackett",
		"BaseUrlOverride":  "",
		"AdminPassword":    "",
		"UpdateDisabled":   true,
		"BlackholeDir":     "/data/downloads/blackhole",
	} {
		if got[key] != want {
			t.Errorf("%s = %#v, want %#v", key, got[key], want)
		}
	}
	for key, want := range map[string]any{
		"APIKey":     "0123456789abcdef0123456789abcdef",
		"InstanceId": "3b1e8f4a2c",
		"CacheTtl":   float64(2100),
	} {
		if got[key] != want {
			t.Errorf("%s = %#v, want the source's own %#v", key, got[key], want)
		}
	}
	// The indexer list and its key are what a person migrated, and the .bak the app
	// writes beside it is part of that file's own state.
	entries, err := os.ReadDir(filepath.Join(in.Dir, "Jackett", "Indexers"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("Indexers/ holds %d files, want the two the source had", len(entries))
	}
}

func TestASecondWriteChangesNothing(t *testing.T) {
	in := input(t)
	if _, err := (rewriter{}).Write(context.Background(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	before, err := os.ReadFile(filepath.Join(in.Dir, "Jackett", "ServerConfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := (rewriter{}).Write(context.Background(), in)
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if len(rep.Changes) != 0 {
		t.Errorf("a second pass reported %v", rep.Changes)
	}
	after, err := os.ReadFile(filepath.Join(in.Dir, "Jackett", "ServerConfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("a second pass rewrote the file:\n%s", after)
	}
}

func TestAnUncoveredBlackholeStopsTheWrite(t *testing.T) {
	in := input(t)
	in.Plan = &plan.Plan{Version: 2, Apps: map[string]plan.App{"jackett": {}}}
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) != 1 || !strings.Contains(rep.Uncovered[0].Path, "blackhole") {
		t.Fatalf("Check reported %v, want the blackhole directory as uncovered", rep.Uncovered)
	}
	before, err := os.ReadFile(filepath.Join(in.Dir, "Jackett", "ServerConfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (rewriter{}).Write(context.Background(), in); err == nil {
		t.Fatal("Write went ahead with a path the plan does not settle")
	}
	after, err := os.ReadFile(filepath.Join(in.Dir, "Jackett", "ServerConfig.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("a refused Write changed the file")
	}
}

func TestAFileTheAppDidNotWriteIsRefused(t *testing.T) {
	in := input(t)
	if err := os.WriteFile(filepath.Join(in.Dir, "Jackett", "ServerConfig.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (rewriter{}).Check(context.Background(), in); err == nil {
		t.Fatal("a half-written settings file was guessed at")
	}
}

func TestASourceWithNoSettingsFileIsNotAnError(t *testing.T) {
	in := input(t)
	if err := os.Remove(filepath.Join(in.Dir, "Jackett", "ServerConfig.json")); err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Changes) != 0 || len(rep.Notes) == 0 {
		t.Fatalf("a source with no settings file reported changes %v and notes %v", rep.Changes, rep.Notes)
	}
}
