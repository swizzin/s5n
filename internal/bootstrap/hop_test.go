package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

// hopHost is one k0s host as a hop sees it: the binary at a path, a runner that answers
// from what that file holds, and a readiness check that answers without a cluster.
type hopHost struct {
	bin     string
	backups string
	oldBody []byte
	newBody []byte
	oldTag  string
	newTag  string
	// failStart is a release that is downloaded, summed and will not run.
	failStart bool
	// failBackup refuses the archive, which is the one refusal before anything changes.
	failBackup bool
	kubelet    string
	ips        []string
	trace      []string
	fetched    []string
}

func newHopHost(t *testing.T) *hopHost {
	t.Helper()
	dir := t.TempDir()
	f := &hopHost{
		bin:     filepath.Join(dir, "k0s"),
		backups: filepath.Join(dir, "backups"),
		oldBody: []byte("#!/bin/sh\n# k0s v1.37.2+k0s.1\n"),
		newBody: []byte("#!/bin/sh\n# k0s v1.37.3+k0s.0\n"),
		oldTag:  "v1.37.2+k0s.1",
		newTag:  "v1.37.3+k0s.0",
		kubelet: "v1.37.2+k0s",
		ips:     []string{"192.0.2.10"},
	}
	if err := os.WriteFile(f.bin, f.oldBody, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *hopHost) Fetch(_ context.Context, url string) (io.ReadCloser, error) {
	f.fetched = append(f.fetched, url)
	return io.NopCloser(bytes.NewReader(f.newBody)), nil
}

// Run answers from the binary on disk: a hop that renamed the staged file into place is
// the only thing that makes `k0s version` say the new tag.
func (f *hopHost) Run(_ context.Context, path string, args ...string) ([]byte, error) {
	f.trace = append(f.trace, strings.Join(args, " "))
	switch args[0] {
	case "version":
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if bytes.Equal(body, f.newBody) {
			return []byte(f.newTag + "\n"), nil
		}
		return []byte(f.oldTag + "\n"), nil
	case "backup":
		if f.failBackup {
			return []byte("backup failed"), errors.New("exit status 1")
		}
		name := filepath.Join(args[2], "k0s_backup_2026-12-06T10_00_00_000Z.tar.gz")
		return nil, os.WriteFile(name, []byte("archive"), 0o600)
	case "stop":
		return nil, nil
	case "start":
		// A broken release is broken: the old binary beside it still starts, which is
		// what makes the rollback the same command.
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if f.failStart && bytes.Equal(body, f.newBody) {
			return []byte("k0s.service: Main process exited, code=exited, status=1/FAILURE"), errors.New("exit status 1")
		}
		return nil, nil
	}
	return nil, nil
}

func (f *hopHost) Ready(context.Context) error { return nil }

func (f *hopHost) NodeIPs(context.Context) ([]string, error) { return f.ips, nil }

func (f *hopHost) KubeletVersion(context.Context) (string, error) { return f.kubelet, nil }

func (f *hopHost) hop(t *testing.T, version string) (K0sHopResult, error) {
	t.Helper()
	out := &say.Plain{W: &strings.Builder{}}
	clock := time.Unix(0, 0)
	return K0sHop{
		BinPath:  f.bin,
		Backups:  f.backups,
		Fetch:    f,
		Run:      f,
		Ready:    f,
		Kubelets: f,
		Say:      out,
		Timeout:  3 * time.Second,
		Interval: time.Second,
		Now:      func() time.Time { return clock },
		Sleep:    func(d time.Duration) { clock = clock.Add(d) },
	}.Hop(context.Background(), release.Versions{
		K0s:       version,
		K0sSHA256: map[string]string{runtime.GOARCH: sumOf(f.newBody)},
	})
}

func sumOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func (f *hopHost) binary(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile(f.bin)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// The hop: one verified download, one backup, stop, the old binary kept, start, the
// version checked, and an archive left for the next rollback.
func TestAHopMovesK0sAndKeepsTheOldBinary(t *testing.T) {
	f := newHopHost(t)
	res, err := f.hop(t, f.newTag)
	if err != nil {
		t.Fatalf("hop: %v", err)
	}
	if !res.Changed || res.From != f.oldTag || res.To != f.newTag || res.Restored {
		t.Fatalf("result %+v, want %s -> %s changed", res, f.oldTag, f.newTag)
	}
	if !bytes.Equal(f.binary(t), f.newBody) {
		t.Error("the binary at the k0s path is not the release the chart pins")
	}
	previous, err := os.ReadFile(f.bin + ".previous")
	if err != nil || !bytes.Equal(previous, f.oldBody) {
		t.Errorf("the binary a hop replaced is not kept at %s.previous: %v", f.bin, err)
	}
	if _, err := os.Stat(res.Backup); err != nil {
		t.Errorf("the hop made no archive: %v", err)
	}
	want := []string{"version", "backup --save-path " + f.backups, "stop", "start", "version"}
	if got := strings.Join(f.trace, " · "); !strings.HasPrefix(got, strings.Join(want, " · ")) {
		t.Errorf("the hop ran %q, want it to begin %q", got, strings.Join(want, " · "))
	}
	if len(f.fetched) != 1 || !strings.Contains(f.fetched[0], f.newTag) {
		t.Errorf("fetched %q, want one download of %s", f.fetched, f.newTag)
	}
}

// A release that will not run leaves the box on the version it had, with the old binary
// back at the path: a patch hop needs no restore, because the API server wrote nothing
// the old one cannot read.
func TestAFailedPatchHopPutsTheOldVersionBack(t *testing.T) {
	f := newHopHost(t)
	f.failStart = true
	res, err := f.hop(t, f.newTag)
	if err == nil {
		t.Fatal("a hop whose k0s did not start reported success")
	}
	if !res.Restored {
		t.Errorf("result %+v: the hop does not say it is back on %s", res, f.oldTag)
	}
	if !strings.Contains(err.Error(), "back on "+f.oldTag) {
		t.Errorf("the failure does not name the version it is back on: %v", err)
	}
	if !bytes.Equal(f.binary(t), f.oldBody) {
		t.Error("the binary at the path is not the version box is back on")
	}
	for _, call := range f.trace {
		if strings.HasPrefix(call, "restore ") {
			t.Errorf("a patch hop restored the archive: %q", f.trace)
		}
	}
}

// A minor hop restores the archive before it starts the old binary: a newer API server
// may have migrated what kine holds, and the old one only starts against the backup.
func TestAFailedMinorHopRestoresTheArchive(t *testing.T) {
	f := newHopHost(t)
	f.newTag, f.kubelet = "v1.38.0+k0s.0", "v1.37.2+k0s"
	f.failStart = true
	res, err := f.hop(t, f.newTag)
	if err == nil || !res.Restored {
		t.Fatalf("a failed minor hop: %+v, %v", res, err)
	}
	var restored bool
	for _, call := range f.trace {
		if strings.HasPrefix(call, "restore ") && strings.Contains(call, res.Backup) && strings.Contains(call, "--config-out") {
			restored = true
		}
	}
	if !restored {
		t.Errorf("a minor hop did not restore %s: %q", res.Backup, f.trace)
	}
	if !bytes.Equal(f.binary(t), f.oldBody) {
		t.Error("the binary at the path is not the version box is back on")
	}
}

// No archive is no hop: the controller is untouched, and the failure says why.
func TestAHopWithoutABackupChangesNothing(t *testing.T) {
	f := newHopHost(t)
	f.failBackup = true
	_, err := f.hop(t, f.newTag)
	if err == nil {
		t.Fatal("a hop with no archive carried on")
	}
	if !strings.Contains(err.Error(), "no k0s backup") {
		t.Errorf("the failure does not say the backup stopped it: %v", err)
	}
	if !bytes.Equal(f.binary(t), f.oldBody) {
		t.Error("the binary moved without an archive")
	}
	for _, call := range f.trace {
		if call == "stop" || call == "start" {
			t.Errorf("the controller was touched without an archive: %q", f.trace)
		}
	}
}

// A release already running is no hop, and a release behind what runs is no hop either:
// box only moves k0s forward, and a hand upgrade is the operator's.
func TestAHopIsSilentAtTheSameVersionAndBehindIt(t *testing.T) {
	f := newHopHost(t)
	res, err := f.hop(t, f.oldTag)
	if err != nil || res.Changed {
		t.Fatalf("same release: %+v, %v", res, err)
	}
	if len(f.trace) != 1 || f.trace[0] != "version" {
		t.Errorf("a hop at the running version ran %q, want one version read", f.trace)
	}
	f.trace = nil
	res, err = f.hop(t, "v1.36.9+k0s.0")
	if err != nil || res.Changed {
		t.Fatalf("an older pin: %+v, %v", res, err)
	}
	if len(f.trace) != 1 || f.trace[0] != "version" {
		t.Errorf("a hop at an older pin ran %q, want one version read", f.trace)
	}
	if !bytes.Equal(f.binary(t), f.oldBody) {
		t.Error("an older pin moved the binary backwards")
	}
}

// A binary and a node that disagree mean someone moved one by hand, and the hop stops
// before it writes anything.
func TestAHopRefusesWhenTheNodeRunsAnotherVersion(t *testing.T) {
	f := newHopHost(t)
	f.kubelet = "v1.36.9+k0s"
	_, err := f.hop(t, f.newTag)
	if err == nil {
		t.Fatal("the hop carried on over a kubelet the binary does not match")
	}
	if !strings.Contains(err.Error(), f.kubelet) || !strings.Contains(err.Error(), f.oldTag) {
		t.Errorf("the refusal names neither version: %v", err)
	}
	if len(f.trace) != 1 {
		t.Errorf("the hop ran %q after the cross-check refused", f.trace)
	}
}

// Two archives are kept: the one just made and the one before it, never a third.
func TestAHopKeepsTheLastTwoBackups(t *testing.T) {
	f := newHopHost(t)
	if err := os.MkdirAll(f.backups, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"k0s_backup_2026-12-01T10_00_00_000Z.tar.gz",
		"k0s_backup_2026-12-02T10_00_00_000Z.tar.gz",
		"k0s_backup_2026-12-03T10_00_00_000Z.tar.gz",
	} {
		if err := os.WriteFile(filepath.Join(f.backups, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.hop(t, f.newTag); err != nil {
		t.Fatalf("hop: %v", err)
	}
	entries, err := os.ReadDir(f.backups)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := "k0s_backup_2026-12-03T10_00_00_000Z.tar.gz, k0s_backup_2026-12-06T10_00_00_000Z.tar.gz"
	if got := strings.Join(names, ", "); got != want {
		t.Errorf("kept %q, want %q", got, want)
	}
}

// A hop downloads from the base it was given: that is what lets the e2e serve the bytes
// whose sum the chart pins, a release that is downloaded and will not run.
func TestAHopDownloadsFromTheBaseItWasGiven(t *testing.T) {
	f := newHopHost(t)
	out := &say.Plain{W: &strings.Builder{}}
	clock := time.Unix(0, 0)
	hop := K0sHop{
		BinPath:     f.bin,
		Backups:     f.backups,
		ReleaseBase: "http://127.0.0.1:9/fixtures",
		Fetch:       f,
		Run:         f,
		Ready:       f,
		Kubelets:    f,
		Say:         out,
		Timeout:     3 * time.Second,
		Interval:    time.Second,
		Now:         func() time.Time { return clock },
		Sleep:       func(d time.Duration) { clock = clock.Add(d) },
	}
	if _, err := hop.Hop(context.Background(), release.Versions{
		K0s:       f.newTag,
		K0sSHA256: map[string]string{runtime.GOARCH: sumOf(f.newBody)},
	}); err != nil {
		t.Fatalf("hop: %v", err)
	}
	if len(f.fetched) != 1 || !strings.HasPrefix(f.fetched[0], "http://127.0.0.1:9/fixtures/") {
		t.Errorf("fetched %q, want the base it was given", f.fetched)
	}
}

// The archive is the cluster's keys and its database: box makes its directory root's 0700
// even when something made it first, and its default is the state tree, not config.
func TestTheArchiveDirectoryIsRootsOwn(t *testing.T) {
	f := newHopHost(t)
	if err := os.MkdirAll(f.backups, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.backups, 0o755); err != nil {
		t.Fatal(err)
	}
	out := &say.Plain{W: &strings.Builder{}}
	clock := time.Unix(0, 0)
	if _, err := (K0sHop{
		BinPath:  f.bin,
		Backups:  f.backups,
		Fetch:    f,
		Run:      f,
		Ready:    f,
		Kubelets: f,
		Say:      out,
		Timeout:  3 * time.Second,
		Interval: time.Second,
		Now:      func() time.Time { return clock },
		Sleep:    func(d time.Duration) { clock = clock.Add(d) },
	}).Hop(context.Background(), release.Versions{
		K0s:       f.newTag,
		K0sSHA256: map[string]string{runtime.GOARCH: sumOf(f.newBody)},
	}); err != nil {
		t.Fatalf("hop: %v", err)
	}
	info, err := os.Stat(f.backups)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("%s is %04o, want 0700: it holds the cluster's keys", f.backups, perm)
	}
	if K0sBackupsDir != "/var/lib/s5n/k0s-backups" {
		t.Errorf("the archive directory is %q, want the state tree", K0sBackupsDir)
	}
}
