package seedbox

import (
	"os"
	"testing"
)

func TestMoveBackKeepsSettingsWhoseOldPathIsTheNewOne(t *testing.T) {
	f := newMoveFixture(t)
	if _, err := f.move(); err != nil {
		t.Fatal(err)
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	rec.OldValues = rec.NewValues
	if err := writeRecord(rec); err != nil {
		t.Fatal(err)
	}
	res, err := f.moveBack()
	if err != nil || !res.Moved {
		t.Fatalf("MoveBack = %+v, %v", res, err)
	}
	if got, err := os.ReadFile(f.newValues); err != nil || string(got) != moveTruth {
		t.Fatalf("settings after MoveBack = %q, %v", got, err)
	}
}
