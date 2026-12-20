package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidHostPathRefusesAHomeHoldingCredentials(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := validHostPath(dir)
	if err == nil {
		t.Fatal("validHostPath accepted a directory holding .ssh")
	}
	for _, want := range []string{".ssh", "repointing each app's paths to them", "swizzin reader does the move itself"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %v, want %q", err, want)
		}
	}
}

func TestConfigureRefusesADataPathHoldingCredentials(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".kube"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.host.dirs[dir] = true
	opts := h.unattended()
	opts.DataPath = dir
	opts.ConfigPath = "/srv/s5n/config"
	opts.Apps = []string{"alpha"}
	if _, err := h.run(opts); err == nil {
		t.Fatalf("configure accepted %s as a data path:\n%s", dir, h.out)
	} else {
		for _, want := range []string{dir, ".kube", "repointing each app's paths to them", "swizzin reader does the move itself"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal = %v, want %q", err, want)
			}
		}
	}
	if h.exists(h.grantPath) {
		t.Fatal("a refused configure wrote the grant")
	}
}
