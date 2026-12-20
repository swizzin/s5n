package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/selfupdate"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/tui"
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

// A due wake runs the floor stones before the update, then health even though
// the stone wrote LastCheck: the due decision was already made.
func TestTimerDueRunsStonesThenUpdateThenHealth(t *testing.T) {
	now := at(4, 1)
	state := &timerState{state: update.State{LastCheck: at(3, 0)}}
	var events []string
	var out bytes.Buffer
	tr := timerRun{
		Conf:  hostconf.Config{Timer: true, Interval: time.Hour},
		Path:  "box.yaml",
		State: state,
		Now:   fixed(now),
		Out:   &say.Plain{W: &out},
		Stones: func(context.Context) (bool, error) {
			events = append(events, "stones")
			// The stone writes the same update.json another binary records.
			s := state.state
			s.Checked(now)
			state.state = s
			state.saves++
			return false, nil
		},
		Update: func(context.Context) error {
			events = append(events, "update")
			return nil
		},
		Health: func(context.Context) { events = append(events, "health") },
	}
	if err := tr.run(context.Background()); err != nil {
		t.Fatalf("timer: %v\n%s", err, out.String())
	}
	if !reflect.DeepEqual(events, []string{"stones", "update", "health"}) {
		t.Fatalf("events = %v, want stones, update, health", events)
	}
	if !state.state.LastCheck.Equal(now) || state.saves != 1 {
		t.Fatalf("LastCheck = %v with %d saves, want the stone's %v write and the update still run", state.state.LastCheck, state.saves, now)
	}
}

func TestTimerOffAndNotDueRunNoStones(t *testing.T) {
	for _, tc := range []struct {
		name       string
		conf       hostconf.Config
		last, now  time.Time
		wantHealth int
	}{
		{"off", hostconf.Config{Timer: false, Interval: time.Hour}, at(3, 0), at(4, 1), 0},
		{"not due", hostconf.Config{Timer: true, Interval: time.Hour}, at(4, 0), at(4, 1), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &timerState{state: update.State{LastCheck: tc.last}}
			var events []string
			var out bytes.Buffer
			tr := timerRun{
				Conf:  tc.conf,
				Path:  "box.yaml",
				State: state,
				Now:   fixed(tc.now),
				Out:   &say.Plain{W: &out},
				Stones: func(context.Context) (bool, error) {
					events = append(events, "stones")
					return false, nil
				},
				Update: func(context.Context) error {
					events = append(events, "update")
					return nil
				},
				Health: func(context.Context) { events = append(events, "health") },
			}
			if err := tr.run(context.Background()); err != nil {
				t.Fatalf("timer: %v\n%s", err, out.String())
			}
			if len(events) != tc.wantHealth {
				t.Fatalf("events = %v, want only %d health reads and no stones or update", events, tc.wantHealth)
			}
			if tc.wantHealth == 1 && !reflect.DeepEqual(events, []string{"health"}) {
				t.Fatalf("events = %v, want health read alone", events)
			}
			if state.saves != 0 || !state.state.LastCheck.Equal(tc.last) {
				t.Fatalf("state = %+v with %d saves, want unchanged", state.state, state.saves)
			}
		})
	}
}

func TestTimerDueRunsStonesBeforeStrictValuesParse(t *testing.T) {
	values := writeValues(t, "1: bad\n")
	o := stoneFlags(t, "--values", values)
	now := at(4, 1)
	state := &timerState{state: update.State{LastCheck: at(3, 0)}}
	var events []string
	updated := false
	var out bytes.Buffer
	tr := timerRun{
		Conf:  hostconf.Config{Timer: true, Interval: time.Hour},
		Path:  "box.yaml",
		State: state,
		Now:   fixed(now),
		Out:   &say.Plain{W: &out},
		Stones: func(context.Context) (bool, error) {
			events = append(events, "stones")
			s := state.state
			s.Checked(now)
			state.state = s
			return false, nil
		},
		Update: timerUpdate(o, func(context.Context) error {
			updated = true
			events = append(events, "update")
			return nil
		}),
		Health: func(context.Context) { events = append(events, "health") },
	}
	err := tr.run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "mapping keys must be plain strings") {
		t.Fatalf("timer = %v, want the strict malformed-values error after the stone", err)
	}
	if !reflect.DeepEqual(events, []string{"stones", "health"}) {
		t.Fatalf("events = %v, want the stone before the values parse, then health", events)
	}
	if updated {
		t.Fatal("malformed values still reached the box and chart update")
	}
	if !state.state.LastCheck.Equal(now) {
		t.Fatalf("LastCheck = %v, want the stone's %v write", state.state.LastCheck, now)
	}
}

func TestTimerReadsHealthAfterAFailedStone(t *testing.T) {
	state := &timerState{state: update.State{LastCheck: at(3, 0)}}
	events := 0
	updated := false
	var out bytes.Buffer
	tr := timerRun{
		Conf:  hostconf.Config{Timer: true, Interval: time.Hour},
		Path:  "box.yaml",
		State: state,
		Now:   fixed(at(4, 1)),
		Out:   &say.Plain{W: &out},
		Stones: func(context.Context) (bool, error) {
			return false, errors.New("stone failed")
		},
		Update: func(context.Context) error { updated = true; return nil },
		Health: func(context.Context) { events++ },
	}
	if err := tr.run(context.Background()); err == nil || !strings.Contains(err.Error(), "stone failed") {
		t.Fatalf("timer = %v, want the stone's error", err)
	}
	if updated {
		t.Fatal("a failed stone still ran the update")
	}
	if events != 1 {
		t.Fatalf("health reads = %d, want 1 after a failed stone", events)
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
	// The rows are the check interval root's file holds, not the timer's wake: a
	// wake that is not due checks nothing.
	want := []say.Row{
		{Mark: say.MarkDone, Name: "updates", Facts: []string{"on", "checked every 1h"}},
		{Mark: say.MarkNote, Name: "turn them off", Facts: []string{"set update.timer to off in box.yaml"}},
	}
	rows, follow := scheduleUpdates(context.Background(), dir, "/work/cluster.yaml", "/work/grant.yaml", "/work/values.yaml", out)
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("bootstrap said %+v, want %+v", rows, want)
	}
	if len(follow) != 0 {
		t.Fatalf("a scheduled timer left %+v to do", follow)
	}

	// A second bootstrap writes nothing and reads the same state back.
	again, follow := scheduleUpdates(context.Background(), dir, "/work/cluster.yaml", "/work/grant.yaml", "/work/values.yaml", out)
	if !reflect.DeepEqual(again, want) || len(follow) != 0 {
		t.Fatalf("a second bootstrap said %+v and left %+v, want the same rows", again, follow)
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
	rows, _ := scheduleUpdates(context.Background(), units, record, "grant", "values", &say.Plain{W: &buf})
	if len(rows) == 0 || len(rows[0].Facts) < 2 || rows[0].Facts[1] != "checked every 30m" {
		t.Fatalf("bootstrap said %+v, want the interval root set", rows)
	}
}

// timerOnSystemd is a root run on systemd with the units in a directory and no
// systemctl: what bootstrap writes without touching this machine's systemd.
func timerOnSystemd(t *testing.T, box *unitBox) (timerHost, string) {
	t.Helper()
	units := t.TempDir()
	if box != nil {
		box.root, box.systemd = true, true
	}
	return timerHost{
		root: true, systemd: true,
		files: func(string, bool, bool) (hostconf.Units, string) {
			return hostconf.DirUnits{Dir: units, EnableWith: func(context.Context) error { return nil }}, ""
		},
		box: box,
	}, units
}

// TestScheduleUpdatesNamesTheBoxTheHostWillRun: a host unit names the box the
// install decided on, not the path this process happened to start from.
func TestScheduleUpdatesNamesTheBoxTheHostWillRun(t *testing.T) {
	box := &unitBox{install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
		return selfupdate.Installed{Path: "/usr/local/bin/box"}, nil
	}}
	host, units := timerOnSystemd(t, box)
	var buf bytes.Buffer
	host.schedule(context.Background(), "/work/cluster.yaml", "/work/grant.yaml", "/work/values.yaml", &say.Plain{W: &buf})

	service, err := os.ReadFile(filepath.Join(units, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart=/usr/local/bin/box update --timer") {
		t.Fatalf("the unit does not run the installed box:\n%s", service)
	}
}

// TestScheduleUpdatesWritesNoUnitForABoxThisHostCannotTrust: an install that
// failed with a start path a user owns leaves no unit, and one row says why.
func TestScheduleUpdatesWritesNoUnitForABoxThisHostCannotTrust(t *testing.T) {
	box := &unitBox{
		own: func() (string, error) { return "/home/example/box", nil },
		install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
			return selfupdate.Installed{}, errors.New("read-only file system")
		},
		rootFile: func(string) error { return errors.New("/home/example is not root's") },
	}
	host, units := timerOnSystemd(t, box)
	var buf bytes.Buffer
	rows, follow := host.schedule(context.Background(), "c", "g", "v", &say.Plain{W: &buf})
	for _, name := range []string{hostconf.ServiceFile, hostconf.TimerFile} {
		if _, err := os.Stat(filepath.Join(units, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was written for a box this host cannot trust: %v", name, err)
		}
	}
	if len(rows) != 0 || len(follow) != 1 || follow[0].Command != "box update --timer" {
		t.Fatalf("the rows = %+v and the follow-ups = %+v, want the cron command alone", rows, follow)
	}
	var screen bytes.Buffer
	(&say.Plain{W: &screen}).ToFinish(follow)
	want := "! to finish\n  updates  not scheduled: box is not at /usr/local/bin/box and the running one\n" +
		"           is not root's alone\n           $ box update --timer\n"
	if screen.String() != want {
		t.Fatalf("the block = %q, want %q", screen.String(), want)
	}
}

// TestScheduleUpdatesFallsBackToARootOwnedBox: a failed install on a host whose
// own file only root can replace still writes the unit, naming that file.
func TestScheduleUpdatesFallsBackToARootOwnedBox(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "box")
	box := &unitBox{
		own: func() (string, error) { return own, nil },
		install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
			return selfupdate.Installed{}, errors.New("read-only file system")
		},
		rootFile: func(string) error { return nil },
	}
	host, units := timerOnSystemd(t, box)
	var buf bytes.Buffer
	host.schedule(context.Background(), "c", "g", "v", &say.Plain{W: &buf})
	service, err := os.ReadFile(filepath.Join(units, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart="+own+" update --timer") {
		t.Fatalf("the unit does not run the root-owned box %s:\n%s", own, service)
	}
	if !strings.Contains(buf.String(), "not installed at /usr/local/bin/box: read-only file system") {
		t.Fatalf("bootstrap did not say the install failed:\n%s", buf.String())
	}
}

func TestScheduleUpdatesSaysCronWhenThereIsNowhereToSchedule(t *testing.T) {
	var buf bytes.Buffer
	rows, follow := scheduleUpdates(context.Background(), "", "c", "g", "v", &say.Plain{W: &buf})
	if len(rows) != 0 || len(follow) != 1 {
		t.Fatalf("an unschedulable host left %d rows and %d follow-ups, want one follow-up: %+v %+v", len(rows), len(follow), rows, follow)
	}
	if got, want := follow[0].Command, "box update --timer"; got != want {
		t.Fatalf("the follow-up's command = %q, want %q", got, want)
	}
	var screen bytes.Buffer
	(&say.Plain{W: &screen}).ToFinish(follow)
	want := "! to finish\n  updates  run this from cron every 15 minutes\n           $ box update --timer\n"
	if screen.String() != want {
		t.Fatalf("the block = %q, want %q", screen.String(), want)
	}
}

// The run's last screen is one block: the guard and the timer share a name column,
// each fact hangs under the facts column, and the command is a command line -- no
// backticked phrase in a sentence.
func TestTheLastBlockIsTheGuardAndTheTimerInOneTable(t *testing.T) {
	box := &unitBox{install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
		return selfupdate.Installed{Path: "/usr/local/bin/box"}, nil
	}}
	host, _ := timerOnSystemd(t, box)
	record := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := os.WriteFile(hostconf.Path(record), []byte("guard:\n  host: on\nupdate:\n  timer: on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	follow := []say.Row{{
		Mark:    say.MarkNeeds,
		Name:    "certificates",
		Facts:   []string{"add a DNS record for box.example.test"},
		Command: "sudo box configure",
	}}
	block, finish := finalRows(context.Background(), host, record, "grant", "values", follow, &say.Plain{W: &bytes.Buffer{}})

	var screen bytes.Buffer
	out := &say.Plain{W: &screen}
	out.Rows(block)
	out.ToFinish(finish)
	want := "" +
		"✓ host guard     on · restricts pod network access from the host\n" +
		"· turn it off    set guard.host to off in box.yaml, then\n" +
		"                 $ sudo box bootstrap\n" +
		"✓ updates        on · checked every 1h\n" +
		"· turn them off  set update.timer to off in box.yaml\n" +
		"! to finish\n" +
		"  certificates  add a DNS record for box.example.test\n" +
		"                $ sudo box configure\n"
	if got := screen.String(); got != want {
		t.Fatalf("the last block:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(screen.String(), "`") {
		t.Errorf("the block carries a backticked command:\n%s", screen.String())
	}
}

// lastBlock is the run's last screen for a test: the guard and the timer, and one
// row a person still has to clear.
func lastBlock(t *testing.T, facts string) (block, finish []say.Row) {
	t.Helper()
	box := &unitBox{install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
		return selfupdate.Installed{Path: "/usr/local/bin/box"}, nil
	}}
	host, _ := timerOnSystemd(t, box)
	record := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := os.WriteFile(hostconf.Path(record), []byte("guard:\n  host: on\nupdate:\n  timer: on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	follow := []say.Row{{
		Mark:    say.MarkNeeds,
		Name:    "certificates",
		Facts:   []string{facts},
		Command: "sudo box configure",
	}}
	return finalRows(context.Background(), host, record, "grant", "values", follow, &say.Plain{W: &bytes.Buffer{}})
}

// blockLines renders the block and the to-finish list as a terminal shows them.
func blockLines(t *testing.T, width int, block, finish []say.Row) []string {
	t.Helper()
	var out bytes.Buffer
	r := tui.NewReporter(tui.ReporterOptions{Out: &out, Width: width, NoColor: true, Yes: true})
	r.Rows(block)
	r.ToFinish(finish)
	r.Close()
	return strings.Split(strings.TrimRight(stripColour(out.String()), "\n"), "\n")
}

// The same block on a phone: 44 columns keep the two columns of the table and wrap
// the facts under their own column, never under the name.
func TestTheLastBlockWrapsUnderItsOwnColumn(t *testing.T) {
	block, finish := lastBlock(t, "add a DNS record for box.example.test, plex.box.example.test")
	lines := blockLines(t, 44, block, finish)
	for _, line := range lines {
		if w := lipgloss.Width(line); w > 44 {
			t.Errorf("%d-column line in a 44-column terminal: %q", w, line)
		}
	}
	// The facts column is where the guard's first fact starts; a wrapped fact
	// continues there, and the command after it does too.
	at := strings.Index(lines[0], "on ·")
	if at < 0 {
		t.Fatalf("the first row does not carry its facts:\n%s", strings.Join(lines, "\n"))
	}
	col := strings.Repeat(" ", lipgloss.Width(lines[0][:at]))
	if !containsLine(lines, col+"access from the host") {
		t.Errorf("the guard's fact does not wrap under its own column (column %d):\n%s", len(col), strings.Join(lines, "\n"))
	}
	if !containsLine(lines, col+"$ sudo box bootstrap") {
		t.Errorf("the turn-off command is not under the facts column:\n%s", strings.Join(lines, "\n"))
	}
	if got := strings.Join(lines, "\n"); strings.Contains(got, "`") {
		t.Errorf("the block carries a backticked command:\n%s", got)
	}
}

// Every width fits: the block is one table at 80 and the same table wrapped at 44.
func TestTheLastBlockFitsTheTerminal(t *testing.T) {
	block, finish := lastBlock(t, "add a DNS record for box.example.test, plex.box.example.test")
	for _, width := range []int{80, 44} {
		t.Run(fmt.Sprintf("%d columns", width), func(t *testing.T) {
			lines := blockLines(t, width, block, finish)
			for _, line := range lines {
				if w := lipgloss.Width(line); w > width {
					t.Errorf("%d-column line in a %d-column terminal: %q", w, width, line)
				}
			}
			for _, want := range []string{"host guard", "turn it off", "updates", "turn them off", "! to finish", "certificates"} {
				if !strings.Contains(strings.Join(lines, "\n"), want) {
					t.Errorf("the block does not name %q:\n%s", want, strings.Join(lines, "\n"))
				}
			}
			if width == 80 && len(lines) < 8 {
				t.Errorf("the block is %d lines at 80 columns:\n%s", len(lines), strings.Join(lines, "\n"))
			}
		})
	}
}

// A timer this host cannot install is a follow-up, not a row in the block: one
// row, its reason, and the command cron runs instead.
func TestAnUnschedulableTimerIsOneFollowUp(t *testing.T) {
	record := filepath.Join(t.TempDir(), "cluster.yaml")
	host := timerHost{root: false, systemd: false}
	block, finish := finalRows(context.Background(), host, record, "grant", "values", nil, &say.Plain{W: &bytes.Buffer{}})
	if len(block) != 0 {
		t.Fatalf("a host with no timer put %+v in the block", block)
	}
	if len(finish) != 1 || finish[0].Name != "updates" || finish[0].Command != "box update --timer" {
		t.Fatalf("the follow-ups = %+v, want the cron row", finish)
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
	if got, want := row.Command, "sudo box configure"; got != want {
		t.Fatalf("the row's command = %q, want %q", got, want)
	}
	if _, ok := noDNSFollowUp([]setup.Host{{Host: "box.example.test", Issuer: setup.IssuerLetsEncrypt}}); ok {
		t.Fatal("a name whose record exists left a follow-up")
	}
}

// stripColour is a live reporter's stream as a terminal shows it, without colour
// or cursor movement.
func stripColour(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != 0x1b {
			if s[i] != '\r' {
				b.WriteByte(s[i])
			}
			continue
		}
		for i < len(s) && !isLetter(s[i]) {
			i++
		}
	}
	return b.String()
}

// isLetter ends an escape sequence.
func isLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// containsLine reports whether one of lines is exactly want.
func containsLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}
