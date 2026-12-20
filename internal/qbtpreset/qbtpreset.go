// Package qbtpreset is `box preset qbittorrent`: it replaces the tuning a running
// qBittorrent has with one of box's presets, or puts back the one it had. The app is
// stopped for the write, so no writer sees half a config, and every run keeps the conf it
// replaced under <config>/.box/presets.
//
// The plan reads the files, the release and the StatefulSet before it asks anything, so
// every refusal a person can act on comes before qBittorrent stops. The one context that is
// not the run's is the start at the end: it carries its own deadline, because a cancelled
// run still has to leave the app running.
package qbtpreset

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/update"
	"github.com/swizzin/s5n/internal/wait"
)

// App is the one app a preset tunes: the 15 keys are qBittorrent's Session settings.
const App = "qbittorrent"

// The backup tree lives beside the config root's other box state.
const (
	// stampLayout names a backup directory: UTC, sortable, the second it was taken.
	stampLayout = "20060102T150405Z"
	// undoName is the record inside a backup that says which values preset it replaced.
	undoName = "undo.json"
	// undoSuffix marks the copy an undo writes of the conf it replaces. It is a record of
	// the undo, never a state to return to, so --undo skips it.
	undoSuffix = "-undo"
)

// Defaults for the waits; a caller may move them for a test.
const (
	DefaultSettleWait  = 5 * time.Minute
	DefaultCleanupWait = 5 * time.Minute
	DefaultPoll        = 2 * time.Second
)

// Options is one `box preset qbittorrent`.
type Options struct {
	// App is the app key; only App is accepted.
	App string
	// Preset is the tuning to write, and empty with Undo.
	Preset string
	// Undo puts back the newest backup instead of writing a preset.
	Undo bool
	// GrantPath and ValuesPath are the seedbox's two files.
	GrantPath  string
	ValuesPath string
	// ChartRepo is where the installed chart is pulled from.
	ChartRepo string
}

// Result is what one run read and did.
type Result struct {
	// App is the app the run tuned; Namespace the seedbox's, from the grant.
	App       string
	Namespace string
	// Preset is the tuning written, or for an undo the values preset it put back; Before
	// is the values file's preset the run replaced.
	Preset string
	Before string
	// Changes is every Session key the run replaces, in table order.
	Changes []qbtconf.Change
	// ValuesChange says the values file's preset changes too.
	ValuesChange bool
	// Backup is where this run copied the conf it replaced; --undo's own copy ends in
	// -undo.
	Backup string
	// RestoredDir is the backup an undo put back; empty for a preset run.
	RestoredDir string
	// Stopped says qBittorrent asked for no replicas when the run read it.
	Stopped bool
	// Unchanged says the files already had everything the run would write.
	Unchanged bool

	// The plan's own state: what the later steps write and check against.
	undo       *Backup
	libtorrent string
	valuesPath string
	cluster    Cluster
	// needStart is set once the run stops qBittorrent: every way out then starts it.
	needStart bool
	// startTried guards the one start: the happy path takes it, the defer covers the rest.
	startTried bool
}

// Release is the deployed release as Helm reports it; a preset never moves it.
type Release interface {
	State(ctx context.Context) (release.ReleaseState, error)
}

// Cluster is the app's workloads as a preset touches them.
type Cluster interface {
	// Workload reads the app's StatefulSet: the replicas it asks for and its image.
	Workload(ctx context.Context, app string) (AppWorkload, error)
	// DryRunScale proves the scale to zero would be accepted, writing nothing.
	DryRunScale(ctx context.Context, app string, replicas int32) error
	// Pods lists the app's pods, so preflight proves they can be read.
	Pods(ctx context.Context, app string) ([]string, error)
	// Scale sets the app's replicas, instances included.
	Scale(ctx context.Context, app string, replicas int32) error
	// Gone reports whether every pod of the app is gone.
	Gone(ctx context.Context, app string) (bool, error)
}

// AppWorkload is one app as the plan reads it. ImageTag is the app container's tag, which
// names the libtorrent line two stock sizes depend on.
type AppWorkload struct {
	Replicas int32
	ImageTag string
}

// Preset is `box preset qbittorrent`.
type Preset struct {
	// Files is the seedbox's two files, the conf and the backups.
	Files Files
	// Charts loads the installed release, whose chart must carry the preset key.
	Charts release.ChartSource
	// Open returns the release handle for the grant's namespace.
	Open func(namespace string) (Release, error)
	// OpenCluster returns the app's workloads, after the release was read.
	OpenCluster func(namespace string) (Cluster, error)
	// Confirm asks the one question, before anything is stopped.
	Confirm release.Confirmer
	// Say is every line the run writes.
	Say say.Reporter

	// SettleWait bounds the wait for the scaled-down app's pods to go; zero means five
	// minutes.
	SettleWait time.Duration
	// CleanupWait bounds the start after a failure whose context is gone.
	CleanupWait time.Duration
	// Poll is how often the waits re-read state; zero means two seconds.
	Poll time.Duration
	// Now is time.Now, so a test pins the backup's name.
	Now func() time.Time
}

func (p *Preset) report() say.Reporter { return say.Or(p.Say, nil) }

func (p *Preset) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Preset) settleWait() time.Duration { return orDuration(p.SettleWait, DefaultSettleWait) }

func (p *Preset) cleanupWait() time.Duration { return orDuration(p.CleanupWait, DefaultCleanupWait) }

func (p *Preset) poll() time.Duration { return orDuration(p.Poll, DefaultPoll) }

// Run reads the plan, shows the change list, asks once, then stops qBittorrent, backs up
// its conf, writes the values file and the conf, and starts it again.
//
// The order is what makes it safe: nothing is written before the backup is whole, the
// values file is written before the conf (a values write that fails leaves the conf alone),
// and the conf's own write is the one thing a failure rolls back.
func (p *Preset) Run(ctx context.Context, opts Options) (res Result, err error) {
	res, err = p.plan(ctx, opts)
	if err != nil {
		return res, err
	}
	cluster := res.cluster
	// Once this run stops qBittorrent, every way out starts it again. Before that, a no or a
	// refusal leaves it as it was.
	defer func() {
		if !res.needStart || res.startTried {
			return
		}
		res.startTried = true
		if serr := p.startUp(ctx, cluster); serr != nil {
			err = joinStart(err, serr)
		}
	}()

	if res.Unchanged {
		err = p.unchanged(ctx, cluster, &res)
		return res, err
	}

	p.report().Table("", res.rows())
	// A yes starts a stopped app, so a person should know that before they answer.
	if res.Stopped {
		p.report().Warn("qBittorrent is stopped; yes starts it, no leaves it stopped.")
	}
	if p.Confirm == nil {
		return res, errors.New("preset needs a confirm: it stops qBittorrent")
	}
	question := fmt.Sprintf("qBittorrent stops and starts again. Replace %s?", settingsCount(res))
	ok, err := p.Confirm.Ask(question, false)
	if err != nil {
		return res, err
	}
	if !ok {
		p.report().Line("oh heck, nvm")
		return res, release.ErrCancelled
	}

	// Preflight: every check that can refuse does it here, so a refusal has stopped
	// nothing.
	if err := cluster.DryRunScale(ctx, App, 0); err != nil {
		return res, fmt.Errorf("scaling qBittorrent to zero: %w", err)
	}
	if _, err := cluster.Pods(ctx, App); err != nil {
		return res, err
	}
	if err := p.Files.Prepare(res.Backup); err != nil {
		return res, err
	}

	conf, out, handle, err := p.stopForWrite(ctx, cluster, &res)
	if err != nil {
		return res, err
	}

	// The backup is whole before anything replaces the conf: a conf written over a
	// half-copied one is a state no undo could return to.
	if err := p.Files.Backup(res.Backup, conf.Data, Undo{Values: res.Before, Undone: res.undo != nil}); err != nil {
		err = fmt.Errorf("copying qBittorrent.conf to %s: %w", res.Backup, err)
		handle.Failed(err)
		return res, err
	}

	before, err := p.Files.WritePreset(res.Preset)
	if err != nil {
		handle.Failed(err)
		return res, fmt.Errorf("writing apps.%s.preset: %w", App, err)
	}
	if err := p.Files.WriteConf(conf, out); err != nil {
		// The values file names a preset the conf does not have; put it back rather than
		// leave the two disagreeing.
		if rerr := p.Files.RestoreValues(before); rerr != nil {
			handle.Failed(err)
			return res, fmt.Errorf("writing qBittorrent.conf: %w; and putting your values file back: %v", err, rerr)
		}
		handle.Failed(err)
		return res, fmt.Errorf("writing qBittorrent.conf: %w", err)
	}
	if res.undo != nil {
		if err := p.Files.MarkUndone(*res.undo); err != nil {
			handle.Failed(err)
			return res, fmt.Errorf("recording the undo of %s: %w", res.undo.Dir, err)
		}
	}

	res.startTried = true
	if err := p.startUp(ctx, cluster); err != nil {
		handle.Failed(err)
		return res, joinStart(nil, err)
	}
	handle.Done("")
	p.report().Success(doneLine(res))
	return res, nil
}

// unchanged ends a run with nothing to write: it starts a stopped qBittorrent. An undo with
// nothing to put back is spent, so the next one goes further back.
func (p *Preset) unchanged(ctx context.Context, cluster Cluster, res *Result) error {
	if res.undo != nil {
		if err := p.Files.MarkUndone(*res.undo); err != nil {
			return fmt.Errorf("recording the undo of %s: %w", res.undo.Dir, err)
		}
	}
	p.report().Line("qBittorrent already has these settings; nothing changed")
	if !res.Stopped {
		return nil
	}
	res.needStart, res.startTried = true, true
	if err := p.startUp(ctx, cluster); err != nil {
		return joinStart(nil, err)
	}
	p.report().Line("qBittorrent was stopped, so box started it.")
	return nil
}

// plan is every read and refusal, before anything is stopped or written.
func (p *Preset) plan(ctx context.Context, opts Options) (Result, error) {
	res := Result{App: opts.App}
	if err := checkApp(opts.App); err != nil {
		return res, err
	}
	if !opts.Undo {
		if err := qbtconf.ValidatePreset(opts.Preset); err != nil {
			return res, err
		}
	}
	if p.Files == nil {
		return res, errors.New("preset needs a files seam: it rewrites qBittorrent.conf")
	}
	sb, err := p.Files.Load(opts.GrantPath, opts.ValuesPath)
	if err != nil {
		return res, err
	}
	if !sb.Enabled {
		return res, fmt.Errorf("%s is off: turn it on with box configure first", App)
	}
	res.Namespace = sb.Namespace
	res.valuesPath = opts.ValuesPath
	res.Before = sb.Preset

	if p.Open == nil || p.Charts == nil {
		return res, errors.New("preset needs a release handle and a chart source: it reads the installed chart")
	}
	rel, err := p.Open(sb.Namespace)
	if err != nil {
		return res, err
	}
	state, err := rel.State(ctx)
	if err != nil {
		return res, err
	}
	if !state.Exists {
		return res, fmt.Errorf("no %s release is deployed in %s: a preset rewrites the config of a box that runs", release.ReleaseName, sb.Namespace)
	}
	if err := update.CheckInstallFloor(state.ChartVersion); err != nil {
		return res, err
	}
	chart, err := p.Charts.Load(ctx, release.ChartRef{Repo: opts.ChartRepo, Version: state.ChartVersion})
	if err != nil {
		return res, fmt.Errorf("the box is on chart %s, which cannot be read: %w", state.ChartVersion, err)
	}
	// The values edit would fail the next apply on a chart without the key, so it is a
	// refusal now rather than a broken box after.
	base, err := seedbox.Base(seedbox.Chart{Values: chart.Values, Schema: chart.Schema})
	if err != nil {
		return res, fmt.Errorf("the installed chart %s cannot be read: %w", state.ChartVersion, err)
	}
	if !hasPresetKey(base) {
		return res, fmt.Errorf("chart %s has no apps.%s.preset key, so the values edit would fail the next apply: run box update first", state.ChartVersion, App)
	}

	if opts.Undo {
		backups, err := p.Files.Backups()
		if err != nil {
			return res, err
		}
		backup, ok := newestBackup(backups)
		if !ok {
			return res, fmt.Errorf("%s has no preset backup to undo: box keeps one each time it replaces the settings", App)
		}
		res.undo = &backup
		res.Preset, res.RestoredDir = backup.Values, backup.Dir
	} else {
		res.Preset = opts.Preset
	}

	conf, err := p.Files.ReadConf()
	if err != nil {
		return res, err
	}
	if p.OpenCluster == nil {
		return res, errors.New("preset needs a workload client: it stops qBittorrent")
	}
	cluster, err := p.OpenCluster(sb.Namespace)
	if err != nil {
		return res, err
	}
	res.cluster = cluster
	load, err := cluster.Workload(ctx, App)
	if err != nil {
		return res, err
	}
	res.Stopped = load.Replicas == 0
	res.libtorrent = libtorrentLine(load.ImageTag)

	out, changes, err := p.target(conf.Data, res)
	if err != nil {
		return res, err
	}
	res.Changes = changes
	res.ValuesChange = sb.Preset != res.Preset
	res.Unchanged = len(changes) == 0 && !res.ValuesChange && string(out) == string(conf.Data)
	// Preflight makes this directory; naming it here keeps the plan and the backup one
	// decision. An undo keeps the conf it replaces under a name --undo never offers.
	res.Backup = filepath.Join(sb.ConfigRoot, ".box", "presets", p.now().UTC().Format(stampLayout))
	if res.undo != nil {
		res.Backup += undoSuffix
	}
	return res, nil
}

// stopForWrite stops qBittorrent, waits for its pods to go, and reads the conf again: the
// app writes its settings on the way down, so the changes the person agreed to are the ones
// the file must still hold, and a key that moved stops the run before anything is written.
func (p *Preset) stopForWrite(ctx context.Context, cluster Cluster, res *Result) (Conf, []byte, say.Handle, error) {
	handle := p.report().Start(say.Op{Label: "stopping qBittorrent", Plain: "stopping qBittorrent"})
	// Past this point the app is down, so every exit starts it.
	res.needStart = true
	if err := cluster.Scale(ctx, App, 0); err != nil {
		err = fmt.Errorf("stopping qBittorrent: %w", err)
		handle.Failed(err)
		return Conf{}, nil, nil, err
	}
	if err := p.waitGone(ctx, cluster); err != nil {
		handle.Failed(err)
		return Conf{}, nil, nil, err
	}
	conf, err := p.Files.ReadConf()
	if err != nil {
		err = fmt.Errorf("reading qBittorrent.conf again: %w", err)
		handle.Failed(err)
		return Conf{}, nil, nil, err
	}
	out, changes, err := p.target(conf.Data, *res)
	if err != nil {
		handle.Failed(err)
		return Conf{}, nil, nil, err
	}
	if moved := movedKey(res.Changes, changes); moved != "" {
		cause := fmt.Errorf("qBittorrent.conf changed while qBittorrent was stopping: %s is not what box read, so nothing was replaced", moved)
		p.report().Warn(cause.Error() + "; run the command again.")
		handle.Failed(cause)
		return Conf{}, nil, nil, cause
	}
	res.Changes = changes
	return conf, out, handle, nil
}

// target is what this run writes now: a preset over the conf, or the backup's settings put
// back over it.
func (p *Preset) target(conf []byte, res Result) ([]byte, []qbtconf.Change, error) {
	if res.undo != nil {
		out, changes := qbtconf.Restore(conf, res.undo.Conf)
		return out, changes, nil
	}
	return qbtconf.Overwrite(conf, res.Preset, res.libtorrent)
}

// waitGone waits for the app's pods to go, so the conf the write replaces has no writer.
func (p *Preset) waitGone(ctx context.Context, cluster Cluster) error {
	waited, err := wait.Until(ctx, p.settleWait(), p.poll(), func(ctx context.Context) (bool, error) {
		return cluster.Gone(ctx, App)
	})
	if err != nil {
		return err
	}
	if !waited.Done {
		return fmt.Errorf("qBittorrent's pods still run after %s", p.settleWait())
	}
	return nil
}

// startUp starts qBittorrent again with a deadline of its own: the run's context may be
// cancelled, and a silent API server must not hold the exit open.
func (p *Preset) startUp(ctx context.Context, cluster Cluster) error {
	if cluster == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.cleanupWait())
	defer cancel()
	if err := cluster.Scale(cctx, App, 1); err != nil {
		return err
	}
	return nil
}

// rows is the change list: one line per key, then the values file's preset when it moves.
func (r Result) rows() []say.TableRow {
	rows := make([]say.TableRow, 0, len(r.Changes)+1)
	for _, c := range r.Changes {
		rows = append(rows, say.TableRow{Name: c.Key, Facts: []string{c.Before(r.libtorrent) + " → " + c.After(r.libtorrent)}})
	}
	if r.ValuesChange {
		rows = append(rows, say.TableRow{Name: "values file", Facts: []string{presetText(r.Before) + " → " + presetText(r.Preset)}})
	}
	return rows
}

// presetText is a values preset as the change list shows it.
func presetText(name string) string {
	if name == "" {
		return "(unset)"
	}
	return name
}

// settingsCount is what the question asks about: the rows the person just read.
func settingsCount(res Result) string {
	n := len(res.Changes)
	if res.ValuesChange {
		n++
	}
	if n == 1 {
		return "1 setting"
	}
	return fmt.Sprintf("%d settings", n)
}

func doneLine(res Result) string {
	if res.undo != nil {
		return fmt.Sprintf("qBittorrent is back on the settings it had before. Its previous settings are at %s.", res.Backup)
	}
	return fmt.Sprintf("qBittorrent is on the %s preset. Its previous settings are at %s.", res.Preset, res.Backup)
}

// joinStart adds the start's failure to whatever the run was already reporting, and always
// says the app is down.
func joinStart(cause, start error) error {
	msg := fmt.Sprintf("starting qBittorrent again: %v; qBittorrent is stopped, so run the command again", start)
	if cause == nil {
		return errors.New(msg)
	}
	return fmt.Errorf("%v; %s", cause, msg)
}

// checkApp refuses anything but the one app whose conf a preset knows.
func checkApp(app string) error {
	if app == App {
		return nil
	}
	if strings.TrimSpace(app) == "" {
		return fmt.Errorf("no app: box preset tunes %s", App)
	}
	return fmt.Errorf("box preset tunes %s, not %q: its presets are qBittorrent's own settings", App, app)
}

// hasPresetKey reports whether the chart's own values carry apps.qbittorrent.preset.
func hasPresetKey(values map[string]any) bool {
	apps, _ := values["apps"].(map[string]any)
	entry, _ := apps[App].(map[string]any)
	_, ok := entry["preset"]
	return ok
}

// newestBackup is the newest backup an undo may put back: the copies an undo made of the
// conf it replaced are history, not a state to return to.
func newestBackup(backups []Backup) (Backup, bool) {
	offered := make([]Backup, 0, len(backups))
	for _, b := range backups {
		if b.UndoCopy || b.Undone {
			continue
		}
		offered = append(offered, b)
	}
	if len(offered) == 0 {
		return Backup{}, false
	}
	sort.Slice(offered, func(i, j int) bool {
		return filepath.Base(offered[i].Dir) > filepath.Base(offered[j].Dir)
	})
	return offered[0], true
}

// movedKey names the first key whose change is not the one the person agreed to.
func movedKey(shown, now []qbtconf.Change) string {
	after := make(map[string]qbtconf.Change, len(now))
	for _, c := range now {
		after[c.Key] = c
	}
	for _, c := range shown {
		if a, ok := after[c.Key]; !ok || a != c {
			return c.Key
		}
	}
	for _, c := range now {
		if !hasChange(shown, c.Key) {
			return c.Key
		}
	}
	return ""
}

func hasChange(changes []qbtconf.Change, key string) bool {
	for _, c := range changes {
		if c.Key == key {
			return true
		}
	}
	return false
}

// libtorrentLine is the libtorrent line a build's tag names: the chart's variants spell it
// -lt1.2 or -lt2.1, and a build naming neither leaves the line unknown.
func libtorrentLine(tag string) string {
	switch {
	case strings.Contains(tag, "-lt"+qbtconf.Libtorrent12):
		return qbtconf.Libtorrent12
	case strings.Contains(tag, "-lt"+qbtconf.Libtorrent21):
		return qbtconf.Libtorrent21
	}
	return ""
}

func orDuration(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}
