package qbtpreset

// preset_test.go is Run over fakes: every refusal leaves the cluster uncalled, the calls
// come in the order the safety depends on, and a failure at each step leaves the box in a
// state the run can describe.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/update"
)

// baseConf is a conf as qBittorrent writes one: three of the table's keys, its own save
// path, and the WebUI section box seeds.
const baseConf = `[BitTorrent]
Session\DefaultSavePath=/data/downloads
Session\MaxConnections=500
Session\MaxUploads=20
Session\DiskQueueSize=104857600

[WebUI]
Port=8080
`

// chartValues is the installed chart's own values: the key the preset is written to.
const chartValues = "apps:\n  qbittorrent:\n    enabled: true\n    preset: \"\"\n"

type fakeFiles struct {
	sb      Seedbox
	loadErr error
	conf    Conf
	confErr error
	// reread replaces the conf the second ReadConf answers, which is what the app wrote
	// while it stopped.
	reread       *Conf
	reads        int
	prepareErr   error
	backupErr    error
	valuesErr    error
	confWriteErr error
	markErr      error
	backups      []Backup
	backupsErr   error

	calls      []string
	backupDirs []string
	undo       []Undo
	backupCopy [][]byte
	presets    []string
	written    []byte
	writtenCnf Conf
	before     []byte
	restored   []byte
	marked     []Backup
}

func (f *fakeFiles) record(name string) { f.calls = append(f.calls, name) }

func (f *fakeFiles) Load(string, string) (Seedbox, error) {
	f.record("Load")
	return f.sb, f.loadErr
}

func (f *fakeFiles) ReadConf() (Conf, error) {
	f.record("ReadConf")
	f.reads++
	if f.confErr != nil {
		return Conf{}, f.confErr
	}
	if f.reads > 1 && f.reread != nil {
		return *f.reread, nil
	}
	return f.conf, nil
}

func (f *fakeFiles) Prepare(dir string) error {
	f.record("Prepare")
	f.backupDirs = append(f.backupDirs, dir)
	return f.prepareErr
}

func (f *fakeFiles) Backup(dir string, conf []byte, undo Undo) error {
	f.record("Backup")
	if f.backupErr != nil {
		return f.backupErr
	}
	f.backupDirs = append(f.backupDirs, dir)
	f.undo = append(f.undo, undo)
	f.backupCopy = append(f.backupCopy, append([]byte(nil), conf...))
	return nil
}

func (f *fakeFiles) WriteConf(conf Conf, data []byte) error {
	f.record("WriteConf")
	if f.confWriteErr != nil {
		return f.confWriteErr
	}
	f.writtenCnf = conf
	f.written = append([]byte(nil), data...)
	return nil
}

func (f *fakeFiles) WritePreset(preset string) ([]byte, error) {
	f.record("WritePreset")
	if f.valuesErr != nil {
		return nil, f.valuesErr
	}
	f.presets = append(f.presets, preset)
	f.before = []byte("apps: {}\n")
	return f.before, nil
}

func (f *fakeFiles) RestoreValues(before []byte) error {
	f.record("RestoreValues")
	f.restored = append([]byte(nil), before...)
	return nil
}

func (f *fakeFiles) Backups() ([]Backup, error) {
	f.record("Backups")
	return f.backups, f.backupsErr
}

func (f *fakeFiles) MarkUndone(b Backup) error {
	f.record("MarkUndone")
	if f.markErr != nil {
		return f.markErr
	}
	f.marked = append(f.marked, b)
	return nil
}

type fakeCluster struct {
	replicas int32
	tag      string
	gone     bool

	workloadErr error
	dryRunErr   error
	podsErr     error
	scaleErr    error
	goneErr     error
	startErr    error

	calls  []string
	scales []int32
}

func (c *fakeCluster) record(name string) { c.calls = append(c.calls, name) }

func (c *fakeCluster) Workload(context.Context, string) (AppWorkload, error) {
	c.record("Workload")
	if c.workloadErr != nil {
		return AppWorkload{}, c.workloadErr
	}
	return AppWorkload{Replicas: c.replicas, ImageTag: c.tag}, nil
}

func (c *fakeCluster) DryRunScale(_ context.Context, _ string, replicas int32) error {
	c.record(fmt.Sprintf("DryRunScale(%d)", replicas))
	return c.dryRunErr
}

func (c *fakeCluster) Pods(context.Context, string) ([]string, error) {
	c.record("Pods")
	if c.podsErr != nil {
		return nil, c.podsErr
	}
	return []string{"qbittorrent-0"}, nil
}

func (c *fakeCluster) Scale(_ context.Context, _ string, replicas int32) error {
	c.record(fmt.Sprintf("Scale(%d)", replicas))
	c.scales = append(c.scales, replicas)
	if replicas == 0 {
		return c.scaleErr
	}
	return c.startErr
}

func (c *fakeCluster) Gone(context.Context, string) (bool, error) {
	c.record("Gone")
	return c.gone, c.goneErr
}

// cancelOnGone cancels the run as a Ctrl-C would, on the first reading of a stopped app.
type cancelOnGone struct {
	*fakeCluster
	cancel context.CancelFunc
}

func (c cancelOnGone) Gone(ctx context.Context, app string) (bool, error) {
	c.record("Gone")
	c.cancel()
	return false, ctx.Err()
}

type fakeRelease struct {
	state release.ReleaseState
	err   error
}

func (r fakeRelease) State(context.Context) (release.ReleaseState, error) { return r.state, r.err }

type fakeCharts struct {
	chart release.Chart
	err   error
}

func (c fakeCharts) Load(context.Context, release.ChartRef) (release.Chart, error) {
	return c.chart, c.err
}

type fakeAsk struct {
	answer bool
	err    error
	asked  []string
	defs   []bool
}

func (a *fakeAsk) Ask(question string, def bool) (bool, error) {
	a.asked = append(a.asked, question)
	a.defs = append(a.defs, def)
	return a.answer, a.err
}

type harness struct {
	preset  *Preset
	files   *fakeFiles
	cluster *fakeCluster
	ask     *fakeAsk
	out     *bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		files: &fakeFiles{
			sb: Seedbox{
				Namespace:  "testbox",
				ConfigRoot: "/srv/s5n/config",
				Dir:        "/srv/s5n/config/qbittorrent",
				Enabled:    true,
			},
			conf: Conf{
				Path: "/srv/s5n/config/qbittorrent/qBittorrent/qBittorrent.conf",
				Data: []byte(baseConf),
				Mode: 0o600,
				UID:  1000,
				GID:  1000,
			},
		},
		cluster: &fakeCluster{replicas: 1, tag: "5.3.1-lt2.1", gone: true},
		ask:     &fakeAsk{answer: true},
		out:     &bytes.Buffer{},
	}
	h.preset = &Preset{
		Files:  h.files,
		Charts: fakeCharts{chart: release.Chart{Version: update.InstallFloor, Values: []byte(chartValues)}},
		Open: func(string) (Release, error) {
			return fakeRelease{state: release.ReleaseState{Exists: true, ChartVersion: update.InstallFloor}}, nil
		},
		OpenCluster: func(string) (Cluster, error) { return h.cluster, nil },
		Confirm:     h.ask,
		Say:         &say.Plain{W: h.out},
		Now:         func() time.Time { return time.Date(2026, 12, 2, 15, 4, 5, 0, time.UTC) },
	}
	return h
}

func options(preset string) Options {
	return Options{App: App, Preset: preset, GrantPath: "/etc/s5n/seedboxes/root.yaml", ValuesPath: "/home/alice/.config/box/values.yaml"}
}

func undoOptions() Options {
	o := options("")
	o.Undo = true
	return o
}

func TestRunRefusesAnotherApp(t *testing.T) {
	h := newHarness(t)
	opts := options("light")
	opts.App = "sonarr"
	_, err := h.preset.Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), `"sonarr"`) {
		t.Fatalf("err = %v, want the app refused by name", err)
	}
	if len(h.files.calls) != 0 || len(h.cluster.calls) != 0 {
		t.Fatalf("a refused app read %v and %v", h.files.calls, h.cluster.calls)
	}
}

func TestRunRefusesAnUnknownPreset(t *testing.T) {
	h := newHarness(t)
	_, err := h.preset.Run(context.Background(), options("20g"))
	if err == nil || !strings.Contains(err.Error(), "light") {
		t.Fatalf("err = %v, want the unknown preset refused, naming the ones there are", err)
	}
	if len(h.files.calls) != 0 || len(h.cluster.calls) != 0 {
		t.Fatalf("a refused preset read %v and %v", h.files.calls, h.cluster.calls)
	}
}

func TestRunRefusesAnAppThatIsOff(t *testing.T) {
	h := newHarness(t)
	h.files.sb.Enabled = false
	_, err := h.preset.Run(context.Background(), options("light"))
	if err == nil || !strings.Contains(err.Error(), "is off") {
		t.Fatalf("err = %v, want the off app refused", err)
	}
	if len(h.cluster.calls) != 0 {
		t.Fatalf("a refused run touched the cluster: %v", h.cluster.calls)
	}
}

func TestRunRefusesAChartWithoutThePresetKey(t *testing.T) {
	h := newHarness(t)
	h.preset.Charts = fakeCharts{chart: release.Chart{Version: update.InstallFloor, Values: []byte("apps:\n  qbittorrent:\n    enabled: true\n")}}
	_, err := h.preset.Run(context.Background(), options("light"))
	if err == nil || !strings.Contains(err.Error(), "box update") {
		t.Fatalf("err = %v, want the old chart refused with the way out", err)
	}
	if len(h.cluster.calls) != 0 || len(h.files.calls) != 1 {
		t.Fatalf("a refused chart read %v and %v", h.files.calls, h.cluster.calls)
	}
}

// belowFloor is a release one step below this box's install floor.
func belowFloor(t *testing.T) string {
	t.Helper()
	v := semver.MustParse(update.InstallFloor)
	major, minor, patch := v.Major(), v.Minor(), v.Patch()
	switch {
	case patch > 0:
		patch--
	case minor > 0:
		minor--
	case major > 0:
		major--
	default:
		t.Fatalf("install floor %s has no version below it", update.InstallFloor)
	}
	return fmt.Sprintf("%d.%d.%d", major, minor, patch)
}

// A release below the install floor is refused before the chart is pulled, the app is asked
// about or stopped, or anything is written.
func TestRunRefusesAnInstallBelowTheInstallFloor(t *testing.T) {
	h := newHarness(t)
	below := belowFloor(t)
	h.preset.Charts = fakeCharts{chart: release.Chart{Version: below, Values: []byte(chartValues)}}
	h.preset.Open = func(string) (Release, error) {
		return fakeRelease{state: release.ReleaseState{Exists: true, ChartVersion: below}}, nil
	}
	_, err := h.preset.Run(context.Background(), options("light"))
	if err == nil {
		t.Fatal("the run tuned an install below the install floor")
	}
	want := update.CheckInstallFloor(below)
	if want == nil || err.Error() != want.Error() {
		t.Fatalf("err = %v, want the floor refusal %v", err, want)
	}
	for _, text := range []string{"below the install floor " + update.InstallFloor, "box update"} {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("err = %v, want %q", err, text)
		}
	}
	if got := strings.Join(h.files.calls, ","); got != "Load" {
		t.Errorf("files calls = %s, want only Load", got)
	}
	if len(h.ask.asked) != 0 {
		t.Errorf("asked %d questions: %v", len(h.ask.asked), h.ask.asked)
	}
	if len(h.cluster.calls) != 0 {
		t.Errorf("a refused install touched the cluster: %v", h.cluster.calls)
	}
	if len(h.files.written) != 0 || len(h.files.presets) != 0 {
		t.Errorf("a refused install wrote: conf %q, preset %v", h.files.written, h.files.presets)
	}
}

// A release exactly at the install floor still runs.
func TestRunAtTheInstallFloorProceeds(t *testing.T) {
	h := newHarness(t)
	if _, err := h.preset.Run(context.Background(), options("light")); err != nil {
		t.Fatalf("a release at the install floor was refused: %v", err)
	}
	if len(h.files.presets) != 1 || len(h.files.written) == 0 {
		t.Fatalf("the run did not write: presets %v, conf %q", h.files.presets, h.files.written)
	}
}

func TestRunRefusesAMissingConf(t *testing.T) {
	h := newHarness(t)
	h.files.confErr = errors.New("qBittorrent.conf is not there yet: start qBittorrent once first, then run this again")
	_, err := h.preset.Run(context.Background(), options("light"))
	if err == nil || !strings.Contains(err.Error(), "start qBittorrent once") {
		t.Fatalf("err = %v, want the missing conf refused", err)
	}
	if len(h.cluster.calls) != 0 {
		t.Fatalf("a refused run touched the cluster: %v", h.cluster.calls)
	}
}

// The plan reads everything before the question, and nothing is stopped before the answer.
func TestRunAsksBeforeItStops(t *testing.T) {
	h := newHarness(t)
	if _, err := h.preset.Run(context.Background(), options("light")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(h.files.calls, ","); got != "Load,ReadConf,Prepare,ReadConf,Backup,WritePreset,WriteConf" {
		t.Fatalf("files calls = %s", got)
	}
	if got, want := strings.Join(h.cluster.calls, ","), "Workload,DryRunScale(0),Pods,Scale(0),Gone,Scale(1)"; got != want {
		t.Fatalf("cluster calls = %s, want %s", got, want)
	}
	if len(h.ask.asked) != 1 {
		t.Fatalf("asked %d questions, want one", len(h.ask.asked))
	}
	if h.ask.defs[0] {
		t.Fatal("the question defaults to yes; replacing qBittorrent's settings must default to no")
	}
	if got, want := h.ask.asked[0], "qBittorrent stops and starts again. Replace 11 settings?"; got != want {
		t.Fatalf("question = %q, want %q", got, want)
	}
}

func TestRunNoChangesNothing(t *testing.T) {
	h := newHarness(t)
	h.ask.answer = false
	_, err := h.preset.Run(context.Background(), options("light"))
	if !errors.Is(err, release.ErrCancelled) {
		t.Fatalf("err = %v, want ErrCancelled", err)
	}
	for _, call := range h.files.calls {
		if call != "Load" && call != "ReadConf" {
			t.Fatalf("a cancelled run wrote: %v", h.files.calls)
		}
	}
	for _, scale := range h.cluster.scales {
		if scale == 0 {
			t.Fatalf("a cancelled run scaled qBittorrent to zero: %v", h.cluster.scales)
		}
	}
	if !strings.Contains(h.out.String(), "oh heck, nvm") {
		t.Fatalf("the transcript does not say the run was cancelled:\n%s", h.out.String())
	}
}

func TestRunShowsTheChangeList(t *testing.T) {
	h := newHarness(t)
	res, err := h.preset.Run(context.Background(), options("light"))
	if err != nil {
		t.Fatal(err)
	}
	// Nine keys light writes, and MaxUploads, which light leaves at stock and this file
	// holds.
	if len(res.Changes) != 10 {
		t.Fatalf("%d changes, want 10: %v", len(res.Changes), res.Changes)
	}
	shown := h.out.String()
	for _, want := range []string{
		"DiskQueueSize", "100 MiB → 64 MiB",
		"MaxConnections", "500 → 200",
		"values file", "(unset) → light",
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("the change list lacks %q:\n%s", want, shown)
		}
	}
	// The backup is the config root's, named by the second the run started.
	wantBackup := "/srv/s5n/config/.box/presets/20261202T150405Z"
	if res.Backup != wantBackup || h.files.backupDirs[0] != wantBackup {
		t.Fatalf("backup = %q (%v), want %q", res.Backup, h.files.backupDirs, wantBackup)
	}
	if h.files.undo[0].Values != "" || h.files.undo[0].Undone {
		t.Fatalf("undo record = %+v, want the values preset it replaced and not undone", h.files.undo[0])
	}
	if string(h.files.backupCopy[0]) != baseConf {
		t.Fatalf("the backup holds another file:\n%s", h.files.backupCopy[0])
	}
	if h.files.presets[0] != "light" {
		t.Fatalf("wrote values preset %q, want light", h.files.presets[0])
	}
	if !strings.Contains(string(h.files.written), "[s5n]\nPreset=light") {
		t.Fatalf("the conf does not carry the marker:\n%s", h.files.written)
	}
	if h.files.writtenCnf.UID != 1000 || h.files.writtenCnf.Mode != 0o600 {
		t.Fatalf("the conf was written as %+v, want the file's owner and mode", h.files.writtenCnf)
	}
	if res.Preset != "light" || res.Before != "" || !res.ValuesChange {
		t.Fatalf("result = %+v, want the preset and the values row", res)
	}
}

// libtorrent 1.2 takes the disk queue out of its own cache, so 10g+ writes 128 MiB.
func TestRunOnLibtorrent12(t *testing.T) {
	h := newHarness(t)
	h.cluster.tag = "5.3.1-lt1.2"
	if _, err := h.preset.Run(context.Background(), options("10g+")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(h.files.written), `Session\DiskQueueSize=134217728`) {
		t.Fatalf("10g+ on libtorrent 1.2 did not write 128 MiB:\n%s", h.files.written)
	}
}

// light after 10g+ returns the keys light leaves at stock to their lines' absence.
func TestLightAfterTenGReturnsRequestQueueSizeToStock(t *testing.T) {
	h := newHarness(t)
	h.files.conf.Data = []byte("[BitTorrent]\nSession\\RequestQueueSize=50000\n")
	res, err := h.preset.Run(context.Background(), options("light"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(h.files.written), "RequestQueueSize") {
		t.Fatalf("light kept RequestQueueSize:\n%s", h.files.written)
	}
	for _, c := range res.Changes {
		if c.Key == "RequestQueueSize" {
			if !c.NewStock || c.Before("2.1") != "50000" || c.After("2.1") != "1500 (stock)" {
				t.Fatalf("the change shows %q → %q, want 50000 → 1500 (stock)", c.Before("2.1"), c.After("2.1"))
			}
			return
		}
	}
	t.Fatalf("RequestQueueSize is not in the change list: %v", res.Changes)
}

// A reflection of the change list that is no longer true is a refusal: the app wrote a
// setting while it stopped, and writing the planned bytes over it would lose that write.
func TestRunRefusesWhenTheConfMovedWhileStopping(t *testing.T) {
	h := newHarness(t)
	moved := h.files.conf
	moved.Data = []byte(strings.Replace(baseConf, "MaxConnections=500", "MaxConnections=777", 1))
	h.files.reread = &moved
	_, err := h.preset.Run(context.Background(), options("light"))
	if err == nil || !strings.Contains(err.Error(), "MaxConnections") {
		t.Fatalf("err = %v, want the key that moved named", err)
	}
	for _, call := range h.files.calls {
		switch call {
		case "Backup", "WritePreset", "WriteConf":
			t.Fatalf("a mismatched re-read wrote: %v", h.files.calls)
		}
	}
	if got := h.cluster.scales; len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Fatalf("scales = %v, want 0 then 1", got)
	}
}

// Nothing to change is said, not done, and a stopped app is still started.
func TestRunUnchangedStartsAStoppedApp(t *testing.T) {
	h := newHarness(t)
	h.files.sb.Preset = "light"
	seeded, _, err := qbtconf.Overwrite([]byte(baseConf), "light", "2.1")
	if err != nil {
		t.Fatal(err)
	}
	h.files.conf.Data = seeded
	h.cluster.replicas = 0
	res, err := h.preset.Run(context.Background(), options("light"))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Unchanged {
		t.Fatalf("result = %+v, want unchanged", res)
	}
	if len(h.ask.asked) != 0 {
		t.Fatalf("an unchanged run asked a question: %v", h.ask.asked)
	}
	for _, call := range h.files.calls {
		if call != "Load" && call != "ReadConf" {
			t.Fatalf("an unchanged run wrote: %v", h.files.calls)
		}
	}
	if got := h.cluster.scales; len(got) != 1 || got[0] != 1 {
		t.Fatalf("scales = %v, want the stopped app started", got)
	}
	if !strings.Contains(h.out.String(), "nothing changed") {
		t.Fatalf("the transcript does not say so:\n%s", h.out.String())
	}
}

// A stopped app says so before the question, and every way out starts it, "no" included.
func TestRunStoppedAppWarnsAndStarts(t *testing.T) {
	h := newHarness(t)
	h.cluster.replicas = 0
	if _, err := h.preset.Run(context.Background(), options("light")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.out.String(), "qBittorrent is stopped; yes starts it, no leaves it stopped") {
		t.Errorf("no warning before the question:\n%s", h.out.String())
	}
	if got := h.cluster.scales; len(got) == 0 || got[len(got)-1] != 1 {
		t.Errorf("scales = %v, want the last one to start it", got)
	}
}

// A run that ends before its first write leaves a stopped app stopped.
func TestRunLeavesAStoppedAppStopped(t *testing.T) {
	refused := errors.New("refused")
	for name, spoil := range map[string]func(*harness){
		"no":                   func(h *harness) { h.ask.answer = false },
		"prompt error":         func(h *harness) { h.ask.err = refused },
		"preflight: the scale": func(h *harness) { h.cluster.dryRunErr = refused },
		"preflight: the pods":  func(h *harness) { h.cluster.podsErr = refused },
		"preflight: the files": func(h *harness) { h.files.prepareErr = refused },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.cluster.replicas = 0
			spoil(h)
			if _, err := h.preset.Run(context.Background(), options("light")); err == nil {
				t.Fatal("the run went ahead")
			}
			if len(h.cluster.scales) != 0 {
				t.Errorf("scales = %v, want the app left as it was", h.cluster.scales)
			}
		})
	}
}

// A failure at each step leaves the app running and says what was and was not written.
//
//nolint:gocognit // one table of the steps a run can fail at, each with its own state
func TestRunFailureAtEachStep(t *testing.T) {
	cases := []struct {
		name string
		fail func(h *harness)
		// want checks the state afterwards.
		want func(t *testing.T, h *harness, err error)
	}{
		{
			name: "scale down",
			fail: func(h *harness) { h.cluster.scaleErr = errors.New("the API server said no") },
			want: func(t *testing.T, h *harness, err error) {
				if !strings.Contains(err.Error(), "stopping qBittorrent") {
					t.Errorf("err = %v, want the stop named", err)
				}
				for _, call := range h.files.calls {
					if call == "Backup" || call == "WritePreset" || call == "WriteConf" {
						t.Errorf("a failed stop wrote: %v", h.files.calls)
					}
				}
			},
		},
		{
			name: "wait for the pods",
			fail: func(h *harness) { h.cluster.gone = false; h.preset.SettleWait = time.Millisecond },
			want: func(t *testing.T, h *harness, err error) {
				if !strings.Contains(err.Error(), "still run") {
					t.Errorf("err = %v, want the wait's own sentence", err)
				}
				for _, call := range h.files.calls {
					if call == "Backup" || call == "WritePreset" || call == "WriteConf" {
						t.Errorf("a failed wait wrote: %v", h.files.calls)
					}
				}
			},
		},
		{
			name: "backup",
			fail: func(h *harness) { h.files.backupErr = errors.New("disk full") },
			want: func(t *testing.T, h *harness, err error) {
				if !strings.Contains(err.Error(), "disk full") {
					t.Errorf("err = %v, want the backup's cause", err)
				}
				for _, call := range h.files.calls {
					if call == "WritePreset" || call == "WriteConf" {
						t.Errorf("a failed backup wrote the files: %v", h.files.calls)
					}
				}
			},
		},
		{
			name: "values file",
			fail: func(h *harness) { h.files.valuesErr = errors.New("read-only home") },
			want: func(t *testing.T, h *harness, err error) {
				if !strings.Contains(err.Error(), "read-only home") {
					t.Errorf("err = %v, want the values write's cause", err)
				}
				if h.files.written != nil {
					t.Errorf("the conf was written after the values file failed")
				}
			},
		},
		{
			name: "conf",
			fail: func(h *harness) { h.files.confWriteErr = errors.New("no space") },
			want: func(t *testing.T, h *harness, err error) {
				if !strings.Contains(err.Error(), "no space") {
					t.Errorf("err = %v, want the conf write's cause", err)
				}
				if !bytes.Equal(h.files.restored, h.files.before) {
					t.Errorf("the values file was not put back: %q", h.files.restored)
				}
			},
		},
		{
			name: "start",
			fail: func(h *harness) { h.cluster.startErr = errors.New("the API server said no") },
			want: func(t *testing.T, h *harness, err error) {
				for _, want := range []string{"qBittorrent is stopped", "run the command again"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("err = %v, want %q", err, want)
					}
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			tc.fail(h)
			_, err := h.preset.Run(context.Background(), options("light"))
			if err == nil {
				t.Fatal("the run reported success")
			}
			// Every failure past the question leaves the app asked for again.
			if got := h.cluster.scales; tc.name != "start" && (len(got) == 0 || got[len(got)-1] != 1) {
				t.Errorf("scales = %v, want the last one to start it", got)
			}
			tc.want(t, h, err)
		})
	}
}

// A context cancelled while the pods are waited for still starts the app: the cleanup
// carries its own deadline.
func TestRunCancelledWhileWaitingStillStartsIt(t *testing.T) {
	h := newHarness(t)
	base := h.cluster
	ctx, cancel := context.WithCancel(context.Background())
	h.preset.SettleWait = time.Hour
	h.preset.Poll = time.Millisecond
	h.preset.OpenCluster = func(string) (Cluster, error) {
		return cancelOnGone{fakeCluster: base, cancel: cancel}, nil
	}
	_, err := h.preset.Run(ctx, options("light"))
	if err == nil {
		t.Fatal("a cancelled run reported success")
	}
	if got := h.cluster.scales; len(got) == 0 || got[len(got)-1] != 1 {
		t.Fatalf("scales = %v, want the cancelled run to start the app again", got)
	}
}

// --undo puts the newest backup's settings back, records that it did, and leaves the conf
// it replaced under a name a second undo never offers.
func TestUndoPutsTheNewestBackupBack(t *testing.T) {
	h := newHarness(t)
	older := Backup{Dir: "/srv/s5n/config/.box/presets/20261201T000000Z", Values: "", Conf: []byte("[BitTorrent]\nSession\\MaxConnections=100\n")}
	newest := Backup{Dir: "/srv/s5n/config/.box/presets/20261201T010000Z", Values: "1g", Conf: []byte("[BitTorrent]\nSession\\MaxConnections=900\n")}
	history := Backup{Dir: "/srv/s5n/config/.box/presets/20261201T020000Z-undo", Values: "1g", Conf: []byte("[BitTorrent]\nSession\\MaxConnections=900\n"), UndoCopy: true}
	h.files.backups = []Backup{history, newest, older}
	res, err := h.preset.Run(context.Background(), undoOptions())
	if err != nil {
		t.Fatal(err)
	}
	if res.Preset != "1g" || res.RestoredDir != newest.Dir {
		t.Fatalf("result = %+v, want the newest backup and its values preset", res)
	}
	if h.files.presets[0] != "1g" {
		t.Fatalf("values preset = %q, want the backup's 1g", h.files.presets[0])
	}
	if !strings.Contains(string(h.files.written), "MaxConnections=900") {
		t.Fatalf("the conf does not hold the backup's value:\n%s", h.files.written)
	}
	if !strings.HasSuffix(h.files.backupDirs[0], "-undo") {
		t.Fatalf("the conf it replaced went to %q, want a -undo copy", h.files.backupDirs[0])
	}
	if len(h.files.marked) != 1 || h.files.marked[0].Dir != newest.Dir {
		t.Fatalf("marked %+v, want the backup it put back", h.files.marked)
	}
	// The undo copy is written with undone set, so it is never offered.
	if !h.files.undo[0].Undone {
		t.Fatalf("the -undo copy's record = %+v, want it marked undone", h.files.undo[0])
	}
}

func TestUndoWithNoBackupSaysSo(t *testing.T) {
	h := newHarness(t)
	_, err := h.preset.Run(context.Background(), undoOptions())
	if err == nil || !strings.Contains(err.Error(), "no preset backup") {
		t.Fatalf("err = %v, want the missing backup said", err)
	}
	if len(h.cluster.calls) != 0 {
		t.Fatalf("a box with no backup touched the cluster: %v", h.cluster.calls)
	}
}

// An undo restores a values preset that was unset, so the values file gets the empty
// string rather than keeping a name that no longer describes the conf.
func TestUndoRestoresAnUnsetValuesPreset(t *testing.T) {
	h := newHarness(t)
	h.files.sb.Preset = "10g+"
	h.files.backups = []Backup{{Dir: "/srv/s5n/config/.box/presets/20261201T000000Z", Values: "", Conf: []byte(baseConf)}}
	res, err := h.preset.Run(context.Background(), undoOptions())
	if err != nil {
		t.Fatal(err)
	}
	if res.Preset != "" || h.files.presets[0] != "" {
		t.Fatalf("the values preset came back as %q, want unset", h.files.presets[0])
	}
	if !strings.Contains(h.out.String(), "values file") || !strings.Contains(h.out.String(), "10g+ → (unset)") {
		t.Fatalf("the change list does not show the values row:\n%s", h.out.String())
	}
}

// An undo with nothing to put back is spent: otherwise every later --undo would stop at it.
func TestAnUndoThatChangesNothingIsSpent(t *testing.T) {
	h := newHarness(t)
	h.files.backups = []Backup{{Dir: "/srv/config/.box/presets/20261201T000000Z", Values: h.files.sb.Preset, Conf: h.files.conf.Data}}
	opts := options("")
	opts.Undo = true
	res, err := h.preset.Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Unchanged || len(h.files.marked) != 1 {
		t.Fatalf("unchanged = %v, marked = %v; want the backup marked undone", res.Unchanged, h.files.marked)
	}
}
