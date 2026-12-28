package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/snapshot"
)

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	digestC = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	digestD = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	digestE = "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

// fakeCharts serves only published versions, as the registry would.
type fakeCharts struct {
	values   []byte
	schema   []byte
	catalog  []byte
	charts   map[string]release.Chart
	releases []release.Published
	err      error
	loads    []string
	// floors is each listing's floor, in order.
	floors []string
}

func (f *fakeCharts) Load(_ context.Context, ref release.ChartRef) (release.Chart, error) {
	f.loads = append(f.loads, ref.Version)
	if f.err != nil {
		return release.Chart{}, f.err
	}
	chart, ok := f.charts[ref.Version]
	if !ok {
		return release.Chart{}, fmt.Errorf("no published release %s", ref.Version)
	}
	return chart, nil
}

// Releases applies the floor to the test's own list.
func (f *fakeCharts) Releases(_ context.Context, _ release.ChartRef, floor string) ([]release.Published, error) {
	f.floors = append(f.floors, floor)
	if f.err != nil {
		return nil, f.err
	}
	from, err := semver.NewVersion(strings.TrimSpace(floor))
	if floor == "" || err != nil {
		return f.releases, nil
	}
	var out []release.Published
	for _, r := range f.releases {
		v, err := semver.NewVersion(r.Version)
		if err != nil || !v.GreaterThan(from) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// publish adds one release; sonarrDigest is the one tests move.
func (f *fakeCharts) publish(version, minBox, upgradeFrom, sonarrDigest string) {
	f.publishVariants(version, minBox, upgradeFrom, variants(sonarrDigest))
}

// publishVariants adds a release with an explicit variants.yaml.
func (f *fakeCharts) publishVariants(version, minBox, upgradeFrom string, variants []byte) {
	f.charts[version] = release.Chart{
		Name:       "s5n",
		Version:    version,
		AppVersion: version,
		Annotations: map[string]string{
			release.MinBoxAnnotation:      minBox,
			release.UpgradeFromAnnotation: upgradeFrom,
		},
		Values:   f.values,
		Schema:   f.schema,
		Catalog:  f.catalog,
		Variants: variants,
		Digest:   chartDigest(version),
		Archive:  emptyChart(version),
	}
	f.releases = append(f.releases, release.Published{Version: version, MinBox: minBox, UpgradeFrom: upgradeFrom})
}

func emptyChart(version string) []byte {
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	body := []byte("apiVersion: v2\nname: s5n\nversion: " + version + "\n")
	if err := errors.Join(
		tw.WriteHeader(&tar.Header{Name: "s5n/Chart.yaml", Mode: 0o644, Size: int64(len(body))}),
		func() error { _, err := tw.Write(body); return err }(),
		tw.Close(), gz.Close(),
	); err != nil {
		panic(err)
	}
	return out.Bytes()
}

// chartDigest is the manifest digest a pulled release carries: one per version, so a
// record naming one names the release it installed.
func chartDigest(version string) string {
	sum := sha256.Sum256([]byte(version))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// callLog orders every fake's calls; the order is part of the contract.
type callLog struct {
	calls []string
}

func (l *callLog) add(format string, args ...any) {
	l.calls = append(l.calls, fmt.Sprintf(format, args...))
}

// indexFrom is want's index at or after from, or -1.
func (l *callLog) indexFrom(from int, want string) int {
	for i := from; i < len(l.calls); i++ {
		if l.calls[i] == want {
			return i
		}
	}
	return -1
}

// fakeRelease is Helm's deployed release.
type fakeRelease struct {
	state release.ReleaseState
	// stateErr fails every read; stateErrFrom fails from that read on.
	stateErr     error
	stateErrFrom int
	calls        int
}

func (f *fakeRelease) State(context.Context) (release.ReleaseState, error) {
	f.calls++
	if f.stateErr != nil {
		return f.state, f.stateErr
	}
	if f.stateErrFrom > 0 && f.calls >= f.stateErrFrom {
		return release.ReleaseState{}, errors.New("helm: the API server did not answer")
	}
	return f.state, nil
}

// fakeCluster's scale-to-zero empties pods for the settle wait; its failures
// are per count so a stop can fail while the restart works.
type fakeCluster struct {
	// replaced counts the gate's passes over pods no rollout can replace.
	replaced int
	replicas map[string]int32
	pods     map[string]int
	healthy  bool
	exiting  []Exiting
	// restarts is read after a failed apply to decide on the gate's watch.
	restarts map[string]int32
	// exitingFrom and exitingUntil bound the crashloop's reporting.
	exitingFrom  int
	exitingUntil int
	// pulling is what the gate is told about images it cannot pull, and
	// pullingFrom/pullingUntil bound its reporting; the app is ready after the
	// window, as a registry that answered again.
	pulling      []Waiting
	pullingFrom  int
	pullingUntil int
	// notReady is the moved apps the gate found not rolled out.
	notReady  []string
	healths   int
	moving    []string
	neverGone bool
	scaleErrs map[int32]error
	markErr   error
	healthErr error
	// running is what each app runs.
	running    map[string]Running
	runningErr error
	log        *callLog
}

func (f *fakeCluster) Scale(_ context.Context, app string, replicas int32) error {
	f.log.add("scale %s=%d", app, replicas)
	if err := f.scaleErrs[replicas]; err != nil {
		return err
	}
	f.replicas[app] = replicas
	if replicas == 0 {
		f.pods[app] = 0
	} else {
		f.pods[app] = 1
	}
	return nil
}

func (f *fakeCluster) StopToCopy(ctx context.Context, app string) error {
	return f.Scale(ctx, app, 0)
}

func (f *fakeCluster) MarkRestoring(_ context.Context, app, step, by string) error {
	f.log.add("restoring %s from %s by %s", app, step, by)
	return f.markErr
}

func (f *fakeCluster) Gone(_ context.Context, app string) (bool, error) {
	f.log.add("gone %s", app)
	if f.neverGone {
		return false, nil
	}
	return f.pods[app] == 0, nil
}

func (f *fakeCluster) ReplaceStuck(context.Context) error {
	f.replaced++
	return nil
}

func (f *fakeCluster) Health(_ context.Context, moving []string) (Health, error) {
	f.log.add("health")
	f.healths++
	f.moving = moving
	if f.healthErr != nil {
		return Health{}, f.healthErr
	}
	ready := f.healthy
	pulling := f.pulling
	if f.pullingFrom > 0 && f.healths < f.pullingFrom {
		pulling = nil
	}
	if f.pullingUntil > 0 && f.healths > f.pullingUntil {
		// The registry answered: the image pulls and the app gets there.
		pulling, ready = nil, true
	}
	if len(pulling) > 0 {
		ready = false
	}
	if f.exitingFrom > 0 && f.healths < f.exitingFrom {
		return Health{Ready: ready, Waiting: pulling, NotReady: f.notReady, Restarts: f.restarts}, nil
	}
	if f.exitingUntil > 0 && f.healths > f.exitingUntil {
		return Health{Ready: ready, Waiting: pulling, NotReady: f.notReady, Restarts: f.restarts}, nil
	}
	return Health{Ready: ready, Exiting: f.exiting, Waiting: pulling, NotReady: f.notReady, Restarts: f.restarts}, nil
}

// Running is what each StatefulSet asks for and its pods report.
func (f *fakeCluster) Running(context.Context) (map[string]Running, error) {
	f.log.add("running")
	if f.runningErr != nil {
		return nil, f.runningErr
	}
	return f.running, nil
}

// fakeSnapshots records what it was asked.
type fakeSnapshots struct {
	checks     []snapshotCall
	takes      []snapshotCall
	restores   []snapshotCall
	prunes     []snapshotCall
	checkErr   error
	takeErr    error
	restoreErr error
	log        *callLog
	// taken is what Take answers.
	taken Taken
	// onRestore runs after a restore, so a test can end the fault it put back.
	onRestore func()
}

type snapshotCall struct {
	step   Step
	apps   []string
	images map[string]ImageChange
}

func (f *fakeSnapshots) Check(_ context.Context, step Step, apps []string) error {
	f.log.add("check %s -> %s", step.From, step.To)
	f.checks = append(f.checks, snapshotCall{step: step, apps: apps})
	return f.checkErr
}

func (f *fakeSnapshots) Take(_ context.Context, step Step, apps []string, images map[string]ImageChange) (Taken, error) {
	f.log.add("take %s -> %s", step.From, step.To)
	f.takes = append(f.takes, snapshotCall{step: step, apps: apps, images: images})
	if f.takeErr != nil {
		return Taken{}, f.takeErr
	}
	return f.taken, nil
}

func (f *fakeSnapshots) Restore(_ context.Context, step Step, apps []string) error {
	f.log.add("restore %s -> %s", step.From, step.To)
	f.restores = append(f.restores, snapshotCall{step: step, apps: apps})
	if f.onRestore != nil {
		f.onRestore()
	}
	return f.restoreErr
}

func (f *fakeSnapshots) Prune(_ context.Context, step Step, apps []string) error {
	f.log.add("prune %s -> %s", step.From, step.To)
	f.prunes = append(f.prunes, snapshotCall{step: step, apps: apps})
	return nil
}

// fakeApply moves the release state as a real apply would; errSeq fails one
// apply per call so a step can fail and its re-apply succeed.
type fakeApply struct {
	calls  []release.Options
	errFor map[string]error
	errSeq map[string][]error
	// statusSeq is the status each apply leaves; a missing entry is deployed.
	statusSeq []string
	applied   map[string]bool
	managed   *fakeRelease
	nextRev   int
	log       *callLog
	// receipt is a hooks-on apply's wiring receipt.
	receipt release.Receipt
	onFail  func()
}

func (f *fakeApply) apply(_ context.Context, opts release.Options) (release.Result, error) {
	// The apply that moves runs without hooks; the one after the gate runs them.
	entry := "apply " + opts.ChartVersion
	if opts.SkipHooks {
		entry += " (no hooks)"
	}
	f.log.add("%s", entry)
	f.calls = append(f.calls, opts)
	version := opts.ChartVersion
	err := f.errFor[version]
	if err != nil && f.onFail != nil {
		f.onFail()
	}
	if seq := f.errSeq[version]; len(seq) > 0 {
		err = seq[0]
		f.errSeq[version] = seq[1:]
	}
	status := "deployed"
	if len(f.statusSeq) > 0 {
		status = f.statusSeq[0]
		f.statusSeq = f.statusSeq[1:]
	}
	applied := f.applied[version]
	if applied || err == nil {
		f.nextRev++
		f.managed.state = release.ReleaseState{
			Exists:       true,
			ChartVersion: version,
			Revision:     f.nextRev,
			Status:       status,
		}
	}
	if err != nil {
		return release.Result{Applied: applied, Revision: f.nextRev}, err
	}
	res := release.Result{Applied: true, Revision: f.nextRev}
	if !opts.SkipHooks {
		res.Receipt = f.receipt
	}
	return res, nil
}

// fakeHolds is holds.json in memory: the plan reads it, a step-back writes it.
type fakeHolds struct {
	holds []snapshot.Hold
	root  string
	saves int
	log   *callLog
}

func (f *fakeHolds) Load(root string) ([]snapshot.Hold, error) {
	f.root = root
	f.log.add("holds read")
	return f.holds, nil
}

func (f *fakeHolds) Save(root string, holds []snapshot.Hold) error {
	f.log.add("holds write")
	f.root = root
	f.holds = holds
	f.saves++
	return nil
}

// fakeState is update.json in memory.
type fakeState struct {
	state   State
	loads   int
	saves   int
	saveErr error
}

func (f *fakeState) Load() (State, error) {
	f.loads++
	return f.state, nil
}

func (f *fakeState) Save(state State) error {
	f.saves++
	if f.saveErr != nil {
		return f.saveErr
	}
	f.state = state
	return nil
}

// fakeConfirm answers and counts the one question.
type fakeConfirm struct {
	answer bool
	err    error
	asks   int
	// questions are the words asked, in order.
	questions []string
}

func (f *fakeConfirm) Ask(question string, _ bool) (bool, error) {
	f.asks++
	f.questions = append(f.questions, question)
	return f.answer, f.err
}

// harness is one update on 0.4.0 at revision 3.
type harness struct {
	u       *Updater
	charts  *fakeCharts
	rel     *fakeRelease
	cluster *fakeCluster
	snaps   *fakeSnapshots
	state   *fakeState
	holds   *fakeHolds
	app     *fakeApply
	confirm *fakeConfirm
	log     *callLog
	out     *bytes.Buffer
	now     time.Time
	grant   string
	values  string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	values, err := os.ReadFile("testdata/chart-values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile("testdata/chart-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := os.ReadFile("testdata/catalog.yaml")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		log:    &callLog{},
		out:    &bytes.Buffer{},
		now:    time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		grant:  "testdata/grant.yaml",
		values: "testdata/values.yaml",
	}
	h.charts = &fakeCharts{values: values, schema: schema, catalog: catalog, charts: map[string]release.Chart{}}
	h.rel = &fakeRelease{
		state: release.ReleaseState{Exists: true, ChartVersion: "0.4.0", Revision: 3, Status: "deployed"},
	}
	h.cluster = &fakeCluster{replicas: map[string]int32{}, pods: map[string]int{}, healthy: true, log: h.log}
	h.snaps = &fakeSnapshots{log: h.log}
	h.state = &fakeState{}
	h.holds = &fakeHolds{log: h.log}
	h.app = &fakeApply{errFor: map[string]error{}, applied: map[string]bool{}, managed: h.rel, log: h.log, nextRev: 3}
	h.confirm = &fakeConfirm{answer: true}
	h.u = &Updater{
		Charts:        h.charts,
		Open:          func(string) (Release, error) { return h.rel, nil },
		OpenCluster:   func(string) (Cluster, error) { return h.cluster, nil },
		OpenSnapshots: func(string, map[string]any) (Snapshotter, error) { return h.snaps, nil },
		Apply:         h.app.apply,
		Confirm:       h.confirm,
		State:         h.state,
		Holds:         h.holds,
		BoxVersion:    "0.4.0",
		Say:           &say.Plain{W: h.out},
		HealthWait:    50 * time.Millisecond,
		SettleWait:    50 * time.Millisecond,
		CleanupWait:   50 * time.Millisecond,
		Poll:          time.Millisecond,
		Now:           func() time.Time { return h.now },
	}
	return h
}

func (h *harness) run(t *testing.T, check bool) (Result, error) {
	t.Helper()
	return h.u.Run(context.Background(), Options{
		Apply: release.Options{GrantPath: h.grant, ValuesPath: h.values},
		Check: check,
	})
}

// assertOrder fails unless every call appears, in the order given, in the one
// log the cluster, the snapshotter and the apply share.
func (h *harness) assertOrder(t *testing.T, want ...string) {
	t.Helper()
	at := 0
	for _, name := range want {
		found := h.log.indexFrom(at, name)
		if found < 0 {
			t.Fatalf("calls = %v, want %q next", h.log.calls, name)
		}
		at = found + 1
	}
}

// scales is the scale calls in order, as "app=N".
func (h *harness) scales() []string {
	var out []string
	for _, call := range h.log.calls {
		if rest, ok := strings.CutPrefix(call, "scale "); ok {
			out = append(out, rest)
		}
	}
	return out
}

func TestAlreadyCurrentWritesOnlyTheCheckTime(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	// A wake another command kept out; this check answers it.
	h.state.state.Skipped = &Skip{At: h.now.Add(-time.Minute), Reason: "box preset was running"}

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !res.Current || res.Installed != "0.4.0" || res.Target != "0.4.0" {
		t.Fatalf("result = %+v, want the box already current", res)
	}
	if h.state.state.Skipped != nil {
		t.Fatalf("a completed check kept the skip %+v", h.state.state.Skipped)
	}
	if len(h.app.calls) != 0 || len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("a current box wrote: applies=%d scales=%v snapshots=%d", len(h.app.calls), h.scales(), len(h.snaps.takes))
	}
	if h.confirm.asks != 0 {
		t.Fatalf("asked %d questions on a current box", h.confirm.asks)
	}
	if !h.state.state.LastCheck.Equal(h.now) {
		t.Fatalf("LastCheck = %v, want %v", h.state.state.LastCheck, h.now)
	}
	if !strings.HasPrefix(h.out.String(), "· s5n 0.4.0 is current") {
		t.Fatalf("first line does not answer:\n%s", h.out)
	}
}

func TestUpdateAsksTheRepositoryFromTheInstalledReleaseUp(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)

	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(h.charts.floors, []string{"0.4.0"}) {
		t.Fatalf("the repository was listed from %v, want the installed release 0.4.0", h.charts.floors)
	}
}

func TestABoxAheadOfEveryPublishedReleaseIsCurrent(t *testing.T) {
	h := newHarness(t)
	h.rel.state.ChartVersion = "0.5.0-rc.1"
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0-rc.1", "0.4.0", "0.4.0", digestB)
	// What OCIChart.Releases really returns: no prereleases. Everything that is
	// left is below the release the box is on.
	h.charts.releases = h.charts.releases[:1]

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update on a box ahead of every published release: %v\n%s", err, h.out)
	}
	if !res.Current || res.Installed != "0.5.0-rc.1" || res.Target != "0.5.0-rc.1" {
		t.Fatalf("result = %+v, want the box already current", res)
	}
	if !strings.HasPrefix(h.out.String(), "· s5n 0.5.0-rc.1 is current") {
		t.Fatalf("first line does not answer:\n%s", h.out)
	}
	if h.confirm.asks != 0 || len(h.app.calls) != 0 || len(h.scales()) != 0 {
		t.Fatalf("a current box wrote: asks=%d applies=%d scales=%v", h.confirm.asks, len(h.app.calls), h.scales())
	}
	if !h.state.state.LastCheck.Equal(h.now) {
		t.Fatalf("LastCheck = %v, want the check this run made (%v)", h.state.state.LastCheck, h.now)
	}
}

func TestAPlanThatFailsBeforeChoosingATargetRecordsNothing(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.err = errors.New("cannot list the releases at oci://registry.example.com/charts/s5n: the registry did not answer")

	_, err := h.run(t, false)
	if err == nil {
		t.Fatalf("update: want the listing's failure\n%s", h.out)
	}
	if len(h.state.state.Failed) != 0 {
		t.Fatalf("Failed = %v, want nothing recorded for a plan that chose no target", h.state.state.Failed)
	}
	if h.state.saves != 0 {
		t.Fatalf("a plan that chose no target wrote update.json %d times", h.state.saves)
	}
}

func TestOneStepSnapshotsOnlyTheAppWhoseImageMoved(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 {
		t.Fatalf("steps = %+v, want one", res.Steps)
	}
	if !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("moving = %v, want only sonarr (its digest changed)", res.Steps[0].Moving)
	}
	if !reflect.DeepEqual(h.scales(), []string{"sonarr=0"}) {
		t.Fatalf("scales = %v, want sonarr stopped for the copy", h.scales())
	}
	wantTake := snapshotCall{
		step: Step{From: "0.4.0", To: "0.5.0"},
		apps: []string{"sonarr"},
		images: map[string]ImageChange{"sonarr": {
			Ran:      snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestA},
			MovedTo:  snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestB},
			Snapshot: true,
		}},
	}
	if !reflect.DeepEqual(h.snaps.takes, []snapshotCall{wantTake}) {
		t.Fatalf("takes = %+v, want %+v", h.snaps.takes, wantTake)
	}
	wantPrune := snapshotCall{step: wantTake.step, apps: wantTake.apps}
	if !reflect.DeepEqual(h.snaps.prunes, []snapshotCall{wantPrune}) {
		t.Fatalf("prunes = %+v, want the step's two kept", h.snaps.prunes)
	}
	// The copy is taken with no writer, and the release moves only after it
	// exists. Check comes first, before any app is stopped; the release moves
	// without the chart's hooks, the gate reads the apps, and the hooks run
	// once, after it.
	h.assertOrder(t, "check 0.4.0 -> 0.5.0", "scale sonarr=0", "gone sonarr", "take 0.4.0 -> 0.5.0",
		"apply 0.5.0 (no hooks)", "health", "apply 0.5.0")
	if len(h.app.calls) != 2 || h.app.calls[0].ChartVersion != "0.5.0" || h.app.calls[1].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want 0.5.0 without hooks and then with them", h.app.calls)
	}
	if !h.app.calls[0].SkipHooks || h.app.calls[1].SkipHooks {
		t.Fatalf("applies = %+v, want the release moved without its hooks and the state that stays applied with them", h.app.calls)
	}
	if !h.app.calls[1].RunHooks {
		t.Fatalf("applies = %+v, want the closing apply to install for its hooks", h.app.calls)
	}
	if h.app.calls[0].GrantPath != h.grant || h.app.calls[0].ValuesPath != h.values {
		t.Fatalf("the step applied something other than the operator's files: %+v", h.app.calls[0])
	}
	rec := h.state.state.LastStep
	if rec == nil || rec.Outcome != OutcomeOK || rec.To != "0.5.0" {
		t.Fatalf("LastStep = %+v, want a passing step to 0.5.0", rec)
	}
	if rec.Revision != 3 {
		t.Fatalf("LastStep.Revision = %d, want the revision the step began at (3)", rec.Revision)
	}
	if !reflect.DeepEqual(rec.Moved, []string{"sonarr"}) || rec.Gate != "" || rec.Error != "" {
		t.Fatalf("LastStep = %+v, want the app it moved and no gate", rec)
	}
	if !strings.Contains(h.out.String(), "s5n 0.4.0 → 0.5.0 · 1 step · sonarr will update") {
		t.Fatalf("plan line missing:\n%s", h.out)
	}
}

func TestAnAppWithNoSnapshotIsMovedWithoutACopy(t *testing.T) {
	h := newHarness(t)
	catalog, err := os.ReadFile("testdata/catalog-nosnapshot.yaml")
	if err != nil {
		t.Fatal(err)
	}
	h.charts.catalog = catalog
	h.grant = "testdata/grant-radarr.yaml"
	h.charts.publishVariants("0.4.0", "0.4.0", "0.4.0", variantsBoth(digestA, digestD))
	h.charts.publishVariants("0.5.0", "0.4.0", "0.4.0", variantsBoth(digestB, digestE))

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Steps[0].Moving, []string{"radarr", "sonarr"}) {
		t.Fatalf("moving = %v, want both apps the release moved", res.Steps[0].Moving)
	}
	if !reflect.DeepEqual(res.Steps[0].Copied(), []string{"radarr"}) {
		t.Fatalf("copied = %v, want only radarr: the catalog gives sonarr nothing to copy", res.Steps[0].Copied())
	}
	if !reflect.DeepEqual(h.scales(), []string{"radarr=0"}) {
		t.Fatalf("scales = %v, want only the copied app stopped", h.scales())
	}
	if len(h.snaps.takes) != 1 || !reflect.DeepEqual(h.snaps.takes[0].apps, []string{"radarr"}) {
		t.Fatalf("takes = %+v, want one copy of radarr", h.snaps.takes)
	}
	if !strings.Contains(h.out.String(), "will update without a copy of its config") {
		t.Fatalf("the plan does not mark sonarr as uncopied:\n%s", h.out)
	}
}

func TestAStepThatMovesNoImageTakesNoSnapshot(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestA)

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || len(res.Steps[0].Moving) != 0 {
		t.Fatalf("steps = %+v, want one moving nothing", res.Steps)
	}
	if len(h.scales()) != 0 || len(h.snaps.takes) != 0 || len(h.snaps.prunes) != 0 {
		t.Fatalf("an image-only release change snapshotted: scales=%v takes=%+v", h.scales(), h.snaps.takes)
	}
	if len(h.app.calls) != 2 {
		t.Fatalf("applies = %d, want the release moved without hooks and applied once more with them", len(h.app.calls))
	}
}

func TestAHeldAppIsNamedInThePlan(t *testing.T) {
	h := newHarness(t)
	h.values = "testdata/pinned-values.yaml"
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 {
		t.Fatalf("steps = %+v, want one", res.Steps)
	}
	if len(res.Steps[0].Moving) != 0 {
		t.Fatalf("moving = %v, want nothing: the pin holds sonarr at the digest it runs", res.Steps[0].Moving)
	}
	if !reflect.DeepEqual(res.Steps[0].Held, []string{"sonarr"}) {
		t.Fatalf("held = %v, want sonarr", res.Steps[0].Held)
	}
	if len(h.scales()) != 0 || len(h.snaps.takes) != 0 || len(h.snaps.prunes) != 0 {
		t.Fatalf("a held app was stopped or copied: scales=%v takes=%+v", h.scales(), h.snaps.takes)
	}
	if len(h.app.calls) != 2 || h.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the release applied at 0.5.0 and its hooks run after the gate", h.app.calls)
	}
	for _, want := range []string{
		"0.4.0 → 0.5.0 · 1 step · no app will update",
		"sonarr",
		"held at " + digestA + " by your values",
	} {
		if !strings.Contains(h.out.String(), want) {
			t.Fatalf("plan does not print %q:\n%s", want, h.out)
		}
	}
}

func TestARollbackHoldIsNamedInThePlan(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.holds.holds = []snapshot.Hold{{
		App:      "sonarr",
		At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "4.9.0", Digest: digestC},
		Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestB},
		Snapshot: "0.4.0-0.5.0-20260102T030405Z",
		Since:    h.now,
		By:       snapshot.ByUpdate,
	}}

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || len(res.Steps[0].Moving) != 0 {
		t.Fatalf("steps = %+v, want nothing moving: the hold keeps the app on its image", res.Steps)
	}
	if !reflect.DeepEqual(res.Steps[0].HeldBack, []string{"sonarr"}) {
		t.Fatalf("heldBack = %v, want sonarr", res.Steps[0].HeldBack)
	}
	if len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("a held-back app was stopped or copied: scales=%v takes=%+v", h.scales(), h.snaps.takes)
	}
	for _, want := range []string{
		"0.4.0 → 0.5.0 · 1 step · no app will update",
		"held at 4.9.0 after a rollback",
		"it will update again when a release pins something other than 5.0.0",
	} {
		if !strings.Contains(h.out.String(), want) {
			t.Fatalf("plan does not print %q:\n%s", want, h.out)
		}
	}
}

func TestALapsingHoldMovesTheApp(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.holds.holds = []snapshot.Hold{{
		App:      "sonarr",
		At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "4.8.0", Digest: digestA},
		Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "4.9.0", Digest: digestC},
		Snapshot: "0.4.0-0.5.0-20260102T030405Z",
		Since:    h.now,
		By:       snapshot.ByUpdate,
	}}

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("moving = %v, want sonarr: the release pins another image, so the hold has lapsed", res.Steps[0].Moving)
	}
	if len(res.Steps[0].HeldBack) != 0 {
		t.Fatalf("heldBack = %v, want nothing: the hold lapsed at this release", res.Steps[0].HeldBack)
	}
	if len(h.snaps.takes) != 1 || !reflect.DeepEqual(h.snaps.takes[0].apps, []string{"sonarr"}) {
		t.Fatalf("takes = %+v, want the lapsed app copied before it moves", h.snaps.takes)
	}
	if strings.Contains(h.out.String(), "after a rollback") {
		t.Fatalf("the plan still holds an app the release moved past:\n%s", h.out)
	}
}

func TestTwoStepsWhenTheTargetCannotFollowTheInstalledRelease(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.charts.publish("0.6.0", "0.4.0", "0.5.0", digestC)

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	want := []Step{{From: "0.4.0", To: "0.5.0"}, {From: "0.5.0", To: "0.6.0"}}
	if !reflect.DeepEqual(res.Taken, want) {
		t.Fatalf("taken = %+v, want %+v", res.Taken, want)
	}
	if len(h.app.calls) != 4 || h.app.calls[0].ChartVersion != "0.5.0" || h.app.calls[1].ChartVersion != "0.5.0" ||
		h.app.calls[2].ChartVersion != "0.6.0" || h.app.calls[3].ChartVersion != "0.6.0" {
		t.Fatalf("applies = %+v, want each step moved without hooks and then applied with them, in order", h.app.calls)
	}
	if h.app.calls[0].SkipHooks == h.app.calls[1].SkipHooks || h.app.calls[2].SkipHooks == h.app.calls[3].SkipHooks {
		t.Fatalf("applies = %+v, want one hooks-off and one hooks-on apply per step", h.app.calls)
	}
	if len(h.snaps.takes) != 2 {
		t.Fatalf("takes = %+v, want one per step that moves an image", h.snaps.takes)
	}
	if h.rel.state.ChartVersion != "0.6.0" {
		t.Fatalf("final version = %q, want 0.6.0", h.rel.state.ChartVersion)
	}
	if h.state.state.LastStep == nil || h.state.state.LastStep.To != "0.6.0" || h.state.state.LastStep.Outcome != OutcomeOK {
		t.Fatalf("LastStep = %+v, want the last step to 0.6.0", h.state.state.LastStep)
	}
}

func TestAStepRecordsTheChartDigestItInstalled(t *testing.T) {
	// The digest is what the release's signature covers, and the release record is where
	// a later run reads what the box is actually on.
	t.Run("a passing step", func(t *testing.T) {
		h := newHarness(t)
		h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
		h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
		if _, err := h.run(t, false); err != nil {
			t.Fatalf("update: %v", err)
		}
		rec := h.state.state.LastStep
		if rec == nil || rec.ChartDigest != chartDigest("0.5.0") {
			t.Fatalf("LastStep = %+v, want the digest of the chart it installed (%s)", rec, chartDigest("0.5.0"))
		}
	})
	t.Run("a failed step", func(t *testing.T) {
		h := newHarness(t)
		h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
		h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
		h.app.errSeq = map[string][]error{"0.5.0": {nil, errors.New("wiring receipt says failed")}}
		if _, err := h.run(t, false); err == nil {
			t.Fatal("a failed wiring gate reported success")
		}
		rec := h.state.state.LastStep
		if rec == nil || rec.ChartDigest != chartDigest("0.5.0") {
			t.Fatalf("LastStep = %+v, want the digest of the chart it tried to install", rec)
		}
	})
}

func TestAWiringGateFailureStopsTheUpdate(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	// The apply that moves the release is fine; the one that runs the hooks is
	// where the receipt says the release did not work.
	h.app.errSeq = map[string][]error{"0.5.0": {nil, errors.New("wiring receipt says failed")}}

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a failed wiring gate reported success")
	}
	for _, want := range []string{
		"update s5n to 0.5.0: the wiring gate failed (applying 0.5.0 with its hooks: wiring receipt says failed)",
		"s5n is on 0.5.0 (revision 4, deployed)",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("error %q still says box rolled the release back", err)
	}
	// Nothing touches the apps after the apply: they are the new release's.
	if !reflect.DeepEqual(h.scales(), []string{"sonarr=0"}) {
		t.Fatalf("scales = %v, want nothing after the apply", h.scales())
	}
	if len(h.snaps.takes) != 1 {
		t.Fatalf("a failed step lost its snapshot: takes=%+v", h.snaps.takes)
	}
	if len(h.snaps.prunes) != 0 {
		t.Fatalf("a failed step pruned its snapshot: %v", h.snaps.prunes)
	}
	rec := h.state.state.LastStep
	if rec == nil || rec.Outcome != OutcomeFailed || rec.To != "0.5.0" {
		t.Fatalf("LastStep = %+v, want a failed step to 0.5.0", rec)
	}
	if rec.Gate != gateWiring || rec.Revision != 3 || !reflect.DeepEqual(rec.Moved, []string{"sonarr"}) {
		t.Fatalf("LastStep = %+v, want the wiring gate, the revision it began at and the apps it moved", rec)
	}
	if !strings.Contains(rec.Error, "wiring gate failed") {
		t.Fatalf("LastStep.Error = %q, want the gate and its cause", rec.Error)
	}
	if !reflect.DeepEqual(h.state.state.Failed, []string{"0.5.0"}) {
		t.Fatalf("Failed = %v, want the release recorded", h.state.state.Failed)
	}
	if h.rel.state.ChartVersion != "0.5.0" {
		t.Fatalf("release = %+v, want it left on 0.5.0", h.rel.state)
	}
}

func TestAHealthGateFailureStopsTheUpdate(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.cluster.healthy = false

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a failed health gate reported success")
	}
	const want = "update s5n to 0.5.0: the health gate failed (the release is not deployed and healthy after 50ms); " +
		"s5n is on 0.5.0 (revision 4, deployed)"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	if !reflect.DeepEqual(h.scales(), []string{"sonarr=0"}) {
		t.Fatalf("scales = %v, want nothing after the apply", h.scales())
	}
	if len(h.snaps.takes) != 1 || len(h.snaps.prunes) != 0 {
		t.Fatalf("takes = %+v prunes = %+v, want the failed step's snapshot kept", h.snaps.takes, h.snaps.prunes)
	}
	// A timeout leaves the app exactly where the step put it: no restore, no
	// hold, no second apply.
	if len(h.snaps.restores) != 0 || h.holds.saves != 0 || len(h.app.calls) != 1 {
		t.Fatalf("restores = %+v holds = %d applies = %d, want nothing touched after a timeout",
			h.snaps.restores, h.holds.saves, len(h.app.calls))
	}
	rec := h.state.state.LastStep
	if rec == nil || rec.Outcome != OutcomeFailed || rec.Gate != gateHealth {
		t.Fatalf("LastStep = %+v, want a failed step naming the health gate", rec)
	}
	if !reflect.DeepEqual(h.state.state.Failed, []string{"0.5.0"}) {
		t.Fatalf("Failed = %v, want the release recorded", h.state.state.Failed)
	}
	if strings.Contains(h.out.String(), "box rollback") {
		t.Fatalf("the failure names a rollback with no app down:\n%s", h.out)
	}
}

// A moved app the gate found not ready is one box could put back, so the failure
// names the rollback that nothing else does.
func TestAHealthGateFailureNamesTheRollbackOfTheAppThatIsDown(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.cluster.healthy = false
	h.cluster.notReady = []string{"sonarr"}

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a failed health gate reported success")
	}
	out := h.out.String()
	if !strings.Contains(out, "not ready on the new image") {
		t.Fatalf("the failure does not say the app is not ready:\n%s", out)
	}
	if !strings.Contains(out, "$ sudo box rollback sonarr") {
		t.Fatalf("the failure does not name the rollback:\n%s", out)
	}
}

// An app this step took no copy of cannot be put back, so no rollback is named for
// it: the command would refuse.
func TestAHealthGateFailureNamesNoRollbackWithoutASnapshot(t *testing.T) {
	h := newHarness(t)
	catalog, err := os.ReadFile("testdata/catalog-nosnapshot.yaml")
	if err != nil {
		t.Fatal(err)
	}
	h.charts.catalog = catalog
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.cluster.healthy = false
	h.cluster.notReady = []string{"sonarr"}

	if _, err := h.run(t, false); err == nil {
		t.Fatal("a failed health gate reported success")
	}
	if strings.Contains(h.out.String(), "box rollback") {
		t.Fatalf("the failure names a rollback for an app with no copy:\n%s", h.out)
	}
}

func TestACrashloopRollsTheAppBackAndTheUpdateContinues(t *testing.T) {
	h := newHarness(t)
	h.grant = "testdata/grant-radarr.yaml"
	h.charts.publishVariants("0.4.0", "0.4.0", "0.4.0", variantsMoving(digestA, digestD, "7.0.0"))
	h.charts.publishVariants("0.5.0", "0.4.0", "0.4.0", variantsMoving(digestB, digestE, "7.1.0"))
	h.charts.publishVariants("0.6.0", "0.4.0", "0.5.0", variantsMoving(digestC, digestE, "7.1.0"))
	takenAt := h.now
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-" + takenAt.Format("20060102T150405Z"),
		At:   takenAt,
		Dirs: map[string]string{
			"radarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/radarr",
			"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr",
		},
	}
	// radarr exits on the first gate. The rollback brings it back on the image
	// it ran, and the second gate sees it ready.
	h.cluster.exiting = []Exiting{{App: "radarr", Restarts: 3}}
	h.cluster.exitingUntil = 1

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Taken, []Step{{From: "0.4.0", To: "0.5.0"}, {From: "0.5.0", To: "0.6.0"}}) {
		t.Fatalf("taken = %+v, want both steps: the rollback is what let the first one pass", res.Taken)
	}
	if h.rel.state.ChartVersion != "0.6.0" {
		t.Fatalf("release = %+v, want the run to have gone on to 0.6.0", h.rel.state)
	}

	// One ordered log across every fake: stop the copies, copy, apply without
	// the chart's hooks, watch, then the step-back's own order -- and the
	// hooks-on apply is the rollback's re-apply, after the restore.
	h.assertOrder(t,
		"check 0.4.0 -> 0.5.0", "scale radarr=0", "scale sonarr=0", "gone radarr", "gone sonarr", "take 0.4.0 -> 0.5.0",
		"apply 0.5.0 (no hooks)", "health",
		"scale radarr=0", "gone radarr", "restoring radarr from 0.4.0-0.5.0-20260102T030405Z by update", "restore 0.4.0 -> 0.5.0", "holds write", "apply 0.5.0", "health",
		"apply 0.6.0 (no hooks)", "health", "apply 0.6.0",
	)
	// Only the app that exited was put back; its sibling moved with the
	// release and stayed there.
	if want := []string{"radarr=0", "sonarr=0", "radarr=0", "sonarr=0"}; !reflect.DeepEqual(h.scales(), want) {
		t.Fatalf("scales = %v, want %v: the rollback stops radarr only, and the second step copies sonarr", h.scales(), want)
	}
	// One hold, at the image radarr ran, avoiding the one it exited on.
	if h.holds.saves != 1 || len(h.holds.holds) != 1 {
		t.Fatalf("holds = %+v (saves %d), want one hold", h.holds.holds, h.holds.saves)
	}
	hold := h.holds.holds[0]
	if hold.App != "radarr" || hold.By != snapshot.ByUpdate {
		t.Fatalf("hold = %+v, want radarr written by update", hold)
	}
	if hold.At.Digest != digestD || hold.Avoiding.Digest != digestE {
		t.Fatalf("hold = %+v, want the image it ran (%s) and the one it exited on (%s)", hold, digestD, digestE)
	}
	if hold.Snapshot != h.snaps.taken.Step || !hold.Since.Equal(h.now) {
		t.Fatalf("hold = %+v, want this step's copy and now", hold)
	}
	if !reflect.DeepEqual(h.snaps.restores[0].apps, []string{"radarr"}) {
		t.Fatalf("restored %v, want radarr alone", h.snaps.restores[0].apps)
	}
	// The re-apply is the same release, so Helm records a deployed revision
	// and the hold is what renders the old image -- and it is the step's one
	// hooks-on apply. The second step's two follow the same rule.
	if len(h.app.calls) != 4 || h.app.calls[0].ChartVersion != "0.5.0" || h.app.calls[1].ChartVersion != "0.5.0" ||
		h.app.calls[2].ChartVersion != "0.6.0" || h.app.calls[3].ChartVersion != "0.6.0" {
		t.Fatalf("applies = %+v, want 0.5.0 without hooks, 0.5.0 with them, then the same for 0.6.0", h.app.calls)
	}
	if !h.app.calls[0].SkipHooks || h.app.calls[1].SkipHooks || !h.app.calls[1].RunHooks {
		t.Fatalf("applies = %+v, want the first step's hooks run by its rollback's re-apply", h.app.calls)
	}
	for _, want := range []string{
		"✗ radarr         crashed 3 times on the new image",
		"✓ radarr         rolled back to 7.0.0 · its " + h.now.In(time.Local).Format("15:04") + " snapshot",
		"! radarr is held on 7.0.0 until a release ships a fixed image",
		"  $ box status",
	} {
		if !strings.Contains(h.out.String(), want) {
			t.Fatalf("transcript does not say %q:\n%s", want, h.out)
		}
	}
}

func TestARolledBackStepRecordsTheAppsItPutBack(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}
	h.cluster.exitingUntil = 1

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Taken, []Step{{From: "0.4.0", To: "0.5.0"}}) {
		t.Fatalf("taken = %+v, want the step that was rolled back", res.Taken)
	}
	rec := h.state.state.LastStep
	if rec == nil || rec.Outcome != OutcomeOK || rec.To != "0.5.0" {
		t.Fatalf("LastStep = %+v, want a passing step to 0.5.0", rec)
	}
	if !reflect.DeepEqual(rec.RolledBack, []string{"sonarr"}) || rec.Gate != "" {
		t.Fatalf("LastStep = %+v, want sonarr recorded as rolled back and no gate", rec)
	}
	if h.rel.state.ChartVersion != "0.5.0" {
		t.Fatalf("release = %+v, want the step's release", h.rel.state)
	}
}

func TestAStepRunsTheWiringOnceAfterTheGate(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)

	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	h.assertOrder(t, "apply 0.5.0 (no hooks)", "health", "apply 0.5.0", "health")
	if len(h.app.calls) != 2 {
		t.Fatalf("applies = %+v, want the release moved and then applied once more for its hooks", h.app.calls)
	}
	if !h.app.calls[0].SkipHooks || h.app.calls[1].SkipHooks {
		t.Fatalf("applies = %+v, want the first without the chart's hooks and the second with them", h.app.calls)
	}
	if !h.app.calls[1].RunHooks {
		t.Fatalf("applies = %+v, want the closing apply to install for its hooks: the release is already deployed at this version", h.app.calls)
	}
}

func TestACrashloopingAppIsRestoredBeforeTheHooksRun(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}
	h.cluster.exitingUntil = 1

	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	h.assertOrder(t,
		"apply 0.5.0 (no hooks)", "health",
		"scale sonarr=0", "gone sonarr", "restore 0.4.0 -> 0.5.0", "holds write", "apply 0.5.0",
	)
	if len(h.app.calls) != 2 {
		t.Fatalf("applies = %+v, want the release moved and the rollback's one re-apply", h.app.calls)
	}
	var wired int
	for _, call := range h.app.calls {
		if !call.SkipHooks {
			wired++
			if !call.RunHooks {
				t.Fatalf("applies = %+v, want the only hooks-on apply to be the one that installs for its hooks", h.app.calls)
			}
		}
	}
	if wired != 1 {
		t.Fatalf("applies = %+v, want exactly one hooks-on apply: the hold's", h.app.calls)
	}
}

func TestAnExitingAppWithoutASnapshotStopsTheUpdate(t *testing.T) {
	h := newHarness(t)
	catalog, err := os.ReadFile("testdata/catalog-nosnapshot.yaml")
	if err != nil {
		t.Fatal(err)
	}
	h.charts.catalog = catalog
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 4}}

	_, err = h.run(t, false)
	if err == nil {
		t.Fatalf("an exiting app box cannot restore passed the gate:\n%s", h.out)
	}
	const want = "update s5n to 0.5.0: the health gate failed (sonarr exited 4 times on its new image); " +
		"s5n is on 0.5.0 (revision 4, deployed)"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	if len(h.snaps.restores) != 0 || h.holds.saves != 0 {
		t.Fatalf("restores = %+v holds = %d, want nothing: the app has no copy to restore", h.snaps.restores, h.holds.saves)
	}
	// The app was never stopped: an app with nothing to copy is moved without
	// being scaled.
	if len(h.scales()) != 0 {
		t.Fatalf("scales = %v, want nothing: an uncopied app is not stopped", h.scales())
	}
	rec := h.state.state.LastStep
	if rec == nil || rec.Outcome != OutcomeFailed || rec.Gate != gateHealth {
		t.Fatalf("LastStep = %+v, want a failed health gate", rec)
	}
}

// An image the kubelet never pulls leaves the container unrun, so the step's
// copy is exact: box puts the app back rather than wait out the startup budget.
func TestAnImageThatNeverPullsIsRolledBackBeforeTheGateGivesUp(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	// The registry never answers, and the gate's own budget is long.
	h.cluster.pulling = []Waiting{{App: "sonarr", Reason: "ImagePullBackOff"}}
	h.u.PullWait = 20 * time.Millisecond
	h.u.HealthWait = 10 * time.Second
	// The image that pulled before is the one box puts back.
	h.snaps.onRestore = func() { h.cluster.pulling = nil }

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Taken, []Step{{From: "0.4.0", To: "0.5.0"}}) {
		t.Fatalf("taken = %+v, want the rolled-back step", res.Taken)
	}
	if len(h.snaps.restores) != 1 || h.holds.saves != 1 {
		t.Fatalf("restores = %+v holds = %d, want the app put back and held", h.snaps.restores, h.holds.saves)
	}
	if !strings.Contains(h.out.String(), "✗ sonarr         image not pulled (ImagePullBackOff)") {
		t.Fatalf("the rollback does not name the pull failure:\n%s", h.out)
	}
}

// A registry that answers inside the budget is a blip, not a broken image.
func TestAnImageThatPullsWithinTheBudgetIsNotRolledBack(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	h.cluster.pulling = []Waiting{{App: "sonarr", Reason: "ErrImagePull"}}
	h.cluster.pullingUntil = 2
	// Long enough that only the pull window closes the fault.
	h.u.PullWait = time.Minute

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Taken, []Step{{From: "0.4.0", To: "0.5.0"}}) {
		t.Fatalf("taken = %+v, want the step", res.Taken)
	}
	if len(h.snaps.restores) != 0 || h.holds.saves != 0 {
		t.Fatalf("restores = %+v holds = %d, want nothing: the image pulled", h.snaps.restores, h.holds.saves)
	}
	if h.state.state.LastStep == nil || h.state.state.LastStep.Outcome != OutcomeOK {
		t.Fatalf("LastStep = %+v, want a passing step", h.state.state.LastStep)
	}
}

// A name no registry can resolve never heals, so the budget would only delay the
// rollback.
func TestAnImageNameNoRegistryCanResolveIsRolledBackOnSight(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	h.cluster.pulling = []Waiting{{App: "sonarr", Reason: "InvalidImageName"}}
	// The pull budget is irrelevant: this reason is due the first time it is seen.
	h.u.PullWait = time.Hour
	h.snaps.onRestore = func() { h.cluster.pulling = nil }

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Taken, []Step{{From: "0.4.0", To: "0.5.0"}}) {
		t.Fatalf("taken = %+v, want the rolled-back step", res.Taken)
	}
	if len(h.snaps.restores) != 1 || h.holds.saves != 1 {
		t.Fatalf("restores = %+v holds = %d, want the app put back and held", h.snaps.restores, h.holds.saves)
	}
	// One read to see it, one after the re-apply: the gate did not wait.
	if h.cluster.healths != 2 {
		t.Fatalf("health was read %d times, want two: the gate does not wait on a name no registry can resolve", h.cluster.healths)
	}
}

// The budget is time waited in a row: an image that pulls and fails again starts
// the wait over, so a registry that flaps is not declared broken on history.
func TestThePullBudgetStartsOverAfterAPull(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	health := Health{Waiting: []Waiting{{App: "sonarr", Reason: "ErrImagePull"}}}
	const budget = time.Minute

	due, next := pullDue(health, nil, start, budget)
	if len(due) != 0 || !next["sonarr"].Equal(start) {
		t.Fatalf("first read: due = %+v since = %+v, want the wait to start at %v", due, next, start)
	}
	if due, next = pullDue(health, next, start.Add(10*time.Second), budget); len(due) != 0 {
		t.Fatalf("inside the budget: due = %+v, want nothing", due)
	}
	// The image pulled: the app is not waiting, so the record forgets it.
	if _, next = pullDue(Health{}, next, start.Add(20*time.Second), budget); len(next) != 0 {
		t.Fatalf("after a pull: since = %+v, want nothing kept", next)
	}
	// It fails again at 25s; the minute is counted from there.
	if due, next = pullDue(health, next, start.Add(25*time.Second), budget); len(due) != 0 || !next["sonarr"].Equal(start.Add(25*time.Second)) {
		t.Fatalf("failing again: due = %+v since = %+v, want the wait to start over", due, next)
	}
	due, _ = pullDue(health, next, start.Add(25*time.Second+budget), budget)
	want := []Broken{{App: "sonarr", Reason: "ErrImagePull"}}
	if !reflect.DeepEqual(due, want) {
		t.Fatalf("after a minute in a row: due = %+v, want %+v", due, want)
	}
}

// The gate says which app it waits on and why: a pull failure names the kubelet's
// reason, an app that is merely slow says it is starting.
func TestTheGateLineNamesEveryAppItWaitsOn(t *testing.T) {
	health := Health{
		Waiting:  []Waiting{{App: "sonarr", Reason: "ImagePullBackOff"}},
		NotReady: []string{"radarr", "sonarr"},
	}
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	got := gateLines(health, []string{"radarr", "sonarr", "lidarr"}, map[string]time.Time{"sonarr": start}, start, DefaultPullWait)
	want := []string{"radarr: starting", "sonarr: image not pulled (ImagePullBackOff)"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("gateLines = %v, want %v: a ready app is not named", got, want)
	}
}

// Once a pull has waited a minute, the line says how long of its budget.
func TestTheGateLineCountsTheMinutesAPullHasWaited(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	health := Health{Waiting: []Waiting{{App: "sonarr", Reason: "ImagePullBackOff"}}}
	got := gateLines(health, []string{"sonarr"}, map[string]time.Time{"sonarr": start}, start.Add(2*time.Minute), DefaultPullWait)
	want := []string{"sonarr: image not pulled (ImagePullBackOff), 2m of 5m"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("gateLines = %v, want %v", got, want)
	}
}

// A non-TTY run cannot redraw the line, so the log gets it when it changes and not
// on every poll.
func TestTheGateLogsWhatItWaitsOnOnce(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	var log bytes.Buffer
	h.u.Say = &say.Plain{W: h.out, Log: &log, Sample: time.Millisecond}
	// The registry answers after a moment: long enough to be sampled, short enough
	// that the step passes.
	h.cluster.pulling = []Waiting{{App: "sonarr", Reason: "ImagePullBackOff"}}
	h.cluster.pullingUntil = 25
	h.u.PullWait = time.Minute
	// Only the fake registry's recovery ends the gate: a 50ms budget races the 25
	// reads and their 1ms polls under load.
	h.u.HealthWait = 10 * time.Second

	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	got := log.String()
	const line = "sonarr: image not pulled (ImagePullBackOff)"
	if n := strings.Count(got, line); n != 1 {
		t.Fatalf("the log says %q %d times, want once:\n%s", line, n, got)
	}
}

// The rollback rows a failed gate leaves hang under the step's ✗ row, not over
// it: a person reads the failure first, then the way out.
func TestTheRollbackRowsHangUnderTheFailedStepRow(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.cluster.healthy = false
	h.cluster.notReady = []string{"sonarr"}

	if _, err := h.run(t, false); err == nil {
		t.Fatal("a failed health gate reported success")
	}
	out := h.out.String()
	step := strings.Index(out, "✗ 0.4.0 → 0.5.0")
	rows := strings.Index(out, "$ sudo box rollback sonarr")
	if step < 0 {
		t.Fatalf("the failure does not name the step:\n%s", out)
	}
	if rows < 0 {
		t.Fatalf("the failure does not name the rollback:\n%s", out)
	}
	if rows < step {
		t.Fatalf("the rollback rows print above the failed step row:\n%s", out)
	}
}

func TestTheGateReadsTheAppsBeforeHelmsStatus(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	// The gate runs while Helm still calls the revision failed: the first apply
	// leaves the release failed, the rollback's re-apply leaves it deployed.
	h.app.statusSeq = []string{"failed"}
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}
	h.cluster.exitingUntil = 1

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Taken, []Step{{From: "0.4.0", To: "0.5.0"}}) {
		t.Fatalf("taken = %+v, want the rolled-back step", res.Taken)
	}
	if len(h.snaps.restores) != 1 {
		t.Fatalf("restores = %+v, want the app put back: the gate saw the crashloop although Helm said failed", h.snaps.restores)
	}
}

func TestARestoreThatFailsLeavesTheAppStopped(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	takenAt := h.now
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   takenAt,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	h.snaps.restoreErr = errors.New("restore: no readable manifest.json, so it is not a snapshot box took")
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a failed restore reported success")
	}
	const want = "update s5n to 0.5.0: the rollback gate failed (restore: no readable manifest.json, so it is not a snapshot box took); " +
		"s5n is on 0.5.0 (revision 4, deployed); sonarr is stopped; sonarr's snapshot is at " +
		"/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	if h.holds.saves != 0 {
		t.Fatalf("holds written = %d, want none: the app was never put back", h.holds.saves)
	}
	rec := h.state.state.LastStep
	if rec == nil || rec.Gate != gateRollback || rec.Outcome != OutcomeFailed {
		t.Fatalf("LastStep = %+v, want a failed rollback gate", rec)
	}
}

func TestASecondGateThatFailsRecordsTheRollbackGate(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a second gate that still sees the app exiting reported success")
	}
	const want = "update s5n to 0.5.0: the rollback gate failed (sonarr exited 3 times on its new image); " +
		"s5n is on 0.5.0 (revision 5, deployed); sonarr's snapshot is at " +
		"/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	if h.holds.saves != 1 {
		t.Fatalf("holds written = %d, want the one the rollback made", h.holds.saves)
	}
	rec := h.state.state.LastStep
	if rec == nil || rec.Gate != gateRollback {
		t.Fatalf("LastStep = %+v, want the rollback gate", rec)
	}
	if !reflect.DeepEqual(h.state.state.Failed, []string{"0.5.0"}) {
		t.Fatalf("Failed = %v, want the release recorded", h.state.state.Failed)
	}
}

func TestAFailedApplyAtOneRestartRollsBackWhenItReachesThree(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{
		Step: "0.4.0-0.5.0-20260102T030405Z",
		At:   h.now,
		Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"},
	}
	h.app.errSeq = map[string][]error{"0.5.0": {errors.New("release s5n failed: pod sonarr is in CrashLoopBackOff")}}
	h.cluster.restarts = map[string]int32{"sonarr": 1}
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}
	h.cluster.exitingFrom = 2
	h.cluster.exitingUntil = 2

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Taken, []Step{{From: "0.4.0", To: "0.5.0"}}) {
		t.Fatalf("taken = %+v, want the step that was rolled back", res.Taken)
	}
	if len(h.snaps.restores) != 1 || h.holds.saves != 1 {
		t.Fatalf("restores = %+v holds = %d, want the app put back and held", h.snaps.restores, h.holds.saves)
	}
	// The failed apply, the watch's reading, then the re-apply.
	if len(h.app.calls) != 2 {
		t.Fatalf("applies = %+v, want the failed one and the re-apply", h.app.calls)
	}
}

func TestAFailedApplyThatRecoversReappliesOnce(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.app.errSeq = map[string][]error{"0.5.0": {errors.New("release s5n failed: pod sonarr was restarted")}}
	h.cluster.restarts = map[string]int32{"sonarr": 1}

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Taken, []Step{{From: "0.4.0", To: "0.5.0"}}) {
		t.Fatalf("taken = %+v, want the step", res.Taken)
	}
	// The failed apply, the watch's reading, the retry, and the step's one
	// hooks-on apply.
	if len(h.app.calls) != 3 || h.app.calls[0].ChartVersion != "0.5.0" || h.app.calls[1].ChartVersion != "0.5.0" || h.app.calls[2].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want 0.5.0 three times: the failed one, the re-run, and the hooks", h.app.calls)
	}
	if !h.app.calls[0].SkipHooks || !h.app.calls[1].SkipHooks || h.app.calls[2].SkipHooks || !h.app.calls[2].RunHooks {
		t.Fatalf("applies = %+v, want the retry without hooks and the last one with them", h.app.calls)
	}
	if len(h.snaps.restores) != 0 || h.holds.saves != 0 {
		t.Fatalf("restores = %+v holds = %d, want nothing rolled back", h.snaps.restores, h.holds.saves)
	}
	if h.state.state.LastStep == nil || h.state.state.LastStep.Outcome != OutcomeOK {
		t.Fatalf("LastStep = %+v, want a passing step", h.state.state.LastStep)
	}
}

func TestAFailedApplyWithNoMovedAppRestartingStopsAtTheApplyGate(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.app.errFor["0.5.0"] = errors.New("values file: apps.sonarr.port is not an integer")
	h.u.HealthWait = time.Hour

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a failed apply reported success")
	}
	if h.cluster.healths != 1 {
		t.Fatalf("health was read %d times, want one: the apply's cause is read once, not waited out", h.cluster.healths)
	}
	if !strings.Contains(err.Error(), "the apply failed (values file: apps.sonarr.port is not an integer)") {
		t.Fatalf("error = %q, want the apply's own failure", err)
	}
}

func TestTheBrokenCauseNamesEveryApp(t *testing.T) {
	got := brokenText([]Broken{
		{App: "radarr", Restarts: 5},
		{App: "sonarr", Reason: "ImagePullBackOff"},
		{App: "lidarr", Reason: "InvalidImageName"},
	})
	want := "radarr exited 5 times on its new image; sonarr could not pull its new image (ImagePullBackOff); " +
		"lidarr could not pull its new image (InvalidImageName)"
	if got != want {
		t.Fatalf("brokenText = %q, want %q", got, want)
	}
}

func TestAnApplyThatRefusedStartsTheAppsAgain(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.app.errFor["0.5.0"] = errors.New("values file: apps.sonarr.port is not an integer")

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a refused apply reported success")
	}
	for _, want := range []string{
		"update s5n to 0.5.0: the apply failed (values file: apps.sonarr.port is not an integer)",
		"s5n is on 0.4.0 (revision 3, deployed)",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("error %q says the release was rolled back", err)
	}
	if !reflect.DeepEqual(h.scales(), []string{"sonarr=0", "sonarr=1"}) {
		t.Fatalf("scales = %v, want the app started again after a refusal", h.scales())
	}
	rec := h.state.state.LastStep
	if rec == nil || rec.Outcome != OutcomeFailed || rec.Gate != gateApply {
		t.Fatalf("LastStep = %+v, want a failed step naming the apply gate", rec)
	}
	if !reflect.DeepEqual(h.state.state.Failed, []string{"0.5.0"}) {
		t.Fatalf("Failed = %v, want the release recorded so the timer does not retry it", h.state.state.Failed)
	}
}

func TestAnApplyThatRefusedNamesARestartThatFailed(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.app.errFor["0.5.0"] = errors.New("values file: apps.sonarr.port is not an integer")
	h.cluster.scaleErrs = map[int32]error{1: errors.New("forbidden")}

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a refused apply reported success")
	}
	if !strings.Contains(err.Error(), "; starting sonarr again failed: sonarr: forbidden") {
		t.Fatalf("error %q does not name the restart that failed", err)
	}
	if !reflect.DeepEqual(h.state.state.Failed, []string{"0.5.0"}) {
		t.Fatalf("Failed = %v, want the release still recorded", h.state.state.Failed)
	}
}

func TestAFailedStopStartsTheAppsAgainAndRecordsNothing(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.cluster.scaleErrs = map[int32]error{0: errors.New("forbidden")}

	_, err := h.run(t, false)
	if err == nil || !strings.Contains(err.Error(), "stopping sonarr: sonarr: forbidden") {
		t.Fatalf("error = %v, want the stop named", err)
	}
	if !reflect.DeepEqual(h.scales(), []string{"sonarr=0", "sonarr=1"}) {
		t.Fatalf("scales = %v, want the app started again", h.scales())
	}
	if len(h.app.calls) != 0 {
		t.Fatalf("applied %d times after a failed stop", len(h.app.calls))
	}
	if h.state.state.LastStep != nil || len(h.state.state.Failed) != 0 {
		t.Fatalf("a step that never reached the release was recorded: %+v", h.state.state)
	}
}

func TestPodsThatNeverGoStartTheAppsAgain(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.cluster.neverGone = true

	_, err := h.run(t, false)
	if err == nil || !strings.Contains(err.Error(), "waiting for sonarr to stop") {
		t.Fatalf("error = %v, want the settle wait named", err)
	}
	if !reflect.DeepEqual(h.scales(), []string{"sonarr=0", "sonarr=1"}) {
		t.Fatalf("scales = %v, want the app started again", h.scales())
	}
	if len(h.app.calls) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("applied or copied with the pods still up: applies=%d takes=%+v", len(h.app.calls), h.snaps.takes)
	}
	if h.state.state.LastStep != nil || len(h.state.state.Failed) != 0 {
		t.Fatalf("a step that never reached the release was recorded: %+v", h.state.state)
	}
}

func TestASnapshotterThatCannotCopyStopsBeforeAnythingStops(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.checkErr = errors.New("no space left for a copy")

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a box that cannot copy reported success")
	}
	if want := "update s5n to 0.5.0: sonarr cannot be snapshotted: no space left for a copy"; !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not say %q", err, want)
	}
	if len(h.scales()) != 0 {
		t.Fatalf("scales = %v, want nothing stopped before the copy was refused", h.scales())
	}
	if len(h.snaps.takes) != 0 || len(h.app.calls) != 0 {
		t.Fatalf("took a copy or applied after the refusal: takes=%+v applies=%d", h.snaps.takes, len(h.app.calls))
	}
	if h.state.state.LastStep != nil || len(h.state.state.Failed) != 0 {
		t.Fatalf("a refusal was recorded as a failed release: %+v", h.state.state)
	}
}

func TestAFailedSnapshotStartsTheAppsAgain(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.takeErr = errors.New("no space left")

	_, err := h.run(t, false)
	if err == nil || !strings.Contains(err.Error(), "snapshotting sonarr: no space left") {
		t.Fatalf("error = %v, want the copy named", err)
	}
	if !reflect.DeepEqual(h.scales(), []string{"sonarr=0", "sonarr=1"}) {
		t.Fatalf("scales = %v, want the app started again", h.scales())
	}
	if len(h.app.calls) != 0 {
		t.Fatalf("applied %d times without a copy", len(h.app.calls))
	}
	if h.state.state.LastStep != nil || len(h.state.state.Failed) != 0 {
		t.Fatalf("a step with no copy was recorded as a failed release: %+v", h.state.state)
	}
}

func TestAFailedGateThatCannotReadTheStateSaysSo(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.app.applied["0.5.0"] = true
	h.app.errFor["0.5.0"] = errors.New("wiring receipt says failed")
	// The plan reads once, the step reads once, and the read after the gate
	// is the third.
	h.rel.stateErrFrom = 3

	_, err := h.run(t, false)
	if err == nil {
		t.Fatal("a failed wiring gate reported success")
	}
	if !strings.Contains(err.Error(), "the release's state could not be read (helm: the API server did not answer)") {
		t.Fatalf("error %q does not say the state could not be read", err)
	}
	if strings.Contains(err.Error(), "is on 0.5.0") {
		t.Fatalf("error %q names a release box did not read", err)
	}
	if strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("error %q still says box rolled the release back", err)
	}
}

func TestTheNextRunSkipsAFailedRelease(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.state.state.Failed = []string{"0.5.0"}

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !res.Current {
		t.Fatalf("result = %+v, want the box left current", res)
	}
	if !reflect.DeepEqual(res.Skipped, []string{"0.5.0"}) {
		t.Fatalf("Skipped = %v, want the release that failed", res.Skipped)
	}
	if !strings.Contains(h.out.String(), "s5n 0.5.0 failed to update on this box before") {
		t.Fatalf("the skipped release is not named:\n%s", h.out)
	}
	if len(h.app.calls) != 0 {
		t.Fatalf("retried a release it had already failed on")
	}
}

func TestANewerReleaseClearsTheFailure(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.charts.publish("0.6.0", "0.4.0", "0.4.0", digestC)
	h.state.state.Failed = []string{"0.5.0"}

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if res.Target != "0.6.0" {
		t.Fatalf("target = %q, want the newer release 0.6.0", res.Target)
	}
	if len(h.state.state.Failed) != 0 {
		t.Fatalf("Failed = %v after a passing step past 0.5.0", h.state.state.Failed)
	}
}

func TestAMinBoxSkipIsNamed(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.7.0", "9.0.0", "0.4.0", digestB)

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !res.Current {
		t.Fatalf("result = %+v, want the box left on 0.4.0", res)
	}
	if len(res.Skips) != 1 || res.Skips[0].Version != "0.7.0" {
		t.Fatalf("Skips = %+v, want 0.7.0", res.Skips)
	}
	if !strings.Contains(h.out.String(), "s5n 0.7.0 is out and needs box 9.0.0 or newer") {
		t.Fatalf("the skipped release is not named:\n%s", h.out)
	}
}

func TestCheckWritesOnlyTheCheckTime(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	last := StepRecord{From: "0.3.0", To: "0.4.0", At: time.Unix(1, 0), Outcome: OutcomeOK}
	h.state.state = State{LastStep: &last, Failed: []string{"0.3.5"}}

	res, err := h.run(t, true)
	if err != nil {
		t.Fatalf("update --check: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("--check planned %+v, want the step and its moving app", res.Steps)
	}
	if len(h.app.calls) != 0 || len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("--check wrote to the cluster/copy: applies=%d scales=%v takes=%v", len(h.app.calls), h.scales(), h.snaps.takes)
	}
	if h.confirm.asks != 0 {
		t.Fatalf("--check asked a question")
	}
	if h.state.saves != 1 {
		t.Fatalf("saves = %d, want just lastCheck", h.state.saves)
	}
	if !h.state.state.LastCheck.Equal(h.now) {
		t.Fatalf("LastCheck = %v, want %v", h.state.state.LastCheck, h.now)
	}
	if h.state.state.LastStep == nil || !reflect.DeepEqual(*h.state.state.LastStep, last) {
		t.Fatalf("LastStep = %+v, --check rewrote it", h.state.state.LastStep)
	}
	if !reflect.DeepEqual(h.state.state.Failed, []string{"0.3.5"}) {
		t.Fatalf("Failed = %v, --check rewrote it", h.state.state.Failed)
	}
	if !strings.Contains(h.out.String(), "--check: nothing was written but the check time") {
		t.Fatalf("--check does not say it wrote nothing:\n%s", h.out)
	}
}

func TestADeclinedUpdateWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.confirm.answer = false

	_, err := h.run(t, false)
	if !errors.Is(err, release.ErrCancelled) {
		t.Fatalf("error = %v, want ErrCancelled", err)
	}
	if len(h.app.calls) != 0 || len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("a declined update wrote: applies=%d scales=%v", len(h.app.calls), h.scales())
	}
	if h.state.state.LastStep != nil || len(h.state.state.Failed) != 0 {
		t.Fatalf("a declined update recorded a step: %+v", h.state.state)
	}
}

func TestNoDeployedReleasePointsAtInit(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.rel.state = release.ReleaseState{}

	_, err := h.run(t, false)
	if err == nil || !strings.Contains(err.Error(), "box configure") {
		t.Fatalf("error = %v, want a refusal pointing at box configure", err)
	}
}

func TestABoxWithoutSnapshotSupportRefusesBeforeItStopsAnything(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.u.OpenSnapshots = nil

	_, err := h.run(t, false)
	if err == nil || !strings.Contains(err.Error(), "snapshot support") {
		t.Fatalf("error = %v, want a refusal naming the missing snapshotter", err)
	}
	if h.confirm.asks != 0 || len(h.scales()) != 0 || len(h.app.calls) != 0 {
		t.Fatalf("refused after asking=%d or writing: scales=%v applies=%d", h.confirm.asks, h.scales(), len(h.app.calls))
	}
}

func TestUpdateNeverChoosesAnRCUnasked(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0-rc.1", "0.4.0", "0.4.0", digestB)
	h.charts.publish("0.5.0-rc.2", "0.4.0", "0.4.0", digestC)

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !res.Current || res.Target != "0.4.0" || len(res.Steps) != 0 {
		t.Fatalf("result = %+v, want current 0.4.0 with no steps over rc releases", res)
	}
	if len(h.app.calls) != 0 || len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("an unasked rc moved the box: applies=%d scales=%v snapshots=%d",
			len(h.app.calls), h.scales(), len(h.snaps.takes))
	}
	if strings.Contains(h.out.String(), "0.5.0-rc") {
		t.Fatalf("the update named an rc release:\n%s", h.out)
	}
}

func TestAPinnedPrereleaseIsTheTarget(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0-rc.1", "0.4.0", "0.4.0", digestB)
	// What OCIChart.Releases really returns: no prereleases.
	h.charts.releases = h.charts.releases[:1]

	res, err := h.u.Run(context.Background(), Options{
		Apply: release.Options{GrantPath: h.grant, ValuesPath: h.values, ChartVersion: "0.5.0-rc.1"},
	})
	if err != nil {
		t.Fatalf("update to a pinned prerelease: %v\n%s", err, h.out)
	}
	if res.Target != "0.5.0-rc.1" || len(res.Steps) != 1 || res.Steps[0].To != "0.5.0-rc.1" {
		t.Fatalf("result = %+v, want one step to the pinned prerelease", res)
	}
	if len(h.app.calls) != 2 || h.app.calls[0].ChartVersion != "0.5.0-rc.1" || h.app.calls[1].ChartVersion != "0.5.0-rc.1" {
		t.Fatalf("applies = %+v, want the prerelease installed and its hooks run", h.app.calls)
	}
}

func TestAChartVersionOlderThanTheBoxIsRefused(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.3.0", "0.3.0", "0.3.0", digestA)

	_, err := h.u.Run(context.Background(), Options{
		Apply: release.Options{GrantPath: h.grant, ValuesPath: h.values, ChartVersion: "0.3.0"},
	})
	if err == nil || !strings.Contains(err.Error(), "never moves a release backwards") {
		t.Fatalf("error = %v, want a refusal naming the direction", err)
	}
	if len(h.app.calls) != 0 {
		t.Fatalf("applied %d times for a backwards --chart-version", len(h.app.calls))
	}
}

// The chart half enforces the floor when the floor pass stepped aside: an
// install below the installed box's floor is refused before any listing or step.
func TestUpdaterRefusesAnInstallBelowTheFloor(t *testing.T) {
	for _, check := range []bool{false, true} {
		name := "run"
		if check {
			name = "check"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.u.Floor = InstallFloor
			h.u.BoxVersion = "0.9.0"
			h.rel.state.ChartVersion = "0.8.31"
			common := variants(digestA)
			h.charts.publishVariants("0.8.31", "0.8.25", "0.6.0", common)
			h.charts.publishVariants("0.8.32", "0.8.32", "0.6.0", common)
			h.charts.publishVariants("0.8.33", "0.8.32", "0.6.0", common)
			h.charts.publishVariants("0.8.35", "0.8.32", "0.6.0", common)
			h.charts.publishVariants("0.9.0", "0.9.0", "0.8.32", common)

			res, err := h.run(t, check)
			if err == nil {
				t.Fatalf("box 0.9.0 updated an install on chart 0.8.31 below its floor %s: target %s, %d steps, %d applies",
					InstallFloor, res.Target, len(res.Steps), len(h.app.calls))
			}
			for _, want := range []string{"install floor " + InstallFloor, "no stepping stone ran", "sudo box update"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not name %q", err, want)
				}
			}
			if strings.HasSuffix(err.Error(), ".") {
				t.Errorf("refusal %q ends with a full stop", err)
			}
			if res.Installed != "0.8.31" || len(res.Steps) != 0 || len(h.app.calls) != 0 {
				t.Fatalf("refused result = %+v with %d applies, want no steps or applies", res, len(h.app.calls))
			}
			if len(h.charts.floors) != 0 || len(h.charts.loads) != 0 {
				t.Fatalf("refused update listed or loaded charts: floors=%v loads=%v", h.charts.floors, h.charts.loads)
			}
		})
	}
}

func TestUpdaterFloorAllowsAReleaseAtOrAboveIt(t *testing.T) {
	h := newHarness(t)
	h.u.Floor = InstallFloor
	h.u.BoxVersion = "0.9.0"
	h.rel.state.ChartVersion = "0.8.32"
	common := variants(digestA)
	h.charts.publishVariants("0.8.32", "0.8.32", "0.8.32", common)
	h.charts.publishVariants("0.8.33", "0.8.32", "0.8.32", common)
	h.charts.publishVariants("0.9.0", "0.9.0", "0.8.32", common)

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("floor-satisfying update: %v\n%s", err, h.out)
	}
	if res.Target != "0.9.0" || len(res.Steps) != 1 || len(h.app.calls) != 2 {
		t.Fatalf("result = %+v with %d applies, want one step to 0.9.0 and two applies", res, len(h.app.calls))
	}
}

// The stone box 0.8.32 compiles InstallFloor 0.6.0, so its own update of
// 0.8.31 proceeds while a 0.9.0 box refuses it.
func TestUpdaterFloorLetsTheStoneBoxUpdateBelowTheNewFloor(t *testing.T) {
	h := newHarness(t)
	h.u.Floor = "0.6.0"
	h.u.BoxVersion = "0.8.32"
	h.rel.state.ChartVersion = "0.8.31"
	common := variants(digestA)
	h.charts.publishVariants("0.8.31", "0.8.32", "0.6.0", common)
	h.charts.publishVariants("0.8.32", "0.8.32", "0.6.0", common)
	h.charts.publishVariants("0.8.35", "0.8.32", "0.6.0", common)
	h.charts.publishVariants("0.9.0", "0.9.0", "0.8.32", common)

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("stone-box update: %v\n%s", err, h.out)
	}
	if res.Target != "0.8.35" || len(res.Steps) != 1 || len(h.app.calls) != 2 {
		t.Fatalf("result = %+v with %d applies, want one step to 0.8.35 and two applies", res, len(h.app.calls))
	}
}

// notices records what the run told it: the events a person who is not watching
// would read, in the order they happened.
type notices struct{ got []Notice }

func (n *notices) add(ctx context.Context, notice Notice) { n.got = append(n.got, notice) }

func TestAPassingStepNotifiesWhatMoved(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	seen := &notices{}
	h.u.Notify = seen.add

	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(seen.got) != 1 {
		t.Fatalf("notices = %+v, want one for the step", seen.got)
	}
	got := seen.got[0]
	if got.Event != EventUpdated || got.Name != "s5n" || got.From != "0.4.0" || got.To != "0.5.0" {
		t.Fatalf("notice = %+v, want the step that passed", got)
	}
	if len(got.Apps) != 1 || got.Apps[0].App != "sonarr" || got.Apps[0].From == "" || got.Apps[0].To == "" {
		t.Fatalf("Apps = %+v, want sonarr with both its images", got.Apps)
	}
}

func TestARolledBackAppIsNotifiedBeforeTheStep(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.snaps.taken = Taken{Step: "0.4.0-0.5.0-20260102T030405Z", At: h.now, Dirs: map[string]string{"sonarr": "/srv/s5n/config/.box/snapshots/0.4.0-0.5.0-20260102T030405Z/sonarr"}}
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}
	h.cluster.exitingUntil = 1
	seen := &notices{}
	h.u.Notify = seen.add

	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(seen.got) != 2 {
		t.Fatalf("notices = %+v, want the rollback and the step", seen.got)
	}
	if seen.got[0].Event != EventRolledBack || seen.got[0].Apps[0].App != "sonarr" {
		t.Fatalf("first notice = %+v, want sonarr rolled back", seen.got[0])
	}
	if seen.got[1].Event != EventUpdated {
		t.Fatalf("second notice = %+v, want the step that passed", seen.got[1])
	}
	if len(seen.got[1].Apps) != 0 {
		t.Fatalf("the step claims it moved %+v, but that app was rolled back", seen.got[1].Apps)
	}
}

func TestAFailedStepNotifiesTheGateAndTheRelease(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.app.errFor["0.5.0"] = errors.New("helm said no")
	seen := &notices{}
	h.u.Notify = seen.add

	if _, err := h.run(t, false); err == nil {
		t.Fatal("a failed apply passed the update")
	}
	if len(seen.got) != 1 {
		t.Fatalf("notices = %+v, want one for the stop", seen.got)
	}
	got := seen.got[0]
	if got.Event != EventStopped || got.Gate != gateApply || got.From != "0.4.0" || got.To != "0.5.0" {
		t.Fatalf("notice = %+v, want the apply gate named", got)
	}
	if !strings.Contains(got.Error, "helm said no") {
		t.Fatalf("Error = %q, want what stopped the step", got.Error)
	}
	if got.On != "0.4.0" {
		t.Fatalf("On = %q, want the release Helm still reports", got.On)
	}
}

func TestACheckNotifiesNothing(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	seen := &notices{}
	h.u.Notify = seen.add

	if _, err := h.run(t, true); err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(seen.got) != 0 {
		t.Fatalf("a --check posted %+v", seen.got)
	}
}

// A hop converges the host and platform before its chart moves: the platform's rows
// come first, at that hop's release.
func TestAHopConvergesThePlatformBeforeItsChart(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	var converged []Step
	h.u.Converge = func(_ context.Context, step Step) error {
		h.log.add("converge %s", step.To)
		converged = append(converged, step)
		return nil
	}

	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(converged) != 1 || converged[0].To != "0.5.0" || converged[0].From != "0.4.0" {
		t.Fatalf("converged %+v, want the one hop 0.4.0 -> 0.5.0", converged)
	}
	h.assertOrder(t, "converge 0.5.0", "apply 0.5.0 (no hooks)")
}

// A platform that could not converge stops the hop before the chart moves, and the
// record says which half of the step failed.
func TestAFailedConvergeStopsTheHopWithTheChartWhereItWas(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.u.Converge = func(context.Context, Step) error {
		return errors.New("cert-manager refused its ClusterIssuers")
	}

	res, err := h.run(t, false)
	if err == nil {
		t.Fatalf("a hop whose platform failed reported success\n%s", h.out)
	}
	if !strings.Contains(err.Error(), "platform gate failed") || !strings.Contains(err.Error(), "cert-manager refused its ClusterIssuers") {
		t.Fatalf("err = %v, want the platform gate and its reason", err)
	}
	if len(h.app.calls) != 0 {
		t.Fatalf("the chart moved after the platform failed: %+v", h.app.calls)
	}
	if res.state.LastStep == nil || res.state.LastStep.Outcome != OutcomeFailed {
		t.Fatalf("the record kept %+v, want the failed hop", res.state.LastStep)
	}
}

// The installed chart is read from Helm's record, never pulled again: a box on a
// release the registry cannot serve or verify any more still updates off it.
func TestTheInstalledChartComesFromHelmsRecord(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	installed := h.charts.charts["0.4.0"]
	h.rel.state.Chart = release.Chart{Name: installed.Name, Version: installed.Version, Variants: installed.Variants, Values: installed.Values, Schema: installed.Schema}
	delete(h.charts.charts, "0.4.0") // the registry no longer serves it

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("steps = %+v, want one step moving sonarr, compared against the record's variants", res.Steps)
	}
	if slices.Contains(h.charts.loads, "0.4.0") {
		t.Fatalf("loads = %v, want the installed release never pulled", h.charts.loads)
	}
}

// A record without variants.yaml cannot say which images move, so the release is
// pulled rather than compared as "nothing moves".
func TestARecordWithoutVariantsPullsTheInstalledChart(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.rel.state.Chart = release.Chart{Name: "s5n", Version: "0.4.0"}

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !slices.Contains(h.charts.loads, "0.4.0") {
		t.Fatalf("loads = %v, want the installed release pulled", h.charts.loads)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("steps = %+v, want sonarr moving", res.Steps)
	}
}

// A wiring failure the apply can name leads the step's error with the Job's own
// reason, not the path box took to the hook.
func TestAWiringGateFailureNamesTheFailedCheck(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	reason := "seerr/radarr: update radarr server: Bad Request: request/body/id is read-only"
	h.app.errSeq = map[string][]error{"0.5.0": {nil, &release.WiringError{Reason: reason}}}

	_, err := h.run(t, false)
	want := "update s5n to 0.5.0: wiring failed: " + reason + "; s5n is on 0.5.0 (revision 4, deployed)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if strings.Contains(err.Error(), "with its hooks") {
		t.Fatalf("error %q still names the path to the hook", err)
	}
	if rec := h.state.state.LastStep; rec == nil || rec.Gate != gateWiring || !strings.Contains(rec.Error, reason) {
		t.Fatalf("LastStep = %+v, want the wiring gate and the Job's reason", rec)
	}
}

type askedDuring struct {
	do     func()
	answer bool
}

func (a askedDuring) Ask(string, bool) (bool, error) { a.do(); return a.answer, nil }

func TestAStepRefusesAReleaseAnotherRunMoved(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.u.Confirm = askedDuring{answer: true, do: func() { h.rel.state.ChartVersion = "0.6.0" }}
	_, err := h.run(t, false)
	if err == nil || !strings.Contains(err.Error(), "0.6.0") {
		t.Fatalf("err = %v, want a refusal that names 0.6.0", err)
	}
	if len(h.app.calls) != 0 || len(h.scales()) != 0 || len(h.state.state.Failed) != 0 || h.state.state.LastStep != nil {
		t.Fatalf("applies %d, scales %v, state %+v; want nothing done and nothing recorded", len(h.app.calls), h.scales(), h.state.state)
	}
}

func TestABoxWhoseEveryReleaseFailedIsCurrent(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.state.state.Failed = []string{"0.4.0", "0.5.0"}
	res, err := h.run(t, false)
	if err != nil || !res.Current || !reflect.DeepEqual(res.Skipped, []string{"0.5.0"}) {
		t.Fatalf("current %v, Skipped %v, err %v; want current with 0.5.0 skipped", res.Current, res.Skipped, err)
	}
}

func TestAStableBoxOnACandidateSkipsItsFailedRelease(t *testing.T) {
	h := newHarness(t)
	h.u.BoxVersion = "0.5.0"
	h.charts.publish("0.5.0-rc.1", "0.4.0", "0.4.0", digestA)
	h.rel.state.ChartVersion = "0.5.0-rc.1"
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.state.state.Failed = []string{"0.5.0"}
	res, err := h.run(t, false)
	if err != nil || !res.Current {
		t.Fatalf("current %v, err %v; want current on the candidate", res.Current, err)
	}
}

func TestCtrlCWaitsWhileAnUpdateChangesTheServer(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestC)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestC)
	held := false
	h.u.Converge = func(context.Context, Step) error { held = !say.Breakable(); return nil }
	if _, err := h.run(t, false); err != nil {
		t.Fatal(err)
	}
	if !held || !say.Breakable() {
		t.Fatalf("held during the change %v, free after it %v; want both", held, say.Breakable())
	}
}

// The app already runs the new image, so its config is the new version's: only the copy the
// stopped update made is worth keeping.
func TestARetryTakesNoCopyOfAnAppAlreadyMoved(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.cluster.running = map[string]Running{"sonarr": {Images: map[string]snapshot.ImageRef{
		"sonarr":    {Repository: sonarrRepo, Tag: "5.0.0", Digest: digestB},
		"sonarr-4k": {Repository: sonarrRepo, Tag: "5.0.0", Digest: digestA},
	}}}
	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !strings.Contains(h.out.String(), "already moved by an earlier update") {
		t.Errorf("the update does not say why it takes no copy:\n%s", h.out)
	}
	if len(h.app.calls) == 0 || len(h.snaps.takes) != 0 || len(h.scales()) != 0 {
		t.Fatalf("applies %d, copies %v, scales %v; want the release applied and no copy", len(h.app.calls), h.snaps.takes, h.scales())
	}
}
