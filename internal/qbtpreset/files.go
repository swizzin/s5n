package qbtpreset

// files.go is the host half of a preset: the conf a run rewrites, the backups it keeps
// beside the config root, and the values file's one key. Everything under the config root
// goes through internal/safefs, because the seedbox's user owns that tree and box writes
// there as root: a link planted where box is about to write is the hole this closes.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/settingsdirs"
)

// confName is qBittorrent.conf inside the app's config directory: qBittorrent keeps its
// data in a directory named after itself.
const confName = "qBittorrent/qBittorrent.conf"

// MaxConfSize bounds the file a run holds in memory and writes back: a larger file is not
// a qBittorrent config, and rewriting it would be a guess.
const MaxConfSize = 4 << 20

// The modes box gives what it creates under the config root, as snapshot's tree does: the
// seedbox's own box reads the backups, so they are 0750/0600, not root's alone.
const (
	dirMode  fs.FileMode = 0o750
	fileMode fs.FileMode = 0o600
)

// presetPath is the values key a preset is chosen with.
const presetPath = "apps." + App + ".preset"

// Conf is qBittorrent's config file as the plan read it: the bytes, and the owner and mode
// the rewrite keeps.
type Conf struct {
	Path string
	Data []byte
	Mode fs.FileMode
	UID  int
	GID  int
}

// Undo is a backup's record: the values file's preset before the change, and whether an
// undo has already put it back.
type Undo struct {
	Values string `json:"values"`
	Undone bool   `json:"undone"`
}

// Backup is one recorded replacement of qBittorrent.conf.
type Backup struct {
	// Dir is the backup directory on the host.
	Dir string
	// Values is the values file's preset before that run; "" when it was unset.
	Values string
	// Conf is qBittorrent.conf as the run found it.
	Conf []byte
	// Undone says an undo already put this backup back.
	Undone bool
	// UndoCopy says this is the copy an undo made of the conf it replaced: history, never
	// a state --undo offers.
	UndoCopy bool
}

// Seedbox is what the two files say about the app.
type Seedbox struct {
	Namespace string
	// ConfigRoot is the grant's storage.config.path.
	ConfigRoot string
	// Dir is the app's config directory, the one instance's.
	Dir string
	// Preset is apps.qbittorrent.preset in the values file; "" when unset.
	Preset string
	// Enabled says the grant has the app on.
	Enabled bool
}

// Files is the seedbox's files as a preset reads and writes them.
type Files interface {
	// Load reads the grant and values, and names the app's config directory.
	Load(grantPath, valuesPath string) (Seedbox, error)
	// ReadConf reads qBittorrent.conf as it is now.
	ReadConf() (Conf, error)
	// Prepare makes the backup directory and proves the conf's directory takes a file:
	// a temp file created and removed beside the conf.
	Prepare(backupDir string) error
	// Backup writes the conf and its undo record into dir, whole or not at all.
	Backup(dir string, conf []byte, undo Undo) error
	// WriteConf replaces the conf with data, keeping conf's owner and mode.
	WriteConf(conf Conf, data []byte) error
	// WritePreset sets apps.qbittorrent.preset (the empty string unsets it) and answers
	// the values file's bytes before the write.
	WritePreset(preset string) (before []byte, err error)
	// RestoreValues puts back the bytes WritePreset replaced.
	RestoreValues(before []byte) error
	// Backups lists every backup, newest name first.
	Backups() ([]Backup, error)
	// MarkUndone records that b was put back, so a second undo goes one further back.
	MarkUndone(b Backup) error
}

// Local is Files over this host.
type Local struct {
	grantPath  string
	valuesPath string
	root       string
	dir        string
	// uid is who the config root belongs to: the grant's global.puid, or the user
	// this run is when box runs as one.
	uid int
}

// Load reads the seedbox's two files and settles where the app keeps its config. A second
// instance of the app is a refusal: a preset writes one conf.
func (l *Local) Load(grantPath, valuesPath string) (Seedbox, error) {
	sb, err := seedbox.Load(grantPath, valuesPath)
	if err != nil {
		return Seedbox{}, err
	}
	namespace, err := sb.Namespace()
	if err != nil {
		return Seedbox{}, err
	}
	root, err := configRoot(sb)
	if err != nil {
		return Seedbox{}, err
	}
	// A box from before the allowlist keeps `enabled` in the grant: the app's
	// switch is the values' where they name it, and the grant's where they do not.
	values := sb.Values.Map()
	enabled := appEnabled(values)
	if apps, ok := values["apps"].(map[string]any); !ok {
		enabled = grantEnabled(sb)
	} else if entry, ok := apps[App].(map[string]any); !ok {
		enabled = grantEnabled(sb)
	} else if _, ok := entry["enabled"]; !ok {
		enabled = grantEnabled(sb)
	}
	dirs := settingsdirs.SettingsDirs(root, []string{App}, values)
	switch len(dirs) {
	case 1:
	case 0:
		return Seedbox{}, fmt.Errorf("%s is off in your values: turn it on and run box apply first", App)
	default:
		return Seedbox{}, fmt.Errorf("%s runs %d config directories (%s), and a preset writes one qBittorrent.conf", App, len(dirs), strings.Join(dirs, ", "))
	}
	uid, _ := sb.Owner()
	if os.Geteuid() != 0 {
		// A user's run works in the tree it owns; only root needs the grant's answer.
		uid = os.Geteuid()
	}
	preset := lookupString(values, "apps", App, "preset")
	l.grantPath, l.valuesPath = grantPath, valuesPath
	l.root, l.dir, l.uid = root, dirs[0], uid
	return Seedbox{
		Namespace:  namespace,
		ConfigRoot: root,
		Dir:        dirs[0],
		Preset:     strings.TrimSpace(preset),
		Enabled:    enabled,
	}, nil
}

// grantEnabled is an app's old `apps.<app>.enabled`, for a grant written before
// the allowlist; the values hold it now, and the caller prefers them.
func grantEnabled(sb *seedbox.Seedbox) bool {
	apps, _ := sb.Grant.Map()["apps"].(map[string]any)
	entry, _ := apps[App].(map[string]any)
	on, _ := entry["enabled"].(bool)
	return on
}

// ReadConf reads the conf the app runs with.
func (l *Local) ReadConf() (Conf, error) {
	path := filepath.Join(l.dir, filepath.FromSlash(confName))
	tree, err := l.confTree()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Conf{}, missingConf(path)
		}
		return Conf{}, err
	}
	defer tree.Close()
	// O_NOFOLLOW refuses a link planted at the name after the check; O_NONBLOCK keeps a
	// fifo from holding the open.
	f, err := tree.Root().OpenFile(confName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Conf{}, missingConf(path)
	case errors.Is(err, syscall.ELOOP):
		return Conf{}, fmt.Errorf("%s is a symbolic link, and box rewrites the file itself, never a link's target: remove the link and start qBittorrent once", path)
	case err != nil:
		return Conf{}, tree.Err(confName, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Conf{}, fmt.Errorf("read %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return Conf{}, fmt.Errorf("%s is not a regular file, and a qBittorrent config is one", path)
	}
	if info.Size() > MaxConfSize {
		return Conf{}, tooLarge(path, info.Size())
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxConfSize+1))
	if err != nil {
		return Conf{}, fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) > MaxConfSize {
		return Conf{}, tooLarge(path, int64(len(data)))
	}
	uid, gid := statOwner(info)
	// Root copies these bytes to the seedbox's user, so a hard link to a file that user
	// does not own would hand its contents over.
	dirInfo, err := tree.Root().Stat("qBittorrent")
	if err != nil {
		return Conf{}, tree.Err("qBittorrent", err)
	}
	if dirUID, _ := statOwner(dirInfo); dirUID != uid {
		return Conf{}, fmt.Errorf("%s belongs to another user than the directory it is in: give it to that directory's owner first", path)
	}
	return Conf{Path: path, Data: data, Mode: info.Mode().Perm(), UID: uid, GID: gid}, nil
}

// Prepare is the file half of preflight: the backup directory is made now, and a temp file
// beside the conf proves the directory a rewrite renames into takes one.
func (l *Local) Prepare(backupDir string) error {
	name, err := l.backupName(backupDir)
	if err != nil {
		return err
	}
	tree, err := l.rootTree()
	if err != nil {
		return err
	}
	defer tree.Close()
	own, err := ownerOf(tree)
	if err != nil {
		return err
	}
	if err := makeDirs(tree, name, own); err != nil {
		return err
	}
	conf, err := l.confTree()
	if err != nil {
		return err
	}
	defer conf.Close()
	tmp, err := tempName()
	if err != nil {
		return err
	}
	tmpPath := filepath.Join(filepath.Dir(confName), tmp)
	f, err := conf.Root().OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return fmt.Errorf("write beside %s: %w", filepath.Join(l.dir, filepath.FromSlash(confName)), conf.Err(tmpPath, err))
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write beside qBittorrent.conf: %w", err)
	}
	if err := conf.Root().Remove(tmpPath); err != nil {
		return conf.Err(tmpPath, err)
	}
	return nil
}

// Backup writes the conf and its undo record into dir. The conf goes first, so a record
// never names a copy that is not there.
func (l *Local) Backup(dir string, conf []byte, undo Undo) error {
	name, err := l.backupName(dir)
	if err != nil {
		return err
	}
	tree, err := l.rootTree()
	if err != nil {
		return err
	}
	defer tree.Close()
	own, err := ownerOf(tree)
	if err != nil {
		return err
	}
	if err := makeDirs(tree, name, own); err != nil {
		return err
	}
	record := filepath.Join(name, undoName)
	if _, err := tree.Root().Lstat(record); err == nil {
		return fmt.Errorf("a preset backup is already in %s: run the command again in a second", tree.Path(name))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return tree.Err(record, err)
	}
	if err := writeAs(tree, filepath.Join(name, "qBittorrent.conf"), conf, own); err != nil {
		return err
	}
	data, err := json.MarshalIndent(undo, "", "  ")
	if err != nil {
		return err
	}
	return writeAs(tree, record, append(data, '\n'), own)
}

// WriteConf replaces the conf, keeping the owner and mode the plan read.
func (l *Local) WriteConf(conf Conf, data []byte) error {
	tree, err := l.confTree()
	if err != nil {
		return err
	}
	defer tree.Close()
	return atomicfile.WriteInAs(tree.Root(), confName, data, conf.Mode, conf.UID, conf.GID)
}

// WritePreset writes the values file's preset and answers the bytes it replaced: a failed
// conf write puts them back, so the two files never disagree.
func (l *Local) WritePreset(preset string) ([]byte, error) {
	sb, err := seedbox.Load(l.grantPath, l.valuesPath)
	if err != nil {
		return nil, err
	}
	before := append([]byte(nil), sb.Values.Src...)
	if now := lookupString(sb.Values.Map(), "apps", App, "preset"); now == preset {
		return before, nil
	}
	if err := sb.EditValues([]seedbox.Edit{{Path: presetPath, Value: preset}}, nil); err != nil {
		return nil, err
	}
	return before, nil
}

// RestoreValues puts the bytes WritePreset replaced back with the file's own mode, or
// removes a values file the run created.
func (l *Local) RestoreValues(before []byte) error {
	info, err := os.Stat(l.valuesPath)
	if errors.Is(err, fs.ErrNotExist) && len(before) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	if len(before) == 0 {
		return os.Remove(l.valuesPath) //nolint:forbidigo // box's values file, written by this run
	}
	return atomicfile.Write(l.valuesPath, before, info.Mode().Perm())
}

// Backups lists every backup under the config root, newest name first. A directory without
// an undo record is not a backup box took, so it is left out.
func (l *Local) Backups() ([]Backup, error) {
	tree, err := l.rootTree()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	base := filepath.Join(".box", "presets")
	for _, name := range []string{".box", base} {
		info, err := tree.Root().Lstat(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil
		case err != nil:
			return nil, tree.Err(name, err)
		case info.Mode()&fs.ModeSymlink != 0:
			return nil, linkRefusal(tree, name)
		case !info.IsDir():
			return nil, fmt.Errorf("%s is not a directory, and box keeps its backups in one", tree.Path(name))
		}
	}
	entries, err := fs.ReadDir(tree.Root().FS(), base)
	if err != nil {
		return nil, tree.Err(base, err)
	}
	var out []Backup
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := filepath.Join(base, entry.Name())
		record, err := readNoFollow(tree, filepath.Join(name, undoName))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var undo Undo
		if err := json.Unmarshal(record, &undo); err != nil {
			return nil, fmt.Errorf("%s: %w", tree.Path(filepath.Join(name, undoName)), err)
		}
		// The seedbox's user can write this record, and its value goes into the values
		// file.
		if undo.Values != "" {
			if err := qbtconf.ValidatePreset(undo.Values); err != nil {
				return nil, fmt.Errorf("%s: %w", tree.Path(filepath.Join(name, undoName)), err)
			}
		}
		conf, err := readNoFollow(tree, filepath.Join(name, "qBittorrent.conf"))
		if err != nil {
			return nil, err
		}
		out = append(out, Backup{
			Dir:      tree.Path(name),
			Values:   undo.Values,
			Conf:     conf,
			Undone:   undo.Undone,
			UndoCopy: strings.HasSuffix(entry.Name(), undoSuffix),
		})
	}
	sort.Slice(out, func(i, j int) bool { return filepath.Base(out[i].Dir) > filepath.Base(out[j].Dir) })
	return out, nil
}

// MarkUndone rewrites a backup's record, so the next undo goes one further back.
func (l *Local) MarkUndone(b Backup) error {
	name, err := l.backupName(b.Dir)
	if err != nil {
		return err
	}
	tree, err := l.rootTree()
	if err != nil {
		return err
	}
	defer tree.Close()
	own, err := ownerOf(tree)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(Undo{Values: b.Values, Undone: true}, "", "  ")
	if err != nil {
		return err
	}
	return writeAs(tree, filepath.Join(name, undoName), append(data, '\n'), own)
}

// rootTree opens the config root as an anchor the seedbox's user owns: the root's own
// name may not be a link, and a directory above it that is one is followed.
func (l *Local) rootTree() (*safefs.Tree, error) {
	anchor, err := safefs.OpenOwned(l.root, l.uid)
	if err != nil {
		return nil, err
	}
	tree, err := safefs.OpenSelf(anchor)
	if err != nil {
		anchor.Close()
		return nil, err
	}
	return tree, nil
}

// confTree opens the app's config directory, which refuses a link at the app's own
// directory, and proves its qBittorrent subdirectory is a real one: os.Root follows an
// in-tree link, and a link is how a user points box at another path.
func (l *Local) confTree() (*safefs.Tree, error) {
	tree, err := safefs.OpenAt(l.dir)
	if err != nil {
		return nil, err
	}
	info, err := tree.Root().Lstat("qBittorrent")
	switch {
	case err != nil:
		tree.Close()
		return nil, tree.Err("qBittorrent", err)
	case info.Mode()&fs.ModeSymlink != 0:
		tree.Close()
		return nil, linkRefusal(tree, "qBittorrent")
	case !info.IsDir():
		tree.Close()
		return nil, fmt.Errorf("%s is not a directory", tree.Path("qBittorrent"))
	}
	// The link check is named here so the refusal reads as a sentence: os.Root answers a
	// link that leaves it with its own "path escapes from parent".
	info, err = tree.Root().Lstat(confName)
	switch {
	case err == nil && info.Mode()&fs.ModeSymlink != 0:
		tree.Close()
		return nil, linkRefusal(tree, confName)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		tree.Close()
		return nil, tree.Err(confName, err)
	}
	return tree, nil
}

// backupName spells a backup directory as a name inside the config root, refusing one that
// is not under it: the host path came from the plan, and a refusal here reads better than
// the root's own a call later.
func (l *Local) backupName(dir string) (string, error) {
	rel, err := filepath.Rel(l.root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s is not a backup directory under %s", dir, l.root)
	}
	return filepath.ToSlash(rel), nil
}

// missingConf is a box whose app has never written its config: the app creates the file on
// its first start, and rewriting a file that is not there would seed settings for a build
// that may not be the one running.
func missingConf(path string) error {
	return fmt.Errorf("%s is not there yet: start qBittorrent once first, then run this again", path)
}

func tooLarge(path string, size int64) error {
	return fmt.Errorf("%s is %d bytes, more than the %d a qBittorrent config can be: box will not rewrite it", path, size, int64(MaxConfSize))
}

// configRoot is the grant's storage.config.path, whose child per instance is that
// instance's /config.
func configRoot(sb *seedbox.Seedbox) (string, error) {
	vols, err := sb.Storage()
	if err != nil {
		return "", err
	}
	for _, v := range vols {
		if v.Kind == "config" {
			return v.Path, nil
		}
	}
	return "", errors.New("the grant names no config volume, so there is no qBittorrent.conf to rewrite")
}

// appEnabled is the values' apps.qbittorrent.enabled: an app they do not name is off.
func appEnabled(values map[string]any) bool {
	entry, _ := values["apps"].(map[string]any)
	cfg, _ := entry[App].(map[string]any)
	on, _ := cfg["enabled"].(bool)
	return on
}

// lookupString walks a chain of mapping keys to the string at its end, "" when there is none.
func lookupString(values map[string]any, keys ...string) string {
	var cur any = values
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur, ok = m[key]
		if !ok {
			return ""
		}
	}
	s, _ := cur.(string)
	return s
}

// owner is who box hands what it creates under a config root.
type owner struct{ uid, gid int }

// ownerOf reads that owner from the tree itself: as root that is the config root's owner,
// the seedbox's user, and otherwise whoever box runs as. Nothing here guesses at a user of
// its own; root has no way to know a seedbox's ids except from what the seedbox owns.
func ownerOf(t *safefs.Tree) (owner, error) {
	if os.Geteuid() != 0 {
		return owner{uid: os.Geteuid(), gid: os.Getegid()}, nil
	}
	info, err := t.Root().Stat(".")
	if err != nil {
		return owner{}, fmt.Errorf("preset: %w", t.Err(".", err))
	}
	uid, gid := statOwner(info)
	if uid < 0 || gid < 0 {
		return owner{}, fmt.Errorf("%s: cannot read its owner, and the seedbox's own box has to read what box writes below it", t.Dir())
	}
	return owner{uid: uid, gid: gid}, nil
}

// give hands a name box created to the tree's owner; a run that is not root already created
// it as that user.
func (o owner) give(t *safefs.Tree, name string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	if err := t.Root().Lchown(name, o.uid, o.gid); err != nil {
		return t.Err(name, err)
	}
	return nil
}

// makeDirs creates dir and every missing parent inside the tree, dirMode, and hands each one
// it made to the tree's owner. A component already there is left as it is, but a link is a
// refusal: os.Root follows an in-tree link, and box writes the directory it opened.
func makeDirs(t *safefs.Tree, dir string, own owner) error {
	at := ""
	for _, seg := range strings.Split(filepath.ToSlash(dir), "/") {
		if at == "" {
			at = seg
		} else {
			at += "/" + seg
		}
		info, err := t.Root().Lstat(at)
		switch {
		case err == nil && info.Mode()&fs.ModeSymlink != 0:
			return linkRefusal(t, at)
		case err == nil:
			if !info.IsDir() {
				return fmt.Errorf("%s is not a directory, and box keeps its backup tree in directories", t.Path(at))
			}
			continue
		case !errors.Is(err, fs.ErrNotExist):
			return t.Err(at, err)
		}
		if err := t.Root().Mkdir(at, dirMode); err != nil {
			return t.Err(at, err)
		}
		if err := own.give(t, at); err != nil {
			return err
		}
	}
	return nil
}

// writeAs writes a file box owns inside a tree, 0600, and hands it to the tree's owner.
func writeAs(t *safefs.Tree, name string, data []byte, own owner) error {
	return atomicfile.WriteInAs(t.Root(), name, data, fileMode, own.uid, own.gid)
}

// readNoFollow reads a file inside a tree, refusing a link at the name: box reads the copy
// it wrote, never what someone pointed there.
func readNoFollow(t *safefs.Tree, name string) ([]byte, error) {
	f, err := t.Root().OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, t.Err(name, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxConfSize+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", t.Path(name), err)
	}
	if len(data) > MaxConfSize {
		return nil, tooLarge(t.Path(name), int64(len(data)))
	}
	return data, nil
}

// linkRefusal names a link box will not write through.
func linkRefusal(t *safefs.Tree, name string) error {
	return fmt.Errorf("%s is a symbolic link, and box writes the tree it opened, never a link's target: remove the link and run the command again", t.Path(name))
}

// tempName is a name nothing else uses, for the file preflight creates and removes.
func tempName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return ".box-preset-" + hex.EncodeToString(b[:]), nil
}

// statOwner is a file's uid and gid, or -1 where the system cannot say.
func statOwner(info fs.FileInfo) (uid, gid int) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), int(st.Gid)
	}
	return -1, -1
}
