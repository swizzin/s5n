package seedbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValuesAtNewPathSurvivesMove(t *testing.T) {
	f := newMoveFixture(t)
	ownedMkdir(t, filepath.Join(f.home, ".config", "s5n"), 0o755, f.uid, f.gid)
	ownedWrite(t, f.newValues, "global:\n  tz: Europe/Paris\n", f.uid, f.gid)
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	res, err := Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: f.newValues, Unit: f.unit})
	if err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	data, err := os.ReadFile(f.newValues)
	if err != nil || string(data) != "global:\n  tz: Europe/Paris\n" {
		t.Fatalf("settings after move = %q, %v", data, err)
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.OldValues != f.oldValues {
		t.Fatalf("record OldValues = %q, want restorable old path %q", rec.OldValues, f.oldValues)
	}
	res, err = f.moveBack()
	if err != nil || !res.Moved {
		t.Fatalf("MoveBack = %+v, %v", res, err)
	}
	if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != "global:\n  tz: Europe/Paris\n" {
		t.Fatalf("old settings after MoveBack = %q, %v", got, err)
	}
	if f.exists(f.newValues) {
		t.Fatal("new settings left behind after MoveBack")
	}
}

func TestCleanupNeverRemovesTheFileBoxReads(t *testing.T) {
	t.Run("forward", func(t *testing.T) {
		f := newMoveFixture(t)
		f.mkdirNewParent(t)
		ownedWrite(t, f.newValues, moveTruth, f.uid, f.gid)
		rec := &MoveRecord{
			OldGrant: f.oldGrant, NewGrant: f.newGrant,
			OldValues: f.newValues, NewValues: f.newValues,
			ValuesSHA256: sha256Hex([]byte(moveTruth)), UID: f.uid, GID: f.gid,
		}
		if err := cleanupMoved(rec); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(f.newValues); err != nil || string(got) != moveTruth {
			t.Fatalf("new settings = %q, %v; cleanup removed them", got, err)
		}
	})
	t.Run("backward", func(t *testing.T) {
		f := newMoveFixture(t)
		f.mkdirNewParent(t)
		ownedWrite(t, f.newValues, moveTruth, f.uid, f.gid)
		if err := os.Remove(f.oldValues); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(f.newValues, f.oldValues); err != nil {
			t.Fatal(err)
		}
		rec := &MoveRecord{
			OldGrant: f.oldGrant, NewGrant: f.newGrant,
			OldValues: f.oldValues, NewValues: f.newValues,
			ValuesSHA256: sha256Hex([]byte(moveTruth)), UID: f.uid, GID: f.gid,
		}
		if err := removeNewSettingsIfRecorded(rec); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(f.newValues); err != nil || string(got) != moveTruth {
			t.Fatalf("new settings = %q, %v; rollback cleanup removed the file box reads", got, err)
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
			t.Fatalf("old settings = %q, %v", got, err)
		}
	})
}
