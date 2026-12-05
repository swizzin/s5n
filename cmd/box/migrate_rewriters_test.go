package main

import (
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

// notMoved are the catalog apps `box migrate` has no rewriter for, each with what a
// migration is waiting on. Listing one is a decision; an app that is neither here nor
// linked is the failure.
var notMoved = map[string]string{
	// Netronome names no other app: its speed-test servers are on the internet, so a
	// migrated copy has no in-release address to rewrite.
	"netronome": "its config points at speed-test servers on the internet, not at this release",
}

func TestEveryCatalogAppHasARewriterInTheBinary(t *testing.T) {
	cat, err := catalog.Load(filepath.Join("..", "..", "charts", "s5n"))
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	for _, app := range cat.Names() {
		if _, ok := rewrite.For(app); ok {
			if reason, listed := notMoved[app]; listed {
				t.Errorf("%s is listed as not moved (%s) and has a rewriter: drop the line", app, reason)
			}
			continue
		}
		if _, listed := notMoved[app]; !listed {
			t.Errorf("catalog app %s has no rewriter linked into box (linked: %v)", app, rewrite.Apps())
		}
	}
	if len(rewrite.Apps()) == 0 {
		t.Fatal("box links no rewriter at all")
	}
}
