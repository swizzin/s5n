package qbtpreset

// files_test.go is Local over a real tree: the conf box rewrites, the backups beside it,
// and the links a seedbox's user can plant in a tree root writes.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/qbtconf"
)

// host lays out the config root, the grant and the values file a box has.
type host struct {
	local     *Local
	dir       string
	root      string
	conf      string
	grant     string
	values    string
	configDir string
}

func newHost(t *testing.T) *host {
	t.Helper()
	dir := t.TempDir()
	h := &host{
		local:     &Local{},
		dir:       dir,
		root:      filepath.Join(dir, "config"),
		grant:     filepath.Join(dir, "grant.yaml"),
		values:    filepath.Join(dir, "values.yaml"),
		configDir: filepath.Join(dir, "config", "qbittorrent"),
	}
	h.conf = filepath.Join(h.configDir, "qBittorrent", "qBittorrent.conf")
	for _, sub := range []string{filepath.Join(h.configDir, "qBittorrent"), filepath.Join(dir, "data")} {
		if err := os.MkdirAll(sub, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	write(t, h.conf, baseConf, 0o640)
	write(t, h.grant, "allow: [all]\nnamespace: alice\ngateway:\n  host: box.example.com\nstorage:\n  data:\n    path: "+filepath.Join(dir, "data")+"\n  config:\n    path: "+h.root+"\n", 0o600)
	write(t, h.values, "apps:\n  qbittorrent:\n    enabled: true\n    preset: \"\"\n", 0o600)
	return h
}

func write(t *testing.T, path, content string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func (h *host) backupDir() string {
	return filepath.Join(h.root, ".box", "presets", "20261202T150405Z")
}

//nolint:gocognit // one test walks the whole round trip, in the order the run takes it
func TestLocalRoundTrip(t *testing.T) {
	h := newHost(t)
	sb, err := h.local.Load(h.grant, h.values)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if sb.ConfigRoot != h.root || sb.Dir != h.configDir || sb.Namespace != "alice" {
		t.Fatalf("seedbox = %+v, want the grant's root and the app's one directory", sb)
	}
	if !sb.Enabled || sb.Preset != "" {
		t.Fatalf("seedbox = %+v, want the app on and no preset", sb)
	}
	conf, err := h.local.ReadConf()
	if err != nil {
		t.Fatalf("ReadConf: %v", err)
	}
	if string(conf.Data) != baseConf || conf.Mode != 0o640 {
		t.Fatalf("conf = %q (mode %o), want the file and its mode", conf.Data, conf.Mode)
	}
	if err := h.local.Prepare(h.backupDir()); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if info, err := os.Stat(h.backupDir()); err != nil || !info.IsDir() {
		t.Fatalf("the backup directory was not made: %v", err)
	}
	if err := h.local.Backup(h.backupDir(), conf.Data, Undo{Values: ""}); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	backupFile := filepath.Join(h.backupDir(), "qBittorrent.conf")
	if info, err := os.Stat(backupFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup = %v (mode %v), want 0600", err, info)
	}
	out, changes, err := qbtconf.Overwrite(conf.Data, "light", qbtconf.Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) == 0 {
		t.Fatal("light changed nothing")
	}
	if err := h.local.WriteConf(conf, out); err != nil {
		t.Fatalf("WriteConf: %v", err)
	}
	after, err := h.local.ReadConf()
	if err != nil {
		t.Fatal(err)
	}
	if string(after.Data) != string(out) {
		t.Fatalf("the conf holds other bytes:\n%s", after.Data)
	}
	if after.Mode != conf.Mode {
		t.Fatalf("mode = %o, want %o", after.Mode, conf.Mode)
	}
	if _, err := h.local.WritePreset("light"); err != nil {
		t.Fatalf("WritePreset: %v", err)
	}
	values, err := os.ReadFile(h.values)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(values), "light") {
		t.Fatalf("the values file does not name the preset:\n%s", values)
	}
	backups, err := h.local.Backups()
	if err != nil {
		t.Fatalf("Backups: %v", err)
	}
	if len(backups) != 1 || backups[0].Dir != h.backupDir() || string(backups[0].Conf) != baseConf {
		t.Fatalf("backups = %+v, want the one this run wrote", backups)
	}
	if backups[0].Undone || backups[0].Values != "" {
		t.Fatalf("backup record = %+v, want not undone and no preset", backups[0])
	}
	if err := h.local.MarkUndone(backups[0]); err != nil {
		t.Fatalf("MarkUndone: %v", err)
	}
	again, err := h.local.Backups()
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 1 || !again[0].Undone {
		t.Fatalf("backups = %+v, want the one marked undone", again)
	}
}

// The conf, its directory and .box are all names a user could turn into a link; each is a
// refusal, before anything is stopped.
//
//nolint:gocognit // three links, each with the tree it needs to plant
func TestLocalRefusesLinksInTheConfigRoot(t *testing.T) {
	t.Run("conf", func(t *testing.T) {
		h := newHost(t)
		elsewhere := filepath.Join(t.TempDir(), "other.conf")
		write(t, elsewhere, "[BitTorrent]\n", 0o600)
		if err := os.Remove(h.conf); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, h.conf); err != nil {
			t.Fatal(err)
		}
		if _, err := h.local.Load(h.grant, h.values); err != nil {
			t.Fatal(err)
		}
		if _, err := h.local.ReadConf(); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("err = %v, want the link refused", err)
		}
	})
	t.Run("conf directory", func(t *testing.T) {
		h := newHost(t)
		elsewhere := filepath.Join(t.TempDir(), "qbittorrent")
		if err := os.MkdirAll(filepath.Join(elsewhere, "qBittorrent"), 0o750); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(elsewhere, "qBittorrent", "qBittorrent.conf"), baseConf, 0o600)
		if err := os.RemoveAll(h.configDir); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, h.configDir); err != nil {
			t.Fatal(err)
		}
		if _, err := h.local.Load(h.grant, h.values); err != nil {
			t.Fatal(err)
		}
		if _, err := h.local.ReadConf(); err == nil || !strings.Contains(err.Error(), "qbittorrent") {
			t.Fatalf("err = %v, want the link refused", err)
		}
	})
	t.Run(".box", func(t *testing.T) {
		h := newHost(t)
		if _, err := h.local.Load(h.grant, h.values); err != nil {
			t.Fatal(err)
		}
		elsewhere := t.TempDir()
		if err := os.Symlink(elsewhere, filepath.Join(h.root, ".box")); err != nil {
			t.Fatal(err)
		}
		if err := h.local.Prepare(h.backupDir()); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("err = %v, want the link refused", err)
		}
		if _, err := h.local.Backups(); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("err = %v, want the link refused on reading too", err)
		}
		entries, err := os.ReadDir(elsewhere)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("box wrote through the link: %v", entries)
		}
	})
}

// An atomic host makes /srv a link to /var/srv: a config root under one is the tree box
// installed, so a preset reads and writes it.
func TestLocalWorksUnderALinkedParent(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(filepath.Join(real, "config", "qbittorrent", "qBittorrent"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "data"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "srv")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "srv", "config")
	grant := filepath.Join(dir, "grant.yaml")
	values := filepath.Join(dir, "values.yaml")
	conf := filepath.Join(root, "qbittorrent", "qBittorrent", "qBittorrent.conf")
	write(t, conf, baseConf, 0o640)
	body := fmt.Sprintf("allow: [all]\nglobal:\n  puid: %d\nnamespace: alice\ngateway:\n  host: box.example.com\nstorage:\n  data:\n    path: %s\n  config:\n    path: %s\n",
		os.Geteuid(), filepath.Join(dir, "data"), root)
	write(t, grant, body, 0o600)
	write(t, values, "apps:\n  qbittorrent:\n    enabled: true\n", 0o600)

	local := &Local{}
	if _, err := local.Load(grant, values); err != nil {
		t.Fatalf("Load: %v", err)
	}
	got, err := local.ReadConf()
	if err != nil {
		t.Fatalf("ReadConf: %v", err)
	}
	if string(got.Data) != baseConf {
		t.Fatalf("ReadConf = %q, want the conf under the link", got.Data)
	}
	backup := filepath.Join(root, ".box", "presets", "20261202T150405Z")
	if err := local.Prepare(backup); err != nil {
		t.Fatalf("Prepare under a linked directory: %v", err)
	}
	if err := local.Backup(backup, got.Data, Undo{}); err != nil {
		t.Fatalf("Backup under a linked directory: %v", err)
	}
	if err := local.WriteConf(got, append(append([]byte(nil), got.Data...), '\n')); err != nil {
		t.Fatalf("WriteConf under a linked directory: %v", err)
	}
	if written, err := os.ReadFile(filepath.Join(real, "config", "qbittorrent", "qBittorrent", "qBittorrent.conf")); err != nil || string(written) != baseConf+"\n" {
		t.Fatalf("the conf where the link names it = %q, %v", written, err)
	}
	backups, err := local.Backups()
	if err != nil || len(backups) != 1 {
		t.Fatalf("Backups under a linked directory = %+v, %v; want the one the run wrote", backups, err)
	}
	if err := local.MarkUndone(backups[0]); err != nil {
		t.Fatalf("MarkUndone under a linked directory: %v", err)
	}
}

func TestLocalRefusesAMissingConf(t *testing.T) {
	h := newHost(t)
	if err := os.Remove(h.conf); err != nil {
		t.Fatal(err)
	}
	if _, err := h.local.Load(h.grant, h.values); err != nil {
		t.Fatal(err)
	}
	if _, err := h.local.ReadConf(); err == nil || !strings.Contains(err.Error(), "start qBittorrent once first") {
		t.Fatalf("err = %v, want the way to make the file", err)
	}
}

func TestLocalRefusesAnOversizeConf(t *testing.T) {
	h := newHost(t)
	write(t, h.conf, strings.Repeat("x", MaxConfSize+1), 0o600)
	if _, err := h.local.Load(h.grant, h.values); err != nil {
		t.Fatal(err)
	}
	if _, err := h.local.ReadConf(); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("err = %v, want the size refused", err)
	}
}

// A second undo goes one further back: the newest backup is marked undone, and the answer
// is the one before it.
func TestLocalBackupsLetASecondUndoGoFurtherBack(t *testing.T) {
	h := newHost(t)
	if _, err := h.local.Load(h.grant, h.values); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(h.root, ".box", "presets", "20261201T000000Z")
	second := filepath.Join(h.root, ".box", "presets", "20261201T010000Z")
	for _, dir := range []string{first, second} {
		if err := h.local.Prepare(dir); err != nil {
			t.Fatal(err)
		}
		if err := h.local.Backup(dir, []byte(baseConf), Undo{Values: "1g"}); err != nil {
			t.Fatal(err)
		}
	}
	backups, err := h.local.Backups()
	if err != nil {
		t.Fatal(err)
	}
	newest, ok := newestBackup(backups)
	if !ok || newest.Dir != second {
		t.Fatalf("newest = %+v, want %s", newest, second)
	}
	if err := h.local.MarkUndone(newest); err != nil {
		t.Fatal(err)
	}
	backups, err = h.local.Backups()
	if err != nil {
		t.Fatal(err)
	}
	newest, ok = newestBackup(backups)
	if !ok || newest.Dir != first {
		t.Fatalf("the second undo offers %+v, want %s", newest, first)
	}
}

// A values file the run created is removed again when the conf write failed, so the two
// files are as the run found them.
func TestLocalRestoresAValuesFileItCreated(t *testing.T) {
	h := newHost(t)
	if err := os.Remove(h.values); err != nil {
		t.Fatal(err)
	}
	if _, err := h.local.Load(h.grant, h.values); err != nil {
		t.Fatal(err)
	}
	before, err := h.local.WritePreset("light")
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 0 {
		t.Fatalf("before = %q, want nothing: the file did not exist", before)
	}
	if _, err := os.Stat(h.values); err != nil {
		t.Fatalf("the values file was not written: %v", err)
	}
	if err := h.local.RestoreValues(before); err != nil {
		t.Fatalf("RestoreValues: %v", err)
	}
	if _, err := os.Stat(h.values); !os.IsNotExist(err) {
		t.Fatalf("the values file is still there: %v", err)
	}
}

// The values file says whether the app is on; the grant never does.
func TestLocalReadsWhetherTheAppIsOnFromTheValues(t *testing.T) {
	h := newHost(t)
	if sb, err := h.local.Load(h.grant, h.values); err != nil || !sb.Enabled {
		t.Fatalf("Load = %+v, %v; want the app on", sb, err)
	}
	grant, err := os.ReadFile(h.grant)
	if err != nil {
		t.Fatal(err)
	}
	oldGrant := string(grant)
	write(t, h.grant, strings.Replace(oldGrant, "allow: [all]", "allow: [sonarr]", 1), 0o600)
	if sb, err := h.local.Load(h.grant, h.values); err != nil || !sb.Enabled {
		t.Fatalf("Load = %+v, %v; want the values switch to decide the app", sb, err)
	}
	write(t, h.values, "apps:\n  qbittorrent:\n    enabled: false\n    preset: \"\"\n", 0o600)
	if sb, err := h.local.Load(h.grant, h.values); err != nil || sb.Enabled {
		t.Fatalf("Load = %+v, %v; want the app off from the values", sb, err)
	}
}

// The seedbox's user can write the undo record, and its value goes into the values file.
func TestLocalRefusesAnUndoRecordNamingNoPreset(t *testing.T) {
	h := newHost(t)
	if _, err := h.local.Load(h.grant, h.values); err != nil {
		t.Fatal(err)
	}
	if err := h.local.Backup(h.backupDir(), []byte(baseConf), Undo{Values: "20g"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.local.Backups(); err == nil || !strings.Contains(err.Error(), "20g") {
		t.Fatalf("Backups = %v, want the record refused", err)
	}
}

// Putting the values file back keeps its bytes and its mode.
func TestLocalRestoresTheValuesFilesOwnMode(t *testing.T) {
	h := newHost(t)
	write(t, h.values, "# mine\napps:\n  qbittorrent:\n    preset: light\n", 0o600)
	if err := os.Chmod(h.values, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.local.Load(h.grant, h.values); err != nil {
		t.Fatal(err)
	}
	before, err := h.local.WritePreset("1g")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.local.RestoreValues(before); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(h.values)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(h.values)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(before) || info.Mode().Perm() != 0o644 {
		t.Fatalf("values = %v %q, want 0644 %q", info.Mode().Perm(), got, before)
	}
}

// A preset that is already in the values file is not written again.
func TestLocalLeavesAValuesFileThatAlreadySaysSo(t *testing.T) {
	h := newHost(t)
	if err := os.Remove(h.values); err != nil {
		t.Fatal(err)
	}
	if _, err := h.local.Load(h.grant, h.values); err != nil {
		t.Fatal(err)
	}
	if _, err := h.local.WritePreset(""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.values); !os.IsNotExist(err) {
		t.Fatalf("an unset preset wrote a values file: %v", err)
	}
}

// An old grant's apps.qbittorrent.enabled is not the app switch: values alone say
// whether the app is on, so a values file without it leaves the app off.
func TestLocalLeavesAnOldGrantAppSwitchOff(t *testing.T) {
	h := newHost(t)
	write(t, h.grant, fmt.Sprintf("apps:\n  qbittorrent:\n    enabled: true\nnamespace: alice\ngateway:\n  host: box.example.com\nstorage:\n  data:\n    path: %s\n  config:\n    path: %s\n", filepath.Join(h.dir, "data"), h.root), 0o600)
	write(t, h.values, "apps:\n  qbittorrent:\n    preset: \"\"\n", 0o600)
	sb, err := h.local.Load(h.grant, h.values)
	if err == nil && sb.Enabled {
		t.Fatalf("Load read the old grant's enabled: %+v", sb)
	}
}

// A preset refuses an old or no-allow grant before it reads its storage or rewrites
// either file, naming the grant key or missing allow.
func TestLocalRefusesOldAndNoAllowGrantsBeforeWriting(t *testing.T) {
	oldGrant := "namespace: alice\ngateway:\n  host: box.example.com\napps:\n  qbittorrent:\n    enabled: true\nstorage:\n  data:\n    path: /srv/data\n  config:\n    path: /srv/config\n"
	noAllow := "namespace: alice\ngateway:\n  host: box.example.com\nstorage:\n  data:\n    path: /srv/data\n  config:\n    path: /srv/config\n"
	values := "apps:\n  qbittorrent:\n    enabled: true\n    preset: \"\"\n"
	for _, tc := range []struct {
		name  string
		grant string
		want  string
	}{
		{"an old grant", oldGrant, "apps.qbittorrent.enabled"},
		{"no allow list", noAllow, "allow is missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			write(t, h.grant, tc.grant, 0o600)
			write(t, h.values, values, 0o600)
			_, err := h.local.Load(h.grant, h.values)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load = %v, want a refusal naming %q", err, tc.want)
			}
			gotGrant, _ := os.ReadFile(h.grant)
			gotValues, _ := os.ReadFile(h.values)
			if string(gotGrant) != tc.grant || string(gotValues) != values {
				t.Fatalf("Load rewrote the files")
			}
			local := &Local{grantPath: h.grant, valuesPath: h.values}
			if _, err := local.WritePreset("light"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("WritePreset = %v, want a refusal naming %q", err, tc.want)
			}
			gotGrant, _ = os.ReadFile(h.grant)
			gotValues, _ = os.ReadFile(h.values)
			if string(gotGrant) != tc.grant || string(gotValues) != values {
				t.Fatalf("WritePreset rewrote the files")
			}
		})
	}
}
