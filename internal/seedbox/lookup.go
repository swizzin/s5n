package seedbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/homelink"
	"github.com/swizzin/s5n/internal/hostroot"
	"github.com/swizzin/s5n/internal/safefs"
)

var (
	grantDir       = GrantDir
	moveRecordPath = hostroot.MovePath
	passwdFile     = "/etc/passwd"
)

type MoveRecord struct {
	OldGrant     string      `json:"old_grant"`
	NewGrant     string      `json:"new_grant"`
	OldValues    string      `json:"old_values"`
	NewValues    string      `json:"new_values"`
	OtherValues  []string    `json:"other_values,omitempty"`
	UID          int         `json:"uid"`
	GID          int         `json:"gid"`
	ValuesSHA256 string      `json:"values_sha256"`
	HadValues    bool        `json:"had_values"`
	OldMode      fs.FileMode `json:"old_mode"`
}

func readRecordAt(path string) (*MoveRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rec MoveRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if rec.NewGrant == "" || rec.NewValues == "" {
		return nil, fmt.Errorf("%s is damaged. Restore it from a backup", path)
	}
	return &rec, nil
}

func readRecord() (*MoveRecord, error) {
	rec, err := readRecordAt(moveRecordPath)
	if err != nil && os.Geteuid() != 0 && errors.Is(err, fs.ErrPermission) {
		return nil, fs.ErrNotExist
	}
	return rec, err
}

func writeRecord(rec *MoveRecord) error {
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(moveRecordPath, append(raw, '\n'), 0o600)
}

func legacyValues() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".config", "box", "values.yaml")
	}
	return ""
}

func legacyFiles() Files {
	return Files{Grant: filepath.Join(grantDir, "root.yaml"), Values: legacyValues()}
}

func DefaultFiles() Files {
	oldGrant := filepath.Join(grantDir, "root.yaml")
	if _, err := os.Stat(oldGrant); err == nil {
		return legacyFiles()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return legacyFiles()
	}
	entries, err := os.ReadDir(grantDir)
	if err != nil {
		return legacyFiles()
	}
	var grants []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			grants = append(grants, filepath.Join(grantDir, e.Name()))
		}
	}
	if len(grants) != 1 {
		return legacyFiles()
	}
	rec, err := readRecord()
	if err != nil {
		return Files{Grant: grants[0], Values: legacyValues()}
	}
	return Files{Grant: grants[0], Values: rec.NewValues}
}

func TranslatePath(path string) string {
	oldGrant := filepath.Join(grantDir, "root.yaml")
	_, oldErr := os.Stat(oldGrant)
	oldLayout := oldErr == nil || !errors.Is(oldErr, fs.ErrNotExist)
	rec, err := readRecord()
	if err != nil {
		return path
	}
	cleaned := filepath.Clean(path)
	if oldLayout {
		switch {
		case rec.NewGrant != "" && sameRecordedPath(cleaned, rec.NewGrant):
			return rec.OldGrant
		case rec.NewValues != "" && sameRecordedPath(cleaned, rec.NewValues):
			return rec.OldValues
		}
		return path
	}
	switch {
	case rec.OldGrant != "" && cleaned == filepath.Clean(rec.OldGrant):
		return rec.NewGrant
	case sameRecordedPath(cleaned, rec.OldValues):
		return rec.NewValues
	}
	for _, other := range rec.OtherValues {
		if sameRecordedPath(cleaned, other) {
			return rec.NewValues
		}
	}
	return path
}

func OwnerOldValues(grantPath string) string {
	_, puid, _, _, reason, err := readMoveGrant(grantPath)
	if err != nil || reason != "" {
		return ""
	}
	home, hasHome, err := homeForUID(puid)
	if err != nil || !hasHome || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, ".config", "box", "values.yaml")
}

func homeForUID(uid int) (string, bool, error) {
	if uid <= 0 {
		return "", false, nil
	}
	raw, err := os.ReadFile(passwdFile)
	if err != nil {
		return "", false, err
	}
	for _, u := range homeguard.ParsePasswd(raw) {
		if u.UID == uid && u.Home != "" {
			return filepath.Clean(u.Home), true, nil
		}
	}
	return "", false, nil
}

func relativeToHome(home, path string) (string, bool) {
	rel, err := filepath.Rel(filepath.Clean(home), filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

type ownerTarget struct {
	uid, gid    int
	anchor, rel string
}

func newSettingsTarget(rec *MoveRecord) (ownerTarget, error) {
	path := filepath.Clean(rec.NewValues)
	home, hasHome, err := homeForUID(rec.UID)
	if err != nil {
		if os.Geteuid() != 0 {
			hasHome = false
		} else {
			return ownerTarget{}, err
		}
	}
	if hasHome {
		if rel, ok := relativeToHome(home, path); ok {
			return ownerTarget{rec.UID, rec.GID, home, rel}, nil
		}
	}
	if home, rel, ok := anchorFromSuffix(path, ".config/s5n/values.yaml"); ok {
		return ownerTarget{rec.UID, rec.GID, home, rel}, nil
	}
	return ownerTarget{rec.UID, rec.GID, filepath.Dir(path), filepath.Base(path)}, nil
}

func oldSettingsTarget(rec *MoveRecord) (ownerTarget, bool, error) {
	if rec.OldValues == "" {
		return ownerTarget{}, false, nil
	}
	home, hasHome, err := homeForUID(rec.UID)
	if err != nil {
		if os.Geteuid() != 0 {
			return ownerTarget{}, false, nil
		}
		return ownerTarget{}, false, err
	}
	if !hasHome {
		return ownerTarget{}, false, nil
	}
	if rel, ok := relativeToHome(home, rec.OldValues); ok {
		return ownerTarget{rec.UID, rec.GID, home, rel}, true, nil
	}
	return ownerTarget{}, false, nil
}

func ownerFor(path string) (ownerTarget, bool, error) {
	rec, err := readRecord()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ownerTarget{}, false, nil
		}
		return ownerTarget{}, false, err
	}
	cleaned := filepath.Clean(path)
	if sameRecordedPath(cleaned, rec.NewValues) {
		target, err := newSettingsTarget(rec)
		if err != nil {
			return ownerTarget{}, false, err
		}
		return target, true, nil
	}
	if sameRecordedPath(cleaned, rec.OldValues) {
		target, ok, err := oldSettingsTarget(rec)
		if err != nil || ok {
			return target, ok, err
		}
		if err := safefs.RootsAlone(cleaned); err != nil {
			return ownerTarget{}, false, err
		}
		return ownerTarget{}, false, nil
	}
	return ownerTarget{}, false, nil
}

func SameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	if ai, err := os.Stat(a); err == nil {
		if bi, err := os.Stat(b); err == nil && os.SameFile(ai, bi) {
			return true
		}
	}
	return resolved(a) == resolved(b)
}

func existingFolder(path string) string {
	dir := filepath.Dir(filepath.Clean(path))
	for dir != filepath.Dir(dir) {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		dir = filepath.Dir(dir)
	}
	return dir
}

func resolved(path string) string {
	path = filepath.Clean(path)
	dir := existingFolder(path)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return path
	}
	return filepath.Join(real, rel)
}

func sameRecordedPath(path, recorded string) bool {
	if recorded == "" {
		return false
	}
	return SameFile(path, recorded)
}

func settingsShouldExist(rec *MoveRecord) bool {
	if rec.HadValues {
		return true
	}
	target, err := newSettingsTarget(rec)
	if err != nil {
		return false
	}
	if _, err := os.Stat(target.anchor); errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return false
}

func shouldHaveSettingsFile(path string) bool {
	rec, err := readRecord()
	if err != nil {
		return false
	}
	oldGrant := filepath.Join(grantDir, "root.yaml")
	if _, err := os.Stat(oldGrant); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if !sameRecordedPath(path, rec.NewValues) {
		return false
	}
	return settingsShouldExist(rec)
}

func anchorFromSuffix(path, suffix string) (anchor, rel string, ok bool) {
	tail := string(filepath.Separator) + filepath.FromSlash(suffix)
	if !strings.HasSuffix(path, tail) {
		return "", "", false
	}
	anchor = strings.TrimSuffix(path, tail)
	if anchor == "" {
		anchor = string(filepath.Separator)
	}
	return anchor, filepath.FromSlash(suffix), true
}

func WritesAsOwner(path string) (bool, error) {
	_, ok, err := ownerFor(path)
	if err != nil {
		return false, err
	}
	return ok, nil
}

func WriteFile(path string, data []byte, mode fs.FileMode) error {
	target, ok, err := ownerFor(path)
	if err != nil {
		return err
	}
	if ok {
		if err := homelink.Write(target.anchor, target.rel, data, mode, target.uid, target.gid); err != nil {
			return err
		}
	} else if err := atomicfile.Write(path, data, mode); err != nil {
		return err
	}
	return noteSettingsWritten(path)
}

func noteSettingsWritten(path string) error {
	rec, err := readRecord()
	if err != nil || rec.HadValues {
		return nil
	}
	oldGrant := filepath.Join(grantDir, "root.yaml")
	if _, err := os.Stat(oldGrant); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if !sameRecordedPath(path, rec.NewValues) {
		return nil
	}
	rec.HadValues = true
	return writeRecord(rec)
}

func StatFile(path string) (fs.FileMode, error) {
	target, ok, err := ownerFor(path)
	if err != nil {
		return 0, err
	}
	if ok {
		return homelink.Stat(target.anchor, target.rel, target.uid, target.gid)
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Mode(), nil
}

func RemoveFile(path string) error {
	target, ok, err := ownerFor(path)
	if err != nil {
		return err
	}
	if ok {
		return homelink.Remove(target.anchor, target.rel, target.uid, target.gid)
	}
	return os.Remove(path) //nolint:forbidigo // a settings file outside the owner's home is root's own
}
