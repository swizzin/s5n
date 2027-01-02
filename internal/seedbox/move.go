package seedbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/homelink"
	"github.com/swizzin/s5n/internal/safefs"
)

type MoveReason string

const (
	ReasonGrantNotRoot       MoveReason = "grant_not_root"
	ReasonNoLogin            MoveReason = "no_login"
	ReasonNoPUID             MoveReason = "no_puid"
	ReasonHomeUnwritable     MoveReason = "home_unwritable"
	ReasonSettingsUnreadable MoveReason = "settings_unreadable"
	ReasonNewPathTaken       MoveReason = "new_path_taken"
	ReasonFolderShared       MoveReason = "folder_shared"
)

type MoveResult struct {
	Moved        bool
	Reason       MoveReason
	Files        Files
	SetAside     string
	UID          int
	GID          int
	Folder       string
	FolderInHome bool
	Path         string
	LoginRoot    bool
}

func reasonResult(reason MoveReason, login string, uid, gid int, folder, path string) MoveResult {
	res := MoveResult{Reason: reason, UID: uid, GID: gid, Folder: folder, Path: path}
	if reason == ReasonNoLogin && login == "root" {
		res.LoginRoot = true
	}
	if reason == ReasonNewPathTaken {
		res.Files = Files{Values: path}
	}
	return res
}

func targetFolder(target ownerTarget) string {
	if target.anchor == "" {
		return ""
	}
	return filepath.Join(target.anchor, filepath.Dir(target.rel))
}

type MoveOptions struct {
	GrantPath   string
	ValuesPath  string
	UnitValues  string
	OtherValues []string
	Unit        func(grant, values string) error
}

var moveStopAfter func(step int) error

func stopMove(step int) error {
	if moveStopAfter != nil {
		return moveStopAfter(step)
	}
	return nil
}

func oldGrantPath() string {
	return filepath.Join(grantDir, "root.yaml")
}

func sameGrantPath(a, b string) bool {
	return a != "" && b != "" && filepath.Clean(a) == filepath.Clean(b)
}

func fileExists(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func syncDirPath(path string) {
	if d, err := os.Open(path); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

func renameRootGrant(from, to string) error {
	if err := os.Rename(from, to); err != nil { //nolint:forbidigo // the grant lives in root's /etc/s5n/seedboxes
		return err
	}
	syncDirPath(filepath.Dir(from))
	return nil
}

func writeRootSettings(path string, data []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:forbidigo // settings outside the owner's home are root's own
		return err
	}
	return atomicfile.Write(path, data, mode)
}

func removeRootSettings(path string) error {
	if err := os.Remove(path); err != nil { //nolint:forbidigo // settings outside the owner's home are root's own
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	syncDirPath(filepath.Dir(path))
	return nil
}

func deleteMoveRecord() error {
	if err := os.Remove(moveRecordPath); err != nil { //nolint:forbidigo // the move record lives in root's /etc/s5n
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	syncDirPath(filepath.Dir(moveRecordPath))
	return nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func grantValue(m map[string]any, keys ...string) (any, bool) {
	var cur any = m
	for _, k := range keys {
		next, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = next[k]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func validLogin(name string) bool {
	if name == "" || name != strings.TrimSpace(name) || name == "root" {
		return false
	}
	if name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return false
	}
	return true
}

func checkOldRootPath(path string) error {
	if err := safefs.RootsAlone(filepath.Join(existingFolder(path), "values.yaml")); err != nil {
		return fmt.Errorf("others can write to the folder of the old settings, %s. Move the file to a folder only root can change", path)
	}
	return nil
}

func readOldSettings(rec *MoveRecord) ([]byte, bool, error) {
	if rec.OldValues == "" {
		return nil, false, nil
	}
	target, owner, err := oldSettingsTarget(rec)
	if err != nil {
		return nil, false, err
	}
	var data []byte
	if owner {
		data, _, err = homelink.Read(target.anchor, target.rel, target.uid, target.gid, maxDoc)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		return data, true, nil
	}
	if err := checkOldRootPath(rec.OldValues); err != nil {
		return nil, false, err
	}
	data, _, err = safefs.ReadFile(rec.OldValues, maxDoc)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func writeOldSettings(rec *MoveRecord, data []byte, mode fs.FileMode) error {
	target, owner, err := oldSettingsTarget(rec)
	if err != nil {
		return err
	}
	if owner {
		return homelink.Write(target.anchor, target.rel, data, mode, target.uid, target.gid)
	}
	if err := checkOldRootPath(rec.OldValues); err != nil {
		return err
	}
	return writeRootSettings(rec.OldValues, data, mode)
}

func removeOldSettings(rec *MoveRecord) error {
	target, owner, err := oldSettingsTarget(rec)
	if err != nil {
		return err
	}
	if owner {
		if err := homelink.Remove(target.anchor, target.rel, target.uid, target.gid); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := checkOldRootPath(rec.OldValues); err != nil {
		return err
	}
	return removeRootSettings(rec.OldValues)
}

func readTargetSettings(target ownerTarget, uid, gid int) ([]byte, bool, error) {
	data, _, err := homelink.Read(target.anchor, target.rel, uid, gid, maxDoc)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func writeTargetSettings(target ownerTarget, uid, gid int, data []byte, mode fs.FileMode) error {
	return homelink.Write(target.anchor, target.rel, data, mode, uid, gid)
}

func removeTargetSettings(target ownerTarget, uid, gid int) error {
	if err := homelink.Remove(target.anchor, target.rel, uid, gid); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func readNewSettings(rec *MoveRecord) ([]byte, bool, error) {
	target, err := newSettingsTarget(rec)
	if err != nil {
		return nil, false, err
	}
	data, exists, err := readTargetSettings(target, rec.UID, rec.GID)
	if err != nil {
		return nil, false, fmt.Errorf("%s cannot be read as settings. Move the file away: %w", rec.NewValues, err)
	}
	return data, exists, nil
}

func removeNewSettingsIfRecorded(rec *MoveRecord) error {
	if SameFile(rec.NewValues, rec.OldValues) {
		return nil
	}
	data, exists, err := readNewSettings(rec)
	if err != nil {
		return nil
	}
	if !exists {
		return nil
	}
	allowed := rec.ValuesSHA256 != "" && sha256Hex(data) == rec.ValuesSHA256
	if !allowed {
		oldData, oldExists, oldErr := readOldSettings(rec)
		allowed = oldErr == nil && oldExists && bytes.Equal(oldData, data)
	}
	if !allowed {
		return nil
	}
	target, err := newSettingsTarget(rec)
	if err != nil {
		return err
	}
	return removeTargetSettings(target, rec.UID, rec.GID)
}

func isParentError(err error, finalPath string) bool {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return filepath.Clean(pe.Path) != filepath.Clean(finalPath)
	}
	return false
}

func cleanupMoved(rec *MoveRecord) error {
	if rec.OldValues == "" || rec.ValuesSHA256 == "" {
		return nil
	}
	if SameFile(rec.OldValues, rec.NewValues) {
		return nil
	}
	data, exists, err := readOldSettings(rec)
	if err != nil || !exists || sha256Hex(data) != rec.ValuesSHA256 {
		return nil
	}
	return removeOldSettings(rec)
}

func settingsMissingError(path string) error {
	return fmt.Errorf("no settings file at %s. Restore it, or create an empty one to use the defaults", path)
}

func requireSettingsPresent(rec *MoveRecord) error {
	if !settingsShouldExist(rec) {
		return nil
	}
	_, exists, err := readNewSettings(rec)
	if err != nil {
		return err
	}
	if !exists {
		return settingsMissingError(rec.NewValues)
	}
	return nil
}

func settingsRestoreError(rec *MoveRecord, cause error) error {
	return fmt.Errorf("can't put the settings back at %s. Make %s a folder uid %d can write to: %w",
		rec.OldValues, filepath.Dir(rec.OldValues), rec.UID, cause)
}

func oldSettingsWritable(rec *MoveRecord) error {
	target, owner, err := oldSettingsTarget(rec)
	if err != nil {
		return err
	}
	if owner {
		return homelink.Writable(target.anchor, target.rel, target.uid, target.gid)
	}
	if err := checkOldRootPath(rec.OldValues); err != nil {
		return err
	}
	folder := existingFolder(rec.OldValues)
	info, err := os.Stat(folder)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return &fs.PathError{Op: "open", Path: folder, Err: syscall.ENOTDIR}
	}
	return nil
}

func restorableOldPath(path, home string, hasHome bool, uid, gid int) bool {
	if path == "" {
		return false
	}
	if target, owner := oldMoveTarget(path, home, hasHome, uid, gid); owner {
		return homelink.Writable(target.anchor, target.rel, uid, gid) == nil
	}
	return checkOldRootPath(path) == nil
}

func chooseOldValues(opts MoveOptions, oldGrant, newPath, home string, hasHome bool, uid, gid int) (path string, ok bool) {
	refused := ""
	for _, c := range []string{opts.UnitValues, opts.ValuesPath, OwnerOldValues(oldGrant)} {
		if c == "" || SameFile(c, newPath) {
			continue
		}
		if restorableOldPath(c, home, hasHome, uid, gid) {
			return c, true
		}
		if refused == "" {
			refused = c
		}
	}
	return refused, refused == ""
}

func unrestorableResult(reason MoveReason, login, path, home string, hasHome bool, uid, gid int) MoveResult {
	folder := ""
	if path != "" {
		folder = filepath.Dir(path)
	}
	res := reasonResult(reason, login, uid, gid, folder, "")
	if reason != ReasonSettingsUnreadable || path == "" {
		return res
	}
	if _, owner := oldMoveTarget(path, home, hasHome, uid, gid); owner {
		res.FolderInHome = true
	} else if shared, ok := safefs.SharedWithOthers(existingFolder(path), uid); ok {
		res.Reason = ReasonFolderShared
		res.Folder = shared
	}
	return res
}

func removeNewValuesFolder(rec *MoveRecord) {
	folder := filepath.Dir(rec.NewValues)
	if filepath.Base(folder) != "s5n" {
		return
	}
	folders := []string{folder}
	config := filepath.Dir(folder)
	home := filepath.Dir(config)
	login := strings.TrimSuffix(filepath.Base(rec.NewGrant), ".yaml")
	if account, ok, err := homeForUID(rec.UID); err == nil && filepath.Base(home) == "home-"+login && (!ok || !SameFile(account, home)) {
		folders = append(folders, config, home)
	}
	for _, folder := range folders {
		if !removeEmptyFolder(folder, rec.UID) {
			break
		}
	}
}

func removeEmptyFolder(folder string, uid int) bool {
	parent, base := filepath.Split(folder)
	anchor, err := safefs.OpenAnchor(filepath.Clean(parent))
	if err != nil {
		return false
	}
	defer anchor.Close()
	info, err := anchor.Root().Lstat(base)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !info.IsDir() {
		return false
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != uid {
		return false
	}
	if err := anchor.Root().Remove(base); err != nil {
		return false
	}
	syncDirPath(filepath.Clean(parent))
	return true
}

func finishMoveBack(rec *MoveRecord, unit func(grant, values string) error, setAside string) (MoveResult, error) {
	if err := unit(rec.OldGrant, rec.OldValues); err != nil {
		return MoveResult{}, err
	}
	if err := stopMove(4); err != nil {
		return MoveResult{}, err
	}
	if err := removeNewSettingsIfRecorded(rec); err != nil {
		return MoveResult{}, err
	}
	removeNewValuesFolder(rec)
	if err := stopMove(5); err != nil {
		return MoveResult{}, err
	}
	if err := deleteMoveRecord(); err != nil {
		return MoveResult{}, err
	}
	return MoveResult{Moved: true, Files: Files{Grant: rec.OldGrant, Values: rec.OldValues}, SetAside: setAside}, nil
}

func moveContinue(opts MoveOptions) (MoveResult, error) {
	rec, err := readRecord()
	if errors.Is(err, fs.ErrNotExist) {
		return MoveResult{Reason: ReasonGrantNotRoot}, nil
	}
	if err != nil {
		return MoveResult{}, err
	}
	if !sameGrantPath(opts.GrantPath, rec.OldGrant) && !sameGrantPath(opts.GrantPath, rec.NewGrant) {
		return MoveResult{Reason: ReasonGrantNotRoot}, nil
	}
	newExists, err := fileExists(rec.NewGrant)
	if err != nil {
		return MoveResult{}, err
	}
	if !newExists {
		return MoveResult{}, fmt.Errorf("no grant at %s, where box moved it. Restore it from a backup", rec.NewGrant)
	}
	if err := opts.Unit(rec.NewGrant, rec.NewValues); err != nil {
		return MoveResult{}, err
	}
	if err := stopMove(4); err != nil {
		return MoveResult{}, err
	}
	_ = cleanupMoved(rec)
	if !rec.HadValues {
		if _, exists, err := readNewSettings(rec); err == nil && exists {
			if err := noteSettingsWritten(rec.NewValues); err != nil {
				return MoveResult{}, err
			}
		}
	}
	if err := stopMove(5); err != nil {
		return MoveResult{}, err
	}
	return MoveResult{Moved: true, Files: Files{Grant: rec.NewGrant, Values: rec.NewValues}, UID: rec.UID, GID: rec.GID}, nil
}

func readMoveGrant(oldGrant string) (login string, puid, pgid int, dataPath string, reason MoveReason, err error) {
	doc, err := loadDoc(oldGrant, true, false)
	if err != nil {
		return "", 0, 0, "", "", err
	}
	login, _ = doc.data["login"].(string)
	if !validLogin(login) {
		return login, 0, 0, "", ReasonNoLogin, nil
	}
	sb := &Seedbox{Grant: doc}
	puid, ok := sb.Owner()
	if !ok || puid <= 0 {
		return "", 0, 0, "", ReasonNoPUID, nil
	}
	pgid, ok = sb.Group()
	if !ok || pgid <= 0 {
		return "", 0, 0, "", ReasonNoPUID, nil
	}
	raw, _ := grantValue(doc.data, "storage", "data", "path")
	dataPath, _ = raw.(string)
	return login, puid, pgid, strings.TrimSpace(dataPath), "", nil
}

func moveTarget(puid, pgid int, login, home string, hasHome bool, dataPath string) (ownerTarget, MoveReason) {
	if hasHome && filepath.IsAbs(home) {
		return ownerTarget{puid, pgid, home, filepath.Join(".config", "s5n", "values.yaml")}, ""
	}
	if dataPath == "" || !filepath.IsAbs(dataPath) {
		return ownerTarget{}, ReasonHomeUnwritable
	}
	folder := filepath.Dir(dataPath)
	return ownerTarget{puid, pgid, folder, filepath.Join("home-"+login, ".config", "s5n", "values.yaml")}, ""
}

func prepareNoAccountFolder(folder string, uid, gid int, login string) (MoveReason, string, error) {
	if err := safefs.OwnedAlone(folder, uid); err != nil {
		if shared, ok := safefs.SharedWithOthers(folder, uid); ok {
			return ReasonFolderShared, shared, nil
		}
		return ReasonHomeUnwritable, "", nil
	}
	name := "home-" + login
	rel := filepath.Join(name, ".config", "s5n", "values.yaml")
	rootOnly := safefs.RootsAlone(filepath.Join(folder, name)) == nil
	anchor, err := safefs.OpenAnchor(folder)
	if err != nil {
		return ReasonHomeUnwritable, "", nil
	}
	defer anchor.Close()
	info, err := anchor.Root().Lstat(name)
	if err == nil {
		if !info.IsDir() {
			return ReasonHomeUnwritable, "", nil
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != uid {
			return ReasonHomeUnwritable, "", nil
		}
		if err := homelink.Writable(folder, rel, uid, gid); err != nil {
			return ReasonHomeUnwritable, "", nil
		}
		return "", "", nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return ReasonHomeUnwritable, "", nil
	}
	if !rootOnly {
		if err := homelink.Writable(folder, rel, uid, gid); err != nil {
			return ReasonHomeUnwritable, "", nil
		}
		return "", "", nil
	}
	tree, err := safefs.Make(anchor, name, 0o700)
	if err != nil {
		return ReasonHomeUnwritable, "", nil
	}
	if err := tree.Give(uid, gid, 0o700); err != nil {
		_ = tree.Remove()
		_ = tree.Close()
		return "", "", err
	}
	if err := tree.Close(); err != nil {
		return "", "", err
	}
	if err := homelink.Writable(folder, rel, uid, gid); err != nil {
		return ReasonHomeUnwritable, "", nil
	}
	return "", "", nil
}

func oldMoveTarget(path, home string, hasHome bool, uid, gid int) (ownerTarget, bool) {
	if path == "" || !hasHome || !filepath.IsAbs(home) {
		return ownerTarget{}, false
	}
	if rel, ok := relativeToHome(home, path); ok {
		return ownerTarget{uid, gid, home, rel}, true
	}
	return ownerTarget{}, false
}

func readOldForMove(path, home string, hasHome bool, puid, pgid int) ([]byte, fs.FileMode, bool, MoveReason) {
	if path == "" {
		return nil, 0, false, ""
	}
	target, owner := oldMoveTarget(path, home, hasHome, puid, pgid)
	var data []byte
	var mode fs.FileMode
	var err error
	if owner {
		data, mode, err = homelink.Read(target.anchor, target.rel, puid, pgid, maxDoc)
	} else {
		data, mode, err = safefs.ReadFile(path, maxDoc)
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, 0, false, ""
		}
		return nil, 0, false, ReasonSettingsUnreadable
	}
	if owner {
		if err := homelink.Writable(target.anchor, target.rel, puid, pgid); err != nil {
			return nil, 0, false, ReasonSettingsUnreadable
		}
	} else if err := checkOldRootPath(path); err != nil {
		return nil, 0, false, ReasonSettingsUnreadable
	}
	return data, mode, true, ""
}

func checkMoveNew(recExisting *MoveRecord, newPath string, target ownerTarget, oldData []byte, had bool, puid, pgid int) (MoveReason, bool) {
	existingData, exists, err := readTargetSettings(target, puid, pgid)
	if err != nil {
		if isParentError(err, newPath) {
			return ReasonHomeUnwritable, false
		}
		return ReasonNewPathTaken, false
	}
	if !exists {
		return "", false
	}
	allowed := had && bytes.Equal(existingData, oldData)
	if !allowed && recExisting != nil && recExisting.ValuesSHA256 != "" {
		allowed = sha256Hex(existingData) == recExisting.ValuesSHA256
	}
	if !allowed {
		return ReasonNewPathTaken, false
	}
	return "", !had
}

//nolint:gocognit // the steps are the move order
func moveFresh(opts MoveOptions, oldGrant string) (MoveResult, error) {
	login, puid, pgid, dataPath, reason, err := readMoveGrant(oldGrant)
	if err != nil {
		return MoveResult{}, err
	}
	if reason != "" {
		return reasonResult(reason, login, puid, pgid, "", ""), nil
	}
	newGrant := filepath.Join(grantDir, login+".yaml")
	newExists, err := fileExists(newGrant)
	if err != nil {
		return MoveResult{}, err
	}
	if newExists {
		return MoveResult{}, fmt.Errorf("grants %s and %s both exist. Move one away", oldGrant, newGrant)
	}
	home, hasHome, err := homeForUID(puid)
	if err != nil {
		return MoveResult{}, err
	}
	newTarget, reason := moveTarget(puid, pgid, login, home, hasHome, dataPath)
	if reason != "" {
		folder := targetFolder(newTarget)
		if folder == "" && opts.ValuesPath != "" {
			folder = filepath.Dir(opts.ValuesPath)
		}
		return reasonResult(reason, login, puid, pgid, folder, ""), nil
	}
	newPath := filepath.Join(newTarget.anchor, newTarget.rel)
	oldData, oldMode, hadValues, reason := readOldForMove(opts.ValuesPath, home, hasHome, puid, pgid)
	if reason != "" {
		return unrestorableResult(reason, login, opts.ValuesPath, home, hasHome, puid, pgid), nil
	}
	oldPath, restorable := opts.ValuesPath, true
	sameAsNew := hadValues && SameFile(opts.ValuesPath, newPath)
	if !hadValues || sameAsNew {
		oldPath, restorable = chooseOldValues(opts, oldGrant, newPath, home, hasHome, puid, pgid)
	}
	recExisting, err := readRecord()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return MoveResult{}, err
	}
	if !hasHome || !filepath.IsAbs(home) {
		reason, sharedFolder, err := prepareNoAccountFolder(newTarget.anchor, puid, pgid, login)
		if err != nil {
			return MoveResult{}, err
		}
		if reason == ReasonFolderShared {
			return reasonResult(reason, login, puid, pgid, sharedFolder, ""), nil
		}
		if reason != "" {
			return reasonResult(reason, login, puid, pgid, targetFolder(newTarget), ""), nil
		}
	} else if err := homelink.Writable(newTarget.anchor, newTarget.rel, puid, pgid); err != nil {
		return reasonResult(ReasonHomeUnwritable, login, puid, pgid, targetFolder(newTarget), ""), nil
	}
	reason, staleCopy := checkMoveNew(recExisting, newPath, newTarget, oldData, hadValues, puid, pgid)
	if reason != "" {
		return reasonResult(reason, login, puid, pgid, targetFolder(newTarget), newPath), nil
	}
	if !restorable {
		removeNewValuesFolder(&MoveRecord{NewGrant: newGrant, NewValues: newPath, UID: puid})
		return unrestorableResult(ReasonSettingsUnreadable, login, oldPath, home, hasHome, puid, pgid), nil
	}
	if staleCopy {
		if err := removeTargetSettings(newTarget, puid, pgid); err != nil {
			return MoveResult{}, err
		}
	}
	rec := &MoveRecord{
		OldGrant:     oldGrant,
		NewGrant:     newGrant,
		OldValues:    oldPath,
		NewValues:    newPath,
		OtherValues:  append([]string(nil), opts.OtherValues...),
		UID:          puid,
		GID:          pgid,
		ValuesSHA256: "",
		HadValues:    hadValues,
		OldMode:      0o600,
	}
	if hadValues {
		rec.ValuesSHA256 = sha256Hex(oldData)
		rec.OldMode = oldMode.Perm()
	}
	if err := writeRecord(rec); err != nil {
		return MoveResult{}, err
	}
	if err := stopMove(1); err != nil {
		return MoveResult{}, err
	}
	if hadValues && !sameAsNew {
		if err := writeTargetSettings(newTarget, puid, pgid, oldData, oldMode); err != nil {
			return MoveResult{}, err
		}
	}
	if err := stopMove(2); err != nil {
		return MoveResult{}, err
	}
	if err := renameRootGrant(oldGrant, newGrant); err != nil {
		return MoveResult{}, err
	}
	if err := stopMove(3); err != nil {
		return MoveResult{}, err
	}
	if err := opts.Unit(rec.NewGrant, rec.NewValues); err != nil {
		return MoveResult{}, err
	}
	if err := stopMove(4); err != nil {
		return MoveResult{}, err
	}
	_ = cleanupMoved(rec)
	if err := stopMove(5); err != nil {
		return MoveResult{}, err
	}
	return MoveResult{Moved: true, Files: Files{Grant: rec.NewGrant, Values: rec.NewValues}, UID: puid, GID: pgid}, nil
}

func Move(opts MoveOptions) (MoveResult, error) {
	if opts.Unit == nil {
		return MoveResult{}, errors.New("no unit function")
	}
	oldGrant := oldGrantPath()
	oldExists, err := fileExists(oldGrant)
	if err != nil {
		return MoveResult{}, err
	}
	if !oldExists {
		return moveContinue(opts)
	}
	if filepath.Clean(opts.GrantPath) != filepath.Clean(oldGrant) {
		return MoveResult{Reason: ReasonGrantNotRoot}, nil
	}
	return moveFresh(opts, oldGrant)
}

func moveBackWhenOld(unit func(grant, values string) error, oldGrant string) (MoveResult, error) {
	rec, err := readRecord()
	if errors.Is(err, fs.ErrNotExist) {
		return MoveResult{Files: Files{Grant: oldGrant}}, nil
	}
	if err != nil {
		return MoveResult{}, err
	}
	newExists, err := fileExists(rec.NewGrant)
	if err != nil {
		return MoveResult{}, err
	}
	if newExists {
		return MoveResult{}, fmt.Errorf("grants %s and %s both exist. Move one away", oldGrant, rec.NewGrant)
	}
	return finishMoveBack(rec, unit, "")
}

func setAsideOldSettings(rec *MoveRecord) (string, error) {
	target, owner, err := oldSettingsTarget(rec)
	if err != nil {
		return "", err
	}
	if owner {
		return homelink.SetAside(target.anchor, target.rel, rec.UID, rec.GID)
	}
	if err := checkOldRootPath(rec.OldValues); err != nil {
		return "", err
	}
	return homelink.SetAside(filepath.Dir(rec.OldValues), filepath.Base(rec.OldValues), 0, 0)
}

func finishForwardStep5(rec *MoveRecord) (string, error) {
	if SameFile(rec.OldValues, rec.NewValues) {
		return "", nil
	}
	oldData, oldSettingsExists, err := readOldSettings(rec)
	if err != nil {
		setAside, serr := setAsideOldSettings(rec)
		if serr != nil {
			return "", serr
		}
		return setAside, nil
	}
	if !oldSettingsExists {
		return "", nil
	}
	if rec.ValuesSHA256 == "" || sha256Hex(oldData) != rec.ValuesSHA256 {
		setAside, err := setAsideOldSettings(rec)
		if err != nil {
			return "", err
		}
		return setAside, nil
	}
	if err := removeOldSettings(rec); err != nil {
		return "", err
	}
	return "", nil
}

func copyBackAndRename(rec *MoveRecord, unit func(grant, values string) error, setAside string) (MoveResult, error) {
	newData, newSettingsExists, err := readNewSettings(rec)
	if err != nil {
		return MoveResult{}, err
	}
	rec.ValuesSHA256 = ""
	if newSettingsExists {
		rec.ValuesSHA256 = sha256Hex(newData)
	}
	if err := writeRecord(rec); err != nil {
		return MoveResult{}, err
	}
	if err := stopMove(1); err != nil {
		return MoveResult{}, err
	}
	if newSettingsExists {
		mode := rec.OldMode
		if mode == 0 {
			mode = 0o600
		}
		if err := writeOldSettings(rec, newData, mode); err != nil {
			return MoveResult{}, settingsRestoreError(rec, err)
		}
	}
	if err := stopMove(2); err != nil {
		return MoveResult{}, err
	}
	if err := renameRootGrant(rec.NewGrant, rec.OldGrant); err != nil {
		return MoveResult{}, err
	}
	if err := stopMove(3); err != nil {
		return MoveResult{}, err
	}
	return finishMoveBack(rec, unit, setAside)
}

func moveBackWhenMoved(unit func(grant, values string) error, oldGrant string) (MoveResult, error) {
	rec, err := readRecord()
	if errors.Is(err, fs.ErrNotExist) {
		return MoveResult{Files: Files{Grant: oldGrant}}, nil
	}
	if err != nil {
		return MoveResult{}, err
	}
	newExists, err := fileExists(rec.NewGrant)
	if err != nil {
		return MoveResult{}, err
	}
	if !newExists {
		return MoveResult{}, fmt.Errorf("no grant at %s or %s", oldGrant, rec.NewGrant)
	}
	if err := requireSettingsPresent(rec); err != nil {
		return MoveResult{}, err
	}
	if err := oldSettingsWritable(rec); err != nil {
		return MoveResult{}, settingsRestoreError(rec, err)
	}
	setAside, err := finishForwardStep5(rec)
	if err != nil {
		return MoveResult{}, err
	}
	if err := stopMove(0); err != nil {
		return MoveResult{}, err
	}
	return copyBackAndRename(rec, unit, setAside)
}

func MoveBack(unit func(grant, values string) error) (MoveResult, error) {
	if unit == nil {
		return MoveResult{}, errors.New("no unit function")
	}
	oldGrant := oldGrantPath()
	oldExists, err := fileExists(oldGrant)
	if err != nil {
		return MoveResult{}, err
	}
	if oldExists {
		return moveBackWhenOld(unit, oldGrant)
	}
	return moveBackWhenMoved(unit, oldGrant)
}
