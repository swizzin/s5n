package discover

// config.go is where discovery reads a source app's config: one handle on that app's
// own directory, so every name is resolved from the directory itself and a link that
// leads out of it is refused rather than followed. Nothing here writes.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/safefs"
)

// ConfigHost opens one app's config directory on the host the source ran on.
type ConfigHost interface {
	// Open opens the host directory dir for reading. Its error stops the read: a
	// directory box cannot open is one it cannot plan from.
	Open(dir string) (ConfigReader, error)
}

// ConfigReader is one app's config directory, open for reading: every name is
// resolved from a handle on it, so a link inside it is read where it stays inside
// and refused where it leads out.
type ConfigReader interface {
	// ReadFile reads one file, named relative to the directory.
	ReadFile(name string) ([]byte, error)
	// ReadTo writes one file, named relative to the directory, to w whole, so a
	// database is copied without being held in memory. A file that is not there is
	// the open's own error.
	ReadTo(name string, w io.Writer) error
	// ReadDir lists one directory, named relative to the directory: what a home
	// holds beside the config is a fact only a listing can say.
	ReadDir(name string) ([]fs.DirEntry, error)
	// Close releases the handle.
	Close() error
}

// HostConfig reads a source host's config directories as this machine holds them:
// Root is the directory that host is mounted at, which is / unless --root names
// somewhere else.
type HostConfig struct {
	Root string
}

// linkTarget is a test's seam on the link decision, which is safefs' rule: a test
// process is not root, so a root's link is its own answer.
var linkTarget = safefs.RootLink

// Open opens <Root>/dir through safefs, following a link at that name only when root
// alone could have made it: the tree is then the directory the link names, and every
// file inside it is read through the handle on that directory.
func (h HostConfig) Open(dir string) (ConfigReader, error) {
	root := h.Root
	if root == "" {
		root = "/"
	}
	path := filepath.Join(root, dir)
	tree, err := safefs.OpenAt(path)
	if err == nil {
		return &hostConfig{tree: tree, dir: dir}, nil
	}
	target, lerr := linkTarget(path)
	switch {
	case errors.Is(lerr, safefs.ErrNotLink):
		return nil, err
	case lerr != nil:
		return nil, lerr
	}
	tree, err = safefs.OpenAt(target)
	if err != nil {
		return nil, err
	}
	return &hostConfig{tree: tree, dir: dir}, nil
}

// hostConfig is one app's config directory on this machine: the tree is the handle
// every name is resolved from, dir is the host path the source knows it by.
type hostConfig struct {
	tree *safefs.Tree
	dir  string
}

// ReadFile reads one file of the directory.
func (c *hostConfig) ReadFile(name string) ([]byte, error) {
	data, err := c.tree.Root().ReadFile(path.Clean(name))
	if err != nil {
		return nil, c.refused(name, err)
	}
	return data, nil
}

// ReadTo copies one file of the directory.
func (c *hostConfig) ReadTo(name string, w io.Writer) error {
	f, err := c.tree.Root().Open(path.Clean(name))
	if err != nil {
		return c.refused(name, err)
	}
	defer f.Close()
	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("read %s: %w", c.path(name), err)
	}
	return nil
}

// ReadDir lists one directory of the directory.
func (c *hostConfig) ReadDir(name string) ([]fs.DirEntry, error) {
	f, err := c.tree.Root().Open(path.Clean(name))
	if err != nil {
		return nil, c.refused(name, err)
	}
	defer f.Close()
	return f.ReadDir(-1)
}

// Close releases the handle on the directory.
func (c *hostConfig) Close() error { return c.tree.Close() }

// path is one file of the directory as the source host names it.
func (c *hostConfig) path(name string) string { return path.Join(c.dir, name) }

// refused explains a read the handle would not do: a link on the way out of the
// directory is named as one, and anything else stays the error the read gave.
func (c *hostConfig) refused(name string, err error) error {
	if !leadsOutside(c.tree.Root(), path.Clean(name)) {
		return err
	}
	return &linkOutside{file: name}
}

// linkOutside is a file discovery did not read because a link on the way to it leads
// out of the app's config directory. It is an answer, not a failure: what the file
// would have said stays unsettled, and the report names the file.
type linkOutside struct {
	// file is the name inside the directory, as the read asked for it.
	file string
}

// Error names the file that was not read.
func (e *linkOutside) Error() string {
	return fmt.Sprintf("%s leads outside the app's config directory", e.file)
}

// leadsOutside reports whether a name the handle would not resolve has a link where
// it needed a file or a directory. os.Root follows a link that stays inside and
// refuses one that leaves, or that is absolute, so the deepest name that still
// resolves is the link that stopped the read.
func leadsOutside(root *os.Root, name string) bool {
	parts := strings.Split(name, "/")
	for i := len(parts); i > 0; i-- {
		info, err := root.Lstat(strings.Join(parts[:i], "/"))
		if err != nil {
			continue
		}
		return info.Mode()&fs.ModeSymlink != 0
	}
	return false
}

// appConfig is one app's config directory as the readers take it: the host directory
// its files are in, and the discovery a file it will not read is reported to.
type appConfig struct {
	d   *discovery
	dir string
}

// file reads one file of the app's config, named relative to its directory, through a
// handle opened for that read. A file a link on the way puts outside the directory is
// a row of the report and reads as absent: the plan takes the app's default for it.
func (c appConfig) file(name string) ([]byte, bool, error) {
	tree, err := c.d.opt.Config.Open(c.dir)
	if err != nil {
		return nil, false, err
	}
	defer tree.Close()
	data, err := tree.ReadFile(name)
	var out *linkOutside
	switch {
	case err == nil:
		return data, true, nil
	case errors.As(err, &out):
		c.d.notRead(c.dir, name)
		return nil, false, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	}
	return nil, false, err
}

// notRead is the report's row for a file discovery did not read, named as the source
// host names it: the operator acts on the row, and the plan holds a default for what
// the file would have settled.
func (d *discovery) notRead(dir, name string) {
	d.note("not read: %s leads outside %s", path.Join(dir, name), dir)
}
