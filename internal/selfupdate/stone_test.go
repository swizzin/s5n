package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// scriptRelease builds a signed release serving script as its binary.
func scriptRelease(t *testing.T, version, script string) *fakeRelease {
	t.Helper()
	seed := testKey(t)
	release := releaseOf(t, seed, version)
	release.binary = []byte(script)
	release.sums = []byte(sumsLine(release.binary, binaryAsset()))
	release.signature = SignSums(seed, version, release.sums)
	return release
}

// stoneOptions is FetchStone's or RunStone's options with a private parent
// directory a test owns, never the host's /var/lib/s5n.
func stoneOptions(t *testing.T, server *httptest.Server, path string) (Options, string) {
	t.Helper()
	parent := t.TempDir()
	opts := options(server, path)
	opts.StoneParent = parent
	return opts, parent
}

func assertEmptyDir(t *testing.T, dir, what string) {
	t.Helper()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("%s left %v in %s (%v), want nothing", what, entries, dir, err)
	}
}

func TestStoneParentDefaultsToRootsStateTree(t *testing.T) {
	if got := (Options{}).stoneParent(); got != DefaultStoneParent {
		t.Fatalf("stoneParent() = %q, want %q", got, DefaultStoneParent)
	}
	if DefaultStoneParent != "/var/lib/s5n" {
		t.Fatalf("DefaultStoneParent = %q, want /var/lib/s5n", DefaultStoneParent)
	}
}

func TestFetchStoneVerifiesIntoAFreshPrivateDirectory(t *testing.T) {
	release := releaseOf(t, testKey(t), "0.7.0")
	server := release.serve(t)
	path := installDir(t, "old box")
	opts, parent := stoneOptions(t, server, path)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	// A packaged box still runs stones: nothing of box's is replaced.
	opts.Packaged = "apt"

	dir, binary, err := FetchStone(context.Background(), opts, "0.7.0")
	if err != nil {
		t.Fatalf("FetchStone: %v", err)
	}
	defer os.RemoveAll(dir)
	if filepath.Dir(dir) != parent {
		t.Fatalf("FetchStone made %s, want a fresh directory under %s", dir, parent)
	}
	if filepath.Dir(binary) != dir || filepath.Base(binary) != "box" {
		t.Fatalf("FetchStone returned %s in %s, want box in the fresh directory", binary, dir)
	}
	if dir == filepath.Dir(path) {
		t.Fatalf("the stone was written beside box at %s", dir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("stone directory mode is %04o, want 0700", perm)
	}
	binfo, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	if perm := binfo.Mode().Perm(); perm != 0o755 {
		t.Fatalf("stone binary mode is %04o, want 0755", perm)
	}
	assertContent(t, binary, release.binary)
	assertContent(t, path, []byte("old box"))
	assertDir(t, path, "box")
	assertEmptyDir(t, tmp, "FetchStone")
}

func TestFetchStoneMakesAMissingParent0700(t *testing.T) {
	release := releaseOf(t, testKey(t), "0.7.0")
	server := release.serve(t)
	path := installDir(t, "old box")
	opts := options(server, path)
	opts.StoneParent = filepath.Join(t.TempDir(), "state")
	parent := opts.StoneParent
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	dir, _, err := FetchStone(context.Background(), opts, "0.7.0")
	if err != nil {
		t.Fatalf("FetchStone: %v", err)
	}
	defer os.RemoveAll(dir)
	if filepath.Dir(dir) != parent {
		t.Fatalf("FetchStone made %s, want a directory under the made parent %s", dir, parent)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("made stone parent mode is %04o, want 0700", perm)
	}
	assertEmptyDir(t, tmp, "FetchStone")
}

func TestFetchStoneRefusesAnUnsafeParent(t *testing.T) {
	release := releaseOf(t, testKey(t), "0.7.0")
	server := release.serve(t)
	path := installDir(t, "old box")
	dir := t.TempDir()

	t.Run("a file", func(t *testing.T) {
		parent := filepath.Join(dir, "file")
		if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		opts := options(server, path)
		opts.StoneParent = parent
		if _, _, err := FetchStone(context.Background(), opts, "0.7.0"); err == nil ||
			!strings.Contains(err.Error(), "not a directory") {
			t.Fatalf("FetchStone = %v, want the not-a-directory refusal", err)
		}
		if len(release.asked) != 0 {
			t.Fatalf("an unsafe parent asked for %v, want nothing", release.asked)
		}
	})

	t.Run("group or other writable", func(t *testing.T) {
		parent := t.TempDir()
		if err := os.Chmod(parent, 0o777); err != nil {
			t.Fatal(err)
		}
		opts := options(server, path)
		opts.StoneParent = parent
		if _, _, err := FetchStone(context.Background(), opts, "0.7.0"); err == nil ||
			!strings.Contains(err.Error(), "writable by group or other") {
			t.Fatalf("FetchStone = %v, want the group/other-writable refusal", err)
		}
		assertEmptyDir(t, parent, "FetchStone")
	})

	t.Run("a symbolic link", func(t *testing.T) {
		target := filepath.Join(dir, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		opts := options(server, path)
		opts.StoneParent = link
		if _, _, err := FetchStone(context.Background(), opts, "0.7.0"); err == nil ||
			!strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("FetchStone = %v, want the link refusal", err)
		}
		assertEmptyDir(t, target, "FetchStone")
	})
}

func TestFetchStoneRefusesAnOwnerOtherThanTheRunningUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("a non-root test cannot make a directory owned by another user")
	}
	release := releaseOf(t, testKey(t), "0.7.0")
	server := release.serve(t)
	path := installDir(t, "old box")
	parent := t.TempDir()
	if err := os.Chown(parent, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	opts := options(server, path)
	opts.StoneParent = parent
	if _, _, err := FetchStone(context.Background(), opts, "0.7.0"); err == nil ||
		!strings.Contains(err.Error(), "is not owned by root") {
		t.Fatalf("FetchStone = %v, want the owner refusal", err)
	}
}

func TestFetchStoneRefusesWithoutRoot(t *testing.T) {
	release := releaseOf(t, testKey(t), "0.7.0")
	server := release.serve(t)
	path := installDir(t, "old box")
	opts, parent := stoneOptions(t, server, path)
	opts.Geteuid = func() int { return 1000 }

	if _, _, err := FetchStone(context.Background(), opts, "0.7.0"); err == nil ||
		!strings.Contains(err.Error(), "only as root") {
		t.Fatalf("FetchStone = %v, want the root refusal", err)
	}
	if len(release.asked) != 0 {
		t.Fatalf("a non-root stone asked for %v, want nothing", release.asked)
	}
	assertEmptyDir(t, parent, "FetchStone")
	assertContent(t, path, []byte("old box"))
}

func TestFetchStoneSharesTheSelfUpdateVerification(t *testing.T) {
	testKey(t) // box's key
	other := testKeyFor(t)
	release := releaseOf(t, other, "0.7.0")
	server := release.serve(t)
	path := installDir(t, "old box")
	opts, parent := stoneOptions(t, server, path)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	dir, binary, err := FetchStone(context.Background(), opts, "0.7.0")
	if err == nil {
		os.RemoveAll(dir)
		t.Fatal("FetchStone accepted a release signed by another key")
	}
	if !strings.Contains(err.Error(), "does not verify against the signing key") {
		t.Fatalf("FetchStone refused with %q, want the signature refusal", err)
	}
	if dir != "" || binary != "" {
		t.Fatalf("a refused stone returned %q, %q", dir, binary)
	}
	assertEmptyDir(t, parent, "a refused stone")
	assertEmptyDir(t, tmp, "a refused stone")
	assertContent(t, path, []byte("old box"))
}

func TestFetchStoneRefusesABoxWithNoSigningKeyBeforeFetching(t *testing.T) {
	release := releaseOf(t, testKey(t), "0.7.0")
	server := release.serve(t)
	path := installDir(t, "old box")
	opts, parent := stoneOptions(t, server, path)
	previous := signingKey
	signingKey = ""
	t.Cleanup(func() { signingKey = previous })

	if _, _, err := FetchStone(context.Background(), opts, "0.7.0"); err == nil ||
		!strings.Contains(err.Error(), "built without a signing key") {
		t.Fatalf("FetchStone = %v, want the missing-key refusal", err)
	}
	if len(release.asked) != 0 {
		t.Fatalf("a box with no key asked for %v, want nothing", release.asked)
	}
	assertEmptyDir(t, parent, "FetchStone")
	assertContent(t, path, []byte("old box"))
}

func TestRunStoneExecsTheVerifiedBinaryWithArgsAndCleansUp(t *testing.T) {
	argvDir := t.TempDir()
	argvFile := filepath.Join(argvDir, "argv")
	t.Setenv("STONE_ARGV", argvFile)
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"$STONE_ARGV\"\n" +
		"echo stone-stdout\n" +
		"echo stone-stderr >&2\n"
	release := scriptRelease(t, "0.7.0", script)
	server := release.serve(t)
	path := installDir(t, "old box")
	opts, parent := stoneOptions(t, server, path)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	args := []string{"update", "--hold-box", "--chart-version", "0.9.30", "--yes"}
	var stdout, stderr bytes.Buffer
	if err := RunStone(context.Background(), opts, "0.7.0", args, strings.NewReader("input"), &stdout, &stderr); err != nil {
		t.Fatalf("RunStone: %v", err)
	}
	got, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("the stone did not record its arguments: %v", err)
	}
	gotArgs := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n")
	if !slices.Equal(gotArgs, args) {
		t.Fatalf("stone argv = %q, want %q", gotArgs, args)
	}
	if !strings.Contains(stdout.String(), "stone-stdout") {
		t.Fatalf("stone stdout %q did not stream through", stdout.String())
	}
	if !strings.Contains(stderr.String(), "stone-stderr") {
		t.Fatalf("stone stderr %q did not stream through", stderr.String())
	}
	assertContent(t, path, []byte("old box"))
	assertDir(t, path, "box")
	assertEmptyDir(t, parent, "RunStone")
	assertEmptyDir(t, tmp, "RunStone")
}

func TestRunStoneReturnsItsExitStatusAndRemovesTheDirectory(t *testing.T) {
	release := scriptRelease(t, "0.7.0", "#!/bin/sh\nexit 7\n")
	server := release.serve(t)
	path := installDir(t, "old box")
	opts, parent := stoneOptions(t, server, path)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	err := RunStone(context.Background(), opts, "0.7.0", []string{"update"}, nil, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil {
		t.Fatal("RunStone reported a stone that exited 7 as success")
	}
	var exit StoneExit
	if !errors.As(err, &exit) || exit.Code != 7 || exit.Version != "0.7.0" {
		t.Fatalf("RunStone returned %v, want StoneExit with code 7", err)
	}
	assertEmptyDir(t, parent, "a failed stone")
	assertEmptyDir(t, tmp, "a failed stone")
	assertContent(t, path, []byte("old box"))
}

func TestRunStoneNeverRunsAnUnverifiedBinary(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	script := "#!/bin/sh\ntouch \"" + marker + "\"\n"
	testKey(t) // box's key
	other := testKeyFor(t)
	rel := releaseOf(t, other, "0.7.0")
	rel.binary = []byte(script)
	rel.sums = []byte(sumsLine(rel.binary, binaryAsset()))
	rel.signature = SignSums(other, "0.7.0", rel.sums)
	server := rel.serve(t)
	path := installDir(t, "old box")
	opts, parent := stoneOptions(t, server, path)

	err := RunStone(context.Background(), opts, "0.7.0", []string{"update"}, nil, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "does not verify against the signing key") {
		t.Fatalf("RunStone = %v, want the signature refusal", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an unverified stone ran and left the marker: %v", err)
	}
	assertEmptyDir(t, parent, "RunStone")
}

func TestAStoneThatFinishesAfterCtrlCSucceeded(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	t.Setenv("STONE_STARTED", started)
	release := scriptRelease(t, "0.7.0", "#!/bin/sh\ntouch \"$STONE_STARTED\"\nsleep 0.3\necho finished\n")
	server := release.serve(t)
	opts, _ := stoneOptions(t, server, installDir(t, "old box"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for {
			if _, err := os.Stat(started); err == nil {
				cancel()
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	var stdout bytes.Buffer
	if err := RunStone(ctx, opts, "0.7.0", nil, nil, &stdout, &bytes.Buffer{}); err != nil || !strings.Contains(stdout.String(), "finished") {
		t.Fatalf("RunStone = %v, stdout %q; want the update to finish and pass", err, stdout.String())
	}
}
