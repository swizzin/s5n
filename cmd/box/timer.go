package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/selfupdate"
	"github.com/swizzin/s5n/internal/update"
)

// timerRun is `box update --timer`, which box-update.timer wakes. box decides
// what a wake is worth, so box.yaml is the only switch and systemd is untouched.
type timerRun struct {
	// Conf is root's parsed config.
	Conf hostconf.Config
	// Path lets a not-due line name the file.
	Path string
	// State is update.json: the last check and health.
	State update.StateStore
	// Now lets a test decide due without waiting.
	Now func() time.Time
	Out say.Reporter

	// Stones runs the install-floor pass when a wake is due, before Update.
	// Nil skips it.
	Stones func(context.Context) (bool, error)
	// Update runs only when a check is due: box, then charts.
	Update func(context.Context) error
	// Health is read after Update on a due wake whatever it returned, and alone
	// otherwise. A replaced box never returns here; the new binary reads its own.
	// Nil skips it.
	Health func(context.Context)
}

func (t timerRun) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t timerRun) report() say.Reporter { return say.Or(t.Out, nil) }

// run: off writes nothing; not due reads health only; due updates then reads it.
func (t timerRun) run(ctx context.Context) error {
	if !t.Conf.Timer {
		// One line and no work: the wake still shows the timer is off.
		t.report().Rows([]say.Row{{Mark: say.MarkNote, Name: "updates", State: "off", Facts: []string{t.Path + " says update.timer: off"}}})
		return nil
	}
	state, err := t.State.Load()
	if err != nil {
		return err
	}
	if state.Due(t.now(), t.Conf.Interval) {
		// Read health here, whatever the stones or Update returned: a failed
		// check leaves LastCheck unwritten, so without this a registry outage
		// would silence every health notice. The wake still exits 1.
		var err error
		handled := false
		if t.Stones != nil {
			handled, err = t.Stones(ctx)
		}
		if err == nil && !handled {
			err = t.Update(ctx)
		}
		if t.Health != nil {
			t.Health(ctx)
		}
		return err
	}
	if t.Health != nil {
		t.Health(ctx)
	}
	return nil
}

// unattended is --timer's answer: yes, with plain lines, because nobody watches.
func (o *updateFlags) unattended() (yes, plain bool) {
	if *o.timer {
		return true, true
	}
	return *o.yes, *o.plain
}

// noTimerLine names the cron command when box cannot schedule itself.
const noTimerLine = "no update timer on this host: run box update --timer from cron every 15 minutes"

// systemdRunning: /run/systemd/system exists only while systemd is up.
func systemdRunning() bool {
	info, err := os.Stat("/run/systemd/system")
	return err == nil && info.IsDir()
}

// timerUnits is where bootstrap puts the timer files, or why it cannot.
//
// --unit-dir is the development switch: the files land in a directory this run
// names and no systemctl runs at all, because the systemd they are for is not
// this host's. Otherwise the timer is installed only by root, on a host whose
// systemd is running -- never by a test, and never by a non-root run.
func timerUnits(unitDir string) (hostconf.Units, string) {
	return timerUnitsFor(unitDir, os.Geteuid() == 0, systemdRunning())
}

// timerUnitsFor is timerUnits over the three facts, so a test covers the root and
// systemd cases on a host that is neither.
func timerUnitsFor(unitDir string, root, systemd bool) (hostconf.Units, string) {
	switch {
	case unitDir != "":
		return hostconf.DirUnits{Dir: unitDir}, ""
	case root && systemd:
		return hostconf.Systemd(), ""
	default:
		return nil, noTimerLine
	}
}

// boxPath is the binary the unit runs: this process's, with symlinks resolved,
// because a unit that runs a link runs whatever it points at next time.
func boxPath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find box's binary to schedule: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return path, nil
}

// unitBox is the one binary this process's host units run. It is decided, and
// where this host will run the unit installed, on first use: the guard's unit is
// written before the timer's, and both have to name the same file.
type unitBox struct {
	once sync.Once

	// unitDir is --unit-dir: those units are for another host, so they name this
	// process's box and nothing is installed.
	unitDir string
	// root and systemd say this host will run the unit.
	root, systemd bool
	// install is selfupdate.InstallRunning; target and version are its inputs.
	install          func(selfupdate.InstallOptions) (selfupdate.Installed, error)
	installedVersion func(path string) (string, error)
	// rootFile is safefs.RootFile: whether root alone can replace a file.
	rootFile func(path string) error
	// own is boxPath.
	own             func() (string, error)
	target, version string

	path string
	ok   bool
	// why is why this host has no unit to run, when ok is false.
	why string
}

// binary answers the path a host unit runs, installing first when it must, and
// whether the path is one this host may schedule.
func (b *unitBox) binary(out say.Reporter) (string, bool) {
	b.once.Do(func() { b.decide(out) })
	return b.path, b.ok
}

// decide is one install: the running box copied where root's units look, or a
// newer box already there. A failed install falls back to this process's own
// file only when root alone can replace it.
func (b *unitBox) decide(out say.Reporter) {
	own, err := b.ownPath()
	if err != nil {
		b.why = err.Error()
		return
	}
	if b.unitDir != "" || !b.root || !b.systemd {
		b.path, b.ok = own, true
		return
	}
	target := b.target
	if target == "" {
		target = selfupdate.InstallPath
	}
	install := b.install
	if install == nil {
		install = selfupdate.InstallRunning
	}
	got, err := install(selfupdate.InstallOptions{
		Path:             target,
		Version:          b.version,
		InstalledVersion: b.installedVersion,
	})
	if err == nil {
		b.path, b.ok = got.Path, true
		switch {
		case got.Changed:
			out.Rows([]say.Row{{Mark: say.MarkDone, Name: boxName, Facts: []string{"installed at " + got.Path}}})
		case got.Kept != "":
			out.Rows([]say.Row{{Mark: say.MarkNote, Name: boxName, Facts: []string{got.Kept + " is newer, so it runs from " + got.Path}}})
		}
		return
	}
	// A unit that runs a file another user can replace runs that user's code as
	// root, so only a file root alone can change may stand in for the install.
	rootFile := b.rootFile
	if rootFile == nil {
		rootFile = safefs.RootFile
	}
	if unsafe := rootFile(own); unsafe != nil {
		out.Detail(err.Error())
		out.Detail(unsafe.Error())
		b.why = "box is not at " + target + " and the running one is not root's alone"
		return
	}
	out.Detail(err.Error())
	out.Rows([]say.Row{{Mark: say.MarkNeeds, Name: boxName, Facts: []string{"not installed at " + target + ": " + err.Error()}}})
	b.path, b.ok = own, true
}

func (b *unitBox) ownPath() (string, error) {
	if b.own != nil {
		return b.own()
	}
	return boxPath()
}

// hostUnits is this run's one install: every unit this process writes names its
// answer, and it is decided once however many units are written.
var hostUnits = unitBox{
	own:      boxPath,
	install:  selfupdate.InstallRunning,
	rootFile: safefs.RootFile,
	target:   selfupdate.InstallPath,
	version:  version,
}

// hostBoxFor points that install at this run's host: where --unit-dir is, and
// whether this host's systemd will run the unit.
func hostBoxFor(unitDir string) {
	hostUnits.unitDir = unitDir
	hostUnits.root = os.Geteuid() == 0
	hostUnits.systemd = systemdRunning()
}

// timerHost is the facts scheduleUpdates decides from, so a test drives a root
// run on systemd without being either.
type timerHost struct {
	unitDir string
	root    bool
	systemd bool
	// files is timerUnitsFor; a test points the units at a directory so no
	// systemctl runs.
	files func(unitDir string, root, systemd bool) (hostconf.Units, string)
	// box is hostUnits; a test passes its own.
	box *unitBox
}

func (h timerHost) unitFiles() (hostconf.Units, string) {
	if h.files != nil {
		return h.files(h.unitDir, h.root, h.systemd)
	}
	return timerUnitsFor(h.unitDir, h.root, h.systemd)
}

// schedule is the run: the units, the binary they run, and the rows a missed
// timer leaves. The timer's state is a row like the guard's; the follow-ups are
// what a person still has to do, and never a sentence in the block.
func (h timerHost) schedule(ctx context.Context, record, grant, values string, out say.Reporter) (rows, follow []say.Row) {
	units, why := h.unitFiles()
	if units == nil {
		out.Detail(why)
		return nil, []say.Row{timerFollowUp(why)}
	}
	box := h.box
	if box == nil {
		hostBoxFor(h.unitDir)
		box = &hostUnits
	}
	path, ok := box.binary(out)
	if !ok {
		out.Detail(box.why)
		return nil, []say.Row{timerNotScheduled(box.why)}
	}
	_, err := hostconf.Install(ctx, units, path, record, grant, values)
	if err != nil {
		out.Detail("box's update timer is not running: " + err.Error())
		return nil, []say.Row{timerFollowUp("box's update timer is not running: " + err.Error())}
	}
	conf, _, err := hostconf.Load(hostconf.Path(record))
	if err != nil {
		// The caller parsed this file before it wrote anything; a file it can no
		// longer read is the defaults' wake, not a reason to leave the timer unsaid.
		conf = hostconf.Defaults()
	}
	return timerRows(conf), nil
}

// timerRows is the timer's state in the guard's shape: on and its interval, and the
// one edit that turns it off -- or, when root's file says off, the row that says so.
// The units are written either way: the wake is what reads the file.
func timerRows(conf hostconf.Config) []say.Row {
	if !conf.Timer {
		return []say.Row{{Mark: say.MarkNote, Name: "updates", Facts: []string{"off · update.timer is off in " + hostconf.FileName}}}
	}
	return []say.Row{
		{Mark: say.MarkDone, Name: "updates", Facts: []string{"on", "checked every " + say.Duration(conf.Interval)}},
		{Mark: say.MarkNote, Name: "turn them off", Facts: []string{"set update.timer to off in " + hostconf.FileName}},
	}
}

// scheduleUpdates writes the timer's units for the files this run installed, and
// says what it did. A failure is a follow-up row, not a failed bootstrap: the
// seedbox is installed and serving, and the row names the cron command that
// does the same job. The rows are the caller's to print with whatever else the
// run left a person.
func scheduleUpdates(ctx context.Context, unitDir, record, grant, values string, out say.Reporter) (rows, follow []say.Row) {
	return defaultTimerHost(unitDir).schedule(ctx, record, grant, values, out)
}

// defaultTimerHost is this run's systemd, or the reason there is none.
func defaultTimerHost(unitDir string) timerHost {
	return timerHost{
		unitDir: unitDir,
		root:    os.Geteuid() == 0,
		systemd: systemdRunning(),
	}
}

// timerNotScheduled is the row for a box whose timer would run a file this host
// cannot trust: what was not done, why, and the command cron runs by hand.
func timerNotScheduled(why string) say.Row {
	return say.Row{
		Mark:    say.MarkNeeds,
		Name:    "updates",
		Facts:   []string{"not scheduled: " + why},
		Command: "box update --timer",
	}
}

// timerFollowUp is the row a host with no update timer gets: what is missing,
// and the command cron runs in its place. The words are the same whatever the
// reason -- root's run on a host with systemd is the only one that installs it
// -- and the reason itself goes to the log with the row.
func timerFollowUp(string) say.Row {
	return say.Row{
		Mark:    say.MarkNeeds,
		Name:    "updates",
		Facts:   []string{"run this from cron every 15 minutes"},
		Command: "box update --timer",
	}
}
