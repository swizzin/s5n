package seedbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMoveWithNoSettingsRecordsARestorableOldPath(t *testing.T) {
	f := newMoveFixture(t)
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	adminUID, adminGID := f.uid+5, f.gid+5
	adminHome := filepath.Join(f.base, "admin-home")
	ownedMkdir(t, adminHome, 0o755, adminUID, adminGID)
	ownedMkdir(t, filepath.Join(adminHome, ".config"), 0o755, adminUID, adminGID)
	ownedMkdir(t, filepath.Join(adminHome, ".config", "box"), 0o755, adminUID, adminGID)
	adminVals := filepath.Join(adminHome, ".config", "box", "values.yaml")
	res, err := Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: adminVals, Unit: f.unit})
	if err != nil || !res.Moved {
		t.Fatalf("Move with values %q = %+v, %v; want moved", adminVals, res, err)
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.OldValues != f.oldValues {
		t.Fatalf("record OldValues = %q, want the owner's restorable %q", rec.OldValues, f.oldValues)
	}
	res, err = f.moveBack()
	if err != nil || !res.Moved {
		t.Fatalf("MoveBack of a no-settings move made with an admin HOME = %+v, %v", res, err)
	}
}

func TestMoveWithNoSettingsPrefersTheUnitsOldPath(t *testing.T) {
	f := newMoveFixture(t)
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	adminUID, adminGID := f.uid+5, f.gid+5
	adminHome := filepath.Join(f.base, "admin-home")
	ownedMkdir(t, adminHome, 0o755, adminUID, adminGID)
	ownedMkdir(t, filepath.Join(adminHome, ".config"), 0o755, adminUID, adminGID)
	ownedMkdir(t, filepath.Join(adminHome, ".config", "box"), 0o755, adminUID, adminGID)
	adminVals := filepath.Join(adminHome, ".config", "box", "values.yaml")
	unitVals := filepath.Join(f.home, ".config", "box", "unit-values.yaml")
	res, err := Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: adminVals, UnitValues: unitVals, Unit: f.unit})
	if err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v; want moved", res, err)
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.OldValues != unitVals {
		t.Fatalf("record OldValues = %q, want the unit's %q", rec.OldValues, unitVals)
	}
	res, err = f.moveBack()
	if err != nil || !res.Moved {
		t.Fatalf("MoveBack = %+v, %v", res, err)
	}
	if f.exists(unitVals) || f.exists(f.oldValues) {
		t.Fatal("MoveBack created settings when there were none")
	}
}

func TestMoveRefusesOldSettingsInAFolderOthersCanWrite(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	f := newMoveFixture(t)
	outDir := filepath.Join(f.base, "outside")
	ownedMkdir(t, outDir, 0o775, f.uid, f.gid)
	outside := filepath.Join(outDir, "values.yaml")
	ownedWrite(t, outside, moveTruth, f.uid, f.gid)
	res, err := Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: outside, Unit: f.unit})
	if err != nil {
		t.Fatalf("Move = %v", err)
	}
	if res.Moved || res.Reason != ReasonFolderShared || res.Folder != outDir {
		t.Fatalf("Move = %+v, want ReasonFolderShared with folder %s", res, outDir)
	}
	if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) {
		t.Fatal("a refusal moved or recorded something")
	}
}

func TestMoveRefusesAnOldSettingsFileThatCannotBeRestored(t *testing.T) {
	f := newMoveFixture(t)
	adminUID, adminGID := f.uid+5, f.gid+5
	adminHome := filepath.Join(f.base, "admin-home")
	ownedMkdir(t, adminHome, 0o755, adminUID, adminGID)
	ownedMkdir(t, filepath.Join(adminHome, ".config"), 0o755, adminUID, adminGID)
	ownedMkdir(t, filepath.Join(adminHome, ".config", "box"), 0o755, adminUID, adminGID)
	adminVals := filepath.Join(adminHome, ".config", "box", "values.yaml")
	if err := os.WriteFile(adminVals, []byte(moveTruth), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: adminVals, Unit: f.unit})
	if err != nil || res.Moved || res.Reason != ReasonSettingsUnreadable {
		t.Fatalf("Move = %+v, %v, want ReasonSettingsUnreadable and nothing moved", res, err)
	}
	if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) {
		t.Fatal("a refusal moved or recorded something")
	}
}
