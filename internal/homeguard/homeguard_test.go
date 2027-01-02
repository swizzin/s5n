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
	for _, marker := range []string{".ssh", ".kube", filepath.Join(".config", "box"), filepath.Join(".config", "s5n")} {
		if err := os.MkdirAll(filepath.Join(dir, marker), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := Problem(dir)
	for _, want := range []string{"holds .config/box, .config/s5n, .kube, .ssh", "box cannot mount it into apps", "repointing each app's paths to them", "swizzin reader does the move itself"} {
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

func TestReadPasswdAndLoginUsers(t *testing.T) {
	file := filepath.Join(t.TempDir(), "passwd")
	body := `# a comment
root:x:0:0:root:/root:/bin/bash
alice:x:1000:1000:Alice:/home/alice:/bin/bash
svc:x:900:900:Service:/srv/svc:/bin/sh
bob:x:1001:1001:Bob:/home/bob:/usr/sbin/nologin
carol:x:1002:1002:Carol:/home/carol:/bin/false
malformed
dave:x:abc:1000:Dave:/home/dave:/bin/bash
`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	users, err := ReadPasswd(file)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 5 {
		t.Fatalf("users = %#v, want 5 valid entries", users)
	}
	if u := users[1]; u.Name != "alice" || u.UID != 1000 || u.GID != 1000 || u.Home != "/home/alice" || u.Shell != "/bin/bash" {
		t.Errorf("alice = %#v", u)
	}
	logins := map[string]bool{}
	for _, u := range users {
		if u.IsLogin() {
			logins[u.Name] = true
		}
	}
	if !logins["alice"] || len(logins) != 1 {
		t.Errorf("login users = %v, want only alice", logins)
	}
	if got, ok := HomeOf(users, "alice"); !ok || got != "/home/alice" {
		t.Errorf("HomeOf(alice) = %q (%v)", got, ok)
	}
	if _, ok := HomeOf(users, "nobody"); ok {
		t.Error("HomeOf(nobody) found a user")
	}
}

func TestReadPasswdKeepsAnEntryWithAnEmptyHome(t *testing.T) {
	file := filepath.Join(t.TempDir(), "passwd")
	body := "alice:x:1000:1000:Alice::/bin/bash\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	users, err := ReadPasswd(file)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 || users[0].Name != "alice" || users[0].UID != 1000 || users[0].Home != "" {
		t.Fatalf("users = %#v, want the valid entry with an empty home kept", users)
	}
	if _, ok := HomeOf(users, "alice"); ok {
		t.Error("HomeOf(alice) accepted an empty home")
	}
}

func TestProblemRefusesACredentialDirectoryItself(t *testing.T) {
	base := t.TempDir()
	for _, marker := range []string{".ssh", ".kube", filepath.Join(".config", "box"), filepath.Join(".config", "s5n")} {
		cred := filepath.Join(base, marker)
		if err := os.MkdirAll(cred, 0o700); err != nil {
			t.Fatal(err)
		}
		got := Problem(cred)
		if got == "" || !strings.Contains(got, filepath.ToSlash(marker)) {
			t.Errorf("Problem(%q) = %q, want refusal naming %s", cred, got, marker)
		}
	}
}

func TestProblemRefusesAnUnreadableMarkerDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root user for EACCES")
	}
	dir := filepath.Join(t.TempDir(), "secret")
	if err := os.MkdirAll(filepath.Join(dir, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if got := Problem(dir); got == "" || !strings.Contains(got, "box cannot mount it into apps") {
		t.Errorf("Problem(%q) = %q, want refusal on an unreadable marker directory", dir, got)
	}
}

func TestReadPasswdSkipsAnOverlongMalformedLine(t *testing.T) {
	file := filepath.Join(t.TempDir(), "passwd")
	body := "broken:" + strings.Repeat("x", 70*1024) + "\n" +
		"alice:x:1000:1000::/home/alice:/bin/bash\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	old := passwdFile
	passwdFile = file
	t.Cleanup(func() { passwdFile = old })
	if got := Problem("/home/alice"); !strings.Contains(got, "login home of alice") {
		t.Errorf("Problem(/home/alice) = %q, want the valid entry after the long line", got)
	}
}

func TestProblemKeepsSignificantTrailingSpace(t *testing.T) {
	base := t.TempDir()
	neighbour := filepath.Join(base, "ok")
	if err := os.MkdirAll(filepath.Join(neighbour, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(base, "ok ")
	if err := os.MkdirAll(valid, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := Problem(valid); got != "" {
		t.Errorf("Problem(%q) = %q, want empty: it is a distinct directory", valid, got)
	}
}

func TestProblemRefusesAnAncestorOfLoginHomes(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "data", "home", "alice")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(file, []byte("alice:x:1000:1000::"+home+":/bin/bash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := passwdFile
	passwdFile = file
	t.Cleanup(func() { passwdFile = old })

	root := filepath.Join(base, "data")
	got := Problem(root)
	for _, want := range []string{"contains the login home of alice", home, "repointing each app's paths to them", "swizzin reader does the move itself"} {
		if !strings.Contains(got, want) {
			t.Errorf("Problem(%q) = %q, want %q", root, got, want)
		}
	}
	if got := Problem(filepath.Join(base, "srv", "s5n", "alice", "data")); got != "" {
		t.Errorf("Problem(sibling data root) = %q, want empty", got)
	}
}

func TestProblemAcceptsSrvS5nDataWithTheHomeElsewhere(t *testing.T) {
	file := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(file, []byte("alice:x:1000:1000::/home/alice:/bin/bash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := passwdFile
	passwdFile = file
	t.Cleanup(func() { passwdFile = old })

	if got := Problem("/srv/s5n/alice/data"); got != "" {
		t.Errorf("Problem(/srv/s5n/alice/data) = %q, want empty when the home is /home/alice", got)
	}
}

func TestProblemFailsClosedWhenPasswdCannotBeRead(t *testing.T) {
	old := passwdFile
	passwdFile = filepath.Join(t.TempDir(), "missing-passwd")
	t.Cleanup(func() { passwdFile = old })

	got := Problem("/srv/s5n/alice/data")
	if got == "" {
		t.Fatal("Problem accepted a root when the passwd database could not be read")
	}
	for _, want := range []string{"passwd", "missing-passwd", "box cannot mount it into apps"} {
		if !strings.Contains(got, want) {
			t.Errorf("Problem with unreadable passwd = %q, want %q", got, want)
		}
	}
}
