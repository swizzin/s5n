package apply

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

// A widened root names downloads and media nested under it; the same two
// renames still bring them to <root>/downloads and <root>/media.
func TestRunRenamesNestedContractDirs(t *testing.T) {
	f := newFixture(t)
	old := "version: 2\ndata:\n  root: " + f.dataRoot + "\n  downloads: Downloads\n  media: media\n"
	doc := strings.Replace(f.doc, old,
		"version: 3\ndata:\n  - root: "+f.root+"\n    downloads: data/Downloads\n    media: data/media\n", 1)
	if doc == f.doc {
		t.Fatal("the fixture plan did not name the two data directories")
	}
	p, err := plan.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse the plan: %v", err)
	}
	env := f.env(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{}))
	env.DataRoot = f.root
	if _, err := Run(context.Background(), p, []byte(doc), env); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, want := range []string{"downloads", "media"} {
		if !isDir(filepath.Join(f.root, want)) {
			t.Errorf("%s/%s does not exist after the nested rename", f.root, want)
		}
	}
	for _, gone := range []string{filepath.Join("data", "Downloads"), filepath.Join("data", "media")} {
		if exists(filepath.Join(f.root, gone)) {
			t.Errorf("%s still exists after the nested rename", filepath.Join(f.root, gone))
		}
	}
}
