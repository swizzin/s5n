package setup

// access.go is whether the apps can write a host directory, asked of the kernel as
// the box's own ids. It is what keeps a box from installing k0s and a release and
// then failing the wiring Job's first mkdir (docs/box.md "Storage").

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/say"
)

// Access is what a directory allows the box's user to do.
type Access int

// dataKind and dataRow are the words the report and a refusal use for the data
// path.
const (
	dataKind = "data"
	dataRow  = "data path"
)

const (
	// AccessUnknown says the check could not answer, so nothing may refuse on it.
	AccessUnknown Access = iota
	AccessWritable
	AccessDenied
	// AccessReadOnly is a filesystem mounted read-only: no chown can fix it.
	AccessReadOnly
)

func (a Access) String() string {
	switch a {
	case AccessWritable:
		return "writable"
	case AccessDenied:
		return "denied"
	case AccessReadOnly:
		return "read-only"
	}
	return "unknown"
}

// writableDirs checks the directories the wiring Job writes in under the data path:
// downloads/ and media/ where they exist, else the data path, which must take a new one.
// The returned paths are the ones that were denied, for the chown command.
func writableDirs(h PathHost, dataPath string, uid, gid int) (Access, []string) {
	worst := AccessWritable
	var failed []string
	for _, name := range []string{"downloads", "media"} {
		path := filepath.Join(dataPath, name)
		if _, err := h.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			name, path = "", dataPath
		}
		access := h.CanWrite(dataPath, name, uid, gid)
		if access == AccessDenied && !contains(failed, path) {
			failed = append(failed, path)
		}
		if rank[access] > rank[worst] {
			worst = access
		}
	}
	return worst, failed
}

// rank orders two directories' answers: one that refuses outweighs one box cannot read.
var rank = map[Access]int{AccessWritable: 0, AccessUnknown: 1, AccessReadOnly: 2, AccessDenied: 3}

// writeRefusal is the refusal of a data path the box's user cannot write. Unknown is
// never a refusal.
func (d *Decision) writeRefusal(path string, uid, gid int) error {
	access, failed := writableDirs(d.Host, path, uid, gid)
	if access == AccessWritable || access == AccessUnknown {
		return nil
	}
	return cannotWrite(path, failed, uid, gid, access)
}

// cannotWrite is the one refusal and its fix: a chown of only the directories that
// failed, and no chown at all on a read-only filesystem.
func cannotWrite(dataPath string, failed []string, uid, gid int, access Access) error {
	ids := fmt.Sprintf("%d:%d", uid, gid)
	if access == AccessReadOnly {
		msg := fmt.Sprintf("%s is on a read-only filesystem: the box's user (%s) cannot write there", dataPath, ids)
		return say.Subject{Name: dataRow, Facts: []string{msg}, Err: errors.New(msg)}
	}
	msg := fmt.Sprintf("the box's user (%s) cannot write %s", ids, strings.Join(failed, ", "))
	quoted := make([]string, len(failed))
	for i, p := range failed {
		quoted[i] = shellQuote(p)
	}
	return say.Subject{
		Name:    dataRow,
		Facts:   []string{msg},
		Command: "sudo chown " + ids + " " + strings.Join(quoted, " "),
		Err:     errors.New(msg),
	}
}

// missingPathRefusal is the one refusal of a root that is not there yet, shared by
// configure and bootstrap's preflight. command is the one the person ran, which is
// the one that continues the run once the directory is there.
func missingPathRefusal(command, flag, path string) error {
	return fmt.Errorf("%s %s does not exist: create it (or mount its disk), then run box %s again", flag, path, command)
}

// creationRefusal is the one refusal of a root box cannot make, asked at the
// question: the nearest directory it would be made under is on a read-only
// filesystem, or it is one box cannot anchor a write on (safefs.OpenOwned's rule).
// Unknown is never a refusal, as everywhere else.
func (d *Decision) creationRefusal(path, anchor string, uid, gid int) error {
	if anchor == "" || anchor == path {
		return nil
	}
	if access := d.Host.CanWrite(anchor, "", uid, gid); access == AccessReadOnly {
		return fmt.Errorf("box cannot make %s: %s is on a read-only filesystem, and the box's user (%d:%d) cannot write there", path, anchor, uid, gid)
	}
	if err := d.Host.Owned(anchor, uid); err != nil {
		return fmt.Errorf("box cannot make %s: %w", path, err)
	}
	return nil
}

// dataWriteNote is the report's note for the data path: the "cannot write" claim
// only when the check says so. An unknown check keeps the owner-only text.
func dataWriteNote(infoUID, infoGID, uid, gid int, access Access) string {
	differs := infoUID != uid || infoGID != gid
	switch access {
	case AccessWritable:
		if differs {
			return fmt.Sprintf("\n          note: owned %d:%d, not this box's %d:%d", infoUID, infoGID, uid, gid)
		}
	case AccessDenied:
		if differs {
			return fmt.Sprintf("\n          note: owned %d:%d, not this box's %d:%d; the apps cannot write there as it is", infoUID, infoGID, uid, gid)
		}
		return "\n          note: the apps cannot write there as it is"
	case AccessReadOnly:
		if differs {
			return fmt.Sprintf("\n          note: owned %d:%d, not this box's %d:%d; the filesystem is read-only", infoUID, infoGID, uid, gid)
		}
		return "\n          note: the filesystem is read-only"
	default:
		if differs {
			return fmt.Sprintf("\n          note: owned %d:%d, not this box's %d:%d; the apps cannot write there as it is", infoUID, infoGID, uid, gid)
		}
	}
	return ""
}

// shellQuote makes a path one word for the command a person copies.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '/', r == '.', r == '_', r == '-', r == '+', r == ':', r == '@', r == ',':
		default:
			safe = false
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
