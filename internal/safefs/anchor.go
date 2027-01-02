package safefs

// anchor.go is the directory a run is opened on: the config root, the data root, or
// the directory holding a tree box reads. Every name used under it is resolved from
// the one handle, so a component swapped for a link cannot steer work out of it.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Anchor is a directory held open for as long as box works in it, with the host path
// it was opened on: the root confines every name, the path is what a refusal prints.
type Anchor struct {
	root *os.Root
	dir  string
}

// OpenAnchor opens dir as an Anchor. The last name is read without following it and
// must still be the directory that was opened, so a link planted at the name, or a
// directory swapped for one, is refused rather than adopted: os.OpenRoot follows the
// path it is handed.
func OpenAnchor(dir string) (*Anchor, error) {
	dir = filepath.Clean(dir)
	base := filepath.Base(dir)
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	info, err := parent.Lstat(base)
	if err != nil {
		return nil, named(dir, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, named(dir, errors.New("it is a symbolic link, and box works in the directory it opened, not the one a link names"))
	}
	if !info.IsDir() {
		return nil, named(dir, syscall.ENOTDIR)
	}
	root, err := parent.OpenRoot(base)
	if err != nil {
		return nil, named(dir, err)
	}
	at, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, named(dir, err)
	}
	if !os.SameFile(info, at) {
		root.Close()
		return nil, named(dir, errors.New("it was replaced while box opened it"))
	}
	return &Anchor{root: root, dir: dir}, nil
}

// OpenOwned opens dir as an Anchor for a tree the seedbox's user owns, and refuses
// one that is not a directory owned by uid or by root, which is what box configure leaves
// the config root and the data root as. os.OpenRoot follows the parent path, so a
// parent swapped for a link can still only lead to a directory that user owns.
func OpenOwned(dir string, uid int) (*Anchor, error) {
	anchor, err := OpenAnchor(dir)
	if err != nil {
		return nil, err
	}
	info, err := anchor.root.Stat(".")
	if err != nil {
		anchor.Close()
		return nil, named(dir, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !ownsAnchor(st, uid) {
		anchor.Close()
		owner := "another user"
		if ok {
			owner = fmt.Sprintf("uid %d", st.Uid)
		}
		return nil, fmt.Errorf("%s is owned by %s, and box works only in a root it can trust: one the seedbox's user %d or root owns", dir, owner, uid)
	}
	if int(st.Uid) != uid {
		// Root's directory is only trusted when the user could not have led box to
		// it: a link that user swapped in above it names any root-owned directory.
		if err := RootsAlone(dir); err != nil {
			anchor.Close()
			return nil, err
		}
	}
	return anchor, nil
}

// CheckOwned is OpenOwned's rule without keeping the directory open: a caller that
// decides now and writes later (a question whose answer box makes after the last
// one) refuses what the write would refuse, at the moment a person can still give
// another path. It holds nothing: the handle is closed before it returns.
func CheckOwned(dir string, uid int) error {
	anchor, err := OpenOwned(dir, uid)
	if err != nil {
		return err
	}
	return anchor.Close()
}

// rootsAlone checks that only root can change what dir names: every directory on
// the way to it, as written and as its links resolve, is root's and writable by
// nobody else (a sticky one, like /tmp, only by an entry's own owner, which the next
// step checks). A check by path is sound here because nothing it passes can change
// without root.
func RootsAlone(dir string) error {
	resolved, err := filepath.EvalSymlinks(filepath.Dir(dir))
	if err != nil {
		return named(dir, err)
	}
	for _, path := range [][]string{ancestors(filepath.Dir(dir)), ancestors(resolved)} {
		for _, at := range path {
			info, err := os.Lstat(at)
			if err != nil {
				return named(dir, err)
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				// Its directory, checked just before, is what keeps it fixed.
				continue
			}
			if !rootKeeps(info) {
				return fmt.Errorf("box reaches %s through %s, which someone other than root can change: a link there could have named any directory of root's", dir, at)
			}
		}
	}
	return nil
}

func rootKeeps(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	writable := info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0
	return ok && st.Uid == 0 && !writable
}

func ownedAloneOffender(dir string, uid int) (string, fs.FileInfo, error) {
	dir = filepath.Clean(dir)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", nil, named(dir, err)
	}
	for _, path := range [][]string{ancestors(dir), ancestors(resolved)} {
		for _, at := range path {
			info, err := os.Lstat(at)
			if err != nil {
				return "", nil, named(dir, err)
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				continue
			}
			if !ownerKeeps(info, uid) {
				return at, info, nil
			}
		}
	}
	return "", nil, nil
}

func OwnedAlone(dir string, uid int) error {
	at, _, err := ownedAloneOffender(dir, uid)
	if err != nil {
		return err
	}
	if at != "" {
		return fmt.Errorf("%s is not kept by root or the owner alone. Give it to root or the owner and keep it private", at)
	}
	return nil
}

func SharedWithOthers(dir string, uid int) (string, bool) {
	at, info, err := ownedAloneOffender(dir, uid)
	if err != nil || at == "" {
		return "", false
	}
	if info.Mode()&fs.ModeSticky == 0 && info.Mode().Perm()&0o022 != 0 {
		return at, true
	}
	return "", false
}

func ownerKeeps(info fs.FileInfo, uid int) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || (st.Uid != 0 && int(st.Uid) != uid) {
		return false
	}
	if info.Mode()&fs.ModeSticky != 0 {
		return false
	}
	return info.Mode().Perm()&0o022 == 0
}

// ancestors is dir and every directory above it, from / down.
func ancestors(dir string) []string {
	var out []string
	for at := filepath.Clean(dir); ; at = filepath.Dir(at) {
		out = append([]string{at}, out...)
		if at == filepath.Dir(at) {
			return out
		}
	}
}

// RootFile checks that only root can replace the file at path: the file is root's
// and writable by nobody else, and so is every directory above it. A unit that
// runs a file another user can change runs that user's code as root.
func RootFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file: a unit runs the file itself, never a link to one", path)
	}
	if err := RootsAlone(path); err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is not root's alone: the unit that runs it runs as root, so root must own it and nobody else may write it", path)
	}
	return nil
}

// ErrNotLink is a path that is not a symbolic link: RootLink reads only a link.
var ErrNotLink = errors.New("not a symbolic link")

// RootLink reports the directory the symbolic link at path names, for a link only
// root could have made: the link is root's, and nobody but root can change the
// directory holding it. Any other link is refused, naming the directory to point the
// source at instead: following it opens whatever its owner pointed it at.
func RootLink(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return "", ErrNotLink
	}
	named, err := os.Readlink(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(named) {
		named = filepath.Join(filepath.Dir(path), named)
	}
	named = filepath.Clean(named)
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 || RootsAlone(path) != nil {
		return "", fmt.Errorf("%s is a link someone other than root could change: point the source at %s instead",
			path, named)
	}
	return named, nil
}

// ownsAnchor is the rule for the directory root's work is anchored on: the seedbox's
// user's, so a swapped parent can only have led box into that user's own files, or
// root's, which OpenOwned then holds to rootsAlone.
func ownsAnchor(st *syscall.Stat_t, uid int) bool { return int(st.Uid) == uid || st.Uid == 0 }

// Root is the handle every name under the anchor is resolved against.
func (a *Anchor) Root() *os.Root { return a.root }

// Dir is the host path the anchor was opened on.
func (a *Anchor) Dir() string { return a.dir }

// Path is one name inside the anchor spelled on the host.
func (a *Anchor) Path(name string) string {
	if name == "." || name == "" {
		return a.dir
	}
	return filepath.Join(a.dir, filepath.FromSlash(name))
}

// Close releases the handle.
func (a *Anchor) Close() error {
	if a == nil || a.root == nil {
		return nil
	}
	return a.root.Close()
}

// Err names the host path in a failed call on the anchor: os.Root reports the name it
// was given, which says nothing about where that is.
func (a *Anchor) Err(name string, err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) && !filepath.IsAbs(pe.Path) {
		return &fs.PathError{Op: pe.Op, Path: a.Path(pe.Path), Err: pe.Err}
	}
	return err
}

// named spells a failed call on dir as a path error, with the reason the call gave.
func named(dir string, err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return &fs.PathError{Op: "open", Path: dir, Err: pe.Err}
	}
	return &fs.PathError{Op: "open", Path: dir, Err: err}
}
