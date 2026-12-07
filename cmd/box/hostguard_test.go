package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/hostguard/nft"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/selfupdate"
)

func guardTestSpec(t *testing.T) hostguard.Spec {
	t.Helper()
	spec, err := hostguard.Normalize(hostguard.Spec{V4: []string{"10.244.0.0/16"}})
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// A host where box installs the cluster itself gets the guard without a question:
// the install is the acknowledgement, and the file carries the answer so no later
// run asks.
func TestABoxInstalledClusterTurnsTheGuardOnWithoutAsking(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "cluster.yaml")
	state := guardState(record, false, false, bootstrap.ActionInstall)
	if state.TrustedError != "" {
		t.Skipf("this host's process table is not readable: %v", state.TrustedError)
	}
	if !state.On || state.Ask || state.Off {
		t.Fatalf("state = %+v, want on with no question", state)
	}
	if !state.SaveNow {
		t.Fatal("the answer is not recorded, so a later run asks")
	}
	if state.Save == nil {
		t.Fatal("no way to keep the answer")
	}
	if err := state.Save(true); err != nil {
		t.Fatal(err)
	}
	conf, _, err := hostconf.Load(hostconf.Path(record))
	if err != nil {
		t.Fatal(err)
	}
	if !conf.GuardSet || !conf.Guard {
		t.Fatalf("the saved answer reads back as %+v", conf)
	}
}

// A cluster box did not install still asks: the guard changes the operator's host,
// and box only decides that for a host it set up.
func TestAClusterBoxDidNotInstallStillAsks(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "cluster.yaml")
	for _, action := range []bootstrap.Action{bootstrap.ActionUseCluster, bootstrap.ActionUseManaged} {
		state := guardState(record, false, false, action)
		if state.TrustedError != "" {
			t.Skipf("this host's process table is not readable: %v", state.TrustedError)
		}
		if !state.Ask || state.On || state.Off {
			t.Errorf("%s: state = %+v, want a question", action, state)
		}
		if state.SaveNow {
			t.Errorf("%s: a question's answer is kept, not recorded unasked", action)
		}
	}
}

// --yes still means on, and is written as an answer: the docs say the answer is
// kept, so a later interactive run does not ask a box that already answered.
func TestYesStillMeansOnAndIsKept(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "cluster.yaml")
	state := guardState(record, true, false, bootstrap.ActionUseCluster)
	if state.TrustedError != "" {
		t.Skipf("this host's process table is not readable: %v", state.TrustedError)
	}
	if !state.On || state.Ask {
		t.Fatalf("state = %+v, want --yes to mean on", state)
	}
	if !state.SaveNow {
		t.Error("--yes answered and was not recorded")
	}
}

// A file that says off is root's answer even on a host box installed: nothing
// turns the guard on behind it.
func TestAFilesOffIsHonouredOnABoxInstalledCluster(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "cluster.yaml")
	if err := os.WriteFile(hostconf.Path(record), []byte("guard:\n  host: off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := guardState(record, false, false, bootstrap.ActionInstall)
	if state.TrustedError != "" {
		t.Skipf("this host's process table is not readable: %v", state.TrustedError)
	}
	if !state.Off || state.On || state.Ask {
		t.Fatalf("state = %+v, want the file's off", state)
	}
	if state.SaveNow {
		t.Error("a decided off was recorded again")
	}
}

// The run ends by saying the guard is on and the one line that turns it off, in
// the words the update already uses.
func TestTheRunSaysTheGuardIsOnAndHowToTurnItOff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "box.yaml")
	if err := os.WriteFile(path, []byte("guard:\n  host: on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, ok := guardSummary(path, filepath.Join(dir, "guard-state"))
	if !ok {
		t.Fatalf("a box with the guard on says nothing about it")
	}
	if len(rows) != 2 {
		t.Fatalf("the guard's block is %d rows, want two:\n%+v", len(rows), rows)
	}
	if rows[0].Mark != say.MarkDone || rows[0].Name != "host guard" {
		t.Errorf("the first row is %+v, want the guard's own", rows[0])
	}
	if facts := strings.Join(rows[0].Facts, " · "); !strings.Contains(facts, "on") ||
		!strings.Contains(facts, "restricts pod network access from the host") {
		t.Errorf("the first row's facts = %q", facts)
	}
	if rows[0].Facts[0] != "on" {
		t.Errorf("the guard's state is %q, want on first", rows[0].Facts[0])
	}
	if facts := strings.Join(rows[1].Facts, " · "); facts != "set guard.host to off in box.yaml, then" {
		t.Errorf("the way off = %q, want the update's own words", facts)
	}
	if rows[1].Command != "sudo box bootstrap" {
		t.Errorf("the way off's command = %q, want the one bootstrap runs", rows[1].Command)
	}

	for name, body := range map[string]string{
		"off":     "guard:\n  host: off\n",
		"absent":  "update:\n  timer: on\n",
		"missing": "",
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "box.yaml")
			if body != "" {
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if rows, ok := guardSummary(p, filepath.Join(t.TempDir(), "guard-state")); ok {
				t.Errorf("a guard that is not on still says %+v", rows)
			}
		})
	}
}

// A host box recorded as unable to filter is not one that ends with the guard on:
// root's file says on, and the run does not claim a rule that is not there.
func TestTheRunSaysNothingAboutAGuardItsKernelCannotFilter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "box.yaml")
	if err := os.WriteFile(path, []byte("guard:\n  host: on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "guard-state")
	if err := hostguard.WriteCannotFilter(statePath, time.Now()); err != nil {
		t.Fatal(err)
	}
	if rows, ok := guardSummary(path, statePath); ok {
		t.Errorf("a host that cannot filter still says %+v", rows)
	}
}

func TestGuardPlanOnlyNeverReachesTheWriter(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "cluster.yaml")
	h := guardRun{record: record, planOnly: true}.host()
	if h == nil {
		t.Fatal("a plan-only run has no host seam at all")
	}
	if err := h.Write(context.Background(), guardTestSpec(t)); !errors.Is(err, nft.ErrPlanOnly) {
		t.Fatalf("Write = %v, want ErrPlanOnly", err)
	}
	if _, err := os.Stat(hostguard.Path(record)); !os.IsNotExist(err) {
		t.Errorf("plan-only wrote the guard record: %v", err)
	}
	if err := h.Remove(context.Background()); !errors.Is(err, nft.ErrPlanOnly) {
		t.Errorf("Remove = %v, want ErrPlanOnly", err)
	}
}

func TestGuardStateFollowsTheFileAndTheFlag(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "cluster.yaml")
	path := hostconf.Path(record)
	write := func(t *testing.T, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		file  string
		check func(*testing.T, platform.GuardState)
	}{
		{"absent asks", "update:\n  timer: on\n", func(t *testing.T, s platform.GuardState) {
			if !s.Ask || s.On || s.Off {
				t.Errorf("state = %+v, want a question", s)
			}
		}},
		{"on is on", "guard:\n  host: on\n", func(t *testing.T, s platform.GuardState) {
			if !s.On || s.Ask {
				t.Errorf("state = %+v, want on", s)
			}
		}},
		{"off is off", "guard:\n  host: off\n", func(t *testing.T, s platform.GuardState) {
			if !s.Off || s.Ask {
				t.Errorf("state = %+v, want off", s)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, tc.file)
			state := guardState(record, false, false, bootstrap.ActionUseCluster)
			if state.TrustedError != "" {
				t.Skipf("this host's process table is not readable: %v", state.TrustedError)
			}
			tc.check(t, state)
		})
	}
	// --yes answers yes on a host with no answer, and keeps it.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	state := guardState(record, true, false, bootstrap.ActionUseCluster)
	if state.TrustedError != "" {
		t.Skipf("this host's process table is not readable: %v", state.TrustedError)
	}
	if !state.On || state.Ask {
		t.Fatalf("state = %+v, want --yes to mean on", state)
	}
	if state.Save == nil {
		t.Fatal("no way to keep the answer")
	}
	if err := state.Save(true); err != nil {
		t.Fatal(err)
	}
	conf, _, err := hostconf.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !conf.GuardSet || !conf.Guard {
		t.Fatalf("the saved answer reads back as %+v", conf)
	}
}

// The proof's child answers "connected", "refused" or "could not test", and a
// refused connection is an answer, not an error.
func TestProbeGuardTellsRefusedFromConnected(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback listener: %v", err)
	}
	addr := ln.Addr().String()
	if code := probeGuard(addr, time.Second); code != 0 {
		t.Errorf("a listener answered %d, want 0", code)
	}
	ln.Close()
	if code := probeGuard(addr, time.Second); code != 3 {
		t.Errorf("a closed port answered %d, want refused (3)", code)
	}
	if code := probeGuard("", time.Second); code != 4 {
		t.Errorf("an empty address answered %d, want could-not-test (4)", code)
	}
}

// The e2e's switch is taken out of argv whatever spelling it arrives in, so a
// command that does not know it never sees it.
func TestTakeGuardPlanOnlyAcceptsEverySpelling(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
		rest []string
	}{
		{[]string{"--" + guardProberFlag, "--record", "r"}, true, []string{"--record", "r"}},
		{[]string{"-" + guardProberFlag, "x"}, true, []string{"x"}},
		{[]string{"--" + guardProberFlag + "=false"}, false, nil},
		{[]string{"--" + guardProberFlag + "=true"}, true, nil},
		{[]string{"--record", "r"}, false, []string{"--record", "r"}},
	} {
		got, rest, err := takeGuardPlanOnly(tc.args)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if got != tc.want {
			t.Errorf("%v = %v, want %v", tc.args, got, tc.want)
		}
		if len(rest) != len(tc.rest) {
			t.Errorf("%v left %v, want %v", tc.args, rest, tc.rest)
		}
	}
	if _, _, err := takeGuardPlanOnly([]string{"--" + guardProberFlag + "=maybe"}); err == nil {
		t.Error("a bad value was accepted")
	}
	if _, _, err := takeGuardPlanOnly([]string{"--" + guardProberFlag}); err != nil {
		t.Errorf("a bare switch was refused: %v", err)
	}
}

// guardOnHost is the guard's unit in a directory with the one install faked: the
// same path the timer would name, without this machine's systemd or /usr/local/bin.
func guardOnHost(t *testing.T, box *unitBox) (guardHost, string) {
	t.Helper()
	dir := t.TempDir()
	return guardHost{
		files: func(string) (hostconf.Units, string) {
			return hostconf.DirUnits{Dir: dir, EnableWith: func(context.Context) error { return nil }}, ""
		},
		box: box,
	}, dir
}

// The guard's boot unit runs the installed box, exactly as the timer's does.
func TestTheGuardUnitRunsTheInstalledBox(t *testing.T) {
	box := &unitBox{
		root: true, systemd: true, target: "/usr/local/bin/box", version: "0.7.0",
		install: func(o selfupdate.InstallOptions) (selfupdate.Installed, error) {
			return selfupdate.Installed{Path: o.Path, Changed: true}, nil
		},
	}
	host, dir := guardOnHost(t, box)
	var buf bytes.Buffer
	installGuardFor(context.Background(), host, true, filepath.Join(dir, "cluster.yaml"), false, &say.Plain{W: &buf})

	unit, err := os.ReadFile(filepath.Join(dir, hostconf.GuardFile))
	if err != nil {
		t.Fatalf("the guard's boot unit was not written: %v", err)
	}
	if !strings.Contains(string(unit), "ExecStart=/usr/local/bin/box host-guard load --record ") {
		t.Fatalf("the unit does not run the installed box:\n%s", unit)
	}
	if !strings.Contains(buf.String(), "installed at /usr/local/bin/box") {
		t.Fatalf("box did not say it installed the box it schedules:\n%s", buf.String())
	}
}

// A box this host cannot trust is not what a boot unit runs: the unit is skipped
// and one row says why.
func TestTheGuardUnitIsNotWrittenForABoxThisHostCannotTrust(t *testing.T) {
	box := &unitBox{
		root: true, systemd: true, target: "/usr/local/bin/box",
		own: func() (string, error) { return "/home/example/box", nil },
		install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
			return selfupdate.Installed{}, errors.New("read-only file system")
		},
		rootFile: func(string) error { return errors.New("/home/example is not root's") },
	}
	host, dir := guardOnHost(t, box)
	var buf bytes.Buffer
	installGuardFor(context.Background(), host, true, filepath.Join(dir, "cluster.yaml"), false, &say.Plain{W: &buf})

	if _, err := os.Stat(filepath.Join(dir, hostconf.GuardFile)); !os.IsNotExist(err) {
		t.Fatalf("the guard's boot unit was written for a box this host cannot trust: %v", err)
	}
	want := "! the host guard is not scheduled: box is not at /usr/local/bin/box and the running one is not root's alone"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("the warning is not %q:\n%s", want, buf.String())
	}
}

// The proof's child is the binary that is running, not the path this process was
// started from, which a file may have replaced.
func TestTheGuardProofRunsTheRunningBox(t *testing.T) {
	previous := guardProbe
	var argv [][]string
	guardProbe = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		argv = append(argv, append([]string{name}, args...))
		return exec.CommandContext(ctx, "/bin/true")
	}
	t.Cleanup(func() { guardProbe = previous })

	if _, err := (hostGuard{}).Prove(context.Background(), []string{"127.0.0.1:1"}); err != nil {
		t.Fatalf("Prove: %v", err)
	}
	if len(argv) == 0 {
		t.Fatal("the proof ran no child")
	}
	for _, got := range argv {
		if got[0] != runningExe {
			t.Errorf("the proof ran %q, want %q", got[0], runningExe)
		}
		if len(got) < 2 || got[1] != "host-guard" {
			t.Errorf("the proof ran %v, want the host-guard probe", got)
		}
	}
}
