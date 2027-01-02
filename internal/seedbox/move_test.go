package seedbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

const moveTruth = "global:\n  tz: UTC\n"

var errStopped = errors.New("stopped")

type moveFixture struct {
	t             *testing.T
	base          string
	grantDir      string
	recordPath    string
	passwd        string
	home          string
	dataParent    string
	dataPath      string
	oldGrant      string
	newGrant      string
	oldValues     string
	newValues     string
	uid, gid      int
	calls         []Files
	otherValues   []string
	newValuesMode fs.FileMode
	oldValuesMode fs.FileMode
	noSettings    bool
	valuesPath    string
	unitFiles     Files
}

func ownedMkdir(t *testing.T, path string, mode fs.FileMode, uid, gid int) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
}

func ownedWrite(t *testing.T, path, content string, uid, gid int) {
	const mode fs.FileMode = 0o640
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
}

func newMoveFixture(t *testing.T) *moveFixture {
	t.Helper()
	base := t.TempDir()
	uid, gid := os.Geteuid(), os.Getegid()
	if os.Geteuid() == 0 {
		var err error
		base, err = os.MkdirTemp("/var", "seedbox-move-")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(base, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(base) })
		uid, gid = 4310, 4311
	}
	f := &moveFixture{
		t:             t,
		base:          base,
		grantDir:      filepath.Join(base, "seedboxes"),
		recordPath:    filepath.Join(base, "seedbox-move.json"),
		passwd:        filepath.Join(base, "passwd"),
		home:          filepath.Join(base, "home"),
		dataParent:    filepath.Join(base, "data"),
		uid:           uid,
		gid:           gid,
		newValuesMode: 0o640,
		oldValuesMode: 0o640,
	}
	f.oldGrant = filepath.Join(f.grantDir, "root.yaml")
	f.newGrant = filepath.Join(f.grantDir, "alice.yaml")
	f.oldValues = filepath.Join(f.home, ".config", "box", "values.yaml")
	f.newValues = filepath.Join(f.home, ".config", "s5n", "values.yaml")
	f.dataPath = filepath.Join(f.dataParent, "media")
	oldGrantDir, oldRecord, oldPasswd := grantDir, moveRecordPath, passwdFile
	grantDir, moveRecordPath, passwdFile = f.grantDir, f.recordPath, f.passwd
	t.Cleanup(func() {
		moveStopAfter = nil
		grantDir, moveRecordPath, passwdFile = oldGrantDir, oldRecord, oldPasswd
	})
	if err := os.Mkdir(f.grantDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ownedMkdir(t, f.home, 0o700, uid, gid)
	ownedMkdir(t, filepath.Join(f.home, ".config"), 0o755, uid, gid)
	ownedMkdir(t, filepath.Dir(f.oldValues), 0o755, uid, gid)
	ownedMkdir(t, f.dataParent, 0o755, uid, gid)
	ownedMkdir(t, f.dataPath, 0o755, uid, gid)
	ownedWrite(t, f.oldValues, moveTruth, uid, gid)
	grant := fmt.Sprintf("login: alice\nnamespace: alice\ngateway:\n  host: box.example.com\nallow: [all]\nglobal:\n  puid: %d\n  pgid: %d\nstorage:\n  data:\n    path: %s\n  config:\n    path: %s\n",
		uid, gid, f.dataPath, filepath.Join(base, "config"))
	if err := os.WriteFile(f.oldGrant, []byte(grant), 0o600); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("alice:x:%d:%d:Alice:%s:/bin/bash\n", uid, gid, f.home)
	if err := os.WriteFile(f.passwd, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	f.unitFiles = Files{Grant: f.oldGrant, Values: f.oldValues}
	return f
}

func (f *moveFixture) unit(grant, values string) error {
	f.calls = append(f.calls, Files{Grant: grant, Values: values})
	f.unitFiles = Files{Grant: grant, Values: values}
	return nil
}

func (f *moveFixture) move() (MoveResult, error) {
	values := f.oldValues
	if f.valuesPath != "" {
		values = f.valuesPath
	}
	return Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: values, OtherValues: f.otherValues, Unit: f.unit})
}

func (f *moveFixture) moveBack() (MoveResult, error) {
	return MoveBack(f.unit)
}

func (f *moveFixture) exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (f *moveFixture) rewriteGrant(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(f.oldGrant, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *moveFixture) mkdirNewParent(t *testing.T) {
	t.Helper()
	ownedMkdir(t, filepath.Join(f.home, ".config"), 0o755, f.uid, f.gid)
	ownedMkdir(t, filepath.Dir(f.newValues), 0o755, f.uid, f.gid)
}

func (f *moveFixture) stopAt(step int) {
	moveStopAfter = func(s int) error {
		if s == step {
			return errStopped
		}
		return nil
	}
}

func (f *moveFixture) editInUse(t *testing.T) string {
	t.Helper()
	path := f.newValues
	if f.exists(f.oldGrant) {
		path = f.oldValues
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("settings in use %s: %v", path, err)
	}
	truth := string(data) + "  edited: true\n"
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mode := info.Mode().Perm()
	if err := os.WriteFile(path, []byte(truth), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return truth
}

//nolint:gocognit // one helper checks every stop case
func (f *moveFixture) checkFinished(t *testing.T, moved bool, truth string) {
	t.Helper()
	rootExists := f.exists(f.oldGrant)
	newExists := f.exists(f.newGrant)
	if rootExists && newExists {
		t.Fatalf("both grants exist")
	}
	recExists := f.exists(f.recordPath)
	if moved {
		if !newExists || rootExists {
			t.Fatalf("grants: root=%v new=%v, want the new grant only", rootExists, newExists)
		}
		for _, other := range f.otherValues {
			if got := TranslatePath(other); got != f.newValues {
				t.Fatalf("TranslatePath(%s) = %q, want %q", other, got, f.newValues)
			}
		}
		if f.noSettings {
			if f.exists(f.newValues) || f.exists(f.oldValues) {
				t.Fatalf("settings appeared when there were none")
			}
		} else {
			data, err := os.ReadFile(f.newValues)
			if err != nil || string(data) != truth {
				t.Fatalf("new settings = %q, %v, want %q", data, err, truth)
			}
			info, err := os.Stat(f.newValues)
			if err != nil || info.Mode().Perm() != f.newValuesMode {
				t.Fatalf("new settings mode = %v, %v, want %v", info, err, f.newValuesMode)
			}
			st := info.Sys().(*syscall.Stat_t)
			if int(st.Uid) != f.uid || int(st.Gid) != f.gid {
				t.Fatalf("new settings owner = %d:%d, want %d:%d", st.Uid, st.Gid, f.uid, f.gid)
			}
			if f.exists(f.oldValues) {
				t.Fatalf("old settings left behind after the move")
			}
			dirInfo, err := os.Stat(filepath.Dir(f.newValues))
			if err != nil || !dirInfo.IsDir() {
				t.Fatalf("s5n folder = %v, %v", dirInfo, err)
			}
			dst := dirInfo.Sys().(*syscall.Stat_t)
			if int(dst.Uid) != f.uid || int(dst.Gid) != f.gid {
				t.Fatalf("s5n folder owner = %d:%d, want %d:%d", dst.Uid, dst.Gid, f.uid, f.gid)
			}
		}
		if !recExists {
			t.Fatalf("move record is gone after the move")
		}
		want := Files{f.newGrant, f.newValues}
		if len(f.calls) == 0 || f.calls[len(f.calls)-1] != want {
			t.Fatalf("last unit call = %v, want %v", f.calls, want)
		}
		return
	}
	if !rootExists || newExists {
		t.Fatalf("grants: root=%v new=%v, want the old grant only", rootExists, newExists)
	}
	for _, other := range f.otherValues {
		if got := TranslatePath(other); got != other {
			t.Fatalf("TranslatePath(%s) = %q, want it unchanged", other, got)
		}
	}
	if f.exists(filepath.Dir(f.newValues)) {
		t.Fatalf("the new s5n folder was left behind after the move back")
	}
	if f.noSettings {
		if f.exists(f.oldValues) || f.exists(f.newValues) {
			t.Fatalf("settings appeared when there were none")
		}
	} else {
		data, err := os.ReadFile(f.oldValues)
		if err != nil || string(data) != truth {
			t.Fatalf("old settings = %q, %v, want %q", data, err, truth)
		}
		info, err := os.Stat(f.oldValues)
		if err == nil {
			mode := info.Mode().Perm()
			allowed := mode == f.oldValuesMode || (f.oldValuesMode == 0o600 && mode == 0o640)
			if !allowed {
				t.Fatalf("old settings mode = %v, want %v", info.Mode(), f.oldValuesMode)
			}
		} else {
			t.Fatalf("old settings stat: %v", err)
		}
		if f.exists(f.newValues) {
			t.Fatalf("new settings left behind after the move back")
		}
	}
	if recExists {
		t.Fatalf("move record left behind after the move back")
	}
	want := Files{f.oldGrant, f.oldValues}
	if len(f.calls) == 0 || f.calls[len(f.calls)-1] != want {
		t.Fatalf("last unit call = %v, want %v", f.calls, want)
	}
}

//nolint:gocognit // one test walks the table of cases
func TestStopsAfterEveryStep(t *testing.T) {
	steps := []struct {
		name string
		back bool
		step int
	}{
		{"move 1", false, 1}, {"move 2", false, 2}, {"move 3", false, 3}, {"move 4", false, 4}, {"move 5", false, 5},
		{"back 0", true, 0}, {"back 1", true, 1}, {"back 2", true, 2}, {"back 3", true, 3}, {"back 4", true, 4}, {"back 5", true, 5},
	}
	actions := []string{"again", "other", "edit-again", "edit-other"}
	variants := []struct {
		name       string
		noSettings bool
		backOnly   bool
		sameFile   bool
		setup      func(t *testing.T, f *moveFixture)
		afterMove  func(t *testing.T, f *moveFixture)
	}{
		{"default", false, false, false, func(t *testing.T, f *moveFixture) {}, nil},
		{"same file at new path", false, false, true, func(t *testing.T, f *moveFixture) {
			if err := os.Remove(f.oldValues); err != nil {
				t.Fatal(err)
			}
			f.mkdirNewParent(t)
			ownedWrite(t, f.newValues, moveTruth, f.uid, f.gid)
			f.valuesPath = f.newValues
		}, nil},
		{"other values", false, false, false, func(t *testing.T, f *moveFixture) {
			f.otherValues = []string{
				filepath.Join(f.base, "timer", "box", "values.yaml"),
				filepath.Join(f.base, "other", "values.yaml"),
			}
		}, nil},
		{"no settings", true, false, false, func(t *testing.T, f *moveFixture) {
			if err := os.Remove(f.oldValues); err != nil {
				t.Fatal(err)
			}
			f.noSettings = true
		}, nil},
		{"planted old path", false, true, false, func(t *testing.T, f *moveFixture) {}, func(t *testing.T, f *moveFixture) {
			ownedWrite(t, f.oldValues, "owner's file\n", f.uid, f.gid)
		}},
		{"no settings then new settings", false, true, false, func(t *testing.T, f *moveFixture) {
			if err := os.Remove(f.oldValues); err != nil {
				t.Fatal(err)
			}
			f.oldValuesMode = 0o600
			f.newValuesMode = 0o600
		}, func(t *testing.T, f *moveFixture) {
			f.mkdirNewParent(t)
			ownedWrite(t, f.newValues, moveTruth, f.uid, f.gid)
			if err := os.Chmod(f.newValues, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"no account root folder", false, false, false, func(t *testing.T, f *moveFixture) {
			if os.Geteuid() != 0 {
				t.Skip("needs root")
			}
			if err := os.WriteFile(f.passwd, []byte("nobody:x:65534:65534:Nobody:/nonexistent:/usr/sbin/nologin\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			oldDir := filepath.Join(f.base, "root-old", ".config", "box")
			if err := os.MkdirAll(oldDir, 0o755); err != nil {
				t.Fatal(err)
			}
			oldValues := filepath.Join(oldDir, "values.yaml")
			if err := os.WriteFile(oldValues, []byte(moveTruth), 0o640); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(oldValues, 0, 0); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(f.oldValues); err != nil {
				t.Fatal(err)
			}
			f.oldValues = oldValues
			if err := os.Chown(f.dataParent, 0, 0); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(f.dataParent, 0o755); err != nil {
				t.Fatal(err)
			}
			f.newValues = filepath.Join(f.dataParent, "home-alice", ".config", "s5n", "values.yaml")
		}, nil},
	}
	for _, st := range steps {
		for _, action := range actions {
			for _, v := range variants {
				if v.noSettings && strings.HasPrefix(action, "edit-") {
					continue
				}
				if v.backOnly && !st.back {
					continue
				}
				if v.sameFile {
					allowed := action == "again" || (st.back && action == "edit-again")
					if !allowed {
						continue
					}
				}
				t.Run(st.name+"/"+action+"/"+v.name, func(t *testing.T) {
					f := newMoveFixture(t)
					v.setup(t, f)
					f.unitFiles = Files{Grant: f.oldGrant, Values: f.oldValues}
					if st.back {
						res, err := f.move()
						if err != nil || !res.Moved {
							t.Fatalf("setup move = %+v, %v", res, err)
						}
						f.calls = nil
						if v.afterMove != nil {
							v.afterMove(t, f)
						}
					}
					f.stopAt(st.step)
					var err error
					if st.back {
						_, err = f.moveBack()
					} else {
						_, err = f.move()
					}
					moveStopAfter = nil
					if !errors.Is(err, errStopped) {
						t.Fatalf("stopped at step %d: err = %v, want the stop", st.step, err)
					}
					activeGrant, activeValues := f.newGrant, f.newValues
					if f.exists(f.oldGrant) {
						activeGrant, activeValues = f.oldGrant, f.oldValues
					}
					if got := TranslatePath(f.unitFiles.Grant); got != activeGrant {
						t.Fatalf("after stop at step %d the unit grant translates to %q, want %q (unit has %q)", st.step, got, activeGrant, f.unitFiles.Grant)
					}
					if got := TranslatePath(f.unitFiles.Values); got != activeValues {
						t.Fatalf("after stop at step %d the unit values translate to %q, want %q (unit has %q)", st.step, got, activeValues, f.unitFiles.Values)
					}
					truth := moveTruth
					if strings.HasPrefix(action, "edit-") {
						truth = f.editInUse(t)
					}
					again := strings.HasSuffix(action, "-again") || action == "again"
					var res MoveResult
					switch {
					case st.back && again:
						res, err = f.moveBack()
					case st.back && !again:
						res, err = f.move()
					case !st.back && again:
						res, err = f.move()
					default:
						res, err = f.moveBack()
					}
					if err != nil || !res.Moved {
						t.Fatalf("after stop %s: res = %+v, err = %v", action, res, err)
					}
					wantMoved := (!st.back && again) || (st.back && !again)
					f.checkFinished(t, wantMoved, truth)
				})
			}
		}
	}
}

func TestMoveWithMissingSettings(t *testing.T) {
	f := newMoveFixture(t)
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	res, err := f.move()
	if err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	if f.exists(f.newValues) {
		t.Fatal("Move created a settings file for a box that had none")
	}
	if !f.exists(f.newGrant) || f.exists(f.oldGrant) || f.exists(f.oldValues) {
		t.Fatalf("grants/settings in the wrong place after Move")
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.HadValues || rec.ValuesSHA256 != "" || rec.NewValues != f.newValues || rec.UID != f.uid || rec.GID != f.gid {
		t.Fatalf("record = %+v", rec)
	}
	if info, err := os.Stat(f.recordPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode = %v, %v, want 0600", info, err)
	}
	res, err = f.moveBack()
	if err != nil || !res.Moved {
		t.Fatalf("MoveBack = %+v, %v", res, err)
	}
	if f.exists(f.oldValues) || f.exists(f.newValues) || f.exists(f.newGrant) || f.exists(f.recordPath) || !f.exists(f.oldGrant) {
		t.Fatalf("files left behind after MoveBack with no settings")
	}
	if len(f.calls) != 2 || f.calls[1] != (Files{f.oldGrant, f.oldValues}) {
		t.Fatalf("unit calls = %v, want old paths last", f.calls)
	}
}

func TestMoveRecordsTheCopiedSettings(t *testing.T) {
	f := newMoveFixture(t)
	res, err := f.move()
	if err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	want := MoveRecord{
		OldGrant:     f.oldGrant,
		NewGrant:     f.newGrant,
		OldValues:    f.oldValues,
		NewValues:    f.newValues,
		UID:          f.uid,
		GID:          f.gid,
		ValuesSHA256: sha256Hex([]byte(moveTruth)),
		HadValues:    true,
		OldMode:      0o640,
	}
	if !reflect.DeepEqual(*rec, want) {
		t.Fatalf("record = %+v, want %+v", *rec, want)
	}
}

func TestMoveBackRestoresTheRecordedMode(t *testing.T) {
	t.Run("old file", func(t *testing.T) {
		f := newMoveFixture(t)
		if err := os.Chmod(f.oldValues, 0o640); err != nil {
			t.Fatal(err)
		}
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		if err := os.Chmod(f.newValues, 0o604); err != nil {
			t.Fatal(err)
		}
		if res, err := f.moveBack(); err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		info, err := os.Stat(f.oldValues)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o640 {
			t.Fatalf("restored mode = %v, want the old file's 0640", info.Mode().Perm())
		}
	})
	t.Run("no old file", func(t *testing.T) {
		f := newMoveFixture(t)
		if err := os.Remove(f.oldValues); err != nil {
			t.Fatal(err)
		}
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		f.mkdirNewParent(t)
		ownedWrite(t, f.newValues, moveTruth, f.uid, f.gid)
		if err := os.Chmod(f.newValues, 0o644); err != nil {
			t.Fatal(err)
		}
		if res, err := f.moveBack(); err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		info, err := os.Stat(f.oldValues)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("restored mode = %v, want 0600", info.Mode().Perm())
		}
	})
}

func TestMoveRefusalsLeaveEverything(t *testing.T) {
	cases := []struct {
		name   string
		change func(f *moveFixture)
		call   func(f *moveFixture) (MoveResult, error)
		want   MoveReason
	}{
		{"login root", func(f *moveFixture) {
			f.rewriteGrant(t, strings.Replace(mustRead(t, f.oldGrant), "login: alice", "login: root", 1))
		}, (*moveFixture).move, ReasonNoLogin},
		{"no login", func(f *moveFixture) {
			f.rewriteGrant(t, strings.Replace(mustRead(t, f.oldGrant), "login: alice\n", "", 1))
		}, (*moveFixture).move, ReasonNoLogin},
		{"no puid", func(f *moveFixture) {
			f.rewriteGrant(t, strings.Replace(mustRead(t, f.oldGrant), "  puid: "+fmt.Sprint(f.uid)+"\n", "", 1))
		}, (*moveFixture).move, ReasonNoPUID},
		{"another grant", func(f *moveFixture) {}, func(f *moveFixture) (MoveResult, error) {
			return Move(MoveOptions{GrantPath: filepath.Join(f.base, "other.yaml"), ValuesPath: f.oldValues, Unit: f.unit})
		}, ReasonGrantNotRoot},
		{"home not writable", func(f *moveFixture) {
			cfg := filepath.Join(f.home, ".config")
			if err := os.Chmod(cfg, 0o555); err != nil {
				t.Fatal(err)
			}
			f.t.Cleanup(func() { _ = os.Chmod(cfg, 0o755) })
		}, (*moveFixture).move, ReasonHomeUnwritable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFixture(t)
			tc.change(f)
			res, err := tc.call(f)
			if err != nil {
				t.Fatalf("refusal returned error: %v", err)
			}
			if res.Moved || res.Reason != tc.want {
				t.Fatalf("result = %+v, want reason %q", res, tc.want)
			}
			if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) {
				t.Fatalf("a refusal moved or recorded something")
			}
			if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
				t.Fatalf("old settings changed: %q, %v", got, err)
			}
			if len(f.calls) != 0 {
				t.Fatalf("unit was called: %v", f.calls)
			}
		})
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMoveWithNoAccountUsesTheDataFolder(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("no account moves old settings from a root-only folder: needs root")
	}
	f := newMoveFixture(t)
	if err := os.WriteFile(f.passwd, []byte("nobody:x:65534:65534:Nobody:/nonexistent:/usr/sbin/nologin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(f.base, "root-old", ".config", "box")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldValues := filepath.Join(oldDir, "values.yaml")
	if err := os.WriteFile(oldValues, []byte(moveTruth), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(oldValues, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	f.oldValues = oldValues
	res, err := f.move()
	if err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	want := filepath.Join(f.dataParent, "home-alice", ".config", "s5n", "values.yaml")
	if res.Files.Values != want {
		t.Fatalf("new values = %q, want %q", res.Files.Values, want)
	}
	if got, err := os.ReadFile(want); err != nil || string(got) != moveTruth {
		t.Fatalf("settings at %s = %q, %v", want, got, err)
	}
	if info, err := os.Stat(want); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("settings mode = %v, %v, want 0640", info, err)
	}
	if f.exists(f.newValues) || f.exists(f.oldValues) {
		t.Fatalf("settings in an unexpected place")
	}
	res, err = f.moveBack()
	if err != nil || !res.Moved {
		t.Fatalf("MoveBack = %+v, %v", res, err)
	}
	if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
		t.Fatalf("old settings after MoveBack = %q, %v", got, err)
	}
	if info, err := os.Stat(f.oldValues); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("old settings mode after MoveBack = %v, %v, want 0640", info, err)
	}
	if f.exists(want) || f.exists(filepath.Dir(want)) || f.exists(f.recordPath) || f.exists(f.newGrant) || !f.exists(f.oldGrant) {
		t.Fatalf("files left behind after MoveBack")
	}
}

//nolint:gocognit // one test walks the table of cases
func TestMoveStopsAtAnExistingNewSettingsFile(t *testing.T) {
	t.Run("different", func(t *testing.T) {
		f := newMoveFixture(t)
		f.mkdirNewParent(t)
		ownedWrite(t, f.newValues, "global:\n  tz: Elsewhere\n", f.uid, f.gid)
		res, err := f.move()
		if err != nil {
			t.Fatalf("Move = %v", err)
		}
		if res.Moved || res.Reason != ReasonNewPathTaken || res.Files.Values != f.newValues {
			t.Fatalf("Move = %+v, want ReasonNewPathTaken naming %s", res, f.newValues)
		}
		if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) || len(f.calls) != 0 {
			t.Fatal("Move changed the grants, record or unit")
		}
		if got, err := os.ReadFile(f.newValues); err != nil || string(got) != "global:\n  tz: Elsewhere\n" {
			t.Fatalf("new settings changed: %q, %v", got, err)
		}
	})
	t.Run("a symlink", func(t *testing.T) {
		f := newMoveFixture(t)
		f.mkdirNewParent(t)
		secret := f.rootSecret(t)
		if err := os.Symlink(secret, f.newValues); err != nil {
			t.Fatal(err)
		}
		res, err := f.move()
		if err != nil {
			t.Fatalf("Move = %v", err)
		}
		if res.Moved || res.Reason != ReasonNewPathTaken || res.Files.Values != f.newValues {
			t.Fatalf("Move = %+v, want ReasonNewPathTaken naming %s", res, f.newValues)
		}
		if !isSymlink(f.newValues) {
			t.Fatal("the symlink is gone")
		}
		if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) {
			t.Fatal("Move changed the grants or record")
		}
	})
	t.Run("the same", func(t *testing.T) {
		f := newMoveFixture(t)
		f.mkdirNewParent(t)
		ownedWrite(t, f.newValues, moveTruth, f.uid, f.gid)
		res, err := f.move()
		if err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		f.checkFinished(t, true, moveTruth)
	})
	t.Run("two grants stay an error", func(t *testing.T) {
		f := newMoveFixture(t)
		if err := os.WriteFile(f.newGrant, []byte("login: alice\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if res, err := f.move(); err == nil || !strings.Contains(err.Error(), "both exist") {
			t.Fatalf("Move = %+v, %v, want the two-grant error", res, err)
		}
		if !f.exists(f.oldGrant) || f.exists(f.recordPath) || len(f.calls) != 0 {
			t.Fatal("Move changed files with two grants")
		}
	})
}

//nolint:gocognit // one test walks the table of cases
func TestOldSettingsEditedAfterTheCopy(t *testing.T) {
	t.Run("move leaves it", func(t *testing.T) {
		f := newMoveFixture(t)
		f.stopAt(4)
		if _, err := f.move(); !errors.Is(err, errStopped) {
			t.Fatalf("move = %v, want stop", err)
		}
		moveStopAfter = nil
		edited := moveTruth + "  edited: true\n"
		ownedWrite(t, f.oldValues, edited, f.uid, f.gid)
		res, err := f.move()
		if err != nil || !res.Moved {
			t.Fatalf("resumed Move = %+v, %v", res, err)
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != edited {
			t.Fatalf("edited old settings = %q, %v, want them left in place", got, err)
		}
		if got, err := os.ReadFile(f.newValues); err != nil || string(got) != moveTruth {
			t.Fatalf("new settings = %q, %v", got, err)
		}
	})
	t.Run("move back sets the old path aside", func(t *testing.T) {
		f := newMoveFixture(t)
		f.stopAt(4)
		if _, err := f.move(); !errors.Is(err, errStopped) {
			t.Fatalf("move = %v, want stop", err)
		}
		moveStopAfter = nil
		edited := moveTruth + "  edited: true\n"
		ownedWrite(t, f.oldValues, edited, f.uid, f.gid)
		res, err := f.moveBack()
		if err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		if want := f.oldValues + ".ignored"; res.SetAside != want {
			t.Fatalf("SetAside = %q, want %q", res.SetAside, want)
		}
		if got, err := os.ReadFile(res.SetAside); err != nil || string(got) != edited {
			t.Fatalf("aside file = %q, %v", got, err)
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
			t.Fatalf("old settings = %q, %v, want %q", got, err, moveTruth)
		}
		if f.exists(f.newGrant) || !f.exists(f.oldGrant) || f.exists(f.recordPath) || f.exists(f.newValues) {
			t.Fatal("files left behind after MoveBack")
		}
	})
	t.Run("new settings edited before rollback cleanup", func(t *testing.T) {
		f := newMoveFixture(t)
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		f.stopAt(3)
		if _, err := f.moveBack(); !errors.Is(err, errStopped) {
			t.Fatalf("move back = %v, want stop", err)
		}
		moveStopAfter = nil
		edited := moveTruth + "  edited: true\n"
		ownedWrite(t, f.newValues, edited, f.uid, f.gid)
		res, err := f.moveBack()
		if err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		if got, err := os.ReadFile(f.newValues); err != nil || string(got) != edited {
			t.Fatalf("edited new settings = %q, %v, want them left in place", got, err)
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
			t.Fatalf("old settings = %q, %v, want %q", got, err, moveTruth)
		}
		if f.exists(f.recordPath) || f.exists(f.newGrant) || !f.exists(f.oldGrant) {
			t.Fatal("MoveBack did not finish and remove the record")
		}
	})
}

//nolint:gocognit // one test walks the table of cases
func TestMoveBackSetsAsideAFileAtTheOldPath(t *testing.T) {
	t.Run("next name", func(t *testing.T) {
		f := newMoveFixture(t)
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		for _, suffix := range []string{".ignored", ".ignored-2"} {
			ownedWrite(t, f.oldValues+suffix, "taken\n", f.uid, f.gid)
		}
		ownedWrite(t, f.oldValues, "owner's file\n", f.uid, f.gid)
		res, err := f.moveBack()
		if err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		want := f.oldValues + ".ignored-3"
		if res.SetAside != want {
			t.Fatalf("SetAside = %q, want %q", res.SetAside, want)
		}
		if got, err := os.ReadFile(want); err != nil || string(got) != "owner's file\n" {
			t.Fatalf("aside file = %q, %v", got, err)
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
			t.Fatalf("old settings = %q, %v", got, err)
		}
		if f.exists(f.recordPath) || f.exists(f.newValues) || f.exists(f.newGrant) || !f.exists(f.oldGrant) {
			t.Fatal("files left behind after MoveBack")
		}
	})
	t.Run("root folder", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root")
		}
		f := newMoveFixture(t)
		oldDir := filepath.Join(f.base, "root-old")
		if err := os.Mkdir(oldDir, 0o755); err != nil {
			t.Fatal(err)
		}
		oldValues := filepath.Join(oldDir, "values.yaml")
		if err := os.WriteFile(oldValues, []byte(moveTruth), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.oldValues); err != nil {
			t.Fatal(err)
		}
		f.oldValues = oldValues
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		ownedWrite(t, f.oldValues, "owner's file\n", 0, 0)
		res, err := f.moveBack()
		if err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		want := f.oldValues + ".ignored"
		if res.SetAside != want {
			t.Fatalf("SetAside = %q, want %q", res.SetAside, want)
		}
		if got, err := os.ReadFile(want); err != nil || string(got) != "owner's file\n" {
			t.Fatalf("aside file = %q, %v", got, err)
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
			t.Fatalf("old settings = %q, %v", got, err)
		}
	})
	t.Run("unwritable folder stays an error", func(t *testing.T) {
		f := newMoveFixture(t)
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		dir := filepath.Dir(f.newValues)
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		if res, err := f.moveBack(); err == nil || res.Moved {
			t.Fatalf("MoveBack = %+v, %v, want an error", res, err)
		}
	})
}

//nolint:gocognit // one test walks the table of cases
func TestHostileOwnerDuringMoveAndMoveBack(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	f := newMoveFixture(t)
	rootOnly := filepath.Join(f.base, "root-only")
	if err := os.Mkdir(rootOnly, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(rootOnly, "secret")
	if err := os.WriteFile(secret, []byte("root's secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.mkdirNewParent(t)
	if err := os.Symlink(secret, f.newValues); err != nil {
		t.Fatal(err)
	}
	if res, err := f.move(); err != nil || res.Moved || res.Reason != ReasonNewPathTaken || res.Files.Values != f.newValues {
		t.Fatalf("Move = %+v, %v, want ReasonNewPathTaken naming %s", res, err, f.newValues)
	}
	if got, err := os.ReadFile(secret); err != nil || string(got) != "root's secret" {
		t.Fatalf("root's target changed: %q, %v", got, err)
	}
	if info, err := os.Lstat(f.newValues); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("the link is gone: %v, %v", info, err)
	}
	if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) {
		t.Fatal("Move changed files after refusing the link")
	}
	t.Run("a pipe", func(t *testing.T) {
		f := newMoveFixture(t)
		target := f.rootSecret(t)
		f.mkdirNewParent(t)
		if err := unix.Mkfifo(f.newValues, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(f.newValues, f.uid, f.gid); err != nil {
			t.Fatal(err)
		}
		if res, err := f.move(); err != nil || res.Moved || res.Reason != ReasonNewPathTaken || res.Files.Values != f.newValues {
			t.Fatalf("Move = %+v, %v, want ReasonNewPathTaken naming %s", res, err, f.newValues)
		}
		if info, err := os.Lstat(f.newValues); err != nil || info.Mode()&fs.ModeNamedPipe == 0 {
			t.Fatalf("the pipe is gone: %v, %v", info, err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "root's secret" {
			t.Fatalf("root's target changed: %q, %v", got, err)
		}
	})
	t.Run("a folder", func(t *testing.T) {
		f := newMoveFixture(t)
		target := f.rootSecret(t)
		f.mkdirNewParent(t)
		ownedMkdir(t, f.newValues, 0o700, f.uid, f.gid)
		if res, err := f.move(); err != nil || res.Moved || res.Reason != ReasonNewPathTaken || res.Files.Values != f.newValues {
			t.Fatalf("Move = %+v, %v, want ReasonNewPathTaken naming %s", res, err, f.newValues)
		}
		if info, err := os.Lstat(f.newValues); err != nil || !info.IsDir() {
			t.Fatalf("the folder is gone: %v, %v", info, err)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "root's secret" {
			t.Fatalf("root's target changed: %q, %v", got, err)
		}
	})
	t.Run("a hard link", func(t *testing.T) {
		f := newMoveFixture(t)
		target := f.rootSecret(t)
		f.mkdirNewParent(t)
		if err := os.Link(target, f.newValues); err != nil {
			t.Fatal(err)
		}
		if res, err := f.move(); err != nil || res.Moved || res.Reason != ReasonNewPathTaken || res.Files.Values != f.newValues {
			t.Fatalf("Move = %+v, %v, want ReasonNewPathTaken naming %s", res, err, f.newValues)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "root's secret" {
			t.Fatalf("root's target changed: %q, %v", got, err)
		}
	})
	t.Run("move back refuses a symlink at the new settings", func(t *testing.T) {
		f := newMoveFixture(t)
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		target := f.rootSecret(t)
		if err := os.Remove(f.newValues); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, f.newValues); err != nil {
			t.Fatal(err)
		}
		if _, err := f.moveBack(); err == nil {
			t.Fatal("MoveBack deleted or wrote through a symlink")
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "root's secret" {
			t.Fatalf("root's target changed: %q, %v", got, err)
		}
		if !f.exists(f.newGrant) || f.exists(f.oldGrant) || !f.exists(f.recordPath) {
			t.Fatal("MoveBack changed files after refusing the link")
		}
		if _, err := os.Stat(f.newValues); err != nil || !isSymlink(f.newValues) {
			t.Fatalf("the link is gone: %v", err)
		}
	})
	t.Run("move back refuses a hard link at the old settings", func(t *testing.T) {
		f := newMoveFixture(t)
		if res, err := f.move(); err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		target := f.rootSecret(t)
		if err := os.Link(target, f.oldValues); err != nil {
			t.Fatal(err)
		}
		res, err := f.moveBack()
		if err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		if want := f.oldValues + ".ignored"; res.SetAside != want {
			t.Fatalf("SetAside = %q, want %q", res.SetAside, want)
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "root's secret" {
			t.Fatalf("root's target changed: %q, %v", got, err)
		}
		if info, err := os.Lstat(res.SetAside); err != nil {
			t.Fatalf("the hard link is gone: %v", err)
		} else if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Nlink != 2 {
			t.Fatalf("hard link count = %v, want 2", st)
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
			t.Fatalf("old settings = %q, %v, want %q", got, err, moveTruth)
		}
	})
	t.Run("a symlinked config folder", func(t *testing.T) {
		f := newMoveFixture(t)
		ownedWrite(t, filepath.Join(f.base, "outside-values.yaml"), moveTruth, 0, 0)
		if err := os.RemoveAll(filepath.Join(f.home, ".config")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Dir(filepath.Join(f.base, "outside-values.yaml")), filepath.Join(f.home, ".config")); err != nil {
			t.Fatal(err)
		}
		res, err := f.move()
		if err != nil {
			t.Fatalf("Move returned an error instead of a reason: %v", err)
		}
		if res.Moved || res.Reason == "" {
			t.Fatalf("Move = %+v, want a refusal reason", res)
		}
		if got, err := os.ReadFile(filepath.Join(f.base, "outside-values.yaml")); err != nil || string(got) != moveTruth {
			t.Fatalf("target changed: %q, %v", got, err)
		}
	})
}

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

func (f *moveFixture) rootSecret(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(f.base, "root-only")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "secret")
	if err := os.WriteFile(target, []byte("root's secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	return target
}

//nolint:gocognit // one test walks the table of cases
func TestMoveBackAfterGrantIsBackLeavesUnreadableNewSettings(t *testing.T) {
	replace := map[string]func(t *testing.T, f *moveFixture){
		"a pipe": func(t *testing.T, f *moveFixture) {
			if err := os.Remove(f.newValues); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(f.newValues, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a folder": func(t *testing.T, f *moveFixture) {
			if err := os.Remove(f.newValues); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(f.newValues, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"another owner's file": func(t *testing.T, f *moveFixture) {
			if os.Geteuid() != 0 {
				t.Skip("needs root")
			}
			ownedWrite(t, f.newValues, "someone else\n", 4312, 4313)
		},
	}
	for name, put := range replace {
		t.Run(name, func(t *testing.T) {
			f := newMoveFixture(t)
			if res, err := f.move(); err != nil || !res.Moved {
				t.Fatalf("Move = %+v, %v", res, err)
			}
			f.stopAt(3)
			if _, err := f.moveBack(); !errors.Is(err, errStopped) {
				t.Fatalf("move back = %v, want stop after the rename", err)
			}
			moveStopAfter = nil
			put(t, f)
			res, err := f.moveBack()
			if err != nil || !res.Moved {
				t.Fatalf("MoveBack with the grant already back = %+v, %v", res, err)
			}
			if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
				t.Fatalf("old settings = %q, %v, want %q", got, err, moveTruth)
			}
			if f.exists(f.recordPath) || f.exists(f.newGrant) || !f.exists(f.oldGrant) {
				t.Fatal("MoveBack left the record or moved the grant")
			}
			if _, err := os.Lstat(f.newValues); err != nil {
				t.Fatalf("the unreadable new settings were removed: %v", err)
			}
		})
	}
}

func TestMoveBackBeforeGrantIsBackRefusesUnreadableNewSettings(t *testing.T) {
	for _, name := range []string{"a pipe", "a folder"} {
		t.Run(name, func(t *testing.T) {
			f := newMoveFixture(t)
			if res, err := f.move(); err != nil || !res.Moved {
				t.Fatalf("Move = %+v, %v", res, err)
			}
			if err := os.Remove(f.newValues); err != nil {
				t.Fatal(err)
			}
			if name == "a pipe" {
				if err := unix.Mkfifo(f.newValues, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(f.newValues, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := f.moveBack(); err == nil {
				t.Fatal("MoveBack did not stop on unreadable new settings")
			} else if !strings.Contains(strings.ToLower(err.Error()), "move the file away") {
				t.Fatalf("MoveBack error does not say to move the file away: %v", err)
			}
			if !f.exists(f.newGrant) || f.exists(f.oldGrant) || !f.exists(f.recordPath) {
				t.Fatal("MoveBack changed grants or record before refusing")
			}
		})
	}
}

func TestMoveBackWithNoRecordDoesNothing(t *testing.T) {
	f := newMoveFixture(t)
	if err := os.Remove(f.oldGrant); err != nil {
		t.Fatal(err)
	}
	res, err := f.moveBack()
	if err != nil || res.Moved {
		t.Fatalf("MoveBack = %+v, %v, want no work and no error", res, err)
	}
	if f.exists(f.newGrant) || f.exists(f.recordPath) || len(f.calls) != 0 {
		t.Fatalf("MoveBack acted with no root grant and no record: calls=%v", f.calls)
	}
	if !f.exists(f.oldValues) {
		t.Fatalf("MoveBack removed the settings")
	}
}

func TestMoveWithAnotherGrantAfterMoveDoesNothing(t *testing.T) {
	f := newMoveFixture(t)
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	calls := len(f.calls)
	other := filepath.Join(f.grantDir, "bob.yaml")
	res, err := Move(MoveOptions{GrantPath: other, ValuesPath: f.newValues, Unit: f.unit})
	if err != nil {
		t.Fatalf("Move with another grant = %v", err)
	}
	if res.Moved || res.Reason != ReasonGrantNotRoot {
		t.Fatalf("Move with another grant = %+v, want ReasonGrantNotRoot", res)
	}
	if len(f.calls) != calls {
		t.Fatalf("Move with another grant called unit: %v", f.calls)
	}
	if !f.exists(f.newGrant) || f.exists(f.oldGrant) || !f.exists(f.newValues) || f.exists(f.oldValues) {
		t.Fatalf("Move with another grant changed the moved files")
	}
}

func TestMoveRecordsOtherValues(t *testing.T) {
	f := newMoveFixture(t)
	f.otherValues = []string{
		filepath.Join(f.base, "root", ".config", "box", "values.yaml"),
		filepath.Join(f.home, ".config", "old-box", "values.yaml"),
	}
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rec.OtherValues, f.otherValues) {
		t.Fatalf("record OtherValues = %v, want %v", rec.OtherValues, f.otherValues)
	}
	for _, other := range f.otherValues {
		if got := TranslatePath(other); got != f.newValues {
			t.Fatalf("TranslatePath(%s) = %q, want %q", other, got, f.newValues)
		}
	}
	if res, err := f.moveBack(); err != nil || !res.Moved {
		t.Fatalf("MoveBack = %+v, %v", res, err)
	}
	for _, other := range f.otherValues {
		if got := TranslatePath(other); got != other {
			t.Fatalf("TranslatePath(%s) after MoveBack = %q, want it unchanged", other, got)
		}
	}
}

func TestMoveAfterOldSettingsDeletedRemovesStaleCopy(t *testing.T) {
	f := newMoveFixture(t)
	f.stopAt(2)
	if _, err := f.move(); !errors.Is(err, errStopped) {
		t.Fatalf("Move = %v, want stop", err)
	}
	moveStopAfter = nil
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	res, err := f.move()
	if err != nil || !res.Moved {
		t.Fatalf("Move after deleting old settings = %+v, %v", res, err)
	}
	if f.exists(f.newValues) {
		t.Fatalf("the stale copy at %s came back to life", f.newValues)
	}
	if !f.exists(f.newGrant) || f.exists(f.oldGrant) || f.exists(f.recordPath) == false {
		t.Fatalf("grant or record in the wrong state")
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.HadValues || rec.ValuesSHA256 != "" {
		t.Fatalf("record = %+v, want no settings recorded", rec)
	}
}

func TestOldSettingsOutsideHomeRequiresRootOnlyFolder(t *testing.T) {
	t.Run("writable folder refused", func(t *testing.T) {
		f := newMoveFixture(t)
		outDir := filepath.Join(f.base, "outside")
		ownedMkdir(t, outDir, 0o755, f.uid, f.gid)
		outside := filepath.Join(outDir, "values.yaml")
		ownedWrite(t, outside, moveTruth, f.uid, f.gid)
		res, err := Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: outside, Unit: f.unit})
		if err != nil {
			t.Fatalf("Move = %v", err)
		}
		if res.Moved || res.Reason != ReasonSettingsUnreadable {
			t.Fatalf("Move = %+v, want ReasonSettingsUnreadable", res)
		}
		if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) || len(f.calls) != 0 {
			t.Fatalf("a refusal moved or recorded something")
		}
		if got, err := os.ReadFile(outside); err != nil || string(got) != moveTruth {
			t.Fatalf("outside settings changed: %q, %v", got, err)
		}
	})
	t.Run("root-only folder allowed", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root")
		}
		f := newMoveFixture(t)
		outDir := filepath.Join(f.base, "root-outside")
		ownedMkdir(t, outDir, 0o755, 0, 0)
		outside := filepath.Join(outDir, "values.yaml")
		ownedWrite(t, outside, moveTruth, 0, 0)
		res, err := Move(MoveOptions{GrantPath: f.oldGrant, ValuesPath: outside, Unit: f.unit})
		if err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		if got, err := os.ReadFile(f.newValues); err != nil || string(got) != moveTruth {
			t.Fatalf("new settings = %q, %v", got, err)
		}
		if f.exists(outside) {
			t.Fatalf("old outside settings left behind")
		}
		if res, err := f.moveBack(); err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		if got, err := os.ReadFile(outside); err != nil || string(got) != moveTruth {
			t.Fatalf("restored outside settings = %q, %v", got, err)
		}
		if f.exists(f.newValues) || f.exists(f.recordPath) {
			t.Fatalf("files left behind after MoveBack")
		}
	})
}

//nolint:gocognit // one test walks the table of cases
func TestRootOwnedSettingsInOwnerHome(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	t.Run("root-owned 0644 file moves", func(t *testing.T) {
		f := newMoveFixture(t)
		if err := os.Chown(f.oldValues, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(f.oldValues, 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := f.move()
		if err != nil || !res.Moved {
			t.Fatalf("Move = %+v, %v", res, err)
		}
		if got, err := os.ReadFile(f.newValues); err != nil || string(got) != moveTruth {
			t.Fatalf("new settings = %q, %v", got, err)
		}
		if f.exists(f.oldValues) {
			t.Fatalf("old settings left behind")
		}
		if res, err := f.moveBack(); err != nil || !res.Moved {
			t.Fatalf("MoveBack = %+v, %v", res, err)
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
			t.Fatalf("old settings after MoveBack = %q, %v", got, err)
		}
	})
	t.Run("root-owned folder refuses", func(t *testing.T) {
		f := newMoveFixture(t)
		dir := filepath.Dir(f.oldValues)
		if err := os.Chown(dir, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		res, err := f.move()
		if err != nil {
			t.Fatalf("Move = %v", err)
		}
		if res.Moved || res.Reason != ReasonSettingsUnreadable {
			t.Fatalf("Move = %+v, want ReasonSettingsUnreadable", res)
		}
		if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) || len(f.calls) != 0 {
			t.Fatalf("a refusal moved or recorded something")
		}
		if got, err := os.ReadFile(f.oldValues); err != nil || string(got) != moveTruth {
			t.Fatalf("old settings changed: %q, %v", got, err)
		}
	})
	t.Run("root-owned 0600 file refuses", func(t *testing.T) {
		f := newMoveFixture(t)
		if err := os.Chown(f.oldValues, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(f.oldValues, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := f.move()
		if err != nil {
			t.Fatalf("Move = %v", err)
		}
		if res.Moved || res.Reason != ReasonSettingsUnreadable {
			t.Fatalf("Move = %+v, want ReasonSettingsUnreadable", res)
		}
		if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) || len(f.calls) != 0 {
			t.Fatalf("a refusal moved or recorded something")
		}
	})
}

//nolint:gocognit // one test walks the table of cases
func TestNoAccountDataFolderMustBeKeptByRootOrOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	cases := []struct {
		name       string
		set        func(t *testing.T, f *moveFixture)
		wantReason MoveReason
		wantFolder func(f *moveFixture) string
	}{
		{"world writable", func(t *testing.T, f *moveFixture) {
			if err := os.Chmod(f.dataParent, 0o777); err != nil {
				t.Fatal(err)
			}
		}, ReasonFolderShared, func(f *moveFixture) string { return f.dataParent }},
		{"group writable", func(t *testing.T, f *moveFixture) {
			if err := os.Chmod(f.dataParent, 0o775); err != nil {
				t.Fatal(err)
			}
		}, ReasonFolderShared, func(f *moveFixture) string { return f.dataParent }},
		{"sticky", func(t *testing.T, f *moveFixture) {
			if err := os.Chmod(f.dataParent, os.ModeSticky|0o777); err != nil {
				t.Fatal(err)
			}
		}, ReasonHomeUnwritable, func(f *moveFixture) string { return filepath.Join(f.dataParent, "home-alice", ".config", "s5n") }},
		{"sticky without write", func(t *testing.T, f *moveFixture) {
			if err := os.Chmod(f.dataParent, os.ModeSticky|0o755); err != nil {
				t.Fatal(err)
			}
		}, ReasonHomeUnwritable, func(f *moveFixture) string { return filepath.Join(f.dataParent, "home-alice", ".config", "s5n") }},
		{"ancestor writable", func(t *testing.T, f *moveFixture) {
			if err := os.Chmod(f.base, 0o775); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(f.base, 0o755) })
		}, ReasonFolderShared, func(f *moveFixture) string { return f.base }},
		{"another owner", func(t *testing.T, f *moveFixture) {
			if err := os.Chown(f.dataParent, 4312, 4313); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(f.dataParent, 0o755); err != nil {
				t.Fatal(err)
			}
		}, ReasonHomeUnwritable, func(f *moveFixture) string { return filepath.Join(f.dataParent, "home-alice", ".config", "s5n") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFixture(t)
			if err := os.WriteFile(f.passwd, []byte("nobody:x:65534:65534:Nobody:/nonexistent:/usr/sbin/nologin\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(f.dataParent, 0, 0); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(f.dataParent, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(f.oldValues); err != nil {
				t.Fatal(err)
			}
			tc.set(t, f)
			res, err := f.move()
			if err != nil {
				t.Fatalf("Move = %v", err)
			}
			if res.Moved || res.Reason != tc.wantReason {
				t.Fatalf("Move = %+v, want reason %s", res, tc.wantReason)
			}
			if want := tc.wantFolder(f); res.Folder != want {
				t.Fatalf("Move folder = %q, want %q", res.Folder, want)
			}
			if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) || len(f.calls) != 0 {
				t.Fatal("a refusal moved or recorded something")
			}
		})
	}
}

func TestMoveWithNoAccountAndRootFolder(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	f := newMoveFixture(t)
	if err := os.WriteFile(f.passwd, []byte("nobody:x:65534:65534:Nobody:/nonexistent:/usr/sbin/nologin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(f.base, "root-old", ".config", "box")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldValues := filepath.Join(oldDir, "values.yaml")
	if err := os.WriteFile(oldValues, []byte(moveTruth), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(oldValues, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	f.oldValues = oldValues
	if err := os.Chown(f.dataParent, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.dataParent, 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := f.move()
	if err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	folder := filepath.Join(f.dataParent, "home-alice")
	newValues := filepath.Join(folder, ".config", "s5n", "values.yaml")
	if res.Files.Values != newValues {
		t.Fatalf("new values = %q, want %q", res.Files.Values, newValues)
	}
	dirInfo, err := os.Stat(folder)
	if err != nil {
		t.Fatal(err)
	}
	dst := dirInfo.Sys().(*syscall.Stat_t)
	if int(dst.Uid) != f.uid || int(dst.Gid) != f.gid || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("home = %d:%d %v, want %d:%d 0700", dst.Uid, dst.Gid, dirInfo.Mode(), f.uid, f.gid)
	}
	info, err := os.Stat(newValues)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if int(st.Uid) != f.uid || int(st.Gid) != f.gid || info.Mode().Perm() != 0o640 {
		t.Fatalf("new settings = %d:%d %v, want %d:%d 0640", st.Uid, st.Gid, info.Mode(), f.uid, f.gid)
	}
	if mode, err := StatFile(newValues); err != nil || mode.Perm() != 0o640 {
		t.Fatalf("StatFile = %v, %v, want 0640", mode, err)
	}
	if data, _, err := ReadFile(newValues); err != nil || string(data) != moveTruth {
		t.Fatalf("ReadFile = %q, %v", data, err)
	}
	rec, err := readRecord()
	if err != nil {
		t.Fatal(err)
	}
	if rec.NewValues != newValues {
		t.Fatalf("record NewValues = %q, want %q", rec.NewValues, newValues)
	}
	if f.exists(oldValues) {
		t.Fatalf("old settings left behind")
	}
	res, err = f.moveBack()
	if err != nil || !res.Moved {
		t.Fatalf("MoveBack = %+v, %v", res, err)
	}
	if got, err := os.ReadFile(oldValues); err != nil || string(got) != moveTruth {
		t.Fatalf("old settings after MoveBack = %q, %v", got, err)
	}
	if f.exists(newValues) || f.exists(folder) || f.exists(f.recordPath) || f.exists(f.newGrant) || !f.exists(f.oldGrant) {
		t.Fatalf("files left behind after MoveBack")
	}
}

//nolint:gocognit // one test walks the table of cases
func TestMoveWithNoAccountRefusesABadS5NFolder(t *testing.T) {
	t.Run("a file named s5n", func(t *testing.T) {
		f := newMoveFixture(t)
		if err := os.WriteFile(f.passwd, []byte("nobody:x:65534:65534:Nobody:/nonexistent:/usr/sbin/nologin\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.oldValues); err != nil {
			t.Fatal(err)
		}
		bad := filepath.Join(f.dataParent, "home-alice")
		if err := os.WriteFile(bad, []byte("not a folder"), 0o640); err != nil {
			t.Fatal(err)
		}
		res, err := f.move()
		if err != nil {
			t.Fatalf("Move = %v", err)
		}
		if res.Moved || res.Reason != ReasonHomeUnwritable {
			t.Fatalf("Move = %+v, want ReasonHomeUnwritable", res)
		}
		if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) {
			t.Fatalf("a refusal moved or recorded something")
		}
	})
	t.Run("a folder owned by another user", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root")
		}
		f := newMoveFixture(t)
		if err := os.WriteFile(f.passwd, []byte("nobody:x:65534:65534:Nobody:/nonexistent:/usr/sbin/nologin\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		oldDir := filepath.Join(f.base, "root-old")
		if err := os.MkdirAll(oldDir, 0o755); err != nil {
			t.Fatal(err)
		}
		oldValues := filepath.Join(oldDir, "values.yaml")
		if err := os.WriteFile(oldValues, []byte(moveTruth), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(oldValues, 0, 0); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.oldValues); err != nil {
			t.Fatal(err)
		}
		f.oldValues = oldValues
		if err := os.Chown(f.dataParent, 0, 0); err != nil {
			t.Fatal(err)
		}
		bad := filepath.Join(f.dataParent, "home-alice")
		if err := os.Mkdir(bad, 0o700); err != nil {
			t.Fatal(err)
		}
		res, err := f.move()
		if err != nil {
			t.Fatalf("Move = %v", err)
		}
		if res.Moved || res.Reason != ReasonHomeUnwritable {
			t.Fatalf("Move = %+v, want ReasonHomeUnwritable", res)
		}
		if !f.exists(f.oldGrant) || f.exists(f.newGrant) || f.exists(f.recordPath) {
			t.Fatalf("a refusal moved or recorded something")
		}
	})
}

func TestFirstSettingsAfterAMoveWithNoAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	f := newMoveFixture(t)
	if err := os.WriteFile(f.passwd, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(f.dataParent, 0, 0); err != nil {
		t.Fatal(err)
	}
	f.oldValues = filepath.Join(f.base, "none", "values.yaml")
	res, err := f.move()
	if err != nil || !res.Moved {
		t.Fatalf("Move = %+v, %v", res, err)
	}
	if err := WriteFile(res.Files.Values, []byte(moveTruth), 0o600); err != nil {
		t.Fatalf("the first settings after the move: %v", err)
	}
	if data, _, err := ReadFile(res.Files.Values); err != nil || string(data) != moveTruth {
		t.Fatalf("ReadFile = %q, %v", data, err)
	}
}

func TestMoveResultCarriesRowFacts(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	f := newMoveFixture(t)
	if err := os.WriteFile(f.passwd, []byte("nobody:x:65534:65534:Nobody:/nonexistent:/usr/sbin/nologin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.oldValues); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(f.dataParent, 0, 0); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(f.dataParent, "home-alice")
	if err := os.Mkdir(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(bad, 4312, 4313); err != nil {
		t.Fatal(err)
	}
	res, err := f.move()
	if err != nil {
		t.Fatal(err)
	}
	if res.Reason != ReasonHomeUnwritable || res.UID != f.uid || res.Folder != filepath.Join(bad, ".config", "s5n") {
		t.Fatalf("Move = %+v, want ReasonHomeUnwritable with uid %d and folder %s", res, f.uid, bad)
	}
}

func TestOwnerOldValues(t *testing.T) {
	f := newMoveFixture(t)
	if got := OwnerOldValues(f.oldGrant); got != f.oldValues {
		t.Fatalf("OwnerOldValues = %q, want %q", got, f.oldValues)
	}
	if got := OwnerOldValues(filepath.Join(f.base, "missing.yaml")); got != "" {
		t.Fatalf("OwnerOldValues of a missing grant = %q, want empty", got)
	}
}

func TestAnOwnerCannotStopLaterUpdatesFromTheOldPath(t *testing.T) {
	f := newMoveFixture(t)
	if _, err := f.move(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.oldValues, 0o755); err != nil {
		t.Fatal(err)
	}
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("Move with a folder at the old path = %+v, %v", res, err)
	}
	if res, err := f.move(); err != nil || res.Files.Values != f.newValues {
		t.Fatalf("Move = %+v, %v, want the new settings", res, err)
	}
}
