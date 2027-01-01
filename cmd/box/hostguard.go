package main

// hostguard.go is box's host half of the guard: the hidden `host-guard` command
// the boot unit runs, the seam the platform step writes through, and the
// connection proof that re-executes box as an unprivileged uid.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/hostguard/nft"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/say"
)

// guardProbeUID is the uid and gid the proof dials as: nobody, which no host
// process box runs is.
const guardProbeUID = 65534

// guardCredential is the uid and gid the unprivileged dial runs as: nobody, which no
// host process box runs is. A variable because a test cannot drop privileges.
var guardCredential = &syscall.Credential{Uid: guardProbeUID, Gid: guardProbeUID}

// guardProberFlag is the e2e's switch, taken out of argv before parsing so it is
// never in --help.
const guardProberFlag = "host-guard-plan-only"

// hostGuard is the platform step's host seam.
type hostGuard struct {
	// record is the cluster record; the guard's inputs sit beside it.
	record string
	// planOnly refuses before the record is written and before a socket exists.
	planOnly bool
	// live and conntrack are what a proof that saw a connection records; nil
	// reads this host.
	live      func(ctx context.Context) (string, error)
	conntrack func(proto string, src, dst netip.AddrPort) string
}

// Write keeps the inputs where the boot unit reads them, then replaces the
// table: the record first, so a boot after a half-written table still has the
// same rule.
func (h hostGuard) Write(ctx context.Context, spec hostguard.Spec) error {
	if h.planOnly {
		return nft.ErrPlanOnly
	}
	path := hostguard.Path(h.record)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:forbidigo // box's own file: /etc/s5n is root's 0755, or root's --record
		return err
	}
	if err := atomicfile.Write(path, hostguard.Render(spec), 0o600); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	err := nft.Writer{}.Load(ctx, spec)
	if errors.Is(err, hostguard.ErrNoPacketFilter) {
		// No table, so the record would only replay a write this host refuses.
		_ = os.Remove(path) //nolint:forbidigo // box's own file: /etc/s5n is root's 0755, or root's --record
	}
	return err
}

// Remove takes the table and the record away: off is a state, not a failure.
func (h hostGuard) Remove(ctx context.Context) error {
	if h.planOnly {
		return nft.ErrPlanOnly
	}
	err := nft.Writer{}.Remove(ctx)
	path := hostguard.Path(h.record)
	if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) { //nolint:forbidigo // box's own file: /etc/s5n is root's 0755, or root's --record
		return rmErr
	}
	return err
}

// Prove is the two dials: root must reach every target, and uid 65534 must be
// refused. Anything else is "could not test", which is a warning.
func (h hostGuard) Prove(ctx context.Context, targets []string) (platform.Proof, error) {
	if len(targets) == 0 {
		return platform.Proof{Warning: "no app address to dial"}, nil
	}
	proof := platform.Proof{RootConnected: true}
	var untested []string
	for _, target := range targets {
		code, detail := runGuardProbe(ctx, runningExe, target, nil)
		switch code {
		case 0:
		case 3:
			proof.RootConnected = false
		default:
			proof.RootConnected = false
			untested = append(untested, detail)
		}
		if !proof.RootConnected {
			break
		}
	}
	if proof.RootConnected {
		for _, target := range targets {
			code, detail := runGuardProbe(ctx, runningExe, target, guardCredential)
			switch code {
			case 0:
				proof.UnprivilegedConnected = true
				proof.Evidence = append(proof.Evidence, h.reached(ctx, target, detail)...)
			case 3:
			default:
				untested = append(untested, detail)
			}
		}
	}
	if len(untested) > 0 {
		proof.Warning = strings.Join(untested, "; ")
	}
	return proof, nil
}

// reached is what a proof that saw an unprivileged connection records: the address
// it reached, where the dial came from, conntrack's entry for that tuple, and the
// table this host was running. One of them is the cause, and the screen never says
// a rule held when the run log cannot say why it did not.
func (h hostGuard) reached(ctx context.Context, target, local string) []string {
	out := []string{fmt.Sprintf("uid %d connected to %s", guardProbeUID, target)}
	if local != "" {
		out = append(out, "the dial came from "+local)
	}
	if src, dst, ok := guardTuple(local, target); ok {
		if line := h.conntrackEntry(src, dst); line != "" {
			out = append(out, "conntrack: "+line)
		}
	}
	text, err := h.liveTable(ctx)
	if err != nil {
		out = append(out, "the table can't be read: "+err.Error())
		return out
	}
	return append(out, strings.Split(text, "\n")...)
}

func (h hostGuard) conntrackEntry(src, dst netip.AddrPort) string {
	if h.conntrack != nil {
		return h.conntrack("tcp", src, dst)
	}
	return hostguard.ConntrackEntry("tcp", src, dst)
}

func (h hostGuard) liveTable(ctx context.Context) (string, error) {
	if h.live != nil {
		return h.live(ctx)
	}
	return nft.Writer{}.LiveText(ctx)
}

// guardTuple is the dial's own two ends: where the child says it connected from, and
// the address it was told to dial.
func guardTuple(local, target string) (src, dst netip.AddrPort, ok bool) {
	src, err := netip.ParseAddrPort(local)
	if err != nil {
		return src, dst, false
	}
	dst, err = netip.ParseAddrPort(target)
	if err != nil {
		return src, dst, false
	}
	return src, dst, true
}

// runningExe is the binary that is running: a child box is started from it, not
// from the path this process was started with, which a file can have replaced.
const runningExe = "/proc/self/exe"

// guardProbe is exec.CommandContext, a variable so a test reads the child a proof
// starts before it runs.
var guardProbe = exec.CommandContext

// runGuardProbe runs one dial in a child process and returns its answer: 0
// connected, 3 refused, 4 could not test with the child's words.
func runGuardProbe(ctx context.Context, self, target string, cred *syscall.Credential) (int, string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := guardProbe(ctx, self, "host-guard", "probe", "--address", target, "--timeout", "3s")
	if cred != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), strings.TrimSpace(string(out))
	}
	if err != nil {
		return 4, err.Error()
	}
	// A connected probe prints where it dialled from, which the failure needs.
	return 0, strings.TrimSpace(string(out))
}

// guardRun is what bootstrap hands the platform's guard step, and what it does
// with the boot unit afterwards.
type guardRun struct {
	state    platform.GuardState
	record   string
	unitDir  string
	planOnly bool
}

// host is the write-and-prove half; a plan-only run still gets one, and it
// refuses before the record file or a netlink socket.
func (g guardRun) host() platform.HostGuard {
	if g.record == "" {
		return nil
	}
	return hostGuard{record: g.record, planOnly: g.planOnly}
}

// boxOwnsCluster says the cluster's lifecycle is box's: box installed it, or a
// record says it did and the re-run is still box's to maintain.
func boxOwnsCluster(action bootstrap.Action) bool {
	return action == bootstrap.ActionInstall || action == bootstrap.ActionUseManaged
}

// guardStatePath is where a host that cannot filter packets is recorded: this
// host's state tree, or --guard-state for another host.
func guardStatePath() string {
	if guardStateFile != "" {
		return guardStateFile
	}
	return hostguard.StatePath
}

var trustedUIDs = func(k0s bool) ([]int, error) { return hostguard.TrustedUIDs(hostguard.LinuxProc{}, k0s) }

// guardState is what this run knows before the platform plans: root's answer or
// the question, the trusted uids, and whether box installed the cluster.
func guardState(record string, yes, planOnly bool, action bootstrap.Action) platform.GuardState {
	state := platform.GuardState{Installed: boxOwnsCluster(action), PlanOnly: planOnly, StatePath: guardStatePath(), Record: hostguard.Path(record)}
	conf, _, err := hostconf.Load(hostconf.Path(record))
	switch {
	case err != nil:
		state.TrustedError = err.Error()
		return state
	case conf.GuardSet && conf.Guard:
		state.On = true
	case conf.GuardSet:
		state.Off = true
	case yes || action == bootstrap.ActionInstall:
		// A fresh host's install is the acknowledgement, and --yes answers for
		// anyone: box turns the guard on and writes the answer, so no later run
		// asks about a host box set up itself.
		state.On = true
		state.SaveNow = true
	default:
		state.Ask = true
	}
	uids, err := trustedUIDs(state.Installed)
	if err != nil {
		// A rule trusting only root can refuse the API server's own dials, so
		// no rule is the safe answer.
		state.TrustedError = err.Error()
		return state
	}
	state.Trusted = uids
	state.Save = func(on bool) error {
		path := hostconf.Path(record)
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			// A migrating host has no file yet: the answer is its first setting.
			raw = hostconf.Template()
		} else if err != nil {
			return err
		}
		out, err := hostconf.SetGuard(raw, on)
		if err != nil {
			return err
		}
		return hostconf.Write(path, out)
	}
	return state
}

// installGuard puts the boot unit where this host's systemd reads it, or takes
// it away; a host without systemd gets the line that says what will not survive
// a reboot.
func installGuard(ctx context.Context, on bool, unitDir, record string, planOnly bool, out say.Reporter) {
	installGuardFor(ctx, guardHost{unitDir: unitDir}, on, record, planOnly, out)
}

// guardHost is installGuard's host: where the unit goes, and the one install it
// shares with the timer. A test points the files at a directory and the box at a
// fake.
type guardHost struct {
	unitDir string
	files   func(unitDir string) (hostconf.Units, string)
	box     *unitBox
}

func (h guardHost) unitFiles() (hostconf.Units, string) {
	if h.files != nil {
		return h.files(h.unitDir)
	}
	return timerUnits(h.unitDir)
}

func installGuardFor(ctx context.Context, host guardHost, on bool, record string, planOnly bool, out say.Reporter) {
	if planOnly {
		return
	}
	units, why := host.unitFiles()
	if units == nil {
		out.Detail(why)
		out.Rows([]say.Row{guardUnitRow(record)})
		return
	}
	if !on {
		if _, err := units.RemoveGuard(ctx); err != nil {
			out.Detail("the host guard's boot unit is still there: " + err.Error())
			out.Rows([]say.Row{guardUnitRow(record)})
			return
		}
		out.Muted("the host guard is off: " + hostconf.GuardFile + " is removed and box took the table away")
		return
	}
	box := host.box
	if box == nil {
		hostBoxFor(host.unitDir)
		box = &hostUnits
	}
	path, ok := box.binary(out)
	if !ok {
		out.Detail(box.why)
		out.Warn("the host guard is not scheduled: " + box.why)
		return
	}
	changed, err := units.InstallGuard(hostconf.GuardUnit(path, record))
	if err != nil {
		out.Detail("the host guard's boot unit is not installed: " + err.Error())
		out.Rows([]say.Row{guardUnitRow(record)})
		return
	}
	if changed {
		if err := units.EnableGuard(ctx); err != nil {
			out.Detail("the host guard's boot unit is written but not enabled: " + err.Error())
			out.Rows([]say.Row{guardUnitRow(record)})
			return
		}
		out.Muted("the host guard loads at boot, before the cluster: " + hostconf.GuardFile)
		return
	}
	out.Muted(hostconf.GuardFile + " is already installed and up to date")
}

// guardUnitRow is the one row a host with no working unit gets: the fact, and the
// command that does the same at boot, drawn as a command.
func guardUnitRow(record string) say.Row {
	return say.Row{
		Mark:    say.MarkNeeds,
		Facts:   []string{"host guard will stop at reboot"},
		Command: "box host-guard load --record " + record,
	}
}

// guardRowName is the guard's name in every row box prints about it.
const guardRowName = "host guard"

const guardEffect = "restricts host access to pod networking"

// sudoBootstrap is the command that answers the guard's question again: root's,
// because the guard writes the host's packet filter.
const sudoBootstrap = "sudo box bootstrap"

// guardSummary is what a run that ends with the guard on says about it: the fact,
// and the one edit that turns it off, in the words root's file and an update's
// turn-on already use. The command is a command, not a backticked phrase. A host
// box recorded as unable to filter is not one that ends with the guard on,
// whatever root's file says.
func guardSummary(confPath, statePath string) ([]say.Row, bool) {
	conf, _, err := hostconf.Load(confPath)
	if err != nil || !conf.GuardSet || !conf.Guard {
		return nil, false
	}
	if _, found, _ := hostguard.ReadCannotFilter(statePath); found {
		return nil, false
	}
	return []say.Row{
		{Mark: say.MarkDone, Name: guardRowName, Facts: []string{"on", guardEffect}},
		{Mark: say.MarkNote, Name: "turn it off", Facts: []string{"set guard.host: off in " + hostconf.FileName + ", then"}, Command: sudoBootstrap},
	}, true
}

// runHostGuard is the hidden command: the boot unit's load and unload, and the
// child dial the proof runs as another uid.
func runHostGuard(ctx context.Context, args []string) {
	if len(args) == 0 {
		fatal(errors.New("host-guard needs load, unload or probe"), 2)
	}
	out := &say.Plain{W: os.Stdout, Err: os.Stderr}
	verb, args := args[0], args[1:]
	switch verb {
	case "load", "unload":
		fs := flag.NewFlagSet("host-guard "+verb, flag.ExitOnError)
		record := fs.String("record", bootstrap.RecordPath, "the cluster record (default: "+bootstrap.RecordPath+")")
		if err := fs.Parse(args); err != nil {
			os.Exit(2)
		}
		var err error
		if verb == "load" {
			err = loadGuard(ctx, *record)
		} else {
			err = nft.Writer{}.Remove(ctx)
		}
		if err != nil {
			out.Error(err)
			os.Exit(1)
		}
	case "probe":
		fs := flag.NewFlagSet("host-guard probe", flag.ExitOnError)
		address := fs.String("address", "", "host:port to dial")
		timeout := fs.Duration("timeout", 3*time.Second, "how long one dial gets")
		if err := fs.Parse(args); err != nil {
			os.Exit(2)
		}
		os.Exit(probeGuard(*address, *timeout))
	default:
		fatal(fmt.Errorf("no host-guard command %q", verb), 2)
	}
}

// loadGuard is what the boot unit runs: the record's inputs, before the API
// exists.
func loadGuard(ctx context.Context, record string) error {
	path := hostguard.Path(record)
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("host guard: read %s: %w (box bootstrap writes it)", path, err)
	}
	if len(raw) == 0 {
		return fmt.Errorf("host guard: %s is empty", path)
	}
	spec, err := hostguard.Parse(path, raw)
	if err != nil {
		return fmt.Errorf("host guard: %w", err)
	}
	if spec.Empty() {
		return fmt.Errorf("host guard: %s names no networks, so there is no rule to load", path)
	}
	return nft.Writer{}.Load(ctx, spec)
}

// probeGuard dials one address and says which answer it got: 0 connected, 3
// refused, 4 could not test. A refused connection is the guard working, so it is
// not an error to box. A connection prints where it came from, which is what a
// failed proof needs to name the tuple conntrack kept.
func probeGuard(address string, timeout time.Duration) int {
	if address == "" {
		errOut().Error(errors.New("host-guard probe needs --address"))
		return 4
	}
	conn, err := net.DialTimeout("tcp", address, timeout)
	if err == nil {
		fmt.Fprintln(os.Stdout, conn.LocalAddr())
		_ = conn.Close()
		return 0
	}
	var op *net.OpError
	if errors.As(err, &op) {
		if errors.Is(op.Err, syscall.ECONNREFUSED) || errors.Is(op.Err, syscall.ECONNRESET) || errors.Is(op.Err, syscall.EHOSTUNREACH) || errors.Is(op.Err, syscall.ENETUNREACH) {
			return 3
		}
	}
	errOut().Error(err)
	return 4
}

// takeGuardPlanOnly is the e2e's switch out of argv before parsing.
func takeGuardPlanOnly(args []string) (set bool, rest []string, err error) {
	return takeBoolFlag(args, guardProberFlag)
}
