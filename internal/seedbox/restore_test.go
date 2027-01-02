package seedbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//nolint:gocognit // one test walks each old-folder failure
func TestMoveBackReportsTheOldFolderToFixAndChangesNothing(t *testing.T) {
	cases := map[string]func(t *testing.T, folder string){
		"old folder read-only": func(t *testing.T, folder string) {
			if err := os.Chmod(folder, 0o500); err != nil {
				t.Fatal(err)
			}
		},
		"old folder is a file": func(t *testing.T, folder string) {
			if err := os.RemoveAll(folder); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(folder, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"old folder is a link": func(t *testing.T, folder string) {
			if err := os.RemoveAll(folder); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/nonexistent", folder); err != nil {
				t.Fatal(err)
			}
		},
		"old folder unreadable": func(t *testing.T, folder string) {
			if err := os.Chmod(folder, 0); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, sabotage := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMoveFixture(t)
			if res, err := f.move(); err != nil || !res.Moved {
				t.Fatalf("Move = %+v, %v", res, err)
			}
			folder := filepath.Dir(f.oldValues)
			t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
			sabotage(t, folder)
			recBefore, err := os.ReadFile(f.recordPath)
			if err != nil {
				t.Fatal(err)
			}
			res, err := f.moveBack()
			want := fmt.Sprintf("can't put the settings back at %s. Make %s a folder uid %d can write to", f.oldValues, folder, f.uid)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("MoveBack = %+v, %v, want error containing %q", res, err, want)
			}
			if !f.exists(f.newGrant) || f.exists(f.oldGrant) || !f.exists(f.recordPath) {
				t.Fatal("MoveBack changed the grants or the record before refusing")
			}
			if got, err := os.ReadFile(f.newValues); err != nil || string(got) != moveTruth {
				t.Fatalf("new settings changed = %q, %v", got, err)
			}
			if f.exists(f.oldValues) {
				t.Fatal("old settings appeared after the refused rollback")
			}
			if recAfter, err := os.ReadFile(f.recordPath); err != nil || string(recAfter) != string(recBefore) {
				t.Fatalf("record changed after the refused rollback: %q, %v", recAfter, err)
			}
		})
	}
}
