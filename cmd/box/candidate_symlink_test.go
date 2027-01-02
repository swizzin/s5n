package main

import (
	"context"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveCandidatesCountASymlinkedHomeAsOneSettingsFile(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	realHome := filepath.Join(h.dir, "mnt-alice")
	linkHome := filepath.Join(h.dir, "home-alice")
	realVals := filepath.Join(realHome, ".config", "box", "values.yaml")
	if err := os.MkdirAll(filepath.Dir(realVals), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realVals, []byte("global: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	linkVals := filepath.Join(linkHome, ".config", "box", "values.yaml")
	h.writeUnit(h.oldGrant, linkVals)
	oldOwnerOld := moveOwnerOldValues
	moveOwnerOldValues = func(string) string { return realVals }
	t.Cleanup(func() { moveOwnerOldValues = oldOwnerOld })

	for _, tc := range []struct {
		name  string
		timer bool
	}{
		{"timer", true},
		{"hand", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			var got seedbox.MoveOptions
			moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
				called = true
				got = opts
				return seedbox.MoveResult{Moved: true, Files: seedbox.Files{Grant: h.newGrant, Values: h.newVals}}, nil
			}
			t.Cleanup(func() { moveSeedbox = seedbox.Move })
			var buf strings.Builder
			_, err := moveCall{grantPath: h.oldGrant, valuesPath: linkVals, timer: tc.timer, out: &say.Plain{W: &buf}}.run(context.Background())
			if err != nil {
				t.Fatalf("one settings file behind a symlink stopped the update: %v", err)
			}
			if !called {
				t.Fatal("Move did not run for one settings file named by two symlinked paths")
			}
			if got.ValuesPath != realVals && got.ValuesPath != linkVals {
				t.Fatalf("Move values = %q, want the one settings file", got.ValuesPath)
			}
		})
	}
}
