package apply

// applied_test.go is the question a caller asks before it builds a run: would this
// plan move anything? The answer is the record Run stops at, read and never written.

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/swizzin/s5n/internal/safefs"
)

// recordFor writes one plan's record under dir the way a finished run leaves it.
func recordFor(t *testing.T, dir string, st *State) {
	t.Helper()
	config, err := safefs.OpenOwned(dir, os.Geteuid())
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	defer config.Close()
	if err := saveState(config, stateName(PlanID(planBytes)), st); err != nil {
		t.Fatalf("record: %v", err)
	}
}

// planBytes is the plan every test here asks about.
var planBytes = []byte("version: 2\ndata:\n  root: /srv/s5n/data\napps: {}\n")

func TestAppliedIsTheRecordRunStopsAt(t *testing.T) {
	dir := t.TempDir()
	env := Env{ConfigRoot: dir, PUID: os.Geteuid()}
	// A plan this box never ran moves everything.
	if done, err := Applied(planBytes, env); err != nil || done {
		t.Fatalf("a plan with no record answered %v, %v; want nothing applied and no error", done, err)
	}
	// Every step but the last is a run with work left.
	recordFor(t, dir, &State{Plan: PlanDigest(planBytes), Moved: []string{"sonarr"}})
	if done, err := Applied(planBytes, env); err != nil || done {
		t.Fatalf("a half-done plan answered %v, %v; want work left", done, err)
	}
	// The last step recorded is what Run reads to do nothing.
	recordFor(t, dir, &State{Plan: PlanDigest(planBytes), Moved: []string{"sonarr"}, Secret: true, Owned: true, Values: true})
	if done, err := Applied(planBytes, env); err != nil || !done {
		t.Fatalf("a finished plan answered %v, %v; want it applied", done, err)
	}
}

func TestAppliedWritesNothing(t *testing.T) {
	dir := t.TempDir()
	recordFor(t, dir, &State{Plan: PlanDigest(planBytes), Values: true})
	before := treeOf(t, dir)
	done, err := Applied(planBytes, Env{ConfigRoot: dir, PUID: os.Geteuid()})
	if err != nil || !done {
		t.Fatalf("Applied = %v, %v; want the plan applied", done, err)
	}
	if after := treeOf(t, dir); after != before {
		t.Errorf("Applied changed the config root:\nbefore %s\nafter  %s", before, after)
	}
}

func TestAppliedIsOnlyAboutItsOwnPlan(t *testing.T) {
	dir := t.TempDir()
	recordFor(t, dir, &State{Plan: PlanDigest(planBytes), Values: true})
	other := []byte("version: 2\ndata:\n  root: /srv/s5n/data\napps:\n  sonarr:\n    source: sonarr\n")
	if done, err := Applied(other, Env{ConfigRoot: dir, PUID: os.Geteuid()}); err != nil || done {
		t.Fatalf("another plan answered %v, %v; want it not applied", done, err)
	}
}

// treeOf is every file under dir with its size, so a write shows up.
func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var out string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		out += rel + " " + info.Mode().String() + " " + strconv.FormatInt(info.Size(), 10) + "\n"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
