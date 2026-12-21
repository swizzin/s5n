package main

import (
	"context"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

// bootstrapChartFlags is bootstrap's chart flags as its command registers them.
func bootstrapChartFlags(t *testing.T, args ...string) *chartFlags {
	t.Helper()
	var flags *initFlags
	parse(t, bootstrapCmd, func(fs *flag.FlagSet) { flags = addInitFlags(fs, chartVersionBootstraps) }, args...)
	return flags.chart
}

// runBootstrapChartPlan drives the steps a bootstrap re-run takes before its
// chart: the installed release read, then the chart load whose pins the k0s
// move, the platform and the inner configure all share.
func runBootstrapChartPlan(t *testing.T, charts *chartRelease, order *applyOrder, state release.ReleaseState) (*chartRelease, error) {
	t.Helper()
	pinned, err := bootstrapCharts(context.Background(), charts.flags, order.installed(state, nil), &say.Plain{W: io.Discard})
	if err != nil {
		return nil, err
	}
	pinned.source = charts.source
	order.add("pins")
	if _, err := pinned.pins(context.Background()); err != nil {
		return nil, err
	}
	order.add("chart")
	if _, err := pinned.load(context.Background()); err != nil {
		return nil, err
	}
	return pinned, nil
}

// applyOrder is one log of the steps a run reached, in the order it reached
// them: the release read, the chart load, the question and the write.
type applyOrder struct{ calls []string }

func (o *applyOrder) add(call string) { o.calls = append(o.calls, call) }

func (o *applyOrder) got() string { return strings.Join(o.calls, " ") }

// installed is the release read runApply makes before it decides anything.
func (o *applyOrder) installed(state release.ReleaseState, err error) func(context.Context) (release.ReleaseState, error) {
	return func(context.Context) (release.ReleaseState, error) {
		o.add("release")
		return state, err
	}
}

// runApplyPlan drives the steps runApply runs, in its order: the release read,
// then -- only when that did not refuse -- the chart load, the question and the
// write. A step is logged where the harness performs it, so a test can see how
// far a run got. The write is logged rather than performed: it is the Helm
// upgrade inside Applier.Apply, past the point these tests are about.
func runApplyPlan(t *testing.T, opts release.Options, order *applyOrder, charts *recordingCharts, state release.ReleaseState) (release.Options, error) {
	t.Helper()
	decided, err := applyRelease(context.Background(), opts, order.installed(state, nil))
	if err != nil {
		return decided, err
	}
	order.add("chart")
	if _, err := charts.Load(context.Background(), decided.ChartRef()); err != nil {
		t.Fatalf("load: %v", err)
	}
	order.add("confirm")
	if _, err := (answered{}).Ask("apply?", false); err != nil {
		t.Fatalf("ask: %v", err)
	}
	order.add("write")
	return decided, nil
}

func applyFlagsFor(t *testing.T, args ...string) *applyFlags {
	t.Helper()
	var flags *applyFlags
	parse(t, "apply", func(fs *flag.FlagSet) { flags = addApplyFlags(fs) }, args...)
	return flags
}

func TestBareApplyKeepsTheInstalledRelease(t *testing.T) {
	flags := applyFlagsFor(t, "--chart-repo", testChartRepo)
	order := &applyOrder{}
	charts := &recordingCharts{}
	state := release.ReleaseState{Exists: true, ChartVersion: "0.6.0", Revision: 4, Status: "deployed"}

	opts, err := runApplyPlan(t, flags.options(), order, charts, state)
	if err != nil {
		t.Fatalf("applyRelease: %v", err)
	}
	if got, want := opts.ChartRef(), (release.ChartRef{Repo: testChartRepo, Version: "0.6.0"}); got != want {
		t.Fatalf("apply asks for %+v, want the installed release %+v", got, want)
	}
	if len(charts.refs) != 1 || charts.refs[0] != opts.ChartRef() {
		t.Fatalf("the chart source was asked for %+v, want the installed release", charts.refs)
	}
	if got, want := order.got(), "release chart confirm write"; got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestBareApplyWithNothingInstalledAsksForTheNewest(t *testing.T) {
	flags := applyFlagsFor(t)
	order := &applyOrder{}
	charts := &recordingCharts{}

	opts, err := runApplyPlan(t, flags.options(), order, charts, release.ReleaseState{})
	if err != nil {
		t.Fatalf("applyRelease: %v", err)
	}
	if got, want := opts.ChartRef(), (release.ChartRef{Repo: release.DefaultChartRepo}); got != want {
		t.Fatalf("apply asks for %+v, want the newest release %+v", got, want)
	}
	if len(charts.refs) != 1 || charts.refs[0] != opts.ChartRef() {
		t.Fatalf("the chart source was asked for %+v, want the newest release", charts.refs)
	}
	if got, want := order.got(), "release chart confirm write"; got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestApplyAcceptsTheInstalledReleaseItNames(t *testing.T) {
	flags := applyFlagsFor(t, "--chart-repo", testChartRepo, "--chart-version", "0.6.0")
	order := &applyOrder{}
	charts := &recordingCharts{}
	state := release.ReleaseState{Exists: true, ChartVersion: "0.6.0", Revision: 4, Status: "deployed"}

	opts, err := runApplyPlan(t, flags.options(), order, charts, state)
	if err != nil {
		t.Fatalf("the installed release was refused: %v", err)
	}
	if got, want := opts.ChartRef(), (release.ChartRef{Repo: testChartRepo, Version: "0.6.0"}); got != want {
		t.Fatalf("apply asks for %+v, want %+v", got, want)
	}
	if got, want := order.got(), "release chart confirm write"; got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestApplyRefusesAChartVersionThatWouldMoveTheRelease(t *testing.T) {
	flags := applyFlagsFor(t, "--chart-repo", testChartRepo, "--chart-version", "0.7.0")
	order := &applyOrder{}
	state := release.ReleaseState{Exists: true, ChartVersion: "0.6.0", Revision: 4, Status: "deployed"}

	_, err := runApplyPlan(t, flags.options(), order, &recordingCharts{}, state)
	if err == nil {
		t.Fatal("a --chart-version that moves the release was accepted")
	}
	if got, want := err.Error(), "apply keeps the installed release (0.6.0): box update moves it to 0.7.0"; got != want {
		t.Fatalf("refusal = %q, want %q", got, want)
	}
	// The log is everything a run reached: the release read, and not the chart
	// load, the question or the write that sit behind the decision.
	if got, want := order.got(), "release"; got != want {
		t.Fatalf("calls = %q, want only %q", got, want)
	}
}

func TestApplyReportsAReleaseItCouldNotRead(t *testing.T) {
	flags := applyFlagsFor(t)
	order := &applyOrder{}

	_, err := applyRelease(context.Background(), flags.options(), order.installed(release.ReleaseState{}, context.DeadlineExceeded))
	if err == nil {
		t.Fatal("an unreadable release was treated as nothing installed")
	}
	if got, want := order.got(), "release"; got != want {
		t.Fatalf("calls = %q, want only %q", got, want)
	}
}

// The two versions these tests tell apart: what a box runs, and what the registry
// has published above it.
const (
	installedVersion = "0.6.0"
	newestVersion    = "0.7.3"
)

// releasedCharts is a registry with one newest release: it answers a named
// version with that version and the newest otherwise, and keeps the references.
type releasedCharts struct {
	newest string
	refs   []release.ChartRef
}

func (r *releasedCharts) Load(_ context.Context, ref release.ChartRef) (release.Chart, error) {
	r.refs = append(r.refs, ref)
	version := ref.Version
	if version == "" {
		version = r.newest
	}
	return release.Chart{Name: "s5n", Version: version}, nil
}

// initChartFlags is configure's chart flags as its command registers them.
func initChartFlags(t *testing.T, args ...string) *chartFlags {
	t.Helper()
	var flags *initFlags
	parse(t, configureCmd, func(fs *flag.FlagSet) { flags = addInitFlags(fs, chartVersionApplies) }, args...)
	return flags.chart
}

// runChartPlan drives the steps configure and migrate apply take before their
// chart: the installed release read, then the chart load. A step is logged where
// the harness performs it, so a test can see how far the run got.
func runChartPlan(t *testing.T, cmd string, charts *chartRelease, order *applyOrder, state release.ReleaseState, readErr error) (release.Chart, error) {
	t.Helper()
	if err := keepInstalled(context.Background(), cmd, charts.flags, order.installed(state, readErr)); err != nil {
		return release.Chart{}, err
	}
	order.add("chart")
	return charts.load(context.Background())
}

func TestConfigureKeepsTheInstalledRelease(t *testing.T) {
	src := &releasedCharts{newest: newestVersion}
	charts := &chartRelease{flags: initChartFlags(t, "--chart-repo", testChartRepo), source: src}
	order := &applyOrder{}
	state := release.ReleaseState{Exists: true, ChartVersion: installedVersion, Revision: 4, Status: "deployed"}

	chart, err := runChartPlan(t, configureCmd, charts, order, state, nil)
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	if got := chart.Version; got != installedVersion {
		t.Fatalf("configure would apply %s, want the installed %s (the newest is %s)", got, installedVersion, newestVersion)
	}
	if want := (release.ChartRef{Repo: testChartRepo, Version: installedVersion}); len(src.refs) != 1 || src.refs[0] != want {
		t.Fatalf("the chart source was asked for %+v, want the installed release %+v", src.refs, want)
	}
	// The release is read first: its catalog is what the questions come from.
	if got, want := order.got(), "release chart"; got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestMigrateApplyKeepsTheInstalledRelease(t *testing.T) {
	src := &releasedCharts{newest: newestVersion}
	charts := &chartRelease{flags: initChartFlags(t, "--chart-repo", testChartRepo), source: src}
	order := &applyOrder{}
	state := release.ReleaseState{Exists: true, ChartVersion: installedVersion, Revision: 4, Status: "deployed"}

	chart, err := runChartPlan(t, migrateCmd+" "+migrateApplyCmd, charts, order, state, nil)
	if err != nil {
		t.Fatalf("migrate apply: %v", err)
	}
	if got := chart.Version; got != installedVersion {
		t.Fatalf("migrate apply would install %s, want the installed %s (the newest is %s)", got, installedVersion, newestVersion)
	}
	if want := (release.ChartRef{Repo: testChartRepo, Version: installedVersion}); len(src.refs) != 1 || src.refs[0] != want {
		t.Fatalf("the chart source was asked for %+v, want the installed release %+v", src.refs, want)
	}
	if got, want := order.got(), "release chart"; got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestConfigureRefusesAChartVersionThatWouldMoveTheRelease(t *testing.T) {
	src := &releasedCharts{newest: newestVersion}
	charts := &chartRelease{flags: initChartFlags(t, "--chart-repo", testChartRepo, "--chart-version", newestVersion), source: src}
	order := &applyOrder{}
	state := release.ReleaseState{Exists: true, ChartVersion: installedVersion, Revision: 4, Status: "deployed"}

	_, err := runChartPlan(t, configureCmd, charts, order, state, nil)
	if err == nil {
		t.Fatal("a --chart-version that moves the release was accepted")
	}
	if got, want := err.Error(), "configure keeps the installed release (0.6.0): box update moves it to 0.7.3"; got != want {
		t.Fatalf("refusal = %q, want %q", got, want)
	}
	if got, want := order.got(), "release"; got != want {
		t.Fatalf("calls = %q, want only %q", got, want)
	}
	if len(src.refs) != 0 {
		t.Fatalf("the chart was loaded before the refusal: %+v", src.refs)
	}
}

func TestConfigureAndMigrateApplyAskForTheNewestWithNoRelease(t *testing.T) {
	for _, cmd := range []string{configureCmd, migrateCmd + " " + migrateApplyCmd} {
		t.Run(cmd, func(t *testing.T) {
			src := &releasedCharts{newest: newestVersion}
			charts := &chartRelease{flags: initChartFlags(t, "--chart-repo", testChartRepo), source: src}
			order := &applyOrder{}

			chart, err := runChartPlan(t, cmd, charts, order, release.ReleaseState{}, nil)
			if err != nil {
				t.Fatalf("%s: %v", cmd, err)
			}
			if got := chart.Version; got != newestVersion {
				t.Fatalf("%s would use %s, want the newest %s", cmd, got, newestVersion)
			}
			if want := (release.ChartRef{Repo: testChartRepo}); len(src.refs) != 1 || src.refs[0] != want {
				t.Fatalf("the chart source was asked for %+v, want the newest release %+v", src.refs, want)
			}
			if got, want := order.got(), "release chart"; got != want {
				t.Fatalf("calls = %q, want %q", got, want)
			}
		})
	}
}

// TestBootstrapKeepsTheInstalledRelease is #196: a re-run on a box that has a
// release installs that release's pins and hands the same chart to its inner
// configure, so it cannot move the platform or the release past `box update`.
func TestBootstrapKeepsTheInstalledRelease(t *testing.T) {
	src := &releasedCharts{newest: newestVersion}
	charts := &chartRelease{flags: bootstrapChartFlags(t, "--chart-repo", testChartRepo), source: src}
	order := &applyOrder{}
	state := release.ReleaseState{Exists: true, ChartVersion: installedVersion, Revision: 4, Status: "deployed"}

	pinned, err := runBootstrapChartPlan(t, charts, order, state)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if got := *pinned.flags.version; got != installedVersion {
		t.Fatalf("bootstrap's inner configure would install %s, want the installed %s (the newest is %s)", got, installedVersion, newestVersion)
	}
	if want := (release.ChartRef{Repo: testChartRepo, Version: installedVersion}); len(src.refs) != 1 || src.refs[0] != want {
		t.Fatalf("the chart source was asked for %+v, want one load of the installed release %+v", src.refs, want)
	}
	// The release is read before the chart: its pins are what the platform and
	// the k0s decision below are made from.
	if got, want := order.got(), "release pins chart"; got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

func TestBootstrapRefusesAChartVersionThatWouldMoveTheRelease(t *testing.T) {
	src := &releasedCharts{newest: newestVersion}
	charts := &chartRelease{flags: bootstrapChartFlags(t, "--chart-repo", testChartRepo, "--chart-version", newestVersion), source: src}
	order := &applyOrder{}
	state := release.ReleaseState{Exists: true, ChartVersion: installedVersion, Revision: 4, Status: "deployed"}

	_, err := runBootstrapChartPlan(t, charts, order, state)
	if err == nil {
		t.Fatal("a --chart-version that moves the release was accepted")
	}
	if got, want := err.Error(), "bootstrap keeps the installed release (0.6.0): box update moves it to 0.7.3"; got != want {
		t.Fatalf("refusal = %q, want %q", got, want)
	}
	if got, want := order.got(), "release"; got != want {
		t.Fatalf("calls = %q, want only %q", got, want)
	}
	if len(src.refs) != 0 {
		t.Fatalf("the chart was loaded before the refusal: %+v", src.refs)
	}
}

func TestBootstrapWithNoReleaseAsksForTheNewest(t *testing.T) {
	src := &releasedCharts{newest: newestVersion}
	charts := &chartRelease{flags: bootstrapChartFlags(t, "--chart-repo", testChartRepo), source: src}
	order := &applyOrder{}

	pinned, err := runBootstrapChartPlan(t, charts, order, release.ReleaseState{})
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if got := *pinned.flags.version; got != "" {
		t.Fatalf("bootstrap pinned the chart to %q, want the newest", got)
	}
	if want := (release.ChartRef{Repo: testChartRepo}); len(src.refs) != 1 || src.refs[0] != want {
		t.Fatalf("the chart source was asked for %+v, want the newest %+v", src.refs, want)
	}
}

func TestAReleaseThatCannotBeReadIsNotNoRelease(t *testing.T) {
	for _, cmd := range []string{configureCmd, migrateCmd + " " + migrateApplyCmd} {
		t.Run(cmd, func(t *testing.T) {
			src := &releasedCharts{newest: newestVersion}
			charts := &chartRelease{flags: initChartFlags(t, "--chart-repo", testChartRepo), source: src}
			order := &applyOrder{}

			_, err := runChartPlan(t, cmd, charts, order, release.ReleaseState{}, context.DeadlineExceeded)
			if err == nil {
				t.Fatalf("%s treated an unreadable release as nothing installed", cmd)
			}
			if !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
				t.Fatalf("refusal = %q, want the read's own error", err)
			}
			if got, want := order.got(), "release"; got != want {
				t.Fatalf("calls = %q, want only %q", got, want)
			}
			if len(src.refs) != 0 {
				t.Fatalf("the chart was loaded after a read that failed: %+v", src.refs)
			}
		})
	}
}

// A failed first install has no revision to keep: chart-loading commands read it
// as no release so setup still rewrites the grant before apply's own refusal names
// the command that clears it. Other read errors stay errors.
func TestAnUndeployedReleaseLeavesNoReleaseToKeep(t *testing.T) {
	failed := func(context.Context) (release.ReleaseState, error) {
		return release.ReleaseState{}, say.Subject{
			Name:    release.ReleaseName,
			Facts:   []string{"revision 1", "failed"},
			Why:     "there is no earlier revision to roll back to",
			Command: "helm uninstall s5n -n testbox && box apply",
			Err:     context.DeadlineExceeded,
		}
	}
	read := noUndeployedRelease(failed)
	state, err := read(context.Background())
	if err != nil || state.Exists {
		t.Fatalf("read = %+v, %v; want no deployed release and no error", state, err)
	}
	if _, err := noUndeployedRelease(func(context.Context) (release.ReleaseState, error) {
		return release.ReleaseState{}, context.DeadlineExceeded
	})(context.Background()); err == nil {
		t.Fatal("a plain read error was swallowed")
	}
	rollback := say.Subject{
		Name:    release.ReleaseName,
		Facts:   []string{"revision 2", "failed"},
		Why:     "roll back to revision 1, then apply again",
		Command: "helm rollback s5n 1 -n testbox --server-side=false && box apply",
		Err:     context.DeadlineExceeded,
	}
	if _, err := noUndeployedRelease(func(context.Context) (release.ReleaseState, error) {
		return release.ReleaseState{}, rollback
	})(context.Background()); err == nil {
		t.Fatal("a failed upgrade with a good revision to roll back to was treated as no release")
	}
	src := &releasedCharts{newest: newestVersion}
	charts := &chartRelease{flags: initChartFlags(t, "--chart-repo", testChartRepo), source: src}
	order := &applyOrder{}
	if err := keepInstalled(context.Background(), configureCmd, charts.flags, read); err != nil {
		t.Fatalf("configure over an undeployed release: %v", err)
	}
	order.add("chart")
	chart, err := charts.load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if chart.Version != newestVersion {
		t.Fatalf("configure loaded %s, want the newest %s", chart.Version, newestVersion)
	}
	if got, want := order.got(), "chart"; got != want {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

// TestAHostWithNoBoxHasNoReleaseToKeep is the two cases configure reaches with no
// cluster at all: a host it never ran on (no grant), and a host box was not
// bootstrapped on (a grant, no kubeconfig). Both write their files and apply the
// newest, which is what configure did before it asked the cluster anything.
func TestAHostWithNoBoxHasNoReleaseToKeep(t *testing.T) {
	t.Setenv("KUBECONFIG", "")
	dir := t.TempDir()
	cluster := filepath.Join(dir, "cluster.yaml")
	values := filepath.Join(dir, "values.yaml")

	read, err := thisBoxRelease("", cluster, filepath.Join(dir, "root.yaml"), values)
	if err != nil {
		t.Fatalf("a host with no grant: %v", err)
	}
	if read != nil {
		t.Fatal("a host with no grant was asked for a release")
	}

	grant := filepath.Join(dir, "root.yaml")
	if err := os.WriteFile(grant, []byte("namespace: seedbox\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	read, err = thisBoxRelease("", cluster, grant, values)
	if err != nil {
		t.Fatalf("a host with no kubeconfig: %v", err)
	}
	if read != nil {
		t.Fatal("a host with no kubeconfig was asked for a release")
	}
}

func TestChartVersionHelpIsTheCommands(t *testing.T) {
	cases := []struct {
		name string
		add  func(*flag.FlagSet)
		want string
	}{
		{"bootstrap", func(fs *flag.FlagSet) { addInitFlags(fs, chartVersionBootstraps) }, chartVersionBootstraps},
		{"configure", func(fs *flag.FlagSet) { addInitFlags(fs, chartVersionApplies) }, chartVersionApplies},
		{"update", func(fs *flag.FlagSet) { addUpdateFlags(fs) }, chartVersionInstalls},
		{"apply", func(fs *flag.FlagSet) { addApplyFlags(fs) }, chartVersionApplies},
		{"rollback", func(fs *flag.FlagSet) { addRollbackFlags(fs) }, "not used: a rollback applies the release that is installed"},
	}
	if chartVersionInstalls != "the chart release to install (default: the newest this box supports)" {
		t.Fatalf("the install wording changed: %q", chartVersionInstalls)
	}
	if chartVersionBootstraps != "the chart release to install (default: the installed one, else the newest this box supports)" {
		t.Fatalf("bootstrap's wording changed: %q", chartVersionBootstraps)
	}
	if chartVersionApplies != "the chart release to apply (default: the installed one, else the newest this box supports)" {
		t.Fatalf("the apply wording changed: %q", chartVersionApplies)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet(tc.name, flag.ContinueOnError)
			tc.add(fs)
			f := fs.Lookup("chart-version")
			if f == nil {
				t.Fatal("--chart-version is not registered")
			}
			if f.Usage != tc.want {
				t.Fatalf("%s --chart-version help = %q, want %q", tc.name, f.Usage, tc.want)
			}
			var b strings.Builder
			fs.SetOutput(&b)
			fs.PrintDefaults()
			if !strings.Contains(b.String(), tc.want) {
				t.Fatalf("%s --help does not print %q:\n%s", tc.name, tc.want, b.String())
			}
		})
	}
}

func TestUpdateAndRollbackStillChooseTheirOwnRelease(t *testing.T) {
	var updateF *updateFlags
	parse(t, "update", func(fs *flag.FlagSet) { updateF = addUpdateFlags(fs) }, "--chart-version", "0.6.0")
	if got := updateF.stepOptions("", &say.Plain{W: io.Discard}, nil, &boxHolds{}).ChartVersion; got != "0.6.0" {
		t.Fatalf("update's --chart-version reached its apply as %q, want 0.6.0", got)
	}

	var rollbackF *rollbackFlags
	parse(t, "rollback", func(fs *flag.FlagSet) { rollbackF = addRollbackFlags(fs) }, "--chart-version", "0.6.0")
	if got := rollbackF.options("sonarr").Apply.ChartVersion; got != "0.6.0" {
		t.Fatalf("rollback's --chart-version reached its apply as %q: the installed release it writes is internal/update's", got)
	}
}
