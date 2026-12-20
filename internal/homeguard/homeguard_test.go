package homeguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProblemNamesALoginHomeFromPasswd(t *testing.T) {
	file := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(file, []byte("alice:x:1000:1000::/home/alice:/bin/bash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := passwdFile
	passwdFile = file
	t.Cleanup(func() { passwdFile = old })

	got := Problem("/home/alice")
	for _, want := range []string{"is the login home of alice", "repointing each app's paths to them", "swizzin reader does the move itself"} {
		if !strings.Contains(got, want) {
			t.Errorf("Problem = %q, want %q", got, want)
		}
	}
	if got := Problem("/home/alice/library"); got != "" {
		t.Errorf("Problem of a directory under the home = %q, want empty", got)
	}
}

func TestProblemNamesCredentialMarkers(t *testing.T) {
	dir := t.TempDir()
	for _, marker := range []string{".ssh", ".kube", filepath.Join(".config", "box")} {
		if err := os.MkdirAll(filepath.Join(dir, marker), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := Problem(dir)
	for _, want := range []string{"holds .config/box, .kube, .ssh", "box cannot mount it into apps", "repointing each app's paths to them", "swizzin reader does the move itself"} {
		if !strings.Contains(got, want) {
			t.Errorf("Problem = %q, want %q", got, want)
		}
	}
	if got := Problem(t.TempDir()); got != "" {
		t.Errorf("Problem of an empty directory = %q, want empty", got)
	}
}

func TestProblemFollowsALinkToTheHome(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if got := Problem(link); !strings.Contains(got, "holds .ssh") {
		t.Errorf("Problem of a link to a home = %q, want .ssh", got)
	}
}
