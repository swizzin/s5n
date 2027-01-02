package seedbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func linkedHome(t *testing.T) (f *moveFixture, linkedOld string) {
	t.Helper()
	f = newMoveFixture(t)
	link := filepath.Join(f.base, "home-link")
	if err := os.Symlink(f.home, link); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("alice:x:%d:%d:Alice:%s:/bin/bash\n", f.uid, f.gid, link)
	if err := os.WriteFile(f.passwd, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	return f, filepath.Join(link, ".config", "box", "values.yaml")
}

func wantSettings(t *testing.T, grant, values string) {
	t.Helper()
	sb, err := Load(grant, values)
	if err != nil {
		t.Fatal(err)
	}
	if string(sb.Values.Src) != moveTruth {
		t.Fatalf("settings at %s = %q, want the last ones", values, sb.Values.Src)
	}
}

func TestEitherSpellingOfALinkedHomeFindsTheSettings(t *testing.T) {
	f, old := linkedHome(t)
	move := func() (MoveResult, error) {
		return Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: old, Unit: f.unit})
	}
	f.stopAt(1)
	if _, err := move(); !errors.Is(err, errStopped) {
		t.Fatalf("Move = %v, want the stop", err)
	}
	moveStopAfter = nil
	wantSettings(t, TranslatePath(f.newGrant), TranslatePath(f.newValues))
	if res, err := move(); err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	wantSettings(t, TranslatePath(f.oldGrant), TranslatePath(f.oldValues))
	wantSettings(t, TranslatePath(f.oldGrant), TranslatePath(old))
}

func TestSettingsMoveOnlyWhenARollbackHasAPlaceForThem(t *testing.T) {
	f := newMoveFixture(t)
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	f.mkdirNewParent(t)
	ownedWrite(t, f.newValues, moveTruth, f.uid, f.gid)
	folder := filepath.Dir(f.oldValues)
	if err := os.Chmod(folder, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
	res, err := Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: f.newValues, UnitValues: f.oldValues, Unit: f.unit})
	if err != nil || res.Moved || res.Reason != ReasonSettingsUnreadable || res.Folder != folder || !res.FolderInHome {
		t.Fatalf("Move = %+v, %v, want a refusal that names %s", res, err, folder)
	}
}

func TestAnUpdateRemembersSettingsMadeByHand(t *testing.T) {
	f := newMoveFixture(t)
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	f.mkdirNewParent(t)
	ownedWrite(t, f.newValues, moveTruth, f.uid, f.gid)
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("second Move = %+v, %v", res, err)
	}
	if err := os.Remove(f.newValues); err != nil {
		t.Fatal(err)
	}
	if sb, err := Load(f.newGrant, f.newValues); err == nil {
		t.Fatalf("Load = %q, want an error for the missing settings", sb.Values.Src)
	}
}

func TestMoveBackMakesTheOldFolderAgain(t *testing.T) {
	for _, tc := range []struct {
		name string
		root bool
	}{{"in the owner's home", false}, {"in a folder of root's", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFixture(t)
			if tc.root {
				if os.Geteuid() != 0 {
					t.Skip("needs root")
				}
				f.oldValues = filepath.Join(f.base, "roothome", ".config", "box", "values.yaml")
				if err := os.MkdirAll(filepath.Dir(f.oldValues), 0o755); err != nil {
					t.Fatal(err)
				}
				ownedWrite(t, f.oldValues, moveTruth, 0, 0)
			}
			if res, err := f.move(); err != nil || !res.Moved {
				t.Fatalf("Move = %+v, %v", res, err)
			}
			if err := os.RemoveAll(filepath.Dir(filepath.Dir(f.oldValues)) + "/box"); err != nil {
				t.Fatal(err)
			}
			if res, err := f.moveBack(); err != nil || !res.Moved {
				t.Fatalf("MoveBack = %+v, %v", res, err)
			}
			wantSettings(t, f.oldGrant, f.oldValues)
		})
	}
}
