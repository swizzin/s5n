package setup

// paths_resolve.go is the one rule for a name that passes through a link: when an
// answer is the path, box follows the links in the part that is there and re-appends
// the part that is not, so what it stores, measures, mounts and creates is the
// directory the kernel would reach. The safe-file layer stays strict: it never
// follows a link it was not handed the resolution of.

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

// linkHost is what following a path's links needs: a name's own entry, never what it
// points at.
type linkHost interface {
	Lstat(path string) (FileInfo, error)
	Readlink(path string) (string, error)
}

// resolveLinks is the path it really names: every link in it followed, and the part
// below the last name that is there appended as it was given. A link to nothing is a
// refusal naming both, because the disk it expects is not mounted.
func resolveLinks(h linkHost, path string) (string, error) {
	return resolveUnder(h, filepath.Clean(path), map[string]bool{})
}

// resolveUnder walks path one name at a time, from the root down, and replaces a link
// with its target where it stands. seen is every link already followed in this path,
// which is how a link that leads back to itself is told from one more link down.
func resolveUnder(h linkHost, path string, seen map[string]bool) (string, error) {
	var at []string
	pending := names(path)
	for len(pending) > 0 {
		name := pending[0]
		here := "/" + strings.Join(append(slice(at), name), "/")
		info, err := h.Lstat(here)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "/" + strings.Join(append(slice(at), pending...), "/"), nil
		case err != nil:
			return "", fmt.Errorf("read %s: %w", here, err)
		}
		if !info.Symlink {
			at = append(at, name)
			pending = pending[1:]
			continue
		}
		target, err := h.Readlink(here)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", here, err)
		}
		if seen[here] {
			return "", fmt.Errorf("%s is a link to %s, and the links lead back to it: point it at a directory", here, target)
		}
		seen[here] = true
		if !filepath.IsAbs(target) {
			target = "/" + strings.Join(append(slice(at), target), "/")
		}
		named, err := resolveUnder(h, filepath.Clean(target), seen)
		if err != nil {
			return "", err
		}
		// The target has to be there: a link to a disk that is not mounted is not a
		// new directory box may make, and saying so beats failing after the install.
		if _, err := h.Lstat(named); err != nil {
			return "", fmt.Errorf("%s is a link to %s, which is not there: point it at a directory, or give the path it names", here, target)
		}
		at, pending = names(named), pending[1:]
	}
	if len(at) == 0 {
		return "/", nil
	}
	return "/" + strings.Join(at, "/"), nil
}

// resolveAnswer is one path at the moment it is answered: the path it really names, and
// the name given when that name is or passes through a link, which the table shows
// beside it. A link to nothing, or to a place box refuses anyway, is refused here.
func (d *Decision) resolveAnswer(flag, given string) (path, link string, err error) {
	clean := filepath.Clean(given)
	resolved, err := d.Host.Resolve(clean)
	if err != nil {
		return "", "", fmt.Errorf("%s %s: %w", flag, given, err)
	}
	if resolved == clean {
		return resolved, "", nil
	}
	if err := validHostPath(resolved); err != nil {
		return "", "", fmt.Errorf("%s %s: it is a link to %s, and %w", flag, given, resolved, err)
	}
	return resolved, clean, nil
}

// names splits an absolute path into the names below the root.
func names(path string) []string {
	if path == "/" || path == "" {
		return nil
	}
	return strings.Split(strings.TrimPrefix(path, "/"), "/")
}

// slice copies a name list, so appending to it never writes into its caller's array.
func slice(names []string) []string {
	return append([]string(nil), names...)
}
