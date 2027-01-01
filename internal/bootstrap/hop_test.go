package bootstrap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"maps"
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
	bin             string
	backups         string
	state           string
	restoresNothing bool
	staysUp         bool
	neverReady      bool
	failed          bool
	failKubectl     bool
	oldBody         []byte
	newBody         []byte
	oldTag          string
	newTag          string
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
		state:   filepath.Join(dir, "state"),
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
	f.writeState(t, "db/state.db", "old database")
	f.writeState(t, "manifests/coredns/coredns.yaml", "old manifest")
	return f
}

func (f *hopHost) writeState(t *testing.T, name, body string) {
	t.Helper()
	path := filepath.Join(f.state, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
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
		return nil, writeK0sBackup(name, k0sNodeConfig(f.ips[0]))
	case "restore":
		if out, err := k0sRestore(args[1]); err != nil || f.restoresNothing {
			return out, err
		}
		manifests := filepath.Join(f.state, "manifests", "coredns")
		return nil, errors.Join(
			os.WriteFile(filepath.Join(f.state, "db", "state.db"), []byte("the database"), 0o600),
			os.MkdirAll(manifests, 0o755),
			os.WriteFile(filepath.Join(manifests, "coredns.yaml"), []byte("old manifest"), 0o600))
	case "stop":
		if f.staysUp && path == "systemctl" {
			return []byte("Job for k0scontroller.service canceled"), errors.New("exit status 1")
		}
		return nil, nil
	case "kubectl":
		if f.failKubectl {
			return []byte("error: timed out waiting for the condition"), errors.New("exit status 1")
		}
		return nil, nil
	case "reset-failed":
		f.failed = false
		return nil, nil
	case "start":
		// A broken release is broken: the old binary beside it still starts, which is
		// what makes the rollback the same command.
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if f.failed {
			return []byte("Error: service in failed state"), errors.New("exit status 1")
		}
		if f.neverReady && bytes.Equal(body, f.newBody) {
			f.failed = true
			return nil, nil
		}
		if f.failStart && bytes.Equal(body, f.newBody) {
			return []byte("k0s.service: Main process exited, code=exited, status=1/FAILURE"), errors.New("exit status 1")
		}
		return nil, nil
	}
	return nil, nil
}

func writeK0sBackup(path, config string) error {
	var buf bytes.Buffer
	zipped := gzip.NewWriter(&buf)
	out := tar.NewWriter(zipped)
	for _, file := range []struct{ name, body string }{
		{"kine-state-backup.db", "the database"},
		{"pki/ca.key", "the key"},
		{"k0s.yaml", config},
	} {
		if err := out.WriteHeader(&tar.Header{Name: file.name, Mode: 0o600, Size: int64(len(file.body))}); err != nil {
			return err
		}
		if _, err := io.WriteString(out, file.body); err != nil {
			return err
		}
	}
	if err := errors.Join(out.Close(), zipped.Close()); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o600)
}

func readK0sBackup(path string) (map[string]string, error) {
	in, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	unzipped, err := gzip.NewReader(in)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for r := tar.NewReader(unzipped); ; {
		header, err := r.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		files[header.Name] = string(body)
	}
}

func k0sRestore(path string) ([]byte, error) {
	files, err := readK0sBackup(path)
	if err != nil {
		return nil, err
	}
	values, err := k0sConfigValues([]byte(files["k0s.yaml"]))
	if err != nil {
		return nil, err
	}
	if values["spec.storage.type"] != "kine" {
		return []byte("Error: failed to restore on step `etcd`: etcd snapshot not found"), errors.New("exit status 1")
	}
	return nil, nil
}

func (f *hopHost) Ready(context.Context) error {
	if f.failed {
		return errors.New("connection refused")
	}
	return nil
}

func (f *hopHost) NodeIPs(context.Context) ([]string, error) { return f.ips, nil }

func (f *hopHost) KubeletVersion(context.Context) (string, error) { return f.kubelet, nil }

func (f *hopHost) hop(t *testing.T, version string) (K0sHopResult, error) {
	t.Helper()
	out := &say.Plain{W: &strings.Builder{}}
	clock := time.Unix(0, 0)
	return K0sHop{
		BinPath:  f.bin,
		StateDir: f.state,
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
	want := []string{"version", "backup --save-path " + f.backups, "stop", "reset-failed k0scontroller", "start", "version"}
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
		if strings.HasPrefix(call, "restore ") || strings.HasPrefix(call, "kubectl ") {
			t.Errorf("a patch hop restored the archive: %q", f.trace)
		}
	}
}

// A minor hop restores the archive before it starts the old binary: a newer API server
// may have migrated what kine holds, and the old one only starts against the backup.
func TestAFailedRestartStillSaysTheOldK0sIsBack(t *testing.T) {
	f := newHopHost(t)
	f.newTag, f.kubelet = "v1.38.0+k0s.0", "v1.37.2+k0s"
	f.failStart, f.failKubectl = true, true
	res, err := f.hop(t, f.newTag)
	if !res.Restored || err == nil || !strings.Contains(err.Error(), "back on "+f.oldTag) || !strings.Contains(err.Error(), "couldn't restart pods") {
		t.Fatalf("result %+v: %v", res, err)
	}
	for _, want := range []string{"kube-proxy", "coredns", "kube-router", "metallb-system", "cert-manager", "envoy-gateway-system"} {
		if !strings.Contains(strings.Join(f.trace, "\n"), want) {
			t.Errorf("%s was not restarted: %q", want, f.trace)
		}
	}
}

func TestAHopToAK0sThatNeverGetsReadyStartsTheOldOneAgain(t *testing.T) {
	f := newHopHost(t)
	f.neverReady = true
	res, err := f.hop(t, f.newTag)
	if err == nil || !res.Restored {
		t.Fatalf("result %+v, %v: want a failed hop that is back on %s", res, err, f.oldTag)
	}
	if !bytes.Equal(f.binary(t), f.oldBody) || f.failed {
		t.Errorf("the old k0s is not running: %q", f.trace)
	}
}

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
	calls := strings.Join(f.trace, "\n")
	start, proxy := strings.LastIndex(calls, "\nstart"), strings.Index(calls, "-l k8s-app=kube-proxy")
	if start < 0 || proxy < start {
		t.Errorf("kube-proxy does not start again after the restore: %q", f.trace)
	}
	if strings.Contains(calls, "seedbox") {
		t.Errorf("an app restarted: %q", f.trace)
	}
	if !bytes.Equal(f.binary(t), f.oldBody) {
		t.Error("the binary at the path is not the version box is back on")
	}
}

func configValues(t *testing.T, config string) map[string]string {
	t.Helper()
	values, err := k0sConfigValues([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func rewriteK0sBackup(t *testing.T, config string) map[string]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "k0s_backup.tar.gz")
	if err := writeK0sBackup(path, config); err != nil {
		t.Fatal(err)
	}
	if err := nameK0sStorage(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the backup is %v, want 0600", info.Mode().Perm())
	}
	files, err := readK0sBackup(path)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func (f *hopHost) stateFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(f.state, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(f.state, path)
		files[name] = string(body)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestARestoreKeepsNothingTheNewK0sWrote(t *testing.T) {
	f := newHopHost(t)
	f.newTag, f.kubelet = "v1.38.0+k0s.0", "v1.37.2+k0s"
	f.failStart = true
	f.writeState(t, "db/state.db-wal", "written by the new k0s")
	f.writeState(t, "db/state.db-shm", "written by the new k0s")
	f.writeState(t, "manifests/new/new.yaml", "written by the new k0s")
	if res, err := f.hop(t, f.newTag); err == nil || !res.Restored {
		t.Fatalf("a failed minor hop: %+v, %v", res, err)
	}
	want := map[string]string{"db/state.db": "the database", "manifests/coredns/coredns.yaml": "old manifest"}
	if got := f.stateFiles(t); !maps.Equal(got, want) {
		t.Errorf("k0s's state is %v, want %v", got, want)
	}
}

func TestAK0sThatDoesNotStopIsNotBack(t *testing.T) {
	for _, tag := range []string{"v1.37.3+k0s.0", "v1.38.0+k0s.0"} {
		t.Run(tag, func(t *testing.T) {
			f := newHopHost(t)
			f.newTag = tag
			f.failStart, f.staysUp = true, true
			before := f.stateFiles(t)
			res, err := f.hop(t, f.newTag)
			if err == nil || res.Restored || !res.RollbackFailed {
				t.Errorf("a k0s that did not stop: %+v, %v", res, err)
			}
			if got := f.stateFiles(t); !maps.Equal(got, before) {
				t.Errorf("k0s's state is %v, want %v", got, before)
			}
		})
	}
}

func TestARestoreWithoutADatabaseIsAFailure(t *testing.T) {
	f := newHopHost(t)
	f.newTag, f.kubelet = "v1.38.0+k0s.0", "v1.37.2+k0s"
	f.failStart, f.restoresNothing = true, true
	res, err := f.hop(t, f.newTag)
	if err == nil || res.Restored || !res.RollbackFailed || !strings.Contains(err.Error(), "did not restore its database") {
		t.Errorf("a restore that copied nothing: %+v, %v", res, err)
	}
}

func TestTheBackupNamesItsStorage(t *testing.T) {
	for _, tt := range []struct{ name, config, kind string }{
		{"box's config", k0sNodeConfig("192.0.2.10"), "kine"},
		{"box's dual-stack config", k0sDualStackConfig("192.0.2.10"), "kine"},
		{"a config with a storage type", "spec:\n  storage:\n    type: etcd\n", "etcd"},
		{"a config with storage and no type", "spec:\n  storage:\n    etcd:\n      peerAddress: 192.0.2.10\n", ""},
		{"a config with no spec", "kind: ClusterConfig\n", "kine"},
		{"a config with an empty spec", "kind: ClusterConfig\nspec:\n", "kine"},
		{"values YAML versions read differently", "spec:\n  telemetry:\n    enabled: yes\n  controllerManager:\n    extraArgs:\n      since: 2026-01-01\n", "kine"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := rewriteK0sBackup(t, tt.config)
			if files["kine-state-backup.db"] != "the database" || files["pki/ca.key"] != "the key" {
				t.Errorf("the other files changed: %q", files)
			}
			want := configValues(t, tt.config)
			if tt.kind != "" {
				want["spec.storage.type"] = tt.kind
			}
			if got := configValues(t, files["k0s.yaml"]); !maps.Equal(got, want) {
				t.Errorf("the config is %v, want %v", got, want)
			}
		})
	}
}

func TestADamagedBackupIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k0s_backup.tar.gz")
	if err := writeK0sBackup(path, k0sNodeConfig("192.0.2.10")); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	badSum := bytes.Clone(good)
	badSum[len(badSum)-5] ^= 0xff
	for name, damaged := range map[string][]byte{
		"not an archive": []byte("not an archive"),
		"cut short":      good[:len(good)/2],
		"bad checksum":   badSum,
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, damaged, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := nameK0sStorage(path); err == nil {
				t.Error("a damaged backup was accepted")
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, damaged) {
				t.Errorf("the backup changed: %v", err)
			}
		})
	}
}

type interruptedHost struct {
	*hopHost
	at        string
	during    bool
	interrupt context.CancelFunc
	running   bool
}

func (h *interruptedHost) Run(ctx context.Context, path string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if h.during && args[0] == h.at {
		h.during, h.running = false, false
		h.interrupt()
		return nil, ctx.Err()
	}
	out, err := h.hopHost.Run(ctx, path, args...)
	switch args[0] {
	case "stop":
		h.running = false
	case "start":
		h.running = err == nil
	}
	if args[0] == h.at {
		h.interrupt()
	}
	return out, err
}

func TestAnInterruptedHopStartsTheOldVersion(t *testing.T) {
	for _, tt := range []struct {
		name, at string
		during   bool
	}{
		{"while k0s stops", "stop", true},
		{"after k0s stopped", "stop", false},
		{"while k0s starts", "start", true},
		{"after k0s started", "start", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := &interruptedHost{hopHost: newHopHost(t), at: tt.at, during: tt.during, interrupt: cancel, running: true}
			if err := os.WriteFile(h.bin+".previous", []byte("an older k0s"), 0o755); err != nil {
				t.Fatal(err)
			}
			res, err := K0sHop{
				BinPath: h.bin, StateDir: h.state, Backups: h.backups, Fetch: h, Run: h, Ready: h, Kubelets: h,
				Timeout: time.Second, Interval: time.Millisecond,
			}.Hop(ctx, release.Versions{K0s: h.newTag, K0sSHA256: map[string]string{runtime.GOARCH: sumOf(h.newBody)}})
			if err == nil || !res.Restored {
				t.Errorf("the interrupted hop: %+v, %v", res, err)
			}
			if !h.running {
				t.Error("k0s is stopped")
			}
			if !bytes.Equal(h.binary(t), h.oldBody) {
				t.Error("the binary at the path is not the old version")
			}
		})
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
		StateDir: f.state,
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
