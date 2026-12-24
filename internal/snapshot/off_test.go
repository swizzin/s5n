package snapshot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWhyAnAppIsOffIsKeptUntilItRuns(t *testing.T) {
	root := t.TempDir()
	if err := AddOff(root, Off{Name: "sonarr-4k", Fact: "f"}, Off{Name: "navidrome", Fact: "old"}); err != nil {
		t.Fatal(err)
	}
	if err := AddOff(root, Off{Name: "navidrome", Fact: "new", Log: []string{"boom"}}); err != nil {
		t.Fatal(err)
	}
	off, err := LoadOff(root)
	if err != nil || len(off) != 2 || off[0].Name != "navidrome" || off[0].Fact != "new" || off[0].Log[0] != "boom" {
		t.Fatalf("off = %+v, %v", off, err)
	}
	if err := DropOff(root, "sonarr"); err != nil {
		t.Fatal(err)
	}
	if off, _ := LoadOff(root); len(off) != 2 {
		t.Errorf("another app's start forgot one: %+v", off)
	}
	if err := DropOff(root, "navidrome", "sonarr-4k"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, boxDir, OffName)); !os.IsNotExist(err) {
		t.Errorf("an empty record is still a file: %v", err)
	}
	if err := AddOff(root, Off{Name: "../x"}); err == nil {
		t.Error("a name that is no app was written")
	}
}
