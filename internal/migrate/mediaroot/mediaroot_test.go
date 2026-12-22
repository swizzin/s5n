package mediaroot_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/mediaroot"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func TestEveryLinkMovesAndAStaleOneIsReported(t *testing.T) {
	dir := t.TempDir()
	library := filepath.Join(dir, "root/default/Films")
	if err := os.MkdirAll(library, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"Movies.mblink":  "/home/alice/media/Movies",
		"Movies1.mblink": "/home/alice/media/4k/Movies",
		"old.mblink":     "/mnt/oldnas/films",
		"empty.mblink":   "",
		"poster.jpg":     "/home/alice/media/Movies",
	} {
		if err := os.WriteFile(filepath.Join(library, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	in := rewrite.Input{App: "emby", Dir: dir, Plan: &plan.Plan{Apps: map[string]plan.App{
		"emby": {Paths: []plan.PathRule{{From: "/home/alice/media", To: "/data/media"}}},
	}}}
	edits, uncovered, err := mediaroot.Analyse(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(edits) != 2 || len(uncovered) != 1 || !strings.Contains(mediaroot.Note(uncovered[0]), "/mnt/oldnas/films") {
		t.Fatalf("edits %+v, uncovered %+v", edits, uncovered)
	}
	if err := mediaroot.Write(dir, edits); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"Movies.mblink": "/data/media/Movies", "Movies1.mblink": "/data/media/4k/Movies", "old.mblink": "/mnt/oldnas/films"} {
		if raw, _ := os.ReadFile(filepath.Join(library, name)); string(raw) != want {
			t.Errorf("%s = %q, want %q", name, raw, want)
		}
	}
}
