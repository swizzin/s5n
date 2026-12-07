package e2eapps

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
)

// allowed says why a catalog app has no hack/e2e/apps file yet. An entry is a debt:
// the test fails if the file appears without the entry going.
var allowed = map[string]string{
	"autobrr":     "the migrate scenario seeds it; migrate-apps does not run it",
	"jfa-go":      "migrate-apps switches it on after the migration and seeds no source tree",
	"pbh":         "the migrate scenario seeds it; migrate-apps does not run it",
	"plex":        "the migrate scenario moves it; migrate-apps does not run it",
	"qbittorrent": "migrate-apps seeds it through migrate's shared qBittorrent seed",
	"qui":         "the migrate scenario seeds its instances; migrate-apps does not run it",
	"radarr":      "migrate-apps seeds it through migrate's shared Arr seed",
	"sonarr":      "migrate-apps seeds it through migrate's shared Arr seed",
	"tautulli":    "the migrate scenario moves it; migrate-apps does not run it",
}

// TestEveryCatalogAppHasAnE2EFile is the completeness guard: a catalog app ships
// with a file it is seeded and read back from, or with a stated reason it does not
// yet. Step 2 adds each file's `values` block to the same check.
func TestEveryCatalogAppHasAnE2EFile(t *testing.T) {
	cat, err := catalog.Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	dir := "../../hack/e2e/apps"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	files := make(map[string]bool, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sh") {
			continue
		}
		files[strings.TrimSuffix(name, ".sh")] = true
	}

	apps := make(map[string]bool, len(files))
	for _, app := range cat.Apps() {
		apps[app.Name] = true
		reason, excused := allowed[app.Name]
		switch {
		case files[app.Name] && excused:
			t.Errorf("hack/e2e/apps/%s.sh exists, but the allowlist still excuses it: %s", app.Name, reason)
		case !files[app.Name] && !excused:
			t.Errorf("catalog app %q has neither hack/e2e/apps/%s.sh nor an allowlist reason", app.Name, app.Name)
		case files[app.Name]:
			fn := strings.ReplaceAll(app.Name, "-", "_")
			body, err := os.ReadFile(filepath.Join(dir, app.Name+".sh"))
			if err != nil {
				t.Fatalf("read %s: %v", app.Name, err)
			}
			for _, want := range []string{"e2e_app_" + fn + "_source", "e2e_app_" + fn + "_check"} {
				if !bytes.Contains(body, []byte(want)) {
					t.Errorf("hack/e2e/apps/%s.sh does not define %s", app.Name, want)
				}
			}
		}
	}
	for name := range files {
		if !apps[name] {
			t.Errorf("hack/e2e/apps/%s.sh names no catalog app", name)
		}
	}
}
