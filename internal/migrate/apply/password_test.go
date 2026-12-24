package apply

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/release"
)

func TestTheMigrationRecordsWhoseThePasswordIs(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "staging", "navidrome", release.PasswordMarker)
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	list := filepath.Join(filepath.Dir(marker), release.AccountsFile)
	if err := os.WriteFile(list, []byte(`["alice"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &migration{root: anchorFor(t, root), name: "staging"}
	for _, c := range []struct {
		rep  rewrite.Report
		want string
	}{
		{rewrite.Report{KeepsPassword: true}, "carried\n"},
		{rewrite.Report{}, ""},
		{rewrite.Report{}, ""},
	} {
		if err := m.markPassword("navidrome", c.rep); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(marker); string(got) != c.want {
			t.Errorf("%+v left %q, want %q", c.rep, got, c.want)
		}
	}
	if _, err := os.Stat(list); !os.IsNotExist(err) {
		t.Errorf("the source box's own list of accounts was kept: %v", err)
	}
	kept := rewrite.Report{KeepsPassword: true}
	if _, same := sameReport(kept, rewrite.Report{}); same {
		t.Error("a write that keeps no password was accepted as the check's")
	}
}
