package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/hostapparmor"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/wait"
)

// Downloader fetches one URL. The caller closes the body.
type Downloader interface {
	Fetch(ctx context.Context, url string) (io.ReadCloser, error)
}

// Runner runs one command and returns what it said, for quoting under a failure.
type Runner interface {
	Run(ctx context.Context, path string, args ...string) ([]byte, error)
}

// Readiness answers the questions box asks of the API server it just started: is it
// serving, and which address did the node register? Polled, so it must be cheap and
// write nothing.
type Readiness interface {
	Ready(ctx context.Context) error
	// NodeIPs returns the InternalIPs the nodes registered, asked once after Ready to
	// check the node took the address box pinned.
	NodeIPs(ctx context.Context) ([]string, error)
}

// The readiness wait: a first start brings containerd and the kubelet up and
// registers the node, tens of seconds on a fast host and minutes on a small VPS, so
// three minutes is where box stops guessing.
const (
	DefaultReadyTimeout  = 3 * time.Minute
	DefaultReadyInterval = 2 * time.Second
)

// K0sInstaller is the real Installer: download the pinned release, check it against
// the chart's checksum, write it to K0sBinaryPath, install and start a single-node
// controller, wait until the API and a node answer. The zero value is usable; every
// field exists so a test replaces one piece without a host, network or systemd.
type K0sInstaller struct {
	// Say is every progress line; k0s's own output appears only in a failure, quoted
	// under box's message.
	Say say.Reporter
	// Root reports whether box may install a system service. Default euid 0.
	Root func() bool
	// Evidence reports what is already on the host. Default k0sEvidence.
	Evidence func() []Finding
	Fetch    Downloader
	Run      Runner
	// Ready checks the API. Nil means the admin kubeconfig at ConfPath.
	Ready Readiness
	// BinPath, StateDir and ConfPath are the install target, k0s's state and the admin
	// kubeconfig it writes. Empty means the constants.
	BinPath, StateDir, ConfPath string
	// ReleaseBase is where k0s's assets are served; empty is its own release page. The
	// e2e reads a fixture from a server of its own.
	ReleaseBase string
	// AppArmor ensures box's host runtime profile before k0s starts; nil writes and
	// loads it on this host.
	AppArmor func(ctx context.Context) error
	// AppArmorRetired reports whether this k0s release manages containerd's AppArmor
	// profile itself; nil checks the version and the installed binary.
	AppArmorRetired func(ctx context.Context, version, binPath string) bool
	// Timeout and Interval bound the readiness wait. Zero means the defaults.
	Timeout, Interval time.Duration
	// Now and Sleep are the clock, so the wait is testable without waiting.
	Now   func() time.Time
	Sleep func(time.Duration)
}

// Install is the whole clean-host sequence: every refusal happens before the first byte,
// and everything after the binary reports what it left and how to undo it. The checksum
// is the release's, so nothing resolves it again; a plan without one is refused by
// architecture.
//
// The node's address is pinned twice -- --kubelet-extra-args=--node-ip for the Node's
// InternalIP, spec.api.address for the API server -- both the uplink, so the CNI's
// auto-MTU follows it.
func (k K0sInstaller) Install(ctx context.Context, plan InstallPlan) error {
	arch := plan.Arch
	if arch == "" {
		arch = runtime.GOARCH
	}
	if plan.Version == "" {
		return fmt.Errorf("the install plan names no k0s release: the chart's platform.yaml pins one")
	}
	if plan.SHA256 == "" {
		return fmt.Errorf("no checksum for k0s %s on %q: the chart pins one per architecture, and box installs nothing it cannot verify", plan.Version, arch)
	}
	rel := k0sRelease{Version: plan.Version, Arch: arch, SHA256: plan.SHA256, Base: k.ReleaseBase}
	if why := installRefusal(plan, k.root(), k.evidence()); why != "" {
		return errors.New(why)
	}
	config := k.configPath(plan)
	r := say.Or(k.Say, nil)
	if why := k0sConfigConflict(config, plan.ConfigText); why != "" {
		r.Detail("box installs k0s with a config that pins the API address, and leaves another k0s config alone")
		return errors.New(why)
	}

	bin := k.binPath()
	// One row for the install: download, binary, config and service are one thing that
	// works or does not; the paths are the log's (rule 5). The transcript gets the start
	// as one line, because this is the longest silence of a run.
	install := "installing k0s " + rel.Version
	step := r.Start(say.Op{Name: "k0s " + rel.Version, Label: install, Plain: install})
	r.Detail(fmt.Sprintf("installing k0s %s for %s into %s", rel.Version, rel.Arch, bin))
	if err := k.writeBinary(ctx, rel, bin); err != nil {
		step.Failed(err)
		return err
	}
	r.Detail("installed " + bin)

	// From here the host is changed: every failure names what is there and the one
	// command that removes it. box never runs it -- `k0s reset` would also remove a
	// k0s box did not install, and destroying a cluster is the operator's call.
	if err := k.writeConfig(config, plan.ConfigText); err != nil {
		step.Failed(err)
		return k.leftBehind(plan, "box could not write the k0s config it installs with", nil, err)
	}
	r.Detail("wrote " + config)
	if plan.Uplink.Address6 != "" {
		r.Detail("IPv6 on, with " + plan.Uplink.Address6)
	}
	out, err := k.runK0s(ctx, installArgs(plan, config)...)
	if err != nil {
		step.Failed(err)
		return k.leftBehind(plan, "k0s could not be installed as a service", out, err)
	}
	if err := k.ensureAppArmor(ctx, rel.Version, bin); err != nil {
		step.Failed(err)
		return k.leftBehind(plan, "box could not confine k0s with the AppArmor runtime profile before starting it", nil, err)
	}
	out, err = k.runK0s(ctx, "start")
	if err != nil {
		step.Failed(err)
		return k.leftBehind(plan, "k0s did not start", out, err)
	}
	step.Done("installed")

	// The service is up; a node takes minutes to register and report Ready, so the wait
	// has a budget to show. /readyz turns true a moment before the node object exists.
	timeout, _ := k.bounds()
	node := r.Start(say.Op{
		Name:   "node",
		Label:  "waiting for the node",
		Plain:  fmt.Sprintf("waiting up to %s for the node", timeout),
		Budget: timeout,
	})
	if err := k.waitReady(ctx); err != nil {
		node.Failed(err)
		return k.leftBehind(plan, "the cluster API did not answer ready", nil, err)
	}
	if err := k.verifyNodeIP(ctx, plan); err != nil {
		node.Failed(err)
		return err
	}
	node.Done("ready")
	return nil
}

// ensureAppArmor writes and loads box's runtime profile before k0s starts,
// unless the release already manages containerd's AppArmor profile itself.
func (k K0sInstaller) ensureAppArmor(ctx context.Context, version, binPath string) error {
	retired := k.AppArmorRetired
	if retired == nil {
		retired = func(ctx context.Context, version, binPath string) bool {
			return K0sManagesAppArmor(version) || K0sAdvertisesAppArmorManagement(ctx, binPath)
		}
	}
	if retired(ctx, version, binPath) {
		return nil
	}
	ensure := k.AppArmor
	if ensure == nil {
		ensure = func(ctx context.Context) error {
			_, err := hostapparmor.Ensure(ctx, hostapparmor.Options{})
			return err
		}
	}
	return ensure(ctx)
}

// The two k0s subcommands an install and a unit's ExecStart name.
const (
	k0sInstallSubcommand    = "install"
	k0sControllerSubcommand = "controller"
)

// K0sDisabledComponents is every k0s component box installs none of and never uses.
// The flag takes a comma-separated list (k0s v1.37.2+k0s.1, cmd/controller.go).
var K0sDisabledComponents = []string{
	"metrics-server", // box, the chart and the wiring read no metrics API
	"autopilot",      // k0s's own upgrade controller: box owns the k0s version
	"update-prober",  // k0s's check for new releases: box owns the version
}

// disableComponentsArg is the one install flag that turns them off.
func disableComponentsArg() string {
	return "--disable-components=" + strings.Join(K0sDisabledComponents, ",")
}

func (p InstallPlan) nodeIPs() string {
	if p.Uplink.Address6 == "" {
		return p.NodeIP
	}
	return p.NodeIP + "," + p.Uplink.Address6
}

// installArgs is the one k0s command the installer runs. `k0s install controller`
// writes its flags into the systemd unit, so the pin survives reboots, and
// --kubelet-extra-args is how a kubelet flag reaches k0s's kubelet (k0s v1.37.2+k0s.1,
// pkg/config/cli.go GetWorkerFlags, cmd/install/controller.go).
func installArgs(plan InstallPlan, config string) []string {
	return []string{
		k0sInstallSubcommand, k0sControllerSubcommand, "--single",
		"--config", config,
		"--kubelet-extra-args=--node-ip=" + plan.nodeIPs(),
		disableComponentsArg(),
	}
}

// verifyNodeIP reads the Node's InternalIP once the cluster answers and fails through
// leftBehind when it is not the pinned one: a node on another address took that
// interface's MTU with it. Both addresses are named, so the operator sees which
// interface the host chose.
func (k K0sInstaller) verifyNodeIP(ctx context.Context, plan InstallPlan) error {
	ips, err := k.ready().NodeIPs(ctx)
	if err != nil {
		return k.leftBehind(plan, "box could not read the address the node registered", nil, err)
	}
	if slices.Contains(ips, plan.NodeIP) {
		return nil
	}
	got := "no address"
	if len(ips) > 0 {
		got = strings.Join(ips, ", ")
	}
	return k.leftBehind(plan,
		fmt.Sprintf("the node registered %s, not %s, the uplink address box pinned", got, plan.NodeIP),
		nil, errors.New("every pod would take the MTU of the interface behind that address"))
}

// writeConfig writes the k0s config the install runs with: after the binary and
// before `k0s install`, so a failed download leaves the host as it was.
func (k K0sInstaller) writeConfig(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:forbidigo // the k0s config sits in /etc/k0s, which is root's
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	return atomicfile.Write(path, []byte(text), 0o644)
}

// writeBinary downloads into a temporary file beside the target and renames it into
// place, so an interrupted download never leaves a partial k0s where the unit would
// exec it. The checksum is computed as the bytes are written; a mismatch removes the
// file without touching the target.
func (k K0sInstaller) writeBinary(ctx context.Context, rel k0sRelease, bin string) error {
	body, err := k.fetch().Fetch(ctx, rel.URL())
	if err != nil {
		return fmt.Errorf("download k0s %s: %w", rel.Version, err)
	}
	defer func() { _ = body.Close() }()

	tmp, err := os.CreateTemp(filepath.Dir(bin), ".k0s-download-*") //nolint:forbidigo // /usr/local/bin is root's 0755, and the k0s binary lands there
	if err != nil {
		return fmt.Errorf("stage k0s beside %s: %w", bin, err)
	}
	name := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(name) //nolint:forbidigo // /usr/local/bin is root's 0755, and the k0s binary lands there
		}
	}()

	sum := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, sum), body); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("download k0s %s: %w", rel.Version, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write k0s %s: %w", rel.Version, err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != rel.SHA256 {
		return fmt.Errorf("k0s %s from %s has sha256 %s, want %s: refusing to install it", rel.Version, rel.URL(), got, rel.SHA256)
	}
	if err := os.Chmod(name, 0o755); err != nil { //nolint:forbidigo // /usr/local/bin is root's 0755, and the k0s binary lands there
		return fmt.Errorf("make k0s executable: %w", err)
	}
	if err := os.Rename(name, bin); err != nil { //nolint:forbidigo // /usr/local/bin is root's 0755, and the k0s binary lands there
		return fmt.Errorf("install k0s to %s: %w", bin, err)
	}
	committed = true
	return nil
}

// runK0s runs the binary box just wrote with the arguments k0s needs.
func (k K0sInstaller) runK0s(ctx context.Context, args ...string) ([]byte, error) {
	run := k.Run
	if run == nil {
		run = ExecRunner{}
	}
	return run.Run(ctx, k.binPath(), args...)
}

// bounds are the readiness wait's deadline and poll interval: the installer's, or the
// defaults.
func (k K0sInstaller) bounds() (timeout, interval time.Duration) {
	timeout, interval = k.Timeout, k.Interval
	if timeout <= 0 {
		timeout = DefaultReadyTimeout
	}
	if interval <= 0 {
		interval = DefaultReadyInterval
	}
	return timeout, interval
}

// waitReady polls the API until it is ready or the deadline passes, keeping the last
// refusal so the failure says what was wrong.
func (k K0sInstaller) waitReady(ctx context.Context) error {
	timeout, interval := k.bounds()
	now, sleep := k.Now, k.Sleep
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = time.Sleep
	}

	r := say.Or(k.Say, nil)
	r.Detail(fmt.Sprintf("waiting up to %s for the cluster API", timeout))
	// The installer's clock is the wait's: a test moves a fake Now forward instead of
	// spending the seconds.
	var last error
	waited, err := wait.UntilClock(ctx, wait.Clock{Now: now, Sleep: sleep}, timeout, interval,
		func(ctx context.Context) (bool, error) {
			last = k.ready().Ready(ctx)
			return last == nil, nil
		})
	if err != nil {
		return err
	}
	if waited.Done {
		r.Detail("the cluster API is ready")
		return nil
	}
	return fmt.Errorf("not ready after %s: %w", timeout, last)
}

// leftBehind is the failure once this run has changed the host: what is there now and
// the one command that undoes it.
func (k K0sInstaller) leftBehind(plan InstallPlan, what string, out []byte, err error) error {
	config := k.configPath(plan)
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %v", what, err)
	if quoted := quoteOutput(out); quoted != "" {
		fmt.Fprintf(&b, "\n  k0s said:\n%s", quoted)
	}
	fmt.Fprintf(&b, "\n  what is left on this host: the k0s binary at %s, the k0s config that pins the API address at %s, and what k0s wrote under %s", k.binPath(), config, k.stateDir())
	fmt.Fprintf(&b, "\n  undo it with: k0s stop; k0s reset; rm -f %s", config)
	return errors.New(b.String())
}

// quoteOutput indents a command's output so it reads as quoted material under box's
// sentence.
func quoteOutput(out []byte) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n"))
	if trimmed == "" {
		return ""
	}
	lines := strings.Split(trimmed, "\n")
	for i, line := range lines {
		lines[i] = "    " + strings.TrimRight(line, "\r")
	}
	return strings.Join(lines, "\n")
}

func (k K0sInstaller) root() bool {
	if k.Root != nil {
		return k.Root()
	}
	return os.Geteuid() == 0
}

func (k K0sInstaller) evidence() []Finding {
	if k.Evidence != nil {
		return k.Evidence()
	}
	return k0sEvidence()
}

func (k K0sInstaller) fetch() Downloader {
	if k.Fetch != nil {
		return k.Fetch
	}
	return HTTPDownloader{}
}

func (k K0sInstaller) ready() Readiness {
	if k.Ready != nil {
		return k.Ready
	}
	return APIReadiness{ConfigPath: k.confPath()}
}

func (k K0sInstaller) binPath() string {
	if k.BinPath != "" {
		return k.BinPath
	}
	return K0sBinaryPath
}

func (k K0sInstaller) stateDir() string {
	if k.StateDir != "" {
		return k.StateDir
	}
	return K0sStateDir
}

func (k K0sInstaller) confPath() string {
	if k.ConfPath != "" {
		return k.ConfPath
	}
	return K0sAdminConfig
}

// configPath is the plan's path, or k0s's default (which installRefusal refuses).
func (k K0sInstaller) configPath(plan InstallPlan) string {
	if plan.ConfigPath != "" {
		return plan.ConfigPath
	}
	return K0sConfigPath
}

// DryRunInstaller prints the plan instead of carrying it out: a dry run probes and
// writes nothing, so the only honest thing it can do with an install is say what it
// would have done.
type DryRunInstaller struct {
	Say say.Reporter
}

// Install prints the planned k0s install, the node identity included: the operator's
// one look at the address the cluster will register with, its interface and MTU,
// before anything changes. box sets no MTU; the CNI derives it.
func (p DryRunInstaller) Install(_ context.Context, plan InstallPlan) error {
	arch := plan.Arch
	if arch == "" {
		arch = runtime.GOARCH
	}
	r := say.Or(p.Say, nil)
	r.Line(fmt.Sprintf("box would install k0s %s for %s on this clean host: /usr/local/bin/k0s, install controller --single, start", plan.Version, arch))
	if plan.NodeIP != "" {
		r.Line(fmt.Sprintf("box would pin the node IP to %s on %s (MTU %d), and the k0s API address to the same", plan.NodeIP, plan.Uplink.Interface, plan.Uplink.MTU))
		if plan.Uplink.Address6 != "" {
			r.Line(fmt.Sprintf("box would turn on IPv6 with %s", plan.Uplink.Address6))
		}
	}
	return nil
}
