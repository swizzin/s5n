// Command box is the host CLI: bootstrap decides the cluster and installs the
// platform layer, then runs init; init asks a seedbox's questions, writes its
// two files and hands over to apply, whose diff and confirm are the review;
// apply installs or upgrades the seedbox through the Helm SDK. Init writes
// root's own seedbox: there is no `box adduser` yet.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/term"

	"github.com/swizzin/s5n/internal/authelia"
	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/hostapparmor"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/login"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/selfupdate"
	"github.com/swizzin/s5n/internal/settingsdirs"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/tui"
)

// The operator-visible AppArmor lines, shared by configure, apply and update.
const (
	appArmorExternalWarning   = "AppArmor: box doesn't manage this cluster's runtime, so a host profile such as Transmission's can deny an app its config. Confine the cluster's containerd and runc, or run s5n on a k0s that box installs."
	appArmorStaleWarning      = "AppArmor: the s5n-runtime profile isn't in place. Run `sudo box update` to install it; update restarts k0s and recreates the apps."
	appArmorConfiguredWarning = "AppArmor: installed the s5n-runtime profile. k0s keeps its old profile until it restarts. Run `sudo box update` to restart it and recreate the apps."
	appArmorGrantWarning      = "AppArmor: this host cannot load the profile the grant names, so the pods will fail. Run `sudo box update` to turn AppArmor off and recreate the apps."
)

// appArmorOffRow is update's one plain row when the host's AppArmor answer flips
// from true to false.
func appArmorOffRow() say.Row {
	return appArmorRow("pods will run without the runtime's default profile", "to turn it back on, install apparmor, restart the server and run `sudo box update`")
}

// appArmorRestartRow says why the answer stays off after apparmor is installed.
func appArmorRestartRow() say.Row {
	return appArmorRow("apparmor is installed, but the cluster started without it", "restart the server, then run `sudo box update` to turn it on")
}

func appArmorRow(facts ...string) say.Row {
	return say.Row{Mark: say.MarkNote, Name: "AppArmor", State: "off", Facts: facts}
}

// hostAppArmorRoot is the filesystem root AppArmor host reads use; a test points
// it at a temporary root instead of the host.
var hostAppArmorRoot = ""

// hostAppArmorBooted is when the host at that root booted.
var hostAppArmorBooted = hostBooted

// hostAppArmorEnsure installs the runtime profile and k0s drop-in; a test
// replaces it to watch configure's call.
var hostAppArmorEnsure = hostapparmor.Ensure

// hostAppArmorAnswer is the grant's global.appArmor answer for this host: AppArmor
// is enforced and these are not a test node's paths.
func hostAppArmorAnswer(pathsInNode bool) bool {
	return !pathsInNode && hostapparmor.Enabled(hostAppArmorRoot)
}

// appArmorAnswerFrom is the answer to write over the grant's current one. An off
// answer turns on only once containerd supports it: a parser installed after
// containerd started would leave every pod refused.
func appArmorAnswerFrom(before, pathsInNode bool) (answer, needsRestart bool) {
	answer = hostAppArmorAnswer(pathsInNode)
	if answer && !before && hostapparmor.RuntimeMissedParser(hostAppArmorRoot, hostAppArmorBooted()) {
		return false, true
	}
	return answer, false
}

// setupAppArmorAnswer is appArmorAnswerFrom over the grant on disk; a grant that
// is missing or cannot be read has no answer to keep.
func setupAppArmorAnswer(grantPath, valuesPath string, pathsInNode bool) bool {
	before := false
	if sb, err := seedbox.Load(grantPath, valuesPath); err == nil {
		before = grantAppArmor(sb)
	}
	answer, _ := appArmorAnswerFrom(before, pathsInNode)
	return answer
}

// grantAppArmor reads the grant's global.appArmor answer; a missing or non-bool
// value is false.
func grantAppArmor(sb *seedbox.Seedbox) bool {
	global, _ := sb.Grant.Map()["global"].(map[string]any)
	on, _ := global["appArmor"].(bool)
	return on
}

// warnExternalAppArmor prints the external-cluster warning when the host
// restricts unprivileged unconfined tasks and box does not own the runtime.
func warnExternalAppArmor(recordPath string, pathsInNode bool, out say.Reporter) error {
	rec, err := bootstrap.FilesystemRecords{Path: recordPath}.Load()
	if err != nil {
		return fmt.Errorf("read cluster record: %w", err)
	}
	warnExternalAppArmorRecord(rec, pathsInNode, out)
	return nil
}

func warnExternalAppArmorRecord(rec *bootstrap.Record, pathsInNode bool, out say.Reporter) {
	if pathsInNode || rec == nil || rec.Source != bootstrap.SourceExternal {
		return
	}
	if hostapparmor.KernelEnabled(hostAppArmorRoot) && hostapparmor.Restricted(hostAppArmorRoot) {
		out.Warn(appArmorExternalWarning)
	}
}

// warnApplyAppArmor prints apply's one warning line, if any: the external notice,
// or the managed stale notice when the profile, drop-in or grant answer is missing.
// It only reads host state and writes nothing.
func warnApplyAppArmor(recordPath string, pathsInNode bool, sb *seedbox.Seedbox, out say.Reporter) error {
	if pathsInNode {
		return nil
	}
	rec, err := bootstrap.FilesystemRecords{Path: recordPath}.Load()
	if err != nil {
		return fmt.Errorf("read cluster record: %w", err)
	}
	if rec == nil {
		return nil
	}
	if grantAppArmor(sb) && !hostAppArmorAnswer(pathsInNode) {
		out.Warn(appArmorGrantWarning)
		return nil
	}
	switch rec.Source {
	case bootstrap.SourceExternal:
		if hostapparmor.KernelEnabled(hostAppArmorRoot) && hostapparmor.Restricted(hostAppArmorRoot) {
			out.Warn(appArmorExternalWarning)
		}
	case bootstrap.SourceK0sManaged:
		state := hostapparmor.Probe(hostAppArmorRoot)
		if state.Enabled && state.Restricted && (!grantAppArmor(sb) || !hostapparmor.Loaded(hostAppArmorRoot) || !hostapparmor.DropInPresent(hostAppArmorRoot)) {
			out.Warn(appArmorStaleWarning)
		}
	}
	return nil
}

// configureHostAppArmorRetired reports whether the k0s this host runs already
// manages containerd's AppArmor profile, as update's converge and bootstrap do.
var configureHostAppArmorRetired = func(ctx context.Context) bool {
	if version, err := bootstrap.K0sRunningVersion(ctx); err == nil && bootstrap.K0sManagesAppArmor(version) {
		return true
	}
	return bootstrap.K0sAdvertisesAppArmorManagement(ctx, bootstrap.K0sBinaryPath)
}

// ensureConfigureAppArmor installs the runtime profile and drop-in during
// configure on a restricted k0s-managed host, as root and outside a test node.
// A k0s that manages AppArmor itself keeps its own profile and daemon label.
func ensureConfigureAppArmor(ctx context.Context, recordPath string, pathsInNode bool, out say.Reporter) error {
	if pathsInNode || geteuid() != 0 {
		return nil
	}
	rec, err := bootstrap.FilesystemRecords{Path: recordPath}.Load()
	if err != nil {
		return fmt.Errorf("read cluster record: %w", err)
	}
	if rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return nil
	}
	if configureHostAppArmorRetired(ctx) {
		return nil
	}
	wasEnabled := hostapparmor.Enabled(hostAppArmorRoot)
	changed, err := hostAppArmorEnsure(ctx, hostapparmor.Options{Root: hostAppArmorRoot})
	if err != nil {
		return fmt.Errorf("install the AppArmor runtime profile: %w", err)
	}
	if changed && wasEnabled {
		out.Warn(appArmorConfiguredWarning)
	}
	return nil
}

// isTerminal is the check a dialog needs: /dev/null is a character device, and
// a form on it waits for keys nobody can press.
func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}

// terminalWidth is the drawing width; zero means the narrowest, which is safe.
func terminalWidth(f *os.File) int {
	w, _, err := term.GetSize(int(f.Fd()))
	if err != nil || w <= 0 {
		return 0
	}
	return w
}

// version is the release box was built from (-X main.version); "dev" cannot be
// compared with min-box, so box says it skips that check.
var version = "dev"

// packaged names the package manager (-X main.packaged); a packaged box never
// replaces its own binary, because the manager owns it and would undo that.
var packaged string

// chartReleases is the release page a chart's signature is published on;
// --chart-releases moves it, which is how the e2e verifies the chart it pushes itself.
var chartReleases string

// hostGuardPlanOnly is the e2e's switch: the guard is detected, checked and
// planned, and no netlink socket is opened. Taken out of argv for every command,
// so a call that would reach bootstrap cannot fail on it.
var hostGuardPlanOnly bool

// guardStateFile is --guard-state: where a host that cannot filter packets is
// recorded on another host. A dev switch, taken out of argv for every command.
var guardStateFile string

func main() {
	// A signal cancels the step in flight, instead of killing box between a
	// volume and its claim.
	ctx, stop := signalContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer closeLog()
	if len(os.Args) < 2 {
		usage()
	}
	// --version and -v mean the same as `box version`, not a usage screen.
	if versionFlag(os.Args[1]) {
		fmt.Println(version)
		return
	}
	// `box help <command>` is `box <command> -h`; `box help`, -h and --help are the list.
	if isHelpCommand(os.Args[1]) {
		if len(os.Args) < 3 {
			fmt.Print(topUsage)
			return
		}
		os.Args = append([]string{os.Args[0]}, append(os.Args[2:], "-h")...)
	}
	atStart()
	// Every command that pulls a chart reads its signature from this page, so the switch
	// is taken here rather than in each of them.
	page, args, err := takeDevFlag(os.Args[2:], "chart-releases")
	if err != nil {
		fatal(err, 2)
	}
	chartReleases = page
	state, args, err := takeDevFlag(args, "guard-state")
	if err != nil {
		fatal(err, 2)
	}
	guardStateFile = state
	planOnly, args, err := takeGuardPlanOnly(args)
	if err != nil {
		fatal(err, 2)
	}
	hostGuardPlanOnly = planOnly
	// The commands that write hold the lock until the process ends; a busy one says
	// which command has it and stops. A timer's wake exits 0: the next one retries.
	lock, busy, code, err := takeCommandLock(ctx, os.Args[1], args)
	if err != nil {
		fatal(err, 1)
	}
	if busy != "" {
		// A line in the gutter like every other: a mark, then the fact.
		mark := say.MarkNote
		if code != 0 {
			mark = say.MarkNeeds
		}
		errOut().Rows([]say.Row{{Mark: mark, Facts: []string{busy}}})
		os.Exit(code)
	}
	heldLock = lock
	if heldLock != nil {
		// A command that returns normally (help does) releases here; os.Exit
		// leaves the descriptor to the kernel, which is the same thing.
		defer heldLock.Close()
	}
	switch os.Args[1] {
	case "bootstrap":
		runBootstrap(ctx, args)
	// init is configure's first name, kept so a script that calls it still runs.
	case configureCmd, "init":
		runConfigure(ctx, args)
	case "apply":
		runApply(ctx, args)
	case "update":
		runUpdate(ctx, args)
	case "status":
		runStatus(ctx, args)
	case logsCmd:
		runLogs(ctx, args)
	case "rollback":
		runRollback(ctx, args)
	case pinCommand:
		runPin(ctx, args)
	case unpinCommand:
		runUnpin(ctx, args)
	case presetCommand:
		runPreset(ctx, args)
	case shellCommand:
		runShell(ctx, args)
	case installCmd:
		runAppCommand(ctx, installCmd, args, true)
	case removeCmd:
		runAppCommand(ctx, removeCmd, args, false)
	case allowCmd:
		runAllowCommand(ctx, allowCmd, args, true)
	case disallowCmd:
		runAllowCommand(ctx, disallowCmd, args, false)
	case migrateCmd:
		runMigrate(ctx, args)
	case enableIPv6Cmd:
		runEnableIPv6(ctx, args)
	case "host-guard":
		runHostGuard(ctx, args)
	default:
		usage()
	}
}

// versionFlag reports whether this invocation asks for the version. All three
// spellings print the same line, so a script cannot get usage out of the one it
// guessed.
func versionFlag(arg string) bool {
	switch arg {
	case "version", "--version", "-v":
		return true
	}
	return false
}

// closeLog finishes the transcript; a failing command already wrote every line.
func closeLog() {
	if runLog != nil {
		_ = runLog.Close()
	}
}

// signalContext cancels on the first signal and stops handling it, so a second
// Ctrl-C terminates box, as it should when the first looked stuck.
func signalContext(parent context.Context, signals ...os.Signal) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(parent, signals...)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

// usage is a bad or missing command: the list, on stderr.
func usage() {
	if len(os.Args) > 1 {
		usageError(fmt.Errorf("no command %q", os.Args[1]), topUsage)
	}
	fmt.Fprint(os.Stderr, topUsage)
	os.Exit(2)
}

// chartSource reads a published release; box never loads charts/ from its own
// tree (docs/box.md, "box only uses published charts").
func chartSource(r say.Reporter) release.ChartSource {
	return &release.OCIChart{BoxVersion: version, Say: r, VerifyChart: selfupdate.VerifyChartSignature, ReleasesURL: chartReleases}
}

// terminalSet is read once, so a run cannot be half live and half plain.
func terminalSet(plain bool) tui.Terminal {
	return tui.Terminal{
		Stdin:   isTerminal(os.Stdin),
		Stdout:  isTerminal(os.Stdout),
		TERM:    os.Getenv("TERM"),
		NoColor: os.Getenv("NO_COLOR") != "",
		Plain:   plain,
	}
}

// newOutput picks the renderer: a form-capable terminal gets the live reporter;
// --plain, TERM=dumb or a piped stdout gets the plain transcript.
func newOutput(t tui.Terminal, yes bool, palette string) say.Reporter {
	startLog()
	plan := tui.Decide(t)
	if plan.Mode == tui.ModeHuh {
		r := tui.NewReporter(tui.ReporterOptions{
			Width:   terminalWidth(os.Stdout),
			NoColor: plan.NoColor,
			Yes:     yes,
			Theme:   palette,
			Log:     runLog,
			LogPath: logPath(runLog),
		})
		return r
	}
	// A flow that asks builds its own question: --yes is its policy, not this
	// reporter's.
	return &say.Plain{W: os.Stdout, Err: os.Stderr, Log: runLog, LogPath: logPath(runLog)}
}

// live returns the TUI reporter when the command has one.
func live(r say.Reporter) (*tui.Reporter, bool) {
	tr, ok := r.(*tui.Reporter)
	return tr, ok
}

// setPhase names the section the next question belongs to, without drawing a
// header: a confirm or a setup page headed for the section before it names the
// command that is asking.
func setPhase(out say.Reporter, name string) {
	if p, ok := out.(interface{ SetPhase(string) }); ok {
		p.SetPhase(name)
	}
}

// asker is the one question both confirmers ask; the flow chooses def.
type asker interface {
	Ask(question string, def bool) (bool, error)
}

// confirmer asks with the live reporter or the plain line prompt. yes is the
// flow's unattended policy. The plain prompt gets a reader only from a real
// terminal: /dev/null is a character device, and an EOF nobody typed would fail.
func confirmer(out say.Reporter, yes bool) asker {
	if tr, ok := live(out); ok {
		tr.SetYes(yes)
		return tr
	}
	p := &say.Plain{W: os.Stdout, Err: os.Stderr, Yes: yes, Log: runLog, LogPath: logPath(runLog)}
	if isTerminal(os.Stdin) {
		p.In = os.Stdin
	}
	return p
}

// answered is the confirm for an apply a flow already asked about: a second form
// would come after the first step had written.
type answered struct{}

func (answered) Ask(string, bool) (bool, error) { return true, nil }

// chartFlags are the two release flags every chart-loading command shares.
type chartFlags struct {
	repo    *string
	version *string
}

// --chart-version means install for bootstrap and update, and apply for apply,
// configure and migrate apply, so one flag set serves all of them and a second
// copy cannot drift.
const (
	// chartVersionInstalls is update's: it is the command that moves a release.
	chartVersionInstalls = "the chart release to install (default: the newest this box supports)"
	// chartVersionBootstraps is bootstrap's: a re-run keeps the installed release.
	chartVersionBootstraps = "the chart release to install (default: the installed one, else the newest this box supports)"
	// chartVersionApplies is apply's, configure's and migrate apply's: the
	// release is the box's to choose.
	chartVersionApplies = "the chart release to apply (default: the installed one, else the newest this box supports)"
)

func addChartFlags(fs *flag.FlagSet, versionUsage string) *chartFlags {
	return &chartFlags{
		repo:    fs.String("chart-repo", release.DefaultChartRepo, "the chart's OCI repository (default: "+release.DefaultChartRepo+")"),
		version: fs.String("chart-version", "", versionUsage),
	}
}

// ref is the reference the chart source is asked for.
func (c *chartFlags) ref() release.ChartRef {
	return release.ChartRef{Repo: *c.repo, Version: *c.version}
}

// load reads the named release; init hands the same value to its apply.
func (c *chartFlags) load(ctx context.Context, src release.ChartSource) (release.Chart, error) {
	return src.Load(ctx, c.ref())
}

// chartRelease is the one release a box command works with, pulled at most
// once: bootstrap's k0s pin, the platform's chart versions, init's questions and
// apply's install must all be one version, never two.
type chartRelease struct {
	flags *chartFlags
	out   say.Reporter
	// source is the registry; nil means chartSource(out).
	source release.ChartSource
	once   sync.Once
	chart  release.Chart
	err    error
}

// load pulls once and remembers the error too.
func (c *chartRelease) load(ctx context.Context) (release.Chart, error) {
	c.once.Do(func() {
		source := c.source
		if source == nil {
			source = chartSource(c.out)
		}
		c.chart, c.err = c.flags.load(ctx, source)
	})
	return c.chart, c.err
}

// pins is that release's platform.yaml.
func (c *chartRelease) pins(ctx context.Context) (release.Versions, error) {
	chart, err := c.load(ctx)
	if err != nil {
		return release.Versions{}, err
	}
	return chart.Pins, nil
}

// bootstrapCharts is bootstrap's one release: the installed one when this host
// has a box, else the newest. Reading it before the chart is loaded is what
// keeps a re-run at the release `box update` left, for the k0s pin, the platform
// and the inner configure.
func bootstrapCharts(ctx context.Context, flags *chartFlags, read releaseReader, out say.Reporter) (*chartRelease, error) {
	if err := keepInstalled(ctx, bootstrapCmd, flags, read); err != nil {
		return nil, err
	}
	return &chartRelease{flags: flags, out: out}, nil
}

func runBootstrap(ctx context.Context, args []string) {
	// --acme-server is a dev switch: taking it out before parsing is what keeps
	// it off --help, which lists every registered flag.
	acmeServer, args, err := takeDevFlag(args, "acme-server")
	if err != nil {
		fatal(err, 2)
	}
	// --unit-dir writes the units and runs no systemctl; a test host sees what
	// bootstrap would install.
	unitDir, args, err := takeDevFlag(args, "unit-dir")
	if err != nil {
		fatal(err, 2)
	}
	// --k0s-release-base serves k0s's assets from somewhere else: the e2e proves the
	// hop's rollback with a fixture it can hash and box can download.
	k0sReleaseBase, args, err := takeDevFlag(args, "k0s-release-base")
	if err != nil {
		fatal(err, 2)
	}
	// init's dev switches come out too: bootstrap runs init in this process, and
	// the DNS override lets a certificate test move a name from no record to a
	// public one.
	dev, args, err := takeInitDevFlags(args)
	if err != nil {
		fatal(err, 2)
	}
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	usageFor(fs, bootstrapHelp)
	dryRun := fs.Bool("dry-run", false, "print what bootstrap would decide; change nothing")
	kubeconfig := fs.String("kubeconfig", "", "use this kubeconfig and no other")
	recordPath := fs.String("record", bootstrap.RecordPath, "the cluster record (default: "+bootstrap.RecordPath+")")
	yes := fs.Bool("yes", false, "ask nothing: the flags answer")
	plain := fs.Bool("plain", false, "ask with plain line prompts, not forms")
	gatewayClass := fs.String("gateway-class", "", "the GatewayClass to use")
	initFlags := addInitFlags(fs, chartVersionBootstraps)
	if err := parseNoArgs(fs, "bootstrap", args); err != nil {
		fatal(err, 2)
	}

	initFlags.takeDev(dev)
	// Hand init the record path, so root's config beside it is read and asked.
	initFlags.recordPath = *recordPath
	initFlags.command = "bootstrap"

	palette := startupTheme(*initFlags.valuesPath)
	term := terminalSet(*plain)
	out := newOutput(term, *yes, palette)
	defer out.Close()
	// Parse root's config before any probe: a bad key stops the run naming file,
	// line and key. Missing is the defaults; a dry run reports it too.
	if _, _, err := hostconf.Load(hostconf.Path(*recordPath)); err != nil {
		out.Error(err)
		os.Exit(1)
	}

	// One release for k0s, the platform and root's seedbox: the installed one on a
	// re-run, so bootstrap never moves what only `box update` may move.
	read, err := thisBoxRelease(*kubeconfig, *recordPath, *initFlags.grantPath, *initFlags.valuesPath)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	charts, err := bootstrapCharts(ctx, initFlags.chart, read, out)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	initFlags.charts = charts

	var records bootstrap.RecordStore = bootstrap.FilesystemRecords{Path: *recordPath}
	if *dryRun {
		records = bootstrap.ReadOnlyRecords{Inner: records}
	}

	// Choosing a GatewayClass needs a terminal; --yes or a dry run leaves it and
	// the decision names the setting.
	var chooser bootstrap.ClassChooser
	if !*dryRun && !*yes && isTerminal(os.Stdin) {
		chooser = classChooser{prompt: newPrompt(out, term, palette)}
	}

	// A dry run uses an installer that only says what it would do.
	var install bootstrap.Installer = bootstrap.K0sInstaller{Say: out, ReleaseBase: k0sReleaseBase}
	if *dryRun {
		install = bootstrap.DryRunInstaller{Say: out}
	}

	// The header comes before the first probe.
	out.Phase("cluster")

	d := &bootstrap.Decision{
		Source: bootstrap.FilesystemSource{},
		Pins:   charts.pins,
		NewProber: func(kc []byte) (bootstrap.Prober, error) {
			return bootstrap.NewHTTPProber(kc, *dryRun)
		},
		Host:    bootstrap.LinuxHost{},
		Records: records,
		Install: install,
		Prompt:  chooser,
	}

	// A fresh, unattended install checks the data path before the cluster: a path
	// the apps cannot write refuses now, not after k0s and the release exist.
	preflight := bootstrapPreflight(*yes, *dryRun, isTerminal(os.Stdin), initFlags.pathsInNode, initFlags.given("data-path"), *initFlags.grantPath, setup.Options{
		GrantPath: *initFlags.grantPath,
		DataPath:  *initFlags.dataPath,
		PUID:      *initFlags.puid,
		PGID:      *initFlags.pgid,
		PUIDSet:   initFlags.given("puid"),
		PGIDSet:   initFlags.given("pgid"),
		Command:   "bootstrap",
	}, out)
	res, err := preflightThenBootstrap(preflight, func() (bootstrap.Result, error) {
		return d.Bootstrap(ctx, bootstrap.Options{
			Kubeconfig:    *kubeconfig,
			KubeconfigEnv: os.Getenv("KUBECONFIG"),
			Platform:      bootstrap.DefaultPlatform(),
			GatewayClass:  *gatewayClass,
			DryRun:        *dryRun,
		})
	})
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	bootstrap.ReportResult(res, out)
	switch res.Action {
	case bootstrap.ActionStop:
		os.Exit(1)
	case bootstrap.ActionInstall:
		// A fresh k0s host now has a cluster: fall through to platform and init.
	}
	if *dryRun {
		// The platform's plan is read from the cluster, so a dry run says what it
		// decided and where it stops rather than ending in silence.
		out.Rows([]say.Row{dryRunRow()})
		return
	}

	// The platform's versions are the same release's pins, already loaded.
	chart, err := charts.load(ctx)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}

	// The guard's inputs are read before the plan: the answer root's file holds,
	// the answer this run decides, or the one question left, and the uids the host
	// itself runs.
	guard := guardRun{
		state:    guardState(*recordPath, *yes, hostGuardPlanOnly, res.Action),
		record:   *recordPath,
		unitDir:  unitDir,
		planOnly: hostGuardPlanOnly,
	}
	// A guided fresh install asks once for the platform and seedbox together
	// (bootstrap_one.go), installing both in that order.
	one := guidedFresh(*yes, isTerminal(os.Stdin), res.Platform)
	wroteBoxConf := false
	guardAnswered := false
	if one {
		// One confirmer for both of this run's questions, which read the same
		// terminal: the guard's if a host box did not install needs one, then the
		// one that installs both halves.
		ask := confirmer(out, false)
		pd := platformDecision(res.Kubeconfig, res.Gateway.Class, acmeServer, chart.Pins, res.Firewall, ask, true, &guard, out)
		plan, err := pd.PlanFor(ctx, res.Platform)
		if err != nil {
			out.Error(err)
			os.Exit(1)
		}
		out.Phase("platform")
		platform.PrintPlan(out, plan)
		// Write root's config before init asks for its notice address; a cancel
		// takes it back below. The guard's answer is written into it.
		if wroteBoxConf, err = hostconf.Ensure(hostconf.Path(*recordPath)); err != nil {
			out.Error(err)
			os.Exit(1)
		}
		oneQ := &oneQuestion{
			ask: ask,
			guard: func(ctx context.Context) error {
				asked, err := pd.AskGuard(&plan)
				guardAnswered = asked
				return err
			},
			platform: func(ctx context.Context) error {
				pres, err := pd.ApplyPlan(ctx, plan)
				if err != nil {
					return err
				}
				afterPlatform(ctx, pres, guard, out)
				return nil
			},
			out: out,
		}
		initFlags.beforeWrite = oneQ.beforeWrite
		// The release was in the agreed plan: the inner apply asks no second time.
		initFlags.confirmed = true
	} else {
		// Write root's config before the platform asks about the guard: a fresh
		// host's answer is recorded in it, and an existing file is root's, never
		// rewritten.
		if wroteBoxConf, err = hostconf.Ensure(hostconf.Path(*recordPath)); err != nil {
			out.Error(err)
			os.Exit(1)
		}
		out.Phase("platform")
		conv := converge{
			record:     *recordPath,
			unitDir:    unitDir,
			pins:       chart.Pins,
			acme:       acmeServer,
			grantPath:  *initFlags.grantPath,
			valuesPath: *initFlags.valuesPath,
			out:        out,
			confirm:    confirmer(out, *yes || !isTerminal(os.Stdin)),
			guard:      &guard,
			cluster:    func(context.Context) (bootstrap.Result, error) { return res, nil },
		}
		if err := conv.run(ctx); err != nil {
			if errors.Is(err, platform.ErrCancelled) {
				os.Exit(1)
			}
			out.Error(err)
			os.Exit(1)
		}
	}
	if wroteBoxConf {
		// The file, and what a person would otherwise have to guess it holds.
		out.Rows([]say.Row{boxConfigRow(hostconf.Path(*recordPath))})
		out.Detail("wrote " + hostconf.Path(*recordPath))
	}

	// init runs here over the same cluster and flags, and stays runnable alone.
	if err := initFlags.run(ctx, res.Kubeconfig, *yes, *plain, out); err != nil {
		// A declined question stops before init writes, so take back the early
		// root's config. An answer about the guard is root's to keep, and the file
		// is where it lives, so a file holding one stays.
		if one && !guardAnswered && errors.Is(err, setup.ErrCancelled) {
			dropBoxConf(hostconf.Path(*recordPath), wroteBoxConf)
		}
		if errors.Is(err, release.ErrCancelled) || errors.Is(err, setup.ErrCancelled) {
			os.Exit(1)
		}
		out.Error(err)
		os.Exit(1)
	}

	// The last block: the guard this run left on and the timer it scheduled, as one
	// table so their columns line up, then what a person still has to do.
	block, finish := finalRows(ctx, defaultTimerHost(unitDir), *recordPath, *initFlags.grantPath, *initFlags.valuesPath, initFlags.followUps, out)
	if len(block) > 0 {
		out.Rows(block)
	}
	out.ToFinish(finish)
}

// finalRows is the run's last screen: the host guard and the update timer as one
// block (one name column), and the things a person still has to do, each with the
// command that clears it.
func finalRows(ctx context.Context, host timerHost, record, grant, values string, followUps []say.Row, out say.Reporter) (block, finish []say.Row) {
	if rows, ok := guardSummary(hostconf.Path(record), guardStatePath()); ok {
		block = append(block, rows...)
	}
	timer, missed := host.schedule(ctx, record, grant, values, out)
	block = append(block, timer...)
	return block, append(followUps, missed...)
}

// platformDecision is one run's platform half: a guided fresh install builds it
// before its plan, since the guard's question is asked there. holdPlan means the
// caller showed the plan in its own confirm -- a migration asks once for platform
// and apps -- so this package stays quiet and the caller places the heading. A nil
// guard plans no guard step: update's is its own, after the platform.
func platformDecision(kubeconfig, gatewayClass, acmeServer string, pins release.Versions, firewall bootstrap.FirewallState, confirm platform.Confirmer, holdPlan bool, guard *guardRun, out say.Reporter) *platform.Decision {
	d := &platform.Decision{
		GatewayClass: gatewayClass,
		ACMEServer:   acmeServer,
		Pins:         pins,
		Open:         func() (platform.Cluster, error) { return platform.NewCluster(kubeconfig) },
		Releases:     platform.NewHelm(kubeconfig),
		// The probe is built only after the confirm, when the Gateway exists.
		Probe:   func() (platform.GatewayProbe, error) { return platform.NewGatewayProbe(kubeconfig) },
		Confirm: confirm,
		Say:     out,
		// The root's Secret is read on every run; its key is replaced when it is not
		// the P-384 one a current box writes.
		Root: &platform.RootKey{
			Open: func() (platform.RootKeyCluster, error) { return platform.NewCluster(kubeconfig) },
			Say:  out,
		},
		// The packet filter is bootstrap's host finding, not a cluster object.
		Firewall:       firewall,
		HostFirewall:   bootstrap.Firewalld{},
		CallerConfirms: holdPlan,
	}
	if guard != nil {
		// The guard reads the cluster it protects, and writes the host with the same
		// record bootstrap wrote.
		d.Guard = guard.state
		d.GuardReads = func() (platform.GuardCluster, error) { return platform.NewGuardCluster(kubeconfig) }
		d.HostGuard = guard.host()
	}
	return d
}

// afterPlatform puts the guard's boot unit where this host reads it, for the answer
// the layer ran under.
func afterPlatform(ctx context.Context, res platform.Result, guard guardRun, out say.Reporter) {
	if res.Guard == nil {
		return
	}
	installGuard(ctx, *res.Guard, guard.unitDir, guard.record, guard.planOnly, out)
}

// dropBoxConf removes root's config a cancelled guided install wrote early.
func dropBoxConf(path string, wrote bool) {
	if !wrote {
		return
	}
	// Best effort: the run is already stopping.
	_ = os.Remove(path) //nolint:forbidigo // box's own file: /etc/s5n is root's 0755, or root's --record
}

// boxValues reads cluster-derived values. gatewayFrom follows the Gateway's own
// address to the Service holding it, so the namespace is a fact, never a guess
// at envoy-gateway-system. authBypass is the pod network minus this host's own
// source.
func boxValues(kubeconfig string) func(context.Context, release.Chart, func(string)) (map[string]any, error) {
	return func(ctx context.Context, _ release.Chart, warn func(string)) (map[string]any, error) {
		peers, err := platform.GatewayFrom(ctx, kubeconfig)
		if err != nil {
			return nil, fmt.Errorf("networkPolicy.gatewayFrom: %w", err)
		}
		return derivedValues(peers, func() ([]string, error) {
			return platform.QbtBypass(ctx, kubeconfig)
		}, warn)
	}
}

// derivedValues builds the overlay box adds after both files: the peers are the
// Gateway's, and the login-skip list is the pod network minus the host's own
// address. A cluster whose Nodes name no pod network keeps the chart's default,
// every private range, and warn says so.
func derivedValues(peers []any, authBypass func() ([]string, error), warn func(string)) (map[string]any, error) {
	values := map[string]any{"networkPolicy": map[string]any{"gatewayFrom": peers}}
	list, err := authBypass()
	if err != nil {
		return nil, fmt.Errorf("apps.qbittorrent.authBypass: %w", err)
	}
	if len(list) == 0 {
		warn("qBittorrent skips its login for every private address, this host's included: the Nodes name no pod network, so box cannot narrow it")
	}
	// The key is written even empty, so a release whose schema predates it refuses.
	out := make([]any, len(list))
	for i, subnet := range list {
		out[i] = subnet
	}
	values["apps"] = map[string]any{"qbittorrent": map[string]any{"authBypass": out}}
	return values, nil
}

// classChooser asks bootstrap's class question with init's dialog.
type classChooser struct {
	prompt setup.Prompter
}

func (c classChooser) ChooseGatewayClass(classes []bootstrap.GatewayClass) (string, error) {
	options := make([]setup.Option, 0, len(classes))
	for _, class := range classes {
		options = append(options, setup.Option{
			Value: class.Name,
			Label: class.Name,
			Help:  class.ControllerName,
		})
	}
	return c.prompt.Select(setup.Select{
		Key:     "platform.gateway.className",
		Prompt:  "which GatewayClass?",
		Options: options,
	})
}

// newPrompt is huh on a form-capable terminal, the line prompt otherwise.
// dryRunRow says where a dry run stops: both plans it cannot make are read from the
// cluster, which a dry run does not write.
func dryRunRow() say.Row {
	return say.Row{Mark: say.MarkNote, Name: "dry run",
		Facts: []string{"the cluster is decided: the platform and the seedbox are planned against one, so this run stops here"}}
}

// boxConfigRow is the one row for root's file when this run made it: where it is,
// and what a person would otherwise have to guess it holds.
func boxConfigRow(path string) say.Row {
	return say.Row{Mark: say.MarkNote, Name: "config", State: "new",
		Facts: []string{path, "the update timer and the notice address"}}
}

// newPrompt is the questions' UI: the reporter's own when it drew this run's
// sections, so the gap before a masthead is counted once and a confirm does not
// repeat its section. A caller with no reporter asks on a UI of its own.
func newPrompt(out say.Reporter, t tui.Terminal, palette string) setup.Prompter {
	plan := tui.Decide(t)
	if plan.Mode == tui.ModeHuh {
		if tr, ok := live(out); ok {
			return tr.Prompter()
		}
		return tui.New(tui.Options{In: os.Stdin, Out: os.Stdout, NoColor: plan.NoColor, Width: terminalWidth(os.Stdout), Theme: palette})
	}
	line := &setup.LinePrompt{In: os.Stdin, Out: os.Stdout}
	// Mask only on a terminal; --set-transient is the unattended form.
	line.Mask = func() (string, error) {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		return string(b), err
	}
	return line
}

// applyFlags are apply's flags, a value so the mapping is testable.
type applyFlags struct {
	chart      *chartFlags
	grantPath  *string
	valuesPath *string
	kubeconfig *string
	// pathsInNode is the dev switch, taken out before parsing.
	pathsInNode bool
	yes         *bool
	// trustNetworkPolicy is --trust-network-policy: registered on apply and migrate
	// apply, and false on every other flow that reaches the same apply.
	trustNetworkPolicy bool
	finishing          bool
}

func addApplyFlags(fs *flag.FlagSet) *applyFlags {
	valuesDefault := ""
	if home, err := os.UserHomeDir(); err == nil {
		valuesDefault = seedbox.ValuesPath(home)
	}
	o := &applyFlags{chart: addChartFlags(fs, chartVersionApplies)}
	o.grantPath = fs.String("grant", seedbox.GrantPath("root"), "the grant file (default: "+seedbox.GrantPath("root")+")")
	o.valuesPath = fs.String("values", valuesDefault, valuesUsage)
	o.kubeconfig = fs.String("kubeconfig", "", "use this kubeconfig and no other")
	o.yes = fs.Bool("yes", false, "apply without asking")
	return o
}

// options is what this invocation hands the Applier; BoxValues is added by the
// caller once it has a kubeconfig.
func (o *applyFlags) options() release.Options {
	ref := o.chart.ref()
	return release.Options{
		ChartRepo:    ref.Repo,
		ChartVersion: ref.Version,
		GrantPath:    *o.grantPath,
		ValuesPath:   *o.valuesPath,
		PathsInNode:  o.pathsInNode,
		Dirs:         settingsdirs.LinuxHost{},
	}
}

func runApply(ctx context.Context, args []string) {
	// --paths-in-node is the e2e's switch, out of --help. See takePathsInNode.
	pathsInNode, args, err := takePathsInNode(args)
	if err != nil {
		fatal(err, 2)
	}
	// --dns-file overrides the resolver the per-host step checks names with; the
	// anchor follows the Certificate, not DNS.
	dnsFile, args, err := takeDevFlag(args, "dns-file")
	if err != nil {
		fatal(err, 2)
	}
	var resolver setup.Resolver = setup.NetResolver{}
	if dnsFile != "" {
		resolver = setup.FileResolver{Path: dnsFile}
	}
	fs := flag.NewFlagSet("apply", flag.ExitOnError)
	usageFor(fs, applyHelp)
	o := addApplyFlags(fs)
	fs.BoolVar(&o.trustNetworkPolicy, "trust-network-policy", false,
		"install even when the cluster cannot be proved to enforce NetworkPolicy")
	// bootstrap's record, so an apply reads the cluster decision it wrote and keeps
	// what it learns about the cluster there. The non-root e2e is why it is a flag.
	recordPath := fs.String("record", bootstrap.RecordPath, "the cluster record (default: "+bootstrap.RecordPath+")")
	if err := parseNoArgs(fs, "apply", args); err != nil {
		fatal(err, 2)
	}
	o.pathsInNode = pathsInNode
	if *o.valuesPath == "" {
		fatal(errors.New("no values file: pass --values"), 2)
	}

	out := newOutput(terminalSet(false), *o.yes, startupTheme(*o.valuesPath))
	defer out.Close()
	res, err := applyRoot(ctx, o, *recordPath, resolver, *o.yes, out, nil)
	if err != nil {
		if errors.Is(err, release.ErrCancelled) {
			os.Exit(1)
		}
		out.Error(portRangeHint(err))
		os.Exit(1)
	}
	if res.Host != "" {
		out.Banner("seedbox ready", res.Host)
	}
	showAppPasswords(out, res)
}

// applyRoot is the one apply over the record's cluster: `box apply`, and the one a
// pin, unpin or rollback finishes its edit with. A caller that already loaded the
// release hands it in, so it is never pulled twice.
func applyRoot(ctx context.Context, o *applyFlags, recordPath string, resolver setup.Resolver, yes bool, out say.Reporter, chart *release.Chart) (release.Result, error) {
	var res release.Result
	// Nothing prints until the Applier's own first step, and everything before it
	// reads: the deployed release, the cluster-derived values, a tag pin's registry
	// answer. On a slow API server that is a screen that says nothing, so the reads
	// are one line, and the transcript gets the line without a row of its own.
	reads := out.Start(say.Op{Label: "checking install"})
	kc, err := resolveKubeconfig(*o.kubeconfig, recordPath)
	if err != nil {
		return res, err
	}
	// Read the installed release before saying what is installed; the apply
	// below loads the files again and is the one place that refuses them.
	sb, err := seedbox.Load(*o.grantPath, *o.valuesPath)
	if err != nil {
		return res, err
	}
	namespace, err := sb.Namespace()
	if err != nil {
		return res, err
	}
	if !o.finishing {
		if err := checkUpdateFinished(ctx, kc, namespace); err != nil {
			return res, err
		}
	}
	opts := o.options()
	defer sayLeftStopped(ctx, kc, namespace, out)
	if opts.RunHooks, err = resumeKilled(ctx, kc, namespace, opts, out); err != nil {
		return res, err
	}
	if chart != nil {
		opts.Chart = chart
	} else {
		installed, err := newHelm(kc, namespace)
		if err != nil {
			return res, err
		}
		if opts, err = applyRelease(ctx, opts, installed.State); err != nil {
			return res, err
		}
	}

	app := &release.Applier{
		Charts:  chartSource(out),
		Confirm: confirmer(out, yes),
		Say:     out,
		Open: func(namespace string) (release.ReleaseClient, error) {
			return newHelm(kc, namespace)
		},
		OpenSecret: func(namespace string) (release.SecretKeys, error) {
			return release.NewSecret(kc, namespace)
		},
		OpenStorage: func(namespace string) (release.StorageClient, error) {
			return release.NewStorage(kc, namespace)
		},
	}

	opts.BoxValues = boxValues(kc)
	// A cluster box did not install is proved to enforce NetworkPolicy once, here:
	// no app is installed behind a policy the CNI ignores.
	opts.NetworkProof = networkPolicyProof(kc, recordPath, o.trustNetworkPolicy, "box apply", out)
	// Per-host TLS writes a listener before the release moves, so no apply
	// leaves an app host unreachable (docs/box.md).
	opts.Hosts = applyHosts{kubeconfig: kc, out: out, resolver: resolver}
	// Render the hold that keeps a rolled-back app on its image.
	holds := newBoxHolds(out)
	opts.Holds = holds.values
	// Render the digest each tag pin follows; a tag alone is never installed.
	pins := newBoxPins(out, release.Registry{})
	opts.Pins = pins.values
	// Copy a pin-moved app before the release, as a step does: `box rollback`
	// restores it, and apply has no automatic rollback.
	opts.Snapshots = applySnapshots(kc)
	// No host-CA step: this run writes no Certificate and must not read
	// cert-manager's namespace. init keeps the anchor right.
	reads.Done("")
	if err := warnApplyAppArmor(recordPath, o.pathsInNode, sb, out); err != nil {
		return res, err
	}
	return applyThenSettle(ctx, playbackSettler{out, recordPath}.wrap(app.Apply), opts, holds, pins)
}

func runConfigure(ctx context.Context, args []string) {
	// configure's dev switches are e2e-only and stripped before parsing.
	dev, args, err := takeInitDevFlags(args)
	if err != nil {
		fatal(err, 2)
	}
	fs := flag.NewFlagSet(configureCmd, flag.ExitOnError)
	usageFor(fs, configureHelp)
	initFlags := addInitFlags(fs, chartVersionApplies)
	initFlags.mounts = &mountFlag{}
	fs.Var(initFlags.mounts, "mount", "a host directory this box serves at /data/<name>, as <name>=<dir> (repeatable); <name>= drops it (default: the grant's mounts)")
	kubeconfig := fs.String("kubeconfig", "", "use this kubeconfig and no other")
	yes := fs.Bool("yes", false, "ask nothing: the flags answer")
	plain := fs.Bool("plain", false, "ask with plain line prompts, not forms")
	if err := parseNoArgs(fs, configureCmd, args); err != nil {
		fatal(err, 2)
	}
	initFlags.takeDev(dev)
	initFlags.recordPath = bootstrap.RecordPath
	initFlags.command = configureCmd
	out := newOutput(terminalSet(*plain), *yes, startupTheme(*initFlags.valuesPath))
	defer out.Close()
	if err := initFlags.run(ctx, *kubeconfig, *yes, *plain, out); err != nil {
		if errors.Is(err, release.ErrCancelled) || errors.Is(err, setup.ErrCancelled) {
			os.Exit(1)
		}
		out.Error(err)
		os.Exit(1)
	}
	out.ToFinish(initFlags.followUps)
}

// mountFlag is --mount <name>=<host directory>, repeatable: an empty directory drops
// the mount, and a run without the flag keeps the grant's.
type mountFlag struct {
	values map[string]string
}

func (m *mountFlag) String() string {
	if m == nil || len(m.values) == 0 {
		return ""
	}
	names := make([]string, 0, len(m.values))
	for name := range m.values {
		names = append(names, name)
	}
	sort.Strings(names)
	pairs := make([]string, 0, len(names))
	for _, name := range names {
		pairs = append(pairs, name+"="+m.values[name])
	}
	return strings.Join(pairs, ",")
}

func (m *mountFlag) Set(v string) error {
	name, path, ok := strings.Cut(v, "=")
	if !ok {
		return errors.New("--mount takes <name>=<host directory>, or <name>= to drop it")
	}
	if err := seedbox.ValidMountName(name); err != nil {
		return fmt.Errorf("--mount %q: %w", name, err)
	}
	if path != "" {
		if !strings.HasPrefix(path, "/") {
			return fmt.Errorf("--mount %s %q: give an absolute path, e.g. /mnt/array/media", name, path)
		}
		path = filepath.Clean(path)
	}
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.values[name] = path
	return nil
}

// given reports whether the flag was passed, so a run without it keeps the grant's
// mounts rather than clearing them.
func (m *mountFlag) given() bool { return m != nil && len(m.values) > 0 }

// runConfigure's copy of the flag's answers, for the run's options.
func (o *initFlags) mountOptions() (map[string]string, bool) {
	if o.mounts == nil {
		return nil, false
	}
	return o.mounts.values, o.mounts.given()
}

// initFlags are init's questions as flags; bootstrap accepts the same ones.
type initFlags struct {
	fs         *flag.FlagSet
	chart      *chartFlags
	grantPath  *string
	valuesPath *string
	namespace  *string
	domain     *string
	dataPath   *string
	configPath *string
	apps       *string
	qbtPreset  string
	loginName  *string
	password   *string
	puid       *int
	pgid       *int
	transient  *transientAnswers
	// dnsFile is the dev resolver override; empty is the system resolver.
	dnsFile string
	// caFile is the dev host-CA source: an ACME certificate has no ca.crt, so
	// the e2e hands box the root it would otherwise read.
	caFile string
	// pathsInNode skips the host checks for a kind node's paths.
	pathsInNode bool
	// adopting is set by migrate apply, so init does not say "nothing runs yet"
	// about a box one step from running.
	adopting bool
	// switchesOn are the apps migrate turns on afterwards, by instance name.
	switchesOn []string
	// sourcePorts are the peer ports a migration read, by values path; nil means
	// none, and configure picks each.
	sourcePorts map[string]int
	// mounts is --mount's answers; bootstrap has no such flag.
	mounts *mountFlag
	// recordPath is bootstrap's record; init has no --record flag, so each
	// caller sets it. Root's config sits beside it.
	recordPath string
	// command is what this flow runs as, for a refusal that names what to run
	// again: bootstrap sets "bootstrap", configure sets its own name.
	command string
	// followUps are what the run leaves a person, each with its command.
	followUps []say.Row
	// charts is bootstrap's already-loaded release, so init asks for no second.
	charts *chartRelease
	// beforeWrite asks about platform and seedbox together; nil asks nothing.
	beforeWrite func(ctx context.Context, a setup.Answers) error
	// confirmed means the flow already asked: the apply takes that answer.
	confirmed bool
}

// addInitFlags is init's questions as flags, under the wording its command gives
// --chart-version: bootstrap installs a release, configure applies the box's.
func addInitFlags(fs *flag.FlagSet, versionUsage string) *initFlags {
	valuesDefault := ""
	if home, err := os.UserHomeDir(); err == nil {
		valuesDefault = seedbox.ValuesPath(home)
	}
	o := &initFlags{fs: fs, chart: addChartFlags(fs, versionUsage)}
	o.grantPath = fs.String("grant", seedbox.GrantPath("root"), "the grant file (default: "+seedbox.GrantPath("root")+")")
	o.valuesPath = fs.String("values", valuesDefault, valuesUsage)
	o.namespace = fs.String("namespace", "", "the seedbox's namespace (default: s5n-<login>, or the grant's)")
	o.domain = fs.String("domain", "", "the box's domain, e.g. box.example.com")
	o.dataPath = fs.String("data-path", "", "where downloads and media live")
	o.configPath = fs.String("config-path", "", "where the apps keep their settings")
	o.apps = fs.String("apps", "", "the apps to install: catalog names, comma-separated, or none")
	// A bad name is refused while the flags are read, before anything is installed.
	fs.Func("qbittorrent-preset", "qBittorrent's preset: "+strings.Join(qbtconf.Presets(), ", ")+" or none; set once (default: 1g on a new box)", func(v string) error {
		o.qbtPreset = v
		return setup.CheckPreset(v)
	})
	o.loginName = fs.String("login", "", "the login's account (default: $SUDO_USER, else you)")
	o.password = fs.String("password-file", "", "read the login's password from a file, or stdin with - (default: ask, or generate one)")
	o.puid = fs.Int("puid", defaultPUID(), "the uid that owns the data path's files, never 0 (default: their current owner, else $SUDO_UID, else yours)")
	o.pgid = fs.Int("pgid", defaultPGID(), "the gid that owns the data path's files, never 0 (default: their current group, else $SUDO_GID, else yours)")
	o.transient = &transientAnswers{}
	fs.Var(o.transient, "set-transient", "an answer kept in no file (repeatable), e.g. secrets.plexClaimToken=claim-xxxx")
	return o
}

// takeDev applies the switches already taken out of argv; none is registered,
// so --help cannot offer a test-node switch.
func (o *initFlags) takeDev(d initDevFlags) {
	o.dnsFile = d.dnsFile
	o.pathsInNode = d.pathsInNode
	o.caFile = d.caFile
}

// given says a flag was set on this run, which --yes runs use to tell a default
// from an answer.
func (o *initFlags) given(name string) bool {
	set := false
	o.fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

// run asks the questions, writes the files and hands over to apply. The
// kubeconfig is bootstrap's decision; apply resolves the record when empty.
func (o *initFlags) run(ctx context.Context, kubeconfig string, yes, plain bool, out say.Reporter) error {
	if *o.valuesPath == "" {
		return errors.New("no values file: pass --values")
	}
	if err := warnExternalAppArmor(o.recordPath, o.pathsInNode, out); err != nil {
		return err
	}
	// Check box's old file locations before the chart or the first question.
	// Read the chart before asking: its catalog is the questions and its values
	// the defaults. The same value goes to the apply, so one release is asked
	// about and installed. An existing box's release is read first: its catalog
	// is what this run asks, and its release is the one it applies.
	source := chartSource(out)
	charts := o.charts
	if charts == nil {
		read, err := thisBoxRelease(kubeconfig, o.recordPath, *o.grantPath, *o.valuesPath)
		if err != nil {
			return err
		}
		if err := keepInstalled(ctx, configureCmd, o.chart, read); err != nil {
			return err
		}
		charts = &chartRelease{flags: o.chart, out: out}
	}
	chart, err := charts.load(ctx)
	if err != nil {
		return err
	}
	cat, err := catalog.Parse(chart.Ref+"/catalog.yaml", chart.Catalog, chart.Values, chart.Schema)
	if err != nil {
		return err
	}
	if chart.Version != "" {
		out.Chart(chart.Name, chart.Version, chart.Ref)
	}

	// huh on a form-capable terminal, the line prompt otherwise. Never huh's
	// accessible mode: it returns an empty secret without a terminal, which
	// would install a box with an empty claim token.
	unattended := yes || !isTerminal(os.Stdin)
	prompt := newPrompt(out, terminalSet(plain), startupTheme(*o.valuesPath))

	set := map[string]bool{}
	o.fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var resolver setup.Resolver = setup.NetResolver{}
	if o.dnsFile != "" {
		resolver = setup.FileResolver{Path: o.dnsFile}
	}
	// applied carries the app passwords this run generated.
	var applied release.Result
	mounts, mountsSet := o.mountOptions()
	d := &setup.Decision{
		Host:     setup.LinuxPathHost{},
		Prompt:   prompt,
		Catalog:  cat,
		Say:      out,
		Resolver: resolver,
		Login:    loginStep(kubeconfig, o.pathsInNode, out, chart),
		// The login defaults to the account that owns the files; this reads the
		// account database and creates nothing.
		UserLookup: osUserName,
		HasLogin:   hasLogin(o.pathsInNode),
		GatewayIP:  gatewayProxyIP(kubeconfig),
		PodCIDRs:   podCIDRs(kubeconfig),
		// --paths-in-node is the kind e2e's switch and a kind node cannot enforce
		// AppArmor: record false there so kind pods stay unconfined, and the host's
		// answer on a real k0s host.
		AppArmor:  func() bool { return setupAppArmorAnswer(*o.grantPath, *o.valuesPath, o.pathsInNode) },
		NodePorts: nodePorts(kubeconfig),
		Installed: boxIsInstalled(kubeconfig),
		Apply: func(ctx context.Context, req setup.ApplyOptions) error {
			// Resolve bootstrap's cluster here, after the files are written, so a
			// host without one still gets them.
			kc, err := resolveKubeconfig(kubeconfig, bootstrap.RecordPath)
			if err != nil {
				return err
			}
			sb, err := seedbox.Load(req.GrantPath, req.ValuesPath)
			if err != nil {
				return err
			}
			namespace, err := sb.Namespace()
			if err != nil {
				return err
			}
			defer sayLeftStopped(ctx, kc, namespace, out)
			finished, err := resumeKilled(ctx, kc, namespace, release.Options{GrantPath: req.GrantPath, ValuesPath: req.ValuesPath}, out)
			if err != nil {
				return err
			}
			confirm := initApplyConfirmer(o.adopting || o.confirmed, out, yes)
			app := &release.Applier{
				Charts:  source,
				Confirm: confirm,
				Say:     out,
				Open: func(namespace string) (release.ReleaseClient, error) {
					return newHelm(kc, namespace)
				},
				// A re-run of init is a re-run of apply, Plex token included.
				OpenSecret: func(namespace string) (release.SecretKeys, error) {
					return release.NewSecret(kc, namespace)
				},
				OpenStorage: func(namespace string) (release.StorageClient, error) {
					return release.NewStorage(kc, namespace)
				},
			}
			holds := newBoxHolds(out)
			pins := newBoxPins(out, release.Registry{})
			applied, err = applyThenSettle(ctx, playbackSettler{out, o.recordPath}.wrap(app.Apply), release.Options{
				Chart:       &chart,
				GrantPath:   req.GrantPath,
				ValuesPath:  req.ValuesPath,
				PathsInNode: req.PathsInNode,
				Dirs:        settingsdirs.LinuxHost{},
				AfterConfirm: afterConfirm(req, func(ctx context.Context) error {
					return ensureConfigureAppArmor(ctx, o.recordPath, o.pathsInNode, out)
				}),
				TransientKeys: req.TransientKeys,
				BoxValues:     boxValues(kc),
				RunHooks:      finished,
				// init's apply proves the cluster too: `box bootstrap` on a cluster
				// box did not install reaches no other apply.
				NetworkProof: networkPolicyProof(kc, o.recordPath, false, "box apply", out),
				// Without the hold, a re-run would move a rolled-back app onto
				// the image it avoided.
				Holds:  holds.values,
				Pins:   pins.values,
				Anchor: hostCA(kc, out, o.caFile),
				// The per-host step runs inside the apply: after the confirm and
				// before the release, because Helm's wait would otherwise hold an
				// app that cannot dial an issuer whose 443 listener does not
				// exist yet. installs: the login comes after the confirm.
				Hosts: applyHosts{kubeconfig: kc, out: out, resolver: resolver, installs: true},
				// Every name init decided: a serving self-signed host still has
				// work to re-issue.
				HostsAll: true,
				// Only bootstrap starts a failed first install over.
				ClearFailedInstall: o.command == "bootstrap",
				// The anchor follows this run's issuer; a first init has no
				// Certificate to read.
				AnchorIssuer: req.Issuer,
				// Each name's own issuer, not tls.issuer, which is empty when DNS
				// decided.
				HostIssuers: req.HostIssuers,
			}, holds, pins)
			return portRangeHint(err)
		},
	}

	res, err := d.Run(ctx, setup.Options{
		Chart:        seedbox.Chart{Values: chart.Values, Schema: chart.Schema},
		GrantPath:    *o.grantPath,
		ValuesPath:   *o.valuesPath,
		Namespace:    *o.namespace,
		Domain:       *o.domain,
		DataPath:     *o.dataPath,
		ConfigPath:   *o.configPath,
		Apps:         []string{*o.apps},
		PUID:         *o.puid,
		PGID:         *o.pgid,
		PUIDSet:      set["puid"],
		PGIDSet:      set["pgid"],
		SetTransient: *o.transient,

		QbittorrentPreset: o.qbtPreset,

		Mounts:    mounts,
		MountsSet: mountsSet,

		Login:        *o.loginName,
		LoginSet:     set["login"],
		DefaultLogin: defaultLogin(),
		PasswordFile: *o.password,
		Unattended:   unattended,
		Adopting:     o.adopting,
		SwitchesOn:   o.switchesOn,
		SourcePorts:  o.sourcePorts,
		PathsInNode:  o.pathsInNode,
		NoticePath:   hostconf.Path(o.recordPath),
		Command:      o.command,
		BeforeWrite:  o.beforeWrite,
	})
	if applied.FirstInstall && applied.Applied && !o.adopting && !o.pathsInNode {
		linkHome(out, *o.grantPath, "")
	}
	if err != nil {
		return err
	}
	if res.Domain != "" && !o.adopting {
		out.Banner("seedbox ready", res.Domain)
	}
	// The login is printed here and nowhere else, password only when box made it.
	if res.Login != "" {
		out.Line("login: " + res.Login + " at https://" + res.Domain + "/auth/")
	}
	if res.GeneratedPassword != "" {
		// The line is on screen; the log records that a password was shown.
		redact(res.GeneratedPassword)
		out.Line("password: " + res.GeneratedPassword + "  (shown once; box keeps only the hash)")
	}
	// The second credential, only on the run that made it.
	showAppPasswords(out, applied)
	// A name with no DNS record leaves the records to add and the command that
	// moves the certificates, in the run's final block.
	if row, ok := noDNSFollowUp(res.Hosts); ok {
		if warning, ok := setup.NoDNSWarning(res.Hosts, configureCmd); ok {
			out.Detail(warning)
		}
		o.followUps = append(o.followUps, row)
	}
	return nil
}

// showAppPasswords prints each app password only on the run that made it; the log
// keeps the fact, not the value, because a terminal may be scrolled back.
func showAppPasswords(out say.Reporter, res release.Result) {
	for _, p := range res.Passwords {
		if p.Password == "" {
			continue
		}
		redact(p.Password)
		out.Line(p.App + " password: " + p.Password + "  (shown once; sign in to " + p.Name + " as " + p.Login + ", and change it there if you like)")
	}
}

// noDNSFollowUp names the hosts without records and the command that moves them
// to Let's Encrypt; the why is the run log's (rule 2). bootstrap is root's, so the
// command it leaves a person carries the sudo that runs it.
func noDNSFollowUp(hosts []setup.Host) (say.Row, bool) {
	var names []string
	for _, h := range hosts {
		if h.NoDNS && strings.TrimSpace(h.Host) != "" {
			names = append(names, h.Host)
		}
	}
	if len(names) == 0 {
		return say.Row{}, false
	}
	return say.Row{
		Mark:    say.MarkNeeds,
		Name:    "certificates",
		Facts:   []string{"add a DNS record for " + strings.Join(names, ", ")},
		Command: "sudo box " + configureCmd,
	}, true
}

// initApplyConfirmer is init's own release question; when another flow runs init
// as one step it already asked once, and a second form would come too late.
func initApplyConfirmer(alreadyAnswered bool, out say.Reporter, yes bool) asker {
	if alreadyAnswered {
		return answered{}
	}
	return confirmer(out, yes)
}

// afterConfirm runs after apply's confirm and before its first write. The
// AppArmor profile installs first, then the login: a release behind a broken
// login would be served unauthenticated.
func afterConfirm(req setup.ApplyOptions, ensureHost func(context.Context) error) func(context.Context) (map[string]any, error) {
	if ensureHost == nil && req.Login == nil && req.AfterConfirm == nil {
		return nil
	}
	return func(ctx context.Context) (map[string]any, error) {
		if ensureHost != nil {
			if err := ensureHost(ctx); err != nil {
				return nil, err
			}
		}
		if req.Login != nil {
			if err := req.Login(ctx); err != nil {
				return nil, err
			}
		}
		if req.AfterConfirm != nil {
			return req.AfterConfirm(ctx)
		}
		return nil, nil
	}
}

// gatewayProxyIP reads the Gateway's proxy address. The kubeconfig is resolved
// inside the closure: init may have none, and resolving early would fail before
// its files are written.
func gatewayProxyIP(kubeconfig string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		kc, err := resolveKubeconfig(kubeconfig, bootstrap.RecordPath)
		if err != nil {
			return "", err
		}
		return platform.GatewayProxyIP(ctx, kc)
	}
}

// podCIDRs reads the pod network for the app trusting the forwarded address,
// resolved like the address step so a refusal opens no client.
func podCIDRs(kubeconfig string) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		kc, err := resolveKubeconfig(kubeconfig, bootstrap.RecordPath)
		if err != nil {
			return nil, err
		}
		return platform.PodCIDRs(ctx, kc)
	}
}

// boxIsInstalled answers whether this box already has its release or its volumes, so
// configure keeps the two host paths an installed box cannot move.
func boxIsInstalled(kubeconfig string) func(context.Context, string, []seedbox.Volume) (bool, error) {
	return func(ctx context.Context, namespace string, vols []seedbox.Volume) (bool, error) {
		kc, err := resolveKubeconfig(kubeconfig, bootstrap.RecordPath)
		if err != nil {
			return false, err
		}
		helm, err := release.NewHelmWithTimeout(kc, namespace, release.ReleaseName, statusClusterTimeout)
		if err != nil {
			return false, err
		}
		exists, err := helm.Exists(ctx)
		if err != nil || exists {
			return exists, err
		}
		// A release removed from under a box leaves its volumes: the paths still
		// back them, so the next apply cannot move them either.
		storage, err := release.NewStorage(kc, namespace)
		if err != nil {
			return false, err
		}
		return storage.Backed(ctx, vols)
	}
}

// loginStep installs root's login, resolving the cluster inside the hook so a
// refusal opens no client.
func loginStep(kubeconfig string, pathsInNode bool, out say.Reporter, chart release.Chart) setup.LoginFunc {
	return func(ctx context.Context, l setup.Login) error {
		kc, err := resolveKubeconfig(kubeconfig, bootstrap.RecordPath)
		if err != nil {
			return err
		}
		d := &login.Decision{
			Open:    func() (login.Cluster, error) { return platform.NewCluster(kc) },
			Storage: func() (release.StorageClient, error) { return release.NewStorage(kc, login.Namespace) },
			Host:    login.LinuxHost{},
			Say:     out,
			Kubectl: kubectlFor(kc),
		}
		_, err = d.Apply(ctx, loginOptions(chart, l, pathsInNode))
		return err
	}
}

// loginOptions is init's answers and the chart's pinned login image: box writes
// the Deployment, so a bump is a chart release.
func loginOptions(chart release.Chart, l setup.Login, pathsInNode bool) login.Options {
	return login.Options{
		Host:        l.Host,
		Login:       l.Name,
		Password:    l.Password,
		NewPassword: l.NewPassword,
		PathsInNode: pathsInNode,
		Image:       chart.Pins.Authelia,
		Values:      l.Values,
		Hosted:      l.Hosted,
		OwnLogin:    l.OwnLogin,
		ClientPaths: l.ClientPaths,
		PortalPaths: l.PortalPaths,
		Namespace:   l.Namespace,
		OIDC:        l.OIDC,
	}
}

// hasLogin says whether the users database holds the account: an empty password
// keeps an existing row and makes one when absent. A kind node's file is
// invisible, so the e2e passes --password-file.
func hasLogin(pathsInNode bool) setup.HasLoginFunc {
	return func(name string) bool {
		if pathsInNode {
			return false
		}
		raw, err := os.ReadFile(filepath.Join(authelia.HostPath, authelia.UsersDBFile))
		if err != nil {
			return false
		}
		db, err := authelia.ParseUsers(raw)
		if err != nil {
			return false
		}
		_, ok := db.Get(name)
		return ok
	}
}

// osUserName names the account behind a uid for the login default; box creates
// no account, and a uid without one has no name.
func osUserName(uid int) (string, bool) {
	u, err := user.LookupId(strconv.Itoa(uid))
	if err != nil || strings.TrimSpace(u.Username) == "" {
		return "", false
	}
	return u.Username, true
}

// defaultLogin is the sudo or invoking user; a root shell has no answer, so init
// asks or refuses.
func defaultLogin() string {
	if user := strings.TrimSpace(os.Getenv("SUDO_USER")); user != "" && user != "root" {
		return user
	}
	if user := strings.TrimSpace(os.Getenv("USER")); user != "" && user != "root" {
		return user
	}
	return ""
}

// takeDevFlag removes one dev flag (either form) before parsing, so it stays
// off --help.
func takeDevFlag(args []string, name string) (value string, rest []string, err error) {
	rest = make([]string, 0, len(args))
	found := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--"+name || arg == "-"+name:
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("--%s needs a value", name)
			}
			value = args[i+1]
			found = true
			i++
		case strings.HasPrefix(arg, "--"+name+"=") || strings.HasPrefix(arg, "-"+name+"="):
			value = arg[strings.Index(arg, "=")+1:]
			found = true
		default:
			rest = append(rest, arg)
		}
	}
	if found && value == "" {
		return "", nil, fmt.Errorf("--%s needs a value", name)
	}
	return value, rest, nil
}

// pathsInNodeFlag is the kind e2e's switch: paths inside the node, unchecked.
const pathsInNodeFlag = "paths-in-node"

// takePathsInNode accepts every boolean spelling (one dash or two, with or
// without =true/false), last wins, so the e2e's bare switch cannot fail as
// undefined and a stray positional cannot swallow it.
func takePathsInNode(args []string) (set bool, rest []string, err error) {
	return takeBoolFlag(args, pathsInNodeFlag)
}

// takeBoolFlag is one unregistered boolean switch, out of argv before parsing:
// every spelling (one dash or two, with or without =true/false), last wins.
func takeBoolFlag(args []string, name string) (set bool, rest []string, err error) {
	rest = make([]string, 0, len(args))
	for _, arg := range args {
		switch {
		case arg == "--"+name || arg == "-"+name:
			set = true
		case strings.HasPrefix(arg, "--"+name+"=") || strings.HasPrefix(arg, "-"+name+"="):
			value := arg[strings.Index(arg, "=")+1:]
			b, perr := strconv.ParseBool(value)
			if perr != nil {
				return false, nil, fmt.Errorf("--%s wants true or false, not %q", name, value)
			}
			set = b
		default:
			rest = append(rest, arg)
		}
	}
	return set, rest, nil
}

// initDevFlags are init's dev switches, never registered so --help cannot offer
// a test-node switch. bootstrap takes these plus --acme-server; apply takes
// --dns-file and --paths-in-node.
type initDevFlags struct {
	dnsFile     string
	pathsInNode bool
	caFile      string
}

func takeInitDevFlags(args []string) (initDevFlags, []string, error) {
	var d initDevFlags
	var err error
	if d.dnsFile, args, err = takeDevFlag(args, "dns-file"); err != nil {
		return initDevFlags{}, nil, err
	}
	if d.pathsInNode, args, err = takePathsInNode(args); err != nil {
		return initDevFlags{}, nil, err
	}
	if d.caFile, args, err = takeDevFlag(args, "ca-file"); err != nil {
		return initDevFlags{}, nil, err
	}
	return d, args, nil
}

// transientAnswers is a repeatable --set-transient key=value.
type transientAnswers map[string]string

func (t transientAnswers) String() string {
	if len(t) == 0 {
		return ""
	}
	parts := make([]string, 0, len(t))
	for k, v := range t {
		parts = append(parts, k+"="+v)
	}
	return strings.Join(parts, ",")
}

func (t transientAnswers) Set(v string) error {
	key, value, ok := strings.Cut(v, "=")
	if !ok || strings.TrimSpace(key) == "" {
		return fmt.Errorf("want key=value, e.g. secrets.plexClaimToken=claim-xxxx")
	}
	t[strings.TrimSpace(key)] = value
	return nil
}

// defaultPUID and defaultPGID use sudo's invoking ids; root's are never good
// (the apps run unprivileged), so a root shell falls back to 1000.
func defaultPUID() int { return defaultID("SUDO_UID", os.Geteuid) }

func defaultPGID() int { return defaultID("SUDO_GID", os.Getegid) }

func defaultID(env string, own func() int) int {
	if s := os.Getenv(env); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	if n := own(); n > 0 {
		return n
	}
	return 1000
}
