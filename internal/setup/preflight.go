package setup

// preflight.go is the data path check `box bootstrap` makes before a cluster
// exists: the refusals are configure's own, over the ids owners settles.

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/say"
)

// Preflight is bootstrap's check before a cluster exists: the data path must be
// there and the box's user must be able to write it. The ids are owners' answer,
// so the flags, the grant and the files' owner decide as they do in configure.
func Preflight(host PathHost, opts Options, out say.Reporter) error {
	if host == nil {
		return errors.New("no host: the data path check needs the filesystem")
	}
	path := strings.TrimSpace(opts.DataPath)
	if path == "" {
		return nil
	}
	// Nobody is here to answer a question: the ids come from the flags and files.
	opts.Unattended = true
	d := &Decision{Host: host, Say: out, command: "bootstrap"}
	// What measure and owner walk can take a moment on a large tree, and nothing
	// else is on screen yet: one line, and the transcript gets the line alone.
	step := say.Or(out, nil).Start(say.Op{Label: "checking the data path"})
	defer step.Done("")
	// The answer is resolved here too: bootstrap's check and the install that follows
	// must measure and use one path.
	path, _, err := d.resolveAnswer(dataPathFlag, path)
	if err != nil {
		return err
	}
	puid, pgid, err := d.owners(opts, nil, false, path)
	if err != nil {
		return err
	}
	return d.preflightPath(path, puid, pgid)
}

// preflightPath refuses a data path that is missing or cannot be written, with the
// text configure uses.
func (d *Decision) preflightPath(path string, uid, gid int) error {
	if problem := homeguard.Problem(path); problem != "" {
		return fmt.Errorf("%s %s", path, problem)
	}
	info, err := d.Host.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return missingPathRefusal(d.commandName(), "--data-path", path)
	case err != nil:
		return fmt.Errorf("read %s: %w", path, err)
	case !info.IsDir:
		return fmt.Errorf("data path %s is a file, not a directory", path)
	}
	return d.writeRefusal(path, uid, gid)
}
