package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/snapshot"
)

// --purge deletes the app's own directory and its granted instances' by exact
// name, and nothing else in the config root that merely starts with the app's name.
func TestPurgeTakesOnlyTheAppsOwnDirectories(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config")
	data := filepath.Join(dir, "data")
	for _, d := range []string{"calibre", "calibre-web", "sonarr", "sonarr-4k", "sonarr-old"} {
		if err := os.MkdirAll(filepath.Join(config, d, "keep"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	grant := filepath.Join(dir, "root.yaml")
	values := filepath.Join(dir, "values.yaml")
	body := fmt.Sprintf(`namespace: s5n-test
gateway:
  host: box.example.com
allow: [all]
global:
  puid: %d
  pgid: %d
storage:
  data:
    path: %s
  config:
    path: %s
apps:
  sonarr:
    instances:
      - suffix: ""
        category: tv
      - suffix: 4k
        category: tv-4k
`, os.Getuid(), os.Getgid(), data, config)
	if err := os.WriteFile(grant, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(values, []byte("apps: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sb, err := seedbox.Load(grant, values)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	files := appFiles{sb: sb}
	if err := snapshot.AddOff(config, snapshot.Off{Name: "sonarr-4k"}, snapshot.Off{Name: "radarr"}); err != nil {
		t.Fatal(err)
	}
	if err := forgetOff(files, []appTarget{target("sonarr", "")}); err != nil {
		t.Fatal(err)
	}
	if off, err := snapshot.LoadOff(config); err != nil || len(off) != 1 || off[0].Name != "radarr" {
		t.Fatalf("removing sonarr left %+v, %v", off, err)
	}
	if err := snapshot.DropOff(config, "radarr"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(config, ".box")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, app := range []string{"sonarr", "calibre"} {
		if err := purgeConfig(context.Background(), &say.Plain{W: &buf}, files, target(app, "")); err != nil {
			t.Fatalf("purge %s: %v", app, err)
		}
	}
	entries, err := os.ReadDir(config)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	sort.Strings(left)
	want := []string{"calibre-web", "sonarr-old"}
	if fmt.Sprint(left) != fmt.Sprint(want) {
		t.Fatalf("config root after purging sonarr and calibre: %v, want %v\n%s", left, want, buf.String())
	}
}
