package e2eapps

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
)

// e2eFunctions are the three a file defines for the cell: the values it switches the
// app on with, its source seed, and the read-back.
var e2eFunctions = []string{"values", "source", "check"}

// TestEveryCatalogAppHasAnE2EFile is the completeness guard: a catalog app ships with
// a file its cell switches on, seeds and reads back through.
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
		if !files[app.Name] {
			t.Errorf("catalog app %q has no hack/e2e/apps/%s.sh", app.Name, app.Name)
			continue
		}
		fn := strings.ReplaceAll(app.Name, "-", "_")
		body, err := os.ReadFile(filepath.Join(dir, app.Name+".sh"))
		if err != nil {
			t.Fatalf("read %s: %v", app.Name, err)
		}
		for _, kind := range e2eFunctions {
			name := "e2e_app_" + fn + "_" + kind
			if !bytes.Contains(body, []byte(name+"()")) {
				t.Errorf("hack/e2e/apps/%s.sh does not define %s", app.Name, name)
			}
		}
	}
	for name := range files {
		if !apps[name] {
			t.Errorf("hack/e2e/apps/%s.sh names no catalog app", name)
		}
	}
}
