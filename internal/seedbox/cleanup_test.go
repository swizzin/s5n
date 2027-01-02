package seedbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMoveAfterGrantRenamedLeavesOldSettingsWhenCleanupCannotRemoveThem(t *testing.T) {
	f := newMoveFixture(t)
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	ownedWrite(t, f.oldValues, moveTruth, f.uid, f.gid)
	folder := filepath.Dir(f.oldValues)
	if err := os.Chmod(folder, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
	res, err := f.move()
	if err != nil || !res.Moved {
		t.Fatalf("resumed Move after cleanup failure = %+v, %v", res, err)
	}
	if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
		t.Fatalf("old settings left = %q, %v, want them left in place", got, err)
	}
}
