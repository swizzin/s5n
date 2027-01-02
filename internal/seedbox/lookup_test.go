package seedbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type lookupHost struct {
	dir        string
	grantDir   string
	recordPath string
	passwd     string
	home       string
	values     string
	uid, gid   int
}

func newLookupHost(t *testing.T) *lookupHost {
	t.Helper()
	dir := t.TempDir()
	h := &lookupHost{
		dir:        dir,
		grantDir:   filepath.Join(dir, "seedboxes"),
		recordPath: filepath.Join(dir, "seedbox-move.json"),
		passwd:     filepath.Join(dir, "passwd"),
		home:       filepath.Join(dir, "home"),
		uid:        os.Geteuid(),
		gid:        os.Getegid(),
	}
	for _, d := range []string{h.grantDir, h.home} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.values = filepath.Join(h.home, ".config", "s5n", "values.yaml")
	line := fmt.Sprintf("alice:x:%d:%d:Alice:%s:/bin/bash\n", h.uid, h.gid, h.home)
	if err := os.WriteFile(h.passwd, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	oldGrantDir, oldRecord, oldPasswd := grantDir, moveRecordPath, passwdFile
	grantDir, moveRecordPath, passwdFile = h.grantDir, h.recordPath, h.passwd
	t.Cleanup(func() {
		grantDir, moveRecordPath, passwdFile = oldGrantDir, oldRecord, oldPasswd
	})
	return h
}

func (h *lookupHost) record(t *testing.T, oldGrant, newGrant, oldValues string) {
	t.Helper()
	rec := MoveRecord{
		OldGrant:  oldGrant,
		NewGrant:  newGrant,
		OldValues: oldValues,
		NewValues: h.values,
		UID:       h.uid,
		GID:       h.gid,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.recordPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultFilesPrefersTheRootGrant(t *testing.T) {
	h := newLookupHost(t)
	t.Setenv("HOME", h.home)
	old := filepath.Join(h.grantDir, "root.yaml")
	for _, p := range []string{old, filepath.Join(h.grantDir, "alice.yaml")} {
		if err := os.WriteFile(p, []byte("namespace: x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.record(t, old, filepath.Join(h.grantDir, "alice.yaml"), filepath.Join(h.home, ".config/box/values.yaml"))
	want := Files{Grant: old, Values: filepath.Join(h.home, ".config/box/values.yaml")}
	if got := DefaultFiles(); got != want {
		t.Fatalf("DefaultFiles() = %+v, want the root grant's old paths %+v", got, want)
	}
}

func TestDefaultFilesUsesTheOnlyMovedGrant(t *testing.T) {
	h := newLookupHost(t)
	t.Setenv("HOME", h.home)
	old := filepath.Join(h.grantDir, "root.yaml")
	moved := filepath.Join(h.grantDir, "alice.yaml")
	if err := os.WriteFile(moved, []byte("namespace: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.record(t, old, moved, filepath.Join(h.home, ".config/box/values.yaml"))
	want := Files{Grant: moved, Values: h.values}
	if got := DefaultFiles(); got != want {
		t.Fatalf("DefaultFiles() = %+v, want %+v", got, want)
	}
}

func TestDefaultFilesFallsBackWithTwoGrants(t *testing.T) {
	h := newLookupHost(t)
	t.Setenv("HOME", h.home)
	for _, name := range []string{"alice.yaml", "bob.yaml"} {
		if err := os.WriteFile(filepath.Join(h.grantDir, name), []byte("namespace: x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.record(t, filepath.Join(h.grantDir, "root.yaml"), filepath.Join(h.grantDir, "alice.yaml"), filepath.Join(h.home, ".config/box/values.yaml"))
	want := Files{Grant: filepath.Join(h.grantDir, "root.yaml"), Values: filepath.Join(h.home, ".config/box/values.yaml")}
	if got := DefaultFiles(); got != want {
		t.Fatalf("DefaultFiles() = %+v, want the old paths %+v", got, want)
	}
}

func TestUnreadableFolderOrRecordIsRootsFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs non-root")
	}
	t.Run("the folder", func(t *testing.T) {
		h := newLookupHost(t)
		if err := os.Chmod(h.grantDir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(h.grantDir, 0o755) })
		files := DefaultFiles()
		if files.Grant != filepath.Join(h.grantDir, "root.yaml") || files.Values == h.recordPath {
			t.Fatalf("DefaultFiles() = %+v, want the old grant and today's settings, never the record path", files)
		}
		_, err := Load(files.Grant, files.Values)
		var rootErr *RootFileError
		if !errors.As(err, &rootErr) {
			t.Fatalf("Load = %v, want RootFileError", err)
		}
	})
	t.Run("the record", func(t *testing.T) {
		h := newLookupHost(t)
		t.Setenv("HOME", h.home)
		moved := filepath.Join(h.grantDir, "alice.yaml")
		grant, err := os.ReadFile(fixture(t, "grant.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(moved, grant, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.recordPath, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(h.recordPath, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(h.recordPath, 0o644) })
		files := DefaultFiles()
		if files.Grant != moved || files.Values != filepath.Join(h.home, ".config", "box", "values.yaml") {
			t.Fatalf("DefaultFiles() = %+v, want the moved grant and today's settings", files)
		}
		if files.Grant == h.recordPath || files.Values == h.recordPath {
			t.Fatalf("DefaultFiles() returned the record path: %+v", files)
		}
		if _, err = Load(files.Grant, files.Values); err != nil {
			t.Fatalf("Load with an unreadable record = %v, want it read as if there were no record", err)
		}
	})
}

func TestDamagedRecordErrorNamesRecord(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	h := newLookupHost(t)
	t.Setenv("HOME", h.home)
	moved := filepath.Join(h.grantDir, "alice.yaml")
	grant, err := os.ReadFile(fixture(t, "grant.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, grant, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.recordPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := DefaultFiles()
	if files.Grant != moved || files.Values != filepath.Join(h.home, ".config", "box", "values.yaml") {
		t.Fatalf("DefaultFiles() = %+v, want the moved grant and today's settings", files)
	}
	if files.Grant == h.recordPath || files.Values == h.recordPath {
		t.Fatalf("DefaultFiles() returned the record path: %+v", files)
	}
	if _, err := Load(files.Grant, files.Values); err == nil || !strings.Contains(err.Error(), h.recordPath) {
		t.Fatalf("Load = %v, want an error naming %s", err, h.recordPath)
	}
}

func TestTranslatePathOnlyAfterTheMove(t *testing.T) {
	h := newLookupHost(t)
	oldGrant := filepath.Join(h.grantDir, "root.yaml")
	newGrant := filepath.Join(h.grantDir, "alice.yaml")
	oldValues := filepath.Join(h.home, ".config", "box", "values.yaml")
	if err := os.WriteFile(oldGrant, []byte("namespace: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.record(t, oldGrant, newGrant, oldValues)
	if got := TranslatePath(oldGrant); got != oldGrant {
		t.Fatalf("with root.yaml TranslatePath(grant) = %q, want the old path", got)
	}
	if got := TranslatePath(oldValues); got != oldValues {
		t.Fatalf("with root.yaml TranslatePath(values) = %q, want the old path", got)
	}
	if err := os.Rename(oldGrant, newGrant); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ in, want string }{
		{oldGrant, newGrant},
		{oldValues, h.values},
		{newGrant, newGrant},
		{h.values, h.values},
		{"/somewhere/else.yaml", "/somewhere/else.yaml"},
	} {
		if got := TranslatePath(tc.in); got != tc.want {
			t.Errorf("TranslatePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMovedSettingsUseOwnerFileAccess(t *testing.T) {
	h := newLookupHost(t)
	oldGrant := filepath.Join(h.grantDir, "root.yaml")
	newGrant := filepath.Join(h.grantDir, "alice.yaml")
	oldValues := filepath.Join(h.home, ".config", "box", "values.yaml")
	h.record(t, oldGrant, newGrant, oldValues)
	if err := WriteFile(h.values, []byte("global:\n  tz: UTC\n"), 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if data, mode, err := ReadFile(h.values); err != nil || string(data) != "global:\n  tz: UTC\n" || mode.Perm() != 0o640 {
		t.Fatalf("ReadFile = %q %v, %v", data, mode, err)
	}
	if mode, err := StatFile(h.values); err != nil || mode.Perm() != 0o640 {
		t.Fatalf("StatFile = %v, %v", mode, err)
	}
	doc, err := LoadValues(h.values)
	if err != nil {
		t.Fatal(err)
	}
	e := doc.Editor()
	if err := e.Set("global.tz", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	if err := e.Save(); err != nil {
		t.Fatalf("Editor.Save: %v", err)
	}
	if data, _, err := ReadFile(h.values); err != nil || !strings.Contains(string(data), "Europe/Berlin") {
		t.Fatalf("after Editor.Save ReadFile = %q, %v", data, err)
	}
	grant := filepath.Join(h.dir, "grant.yaml")
	if err := os.WriteFile(grant, []byte("namespace: testbox\ngateway:\n  host: box.example.com\nallow: [all]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sb, err := Load(grant, h.values)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.EditValues([]Edit{{Path: "global.tz", Value: "UTC"}}, nil); err != nil {
		t.Fatalf("EditValues: %v", err)
	}
	if data, _, err := ReadFile(h.values); err != nil || !strings.Contains(string(data), "UTC") {
		t.Fatalf("after EditValues ReadFile = %q, %v", data, err)
	}
	if err := RemoveFile(h.values); err != nil {
		t.Fatalf("RemoveFile: %v", err)
	}
	if _, _, err := ReadFile(h.values); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadFile after RemoveFile = %v, want not exist", err)
	}
}

func TestMovedSettingsRefuseALinkToAnotherFile(t *testing.T) {
	h := newLookupHost(t)
	h.record(t, filepath.Join(h.grantDir, "root.yaml"), filepath.Join(h.grantDir, "alice.yaml"), filepath.Join(h.home, ".config/box/values.yaml"))
	secret := filepath.Join(h.dir, "secret")
	if err := os.WriteFile(secret, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(h.values), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, h.values); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadFile(h.values); err == nil {
		t.Fatal("ReadFile read through a link")
	}
	if err := WriteFile(h.values, []byte("new"), 0o640); err == nil {
		t.Fatal("WriteFile wrote through a link")
	}
	if err := RemoveFile(h.values); err == nil {
		t.Fatal("RemoveFile deleted a link")
	}
	if got, err := os.ReadFile(secret); err != nil || string(got) != "keep me" {
		t.Fatalf("the target changed: %q, %v", got, err)
	}
	if info, err := os.Lstat(h.values); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("the link is gone: %v, %v", info, err)
	}
}

func TestAnotherSpellingOfTheRecordedPathIsTheOwners(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const uid, gid = 4310, 4311
	base, err := os.MkdirTemp("/var", "seedbox-alias-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	grants, home := filepath.Join(base, "seedboxes"), filepath.Join(base, "home")
	for _, d := range []string{grants, home} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(home, uid, gid); err != nil {
		t.Fatal(err)
	}
	values := filepath.Join(home, ".config", "s5n", "values.yaml")
	dir := filepath.Dir(values)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(filepath.Join(home, ".config"), uid, gid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, uid, gid); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	passwd, record := filepath.Join(base, "passwd"), filepath.Join(base, "seedbox-move.json")
	if err := os.WriteFile(passwd, []byte(fmt.Sprintf("alice:x:%d:%d::%s:/bin/bash\n", uid, gid, home)), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := MoveRecord{
		OldGrant:  filepath.Join(grants, "root.yaml"),
		NewGrant:  filepath.Join(grants, "alice.yaml"),
		OldValues: filepath.Join(home, ".config", "box", "values.yaml"),
		NewValues: values,
		UID:       uid,
		GID:       gid,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	oldGrantDir, oldRecord, oldPasswd := grantDir, moveRecordPath, passwdFile
	grantDir, moveRecordPath, passwdFile = grants, record, passwd
	t.Cleanup(func() {
		grantDir, moveRecordPath, passwdFile = oldGrantDir, oldRecord, oldPasswd
	})
	spelled := filepath.Join(alias, "values.yaml")
	if err := WriteFile(spelled, []byte("global:\n  tz: UTC\n"), 0o640); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	info, err := os.Stat(spelled)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if int(st.Uid) != uid || int(st.Gid) != gid {
		t.Fatalf("settings owned %d:%d, want the owner %d:%d", st.Uid, st.Gid, uid, gid)
	}
}

func TestNonRootIgnoresAnUnreadableRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs non-root")
	}
	h := newLookupHost(t)
	if err := os.MkdirAll(filepath.Dir(h.values), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.values, []byte(moveTruth), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.recordPath, []byte("{}"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadValues(h.values); err != nil {
		t.Fatalf("LoadValues of the caller's own file: %v", err)
	}
	if err := WriteFile(h.values, []byte(moveTruth), 0o640); err != nil {
		t.Fatalf("WriteFile of the caller's own file: %v", err)
	}
}

func TestTranslatePathMapsOtherValues(t *testing.T) {
	h := newLookupHost(t)
	oldGrant := filepath.Join(h.grantDir, "root.yaml")
	newGrant := filepath.Join(h.grantDir, "alice.yaml")
	oldValues := filepath.Join(h.home, ".config", "box", "values.yaml")
	others := []string{
		filepath.Join(h.dir, "root", ".config", "box", "values.yaml"),
		filepath.Join(h.home, ".config", "old", "values.yaml"),
	}
	rec := MoveRecord{
		OldGrant:    oldGrant,
		NewGrant:    newGrant,
		OldValues:   oldValues,
		NewValues:   h.values,
		OtherValues: others,
		UID:         h.uid,
		GID:         h.gid,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.recordPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldGrant, []byte("namespace: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, other := range others {
		if got := TranslatePath(other); got != other {
			t.Fatalf("with root.yaml TranslatePath(%s) = %q, want it unchanged", other, got)
		}
	}
	if err := os.Rename(oldGrant, newGrant); err != nil {
		t.Fatal(err)
	}
	for _, other := range others {
		if got := TranslatePath(other); got != h.values {
			t.Errorf("TranslatePath(%s) = %q, want %q", other, got, h.values)
		}
	}
}
