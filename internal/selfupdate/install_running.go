package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/swizzin/s5n/internal/atomicfile"
)

// InstallPath is where box runs from on a host with systemd: the path root's
// units name, and where bootstrap puts the binary it is running.
const InstallPath = "/usr/local/bin/box"

// InstallOptions is one install of the binary that is running.
type InstallOptions struct {
	// Path is the target; it is required.
	Path string
	// Version is the running box's version.
	Version string
	// Self is the running binary; empty is /proc/self/exe.
	Self string
	// InstalledVersion reads a box's version; nil runs `<path> version`.
	InstalledVersion func(path string) (string, error)
}

// Installed is what InstallRunning did.
type Installed struct {
	// Path is the binary a host unit runs.
	Path string
	// Changed reports this run wrote it.
	Changed bool
	// Kept is the version already at Path that was left there, when it is newer.
	Kept string
}

// InstallRunning writes this process's binary to the target, unless a newer box
// is already there. It copies the binary that is running, and a dev build counts
// as its version: two versions semver cannot order are the same, and the running
// one wins.
func InstallRunning(o InstallOptions) (Installed, error) {
	if strings.TrimSpace(o.Path) == "" {
		return Installed{}, errors.New("install box: no path to install it at")
	}
	res := Installed{Path: o.Path}
	self := o.Self
	if self == "" {
		self = "/proc/self/exe"
	}
	running, err := os.Stat(self)
	if err != nil {
		return res, fmt.Errorf("reading the running box at %s: %w", self, err)
	}
	installed, err := os.Stat(o.Path)
	replaces := false
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return res, fmt.Errorf("looking for %s: %w", o.Path, err)
	case os.SameFile(running, installed):
		return res, nil
	default:
		version, err := installedVersion(o, o.Path)
		if err == nil && newer(version, o.Version) {
			res.Kept = version
			return res, nil
		}
		replaces = true
	}
	// The box this replaces is the one `box update --rollback-box` goes back to,
	// as after an update.
	if replaces {
		if err := keepPrevious(o.Path); err != nil {
			return res, err
		}
	}
	if err := copyRunning(self, o.Path); err != nil {
		return res, err
	}
	res.Changed = true
	return res, nil
}

// copyRunning is the swap self-update makes: a temporary file beside the target,
// 0755, renamed over it, so the path always names a whole box.
func copyRunning(self, target string) error {
	src, err := os.Open(self)
	if err != nil {
		return fmt.Errorf("reading the running box: %w", err)
	}
	defer src.Close()
	if err := atomicfile.Copy(target, src, 0o755); err != nil {
		return fmt.Errorf("installing box at %s: %w", target, err)
	}
	return nil
}

// installedVersion is what the box at path says it is.
func installedVersion(o InstallOptions, path string) (string, error) {
	if o.InstalledVersion != nil {
		return o.InstalledVersion(path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(out))
	if version == "" {
		return "", fmt.Errorf("%s printed no version", path)
	}
	return version, nil
}

// newer reports whether installed is a later box than running. A version semver
// cannot read (a dev build) is its own version: it is not newer, so it loses to
// the one running.
func newer(installed, running string) bool {
	i, ierr := semver.NewVersion(installed)
	r, rerr := semver.NewVersion(running)
	if ierr != nil || rerr != nil {
		return false
	}
	return i.Compare(r) > 0
}
