package seedbox

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestMoveBackKeepsAHomeSomeoneUses(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	for _, used := range []bool{false, true} {
		f := newMoveFixture(t)
		if err := os.WriteFile(f.passwd, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(f.dataParent, 0, 0); err != nil {
			t.Fatal(err)
		}
		f.oldValues = filepath.Join(f.base, "roothome", "values.yaml")
		if err := os.Mkdir(filepath.Dir(f.oldValues), 0o700); err != nil {
			t.Fatal(err)
		}
		ownedWrite(t, f.oldValues, moveTruth, 0, 0)
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		home := filepath.Join(f.dataParent, "home-alice")
		notes := filepath.Join(home, "notes.txt")
		if used {
			ownedWrite(t, notes, "mine", f.uid, f.gid)
		}
		if res, err := f.moveBack(); err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		wantSettings(t, f.oldGrant, f.oldValues)
		_, err := os.Stat(home)
		if used {
			if got := mustRead(t, notes); got != "mine" {
				t.Fatalf("notes = %q", got)
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("an empty %s was left behind: %v", home, err)
		}
	}
}
