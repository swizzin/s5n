package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/Masterminds/semver/v3"

	"github.com/swizzin/s5n/internal/say"
)

// StoneExit is a stepping-stone box that ran and exited non-zero; Code is its
// exit status.
type StoneExit struct {
	Version string
	Code    int
}

func (e StoneExit) Error() string {
	return fmt.Sprintf("stepping-stone box %s exited with status %d", e.Version, e.Code)
}

// FetchStone downloads and verifies box-v<version> exactly as Update verifies
// the newer box, and writes its binary into a fresh 0700 directory under
// StoneParent, never over box and never in $TMPDIR. Stones run as root, like
// self-update; a packaged box still runs them because nothing of box's own is
// replaced. It returns that directory and the binary path; the caller removes
// the directory.
func FetchStone(ctx context.Context, o Options, version string) (dir, binary string, err error) {
	if _, err := semver.NewVersion(version); err != nil {
		return "", "", fmt.Errorf("stepping-stone box %q is not a version: %v", version, err)
	}
	if err := checkRoot(o); err != nil {
		return "", "", err
	}
	key, err := ParsePublicKey(signingKey)
	if err != nil {
		return "", "", err
	}
	parent := o.stoneParent()
	if err := prepareStoneParent(parent); err != nil {
		return "", "", err
	}
	dir, err = os.MkdirTemp(parent, "box-stone-") //nolint:forbidigo // a fresh private directory under box's root-owned state tree, never $TMPDIR
	if err != nil {
		return "", "", fmt.Errorf("making a directory for stepping-stone box %s: %w", version, err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }  //nolint:forbidigo // the fresh directory this call made under box's state tree
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:forbidigo // the fresh directory this call made under box's state tree
		cleanup()
		return "", "", fmt.Errorf("securing stepping-stone box %s's directory: %w", version, err)
	}
	staged, err := verifyRelease(ctx, o, version, dir, key)
	if err != nil {
		cleanup()
		return "", "", fmt.Errorf("verifying stepping-stone box %s: %w", version, err)
	}
	binary = filepath.Join(dir, "box")
	if err := os.Rename(staged, binary); err != nil { //nolint:forbidigo // inside the fresh 0700 directory this call made under box's state tree
		cleanup()
		return "", "", fmt.Errorf("placing stepping-stone box %s: %w", version, err)
	}
	_ = syncDir(dir)
	return dir, binary, nil
}

func (o Options) stoneParent() string {
	if o.StoneParent != "" {
		return o.StoneParent
	}
	return DefaultStoneParent
}

// prepareStoneParent makes the stone parent when it is missing and refuses one
// that is a link, not a directory, not the effective user's, or group/other
// writable. In a real run the effective user is root, so /var/lib/s5n is root's.
func prepareStoneParent(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:forbidigo // box's root-owned state tree: /var/lib/s5n is root's 0700
			return fmt.Errorf("making the stepping-stone directory %s: %w", dir, err)
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return fmt.Errorf("reading the stepping-stone directory %s: %w", dir, err)
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link. Remove it and run this again", dir)
	case !info.IsDir():
		return fmt.Errorf("%s is not a directory. Remove it and run this again", dir)
	case info.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("%s is writable by group or other. Run `chmod 700 %s`", dir, dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is not owned by root. Run `chown root: %s`", dir, dir)
	}
	return nil
}

// RunStone verifies box-v<version>, runs it with args from a fresh 0700
// directory, streams its input and output, and removes the directory when it
// exits or fails. A non-zero exit is a StoneExit carrying the status.
func RunStone(ctx context.Context, o Options, version string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	dir, binary, err := FetchStone(ctx, o, version)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }() //nolint:forbidigo // the fresh directory FetchStone made under box's state tree

	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Cancel = func() error { return os.ErrProcessDone }
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	defer say.Unbroken()()
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code := exit.ExitCode()
			if code <= 0 {
				code = 1
			}
			return StoneExit{Version: version, Code: code}
		}
		return fmt.Errorf("running stepping-stone box %s: %w", version, err)
	}
	return nil
}
