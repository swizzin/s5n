package seedbox

import (
	"os"
	"testing"
)

//nolint:gocognit // one test walks the moved and gone-home cases
func TestLoadRefusesMissingSettingsAfterMoveAndKeepsOldLayoutLenient(t *testing.T) {
	t.Run("old layout", func(t *testing.T) {
		f := newMoveFixture(t)
		if err := os.Remove(f.oldValues); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(f.oldGrant, f.oldValues); err != nil {
			t.Fatalf("Load on old layout with no settings = %v, want empty settings", err)
		}
	})
	t.Run("moved with settings", func(t *testing.T) {
		f := newMoveFixture(t)
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		if err := os.Remove(f.newValues); err != nil {
			t.Fatal(err)
		}
		want := "no settings file at " + f.newValues + ". Restore it, or create an empty one to use the defaults"
		if _, err := Load(f.newGrant, f.newValues); err == nil || err.Error() != want {
			t.Fatalf("Load = %v, want %q", err, want)
		}
		if _, err := LoadValues(f.newValues); err != nil {
			t.Fatalf("LoadValues of the colour theme = %v, want lenient", err)
		}
	})
	t.Run("home gone with settings", func(t *testing.T) {
		f := newMoveFixture(t)
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		if err := os.Rename(f.home, f.home+".away"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Rename(f.home+".away", f.home) })
		want := "no settings file at " + f.newValues + ". Restore it, or create an empty one to use the defaults"
		if _, err := Load(f.newGrant, f.newValues); err == nil || err.Error() != want {
			t.Fatalf("Load with the home gone = %v, want %q", err, want)
		}
	})
	t.Run("home gone with no settings", func(t *testing.T) {
		f := newMoveFixture(t)
		if err := os.Remove(f.oldValues); err != nil {
			t.Fatal(err)
		}
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		if err := os.Rename(f.home, f.home+".away"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Rename(f.home+".away", f.home) })
		want := "no settings file at " + f.newValues + ". Restore it, or create an empty one to use the defaults"
		if _, err := Load(f.newGrant, f.newValues); err == nil || err.Error() != want {
			t.Fatalf("Load with the home gone and no settings = %v, want %q", err, want)
		}
	})
}

func TestWriteAtNewPathTeachesRecordThereAreSettings(t *testing.T) {
	f := newMoveFixture(t)
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	if _, err := Load(f.newGrant, f.newValues); err != nil {
		t.Fatalf("moved box that never had settings = %v, want it to load empty", err)
	}
	if err := WriteFile(f.newValues, []byte(moveTruth), 0o600); err != nil {
		t.Fatalf("first settings write = %v", err)
	}
	if err := os.Remove(f.newValues); err != nil {
		t.Fatal(err)
	}
	want := "no settings file at " + f.newValues + ". Restore it, or create an empty one to use the defaults"
	if _, err := Load(f.newGrant, f.newValues); err == nil || err.Error() != want {
		t.Fatalf("Load after deleting settings box wrote = %v, want %q", err, want)
	}
}

func TestMoveBackRefusesMissingSettingsBeforeChangingAnything(t *testing.T) {
	f := newMoveFixture(t)
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	if err := os.Remove(f.newValues); err != nil {
		t.Fatal(err)
	}
	want := "no settings file at " + f.newValues + ". Restore it, or create an empty one to use the defaults"
	if res, err := f.moveBack(); err == nil || err.Error() != want {
		t.Fatalf("MoveBack = %+v, %v, want %q", res, err, want)
	}
	if !f.exists(f.newGrant) || f.exists(f.oldGrant) || !f.exists(f.recordPath) || f.exists(f.oldValues) {
		t.Fatal("MoveBack changed something before refusing the missing settings")
	}
}
