package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/selfupdate"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/update"
)

// timerState is update.json for a timer test, without a file.
type timerState struct {
	state  update.State
	saves  int
	loadIn error
}

func (s *timerState) Load() (update.State, error) {
	if s.loadIn != nil {
		return update.State{}, s.loadIn
	}
	return s.state, nil
}

func (s *timerState) Save(state update.State) error {
	s.saves++
	s.state = state
	return nil
}

// timerBody is one wake of the timer with the two halves counted.
type timerBody struct {
	updates, healths int
	updateErr        error
}

func (b *timerBody) run(t *testing.T, tr timerRun) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	tr.Out = &say.Plain{W: &buf}
	tr.Update = func(context.Context) error {
		b.updates++
		return b.updateErr
	}
	tr.Health = func(context.Context) { b.healths++ }
	err := tr.run(context.Background())
	return buf.String(), err
}

func at(hour, minute int) time.Time {
	return time.Date(2026, 11, 15, hour, minute, 0, 0, time.UTC)
}

// fixed is a clock stopped at one moment.
func fixed(t time.Time) func() time.Time { return func() time.Time { return t } }

func TestTimerOffWritesNothingAndSaysWhere(t *testing.T) {
	state := &timerState{}
	body := &timerBody{}
	out, err := body.run(t, timerRun{
		Conf:  hostconf.Config{Timer: false, Interval: time.Hour},
		Path:  "/etc/s5n/box.yaml",
		State: state,
		Now:   fixed(at(3, 0)),
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if got, want := strings.TrimSpace(out), "· updates        off       /etc/s5n/box.yaml says update.timer: off"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
	if body.updates != 0 || body.healths != 0 {
		t.Fatalf("a switched-off timer ran %d updates and %d health reads", body.updates, body.healths)
	}
	if state.saves != 0 {
		t.Fatalf("a switched-off timer wrote update.json %d times", state.saves)
	}
}

func TestTimerNotDueReadsHealthOnly(t *testing.T) {
	state := &timerState{state: update.State{LastCheck: at(3, 0)}}
	body := &timerBody{}
	if _, err := body.run(t, timerRun{
		Conf:  hostconf.Config{Timer: true, Interval: time.Hour},
		Path:  "box.yaml",
		State: state,
		Now:   fixed(at(3, 15)),
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if body.updates != 0 {
		t.Fatal("a wake that is not due ran the update")
	}
	if body.healths != 1 {
		t.Fatalf("health reads = %d, want 1", body.healths)
	}
	if !state.state.LastCheck.Equal(at(3, 0)) || state.saves != 0 {
		t.Fatalf("a wake that is not due moved LastCheck to %v (%d saves)", state.state.LastCheck, state.saves)
	}
}

func TestTimerDueUpdatesThenReadsHealth(t *testing.T) {
	for _, c := range []struct {
		name  string
		last  time.Time
		now   time.Time
		dueAt time.Time
	}{
		{"never checked", time.Time{}, at(3, 0), at(3, 0)},
		{"an interval later", at(3, 12), at(4, 12), at(4, 12)},
		{"overdue by a day", at(3, 12), at(3, 12).Add(24 * time.Hour), at(3, 12).Add(24 * time.Hour)},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := &timerState{state: update.State{LastCheck: c.last}}
			body := &timerBody{}
			if _, err := body.run(t, timerRun{
				Conf:  hostconf.Config{Timer: true, Interval: time.Hour},
				Path:  "box.yaml",
				State: state,
				Now:   func() time.Time { return c.now },
			}); err != nil {
				t.Fatalf("run: %v", err)
			}
			if body.updates != 1 {
				t.Fatalf("updates = %d, want 1", body.updates)
			}
			// Once, after the update, and only here: the chart half does not
			// read health itself, so a wake cannot read it twice.
			if body.healths != 1 {
				t.Fatalf("health reads = %d, want 1", body.healths)
			}
		})
	}
}

func TestTimerReadsHealthEvenWhenTheUpdateFails(t *testing.T) {
	state := &timerState{}
	body := &timerBody{updateErr: errors.New("the registry is down")}
	_, err := body.run(t, timerRun{
		Conf:  hostconf.Config{Timer: true, Interval: time.Hour},
		Path:  "box.yaml",
		State: state,
		Now:   fixed(at(3, 0)),
	})
	if err == nil || !strings.Contains(err.Error(), "the registry is down") {
		t.Fatalf("run = %v, want the update's error", err)
	}
	if body.updates != 1 || body.healths != 1 {
		t.Fatalf("a failed due wake ran %d updates and %d health reads, want 1 and 1", body.updates, body.healths)
	}
}

func TestTimerRefusesAStateItCannotRead(t *testing.T) {
	body := &timerBody{}
	_, err := body.run(t, timerRun{
		Conf:  hostconf.Config{Timer: true, Interval: time.Hour},
		Path:  "box.yaml",
		State: &timerState{loadIn: errors.New("update.json: unknown field")},
		Now:   fixed(at(3, 0)),
	})
	if err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("run = %v, want the record's error", err)
	}
	if body.updates != 0 || body.healths != 0 {
		t.Fatal("a run with an unreadable record updated or read health anyway")
	}
}

func TestTimerIsUnattended(t *testing.T) {
	for _, c := range []struct {
		name              string
		timer, yes, plain bool
		wantYes, wantPl   bool
	}{
		{"a hand run asks", false, false, false, false, false},
		{"--yes answers", false, true, false, true, false},
		{"--plain prints plain", false, false, true, false, true},
		{"--timer does both", true, false, false, true, true},
		{"--timer keeps what it was given", true, true, true, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs := flag.NewFlagSet("update", flag.ContinueOnError)
			o := addUpdateFlags(fs)
			if err := fs.Parse(nil); err != nil {
				t.Fatal(err)
			}
			*o.timer, *o.yes, *o.plain = c.timer, c.yes, c.plain
			yes, plain := o.unattended()
			if yes != c.wantYes || plain != c.wantPl {
				t.Fatalf("unattended() = (%v, %v), want (%v, %v)", yes, plain, c.wantYes, c.wantPl)
			}
		})
	}
}

func TestUpdateHoldsTheBoxWhenRootsConfigSaysSo(t *testing.T) {
	conf, _, err := hostconf.Load(writeHostConf(t, "update:\n  hold-box: true\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	o := addUpdateFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if conf.HoldBox {
		// The line runUpdate runs: the config wins before the options are built.
		*o.holdBox = true
	}
	if !*o.holdBox {
		t.Fatal("update.hold-box: true did not hold the box")
	}
	if !o.selfUpdateOptions("").Hold {
		t.Fatal("the self-update did not get the hold for services it talks to")
	}
}

func writeHostConf(t *testing.T, data string) string {
	t.Helper()
	path := t.TempDir() + "/box.yaml"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTimerUnitsNeverSchedulesOnAHostThatCannotRunIt(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name       string
		unitDir    string
		root       bool
		systemd    bool
		wantDir    string
		wantLine   bool
		wantSystem bool
	}{
		{"a test host names the directory", dir, false, false, dir, false, false},
		{"root on systemd", "", true, true, "", false, true},
		{"root without systemd", "", true, false, "", true, false},
		{"a user", "", false, true, "", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			units, line := timerUnitsFor(c.unitDir, c.root, c.systemd)
			if c.wantLine {
				if units != nil {
					t.Fatal("box scheduled an update on a host that cannot run one")
				}
				if line != noTimerLine {
					t.Fatalf("line = %q, want %q", line, noTimerLine)
				}
				return
			}
			if line != "" {
				t.Fatalf("line = %q, want none", line)
			}
			du, ok := units.(hostconf.DirUnits)
			if !ok {
				t.Fatalf("units = %T, want hostconf.DirUnits", units)
			}
			if c.wantSystem {
				if du.Dir != hostconf.UnitDir || du.EnableWith == nil {
					t.Fatalf("root on systemd got %+v, want %s with systemctl", du, hostconf.UnitDir)
				}
				return
			}
			if du.Dir != c.wantDir || du.EnableWith != nil {
				t.Fatalf("--unit-dir got %+v, want %s and no systemctl", du, c.wantDir)
			}
		})
	}
}

func TestScheduleUpdatesWritesTheFilesTheRunUsed(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	out := &say.Plain{W: &buf}
	scheduleUpdates(context.Background(), dir, "/work/cluster.yaml", "/work/grant.yaml", "/work/values.yaml", out)

	for _, name := range []string{hostconf.ServiceFile, hostconf.TimerFile} {
		if _, err := os.Stat(dir + "/" + name); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	service, err := os.ReadFile(dir + "/" + hostconf.ServiceFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"update --timer",
		"--record /work/cluster.yaml",
		"--grant /work/grant.yaml",
		"--values /work/values.yaml",
	} {
		if !strings.Contains(string(service), want) {
			t.Errorf("the service's ExecStart does not carry %q:\n%s", want, service)
		}
	}
	// --unit-dir writes files for another host, so the unit runs this process's
	// own box: the checkout's, not one this run installs.
	own, err := boxPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart="+own+" update --timer") {
		t.Errorf("the service does not run this process's box %s:\n%s", own, service)
	}
	// The line is the check interval root's file holds, not the timer's wake: a wake
	// that is not due checks nothing.
	want := "updates: checked every 1h · off: update.timer: off in /work/box.yaml"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("bootstrap did not say %q: %q", want, buf.String())
	}

	// A second bootstrap changes nothing and says so.
	buf.Reset()
	scheduleUpdates(context.Background(), dir, "/work/cluster.yaml", "/work/grant.yaml", "/work/values.yaml", out)
	if got, want := buf.String(), "updates: already scheduled · checked every 1h\n"; got != want {
		t.Fatalf("a second bootstrap said %q, want %q", got, want)
	}
}

// The line is the interval root's file holds: a box set to check every 30m says
// 30m, because a timer wake is not a check.
func TestTheUpdateLineReadsTheIntervalRootSet(t *testing.T) {
	units := t.TempDir()
	record := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := os.WriteFile(hostconf.Path(record), []byte("update:\n  timer: on\n  interval: 30m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	scheduleUpdates(context.Background(), units, record, "grant", "values", &say.Plain{W: &buf})
	want := "updates: checked every 30m · off: update.timer: off in " + hostconf.Path(record)
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("bootstrap said %q, want %q", buf.String(), want)
	}
}

// installedTest is the host a root run on systemd is, with the units in a
// directory and no systemctl: what bootstrap installs, without touching this
// machine's /usr/local/bin or systemd.
func installedTest(t *testing.T, target string, install func(selfupdate.InstallOptions) (selfupdate.Installed, error)) (timerHost, string) {
	t.Helper()
	units := t.TempDir()
	return timerHost{
		root: true, systemd: true,
		files: func(string, bool, bool) (hostconf.Units, string) {
			return hostconf.DirUnits{Dir: units, EnableWith: func(context.Context) error { return nil }}, ""
		},
		own:     boxPath,
		install: install,
		installedVersion: func(string) (string, error) {
			t.Fatal("a test left the installed box's version unreadable")
			return "", nil
		},
		target:  target,
		version: "0.7.0",
	}, units
}

// TestScheduleUpdatesInstallsTheRunningBox: a root run on systemd puts the
// running binary where the unit names, and the unit runs it.
func TestScheduleUpdatesInstallsTheRunningBox(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "usr-local-bin", "box")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	host, units := installedTest(t, target, selfupdate.InstallRunning)
	var buf bytes.Buffer
	out := &say.Plain{W: &buf}
	host.schedule(context.Background(), "/work/cluster.yaml", "/work/grant.yaml", "/work/values.yaml", out)

	running, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("the running box was not installed: %v", err)
	}
	if !bytes.Equal(installed, running) {
		t.Fatal("the installed file is not the binary that was running")
	}
	service, err := os.ReadFile(filepath.Join(units, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart="+target+" update --timer") {
		t.Fatalf("the unit does not run the installed box %s:\n%s", target, service)
	}
	if want := "✓ box            installed at " + target + "\n"; !strings.Contains(buf.String(), want) {
		t.Fatalf("bootstrap did not say it installed box %q:\n%s", want, buf.String())
	}
}

// TestScheduleUpdatesLeavesANewerInstalledBox: an older box does not replace the
// one already there, the unit runs the newer one, and the row says so.
func TestScheduleUpdatesLeavesANewerInstalledBox(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "box")
	var asked selfupdate.InstallOptions
	host, units := installedTest(t, target, func(o selfupdate.InstallOptions) (selfupdate.Installed, error) {
		asked = o
		return selfupdate.Installed{Path: o.Path, Kept: "0.7.1"}, nil
	})
	var buf bytes.Buffer
	host.schedule(context.Background(), "c", "g", "v", &say.Plain{W: &buf})

	if asked.Path != target || asked.Version != "0.7.0" {
		t.Fatalf("the install was asked for %+v, want %s at 0.7.0", asked, target)
	}
	service, err := os.ReadFile(filepath.Join(units, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart="+target+" update --timer") {
		t.Fatalf("the unit does not run the box already there %s:\n%s", target, service)
	}
	want := "· box            0.7.1 is newer, so it runs from " + target + "\n"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("bootstrap did not say the newer box stayed %q:\n%s", want, buf.String())
	}
}

// TestScheduleUpdatesSaysNothingWhenThisIsTheInstalledBox: a run from
// /usr/local/bin/box installs nothing and has no row for it.
func TestScheduleUpdatesSaysNothingWhenThisIsTheInstalledBox(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "box")
	host, units := installedTest(t, target, func(o selfupdate.InstallOptions) (selfupdate.Installed, error) {
		return selfupdate.Installed{Path: o.Path}, nil
	})
	var buf bytes.Buffer
	host.schedule(context.Background(), "c", "g", "v", &say.Plain{W: &buf})
	if strings.Contains(buf.String(), "installed at") || strings.Contains(buf.String(), "is newer") {
		t.Fatalf("a run already on the installed box said something about installing it:\n%s", buf.String())
	}
	service, err := os.ReadFile(filepath.Join(units, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart="+target+" update --timer") {
		t.Fatalf("the unit does not run the box that is there %s:\n%s", target, service)
	}
}

// TestScheduleUpdatesInstallsNothingForAUnitDir: a unit file for another host
// names this process's own box, and nothing is copied.
func TestScheduleUpdatesInstallsNothingForAUnitDir(t *testing.T) {
	dir := t.TempDir()
	host := timerHost{
		unitDir: dir, root: true, systemd: true,
		own: boxPath,
		install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
			t.Fatal("a --unit-dir run installed box")
			return selfupdate.Installed{}, nil
		},
	}
	var buf bytes.Buffer
	host.schedule(context.Background(), "c", "g", "v", &say.Plain{W: &buf})
	own, err := boxPath()
	if err != nil {
		t.Fatal(err)
	}
	service, err := os.ReadFile(filepath.Join(dir, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart="+own+" update --timer") {
		t.Fatalf("a --unit-dir run does not name this process's box %s:\n%s", own, service)
	}
}

// TestScheduleUpdatesFallsBackToItsOwnBox: an install that fails leaves box
// where it ran from, names that in the unit, and says what did not happen.
func TestScheduleUpdatesFallsBackToItsOwnBox(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "box")
	host, units := installedTest(t, target, func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
		return selfupdate.Installed{}, errors.New("read-only file system")
	})
	var buf bytes.Buffer
	host.schedule(context.Background(), "c", "g", "v", &say.Plain{W: &buf})
	own, err := boxPath()
	if err != nil {
		t.Fatal(err)
	}
	service, err := os.ReadFile(filepath.Join(units, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart="+own+" update --timer") {
		t.Fatalf("a failed install did not fall back to %s:\n%s", own, service)
	}
	if !strings.Contains(buf.String(), "not installed at "+target+": read-only file system") {
		t.Fatalf("bootstrap did not say the install failed:\n%s", buf.String())
	}
}

func TestScheduleUpdatesSaysCronWhenThereIsNowhereToSchedule(t *testing.T) {
	var buf bytes.Buffer
	rows := scheduleUpdates(context.Background(), "", "c", "g", "v", &say.Plain{W: &buf})
	if len(rows) != 1 {
		t.Fatalf("an unschedulable host left %d rows, want one: %+v", len(rows), rows)
	}
	if got, want := rows[0].Command, "box update --timer"; got != want {
		t.Fatalf("the follow-up's command = %q, want %q", got, want)
	}
	var screen bytes.Buffer
	(&say.Plain{W: &screen}).ToFinish(rows)
	want := "! to finish\n  updates  run this from cron every 15 minutes\n           $ box update --timer\n"
	if screen.String() != want {
		t.Fatalf("the block = %q, want %q", screen.String(), want)
	}
}

func TestNoDNSFollowUpNamesTheRecordsAndTheCommand(t *testing.T) {
	hosts := []setup.Host{
		{Host: "box.example.test", Issuer: setup.IssuerSelfSigned, NoDNS: true},
		{Host: "plex.box.example.test", Issuer: setup.IssuerSelfSigned, NoDNS: true},
		{Host: "sonarr.box.example.test", Issuer: setup.IssuerLetsEncrypt},
	}
	row, ok := noDNSFollowUp(hosts)
	if !ok {
		t.Fatal("two names with no record left no follow-up")
	}
	if got, want := strings.Join(row.Facts, " · "), "add a DNS record for box.example.test, plex.box.example.test"; got != want {
		t.Fatalf("the row says %q, want %q", got, want)
	}
	if got, want := row.Command, "box configure"; got != want {
		t.Fatalf("the row's command = %q, want %q", got, want)
	}
	if _, ok := noDNSFollowUp([]setup.Host{{Host: "box.example.test", Issuer: setup.IssuerLetsEncrypt}}); ok {
		t.Fatal("a name whose record exists left a follow-up")
	}
}
