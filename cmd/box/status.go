package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/migrate/space"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/snapshot"
	"github.com/swizzin/s5n/internal/update"
	"github.com/swizzin/s5n/internal/wiring"
)

// `box status` is the one screen that answers "is my box okay?": a header and a
// summary, then a block per thing it read. Every read is cheap -- files, the
// release's own workloads, one receipt and two statfs -- and the cluster gets one
// ten-second budget. The screen and the exit code are a contract, pinned by a test.

// statusFacts is everything the screen says, read before it is written.
type statusFacts struct {
	// BoxVersion is the box this screen is printed by, from main.version.
	BoxVersion string
	// Name is the release and Domain the box's own name.
	Name   string
	Domain string
	// Installed is the chart version; Unreachable means no cluster read at all.
	Installed   string
	Unreachable bool
	// Failed is the release Helm does not read as deployed, as the row a person
	// reads: the revision, its status and the command that clears it.
	Failed     *say.Subject
	Unfinished release.Unfinished
	IPv6       bootstrap.IPv6Setup
	// State is update.json: last step, last check and failures.
	State update.State
	// Timer is `update.timer`; TimerInstalled says the unit is here.
	Timer          bool
	TimerInstalled bool
	Interval       time.Duration
	// HoldBox and Holds are what is kept where it is; Pins are the values'
	// image pins.
	HoldBox bool
	Holds   []snapshot.Hold
	Pins    map[string]valuePin
	// Now is the clock ages are measured against.
	Now time.Time
	// Booted is when this host last booted; zero when it could not be read.
	Booted time.Time
	// Guard is root's answer about the host guard; GuardCannot is box's own
	// record that this host's kernel cannot filter packets.
	Guard       bool
	GuardSet    bool
	GuardCannot bool
	// Apps is every instance the release runs, ready ones included; AppsReason
	// is the block's one clause when it could not be read.
	Apps       []update.Instance
	AppsReason string
	// Granted is the apps the values switch on, including one box holds off the
	// release: the files keep what the person asked for.
	Granted []string
	// Off are the apps box turned off because they couldn't start (#576).
	Off []snapshot.Off
	// Shells are the toolbox pods a `box shell` holds open: one line each, so a shell
	// someone left running is not a mystery.
	Shells []shellRunning
	// Wiring is the last run's receipt; WiringReason is the block's clause when
	// the receipt could not be read.
	Wiring       wiring.Result
	WiringReason string
	// Storage is the grant's host paths, one entry per mount included.
	Storage []statusStorage
	// RootKey names the box root's key when bootstrap would replace it ("P-256");
	// empty for a P-384 root or a box with no anchor.
	RootKey string
}

// statusScreen writes the screen: the header, the summary, then one block per
// thing read. A box with no apps still prints the heading and says none, because an
// empty box is an answer; wiring and storage are the seedbox's, under their own heading.
func statusScreen(f statusFacts, out *say.Plain) {
	out.Line(statusHeader(f))
	out.Line(statusSummary(f))
	out.Line("")
	out.Phase("apps")
	rows := append(statusAppRows(f), statusShellRows(f)...)
	switch {
	case f.AppsReason != "":
		out.Rows([]say.Row{{Facts: []string{statusUnreadable(f.AppsReason)}}})
	case len(rows) == 0:
		out.Rows([]say.Row{{Mark: say.MarkNote, Facts: []string{"none"}}})
	default:
		out.Rows(rows)
	}
	out.Phase("seedbox")
	seedbox := []say.Row{statusWiringRow(f), statusStorageRow(f)}
	seedbox = append(seedbox, statusMountRows(f)...)
	seedbox = append(seedbox, statusRootRows(f)...)
	if f.Failed != nil {
		seedbox = append([]say.Row{{
			Mark: say.MarkFailed, Name: f.Failed.Name, Facts: f.Failed.Facts,
			Why: f.Failed.Why, Command: f.Failed.Command,
		}}, seedbox...)
	}
	if f.Unfinished.Command != "" {
		seedbox = append([]say.Row{{
			Mark: say.MarkNeeds, Name: f.Name, Facts: []string{f.Unfinished.Fact()}, Command: statusFinishCommand(f),
		}}, seedbox...)
	}
	out.Rows(append(statusIPv6Rows(f), seedbox...))
}

func statusFinishCommand(f statusFacts) string {
	if f.Unfinished.Command == release.CommandUpdate {
		return "sudo box update"
	}
	return statusApplyCommand
}

// statusCode is the command's answer: 0 healthy, 1 a problem listed, 2 nothing
// could be read. The screen itself does not change with it.
func statusCode(f statusFacts) int {
	switch {
	case f.Unreachable:
		return 2
	case statusProblemCount(f) > 0:
		return 1
	}
	return 0
}

// statusProblemCount is what the summary counts and the exit code reports: a failed
// release, a not-ready instance or one box stopped and never started again (#550, #554), a failed
// wiring run, a volume at 90% used, or a failed update. Holds, pins, missing
// guard and restarts on a ready app are information.
func statusProblemCount(f statusFacts) int {
	n := 0
	if f.Failed != nil {
		n++
	}
	if f.Unfinished.Command != "" {
		n++
	}
	if f.IPv6 == bootstrap.IPv6SetupInterrupted {
		n++
	}
	if f.AppsReason == "" {
		for _, app := range f.Apps {
			_, _, signInPending := wiring.SignInPending(f.Wiring.Steps, app.App)
			if !app.Updating && (!app.Ready && (!app.Starting || signInPending) || app.StoppedToCopy || app.Restoring) {
				n++
			}
		}
	}
	if f.WiringReason == "" && f.Wiring.Status != "" && f.Wiring.Status != "ok" {
		n++
	}
	// An app the files switch on that the release does not run waits on a person.
	n += len(statusWaitingApps(f))
	for _, v := range f.Storage {
		if v.Full() {
			n++
		}
	}
	if step := f.State.LastStep; step != nil && step.Outcome == update.OutcomeFailed {
		n++
	}
	return n
}

// statusHeader is line one: box's own version, what the box is called, and what
// it is on.
func statusHeader(f statusFacts) string {
	segments := []string{"box"}
	if f.BoxVersion != "" {
		segments[0] += " " + f.BoxVersion
	}
	if f.Domain != "" {
		segments = append(segments, f.Domain)
	}
	return strings.Join(append(segments, statusRelease(f)), " · ")
}

// statusSummary is line two: the problem count, then the segments the one line had,
// in docs/box.md's order. The held segment is omitted when nothing is held.
func statusSummary(f statusFacts) string {
	segments := []string{statusProblems(f), statusGuard(f), statusLastUpdate(f.State)}
	if skipped := statusSkipped(f.State); skipped != "" {
		segments = append(segments, skipped)
	}
	segments = append(segments, statusNextCheck(f))
	if held := statusHeld(f); held != "" {
		segments = append(segments, held)
	}
	return "  " + strings.Join(segments, "   ")
}

// statusProblems is the count a person reads first: a glyph and a noun, never a
// phrase. A cluster that cannot be read is neither ok nor a count.
func statusProblems(f statusFacts) string {
	if f.Unreachable {
		return "● unknown"
	}
	n := statusProblemCount(f)
	if n == 0 {
		return "● ok"
	}
	if n == 1 {
		return "● 1 problem"
	}
	return fmt.Sprintf("● %d problems", n)
}

// statusRelease is Helm's version or "?"; the rest of the screen needs no cluster.
func statusRelease(f statusFacts) string {
	switch {
	case f.Unreachable:
		return f.Name + " ? (cluster not reachable)"
	case f.Failed != nil:
		return f.Name + " ? (" + strings.Join(f.Failed.Facts, ", ") + ")"
	case f.Installed == "":
		return f.Name + " ? (no release is deployed)"
	default:
		return f.Name + " " + f.Installed
	}
}

// statusUnreadable is a block that could not be read: one clause, in brackets.
func statusUnreadable(reason string) string {
	return "? (" + reason + ")"
}

// statusLastUpdate is the last step in local time and how it ended.
func statusLastUpdate(state update.State) string {
	step := state.LastStep
	if step == nil {
		return "last update none"
	}
	line := fmt.Sprintf("last update %s → %s %s %s", step.From, step.To,
		step.At.Local().Format("Jan 2 15:04"), step.Outcome)
	if len(step.RolledBack) > 0 && step.Outcome == update.OutcomeOK {
		line += ", " + strings.Join(step.RolledBack, ", ") + " rolled back"
	}
	if step.Gate != "" && step.Outcome == update.OutcomeFailed {
		line += " (" + step.Gate + ")"
	}
	return line
}

// statusSkipped is the last timer wake another command kept out, beside the update it
// would have made. It is a wait, not a problem: it never changes the exit code.
func statusSkipped(state update.State) string {
	skip := state.Skipped
	if skip == nil {
		return ""
	}
	return "last check skipped " + skip.At.Local().Format("Jan 2 15:04") + ": " + skip.Reason
}

// statusNextCheck is off, not installed, within the interval, or a clock time.
func statusNextCheck(f statusFacts) string {
	switch {
	case !f.Timer:
		return "timer off"
	case !f.TimerInstalled:
		return "timer not installed"
	case f.State.Due(f.Now, f.Interval):
		return fmt.Sprintf("next check within %dm", hostconf.WakeInterval)
	default:
		return "next check ~" + f.State.LastCheck.Add(f.Interval).Local().Format("15:04")
	}
}

// statusGuard is the guard's line: on, off, or the question box has not asked
// yet. A host box recorded as unable to filter packets is never "on", whatever
// root's file says: the table is not there.
func statusGuard(f statusFacts) string {
	switch {
	case !f.GuardSet:
		return "guard not set (box bootstrap sets it)"
	case !f.Guard:
		return "guard off"
	case f.GuardCannot:
		return "guard off · kernel can't filter"
	default:
		return "guard on"
	}
}

// statusHeld names each held thing and why: "held" alone says nothing to do.
func statusHeld(f statusFacts) string {
	var parts []string
	if f.HoldBox {
		parts = append(parts, "box")
	}
	for _, version := range update.OfferedHeld(f.State.Failed, f.BoxVersion, f.Installed) {
		parts = append(parts, "release "+version+" (failed)")
	}
	if f.State.AppArmorFailed != "" {
		parts = append(parts, "AppArmor change (failed)")
	}
	for _, app := range update.HeldPins(f.State.PinsFailed) {
		parts = append(parts, app+" (update failed)")
	}
	for _, h := range f.Holds {
		parts = append(parts, fmt.Sprintf("%s (rolled back from %s)", h.App, h.Avoiding.Label()))
	}
	seenHeld := map[string]bool{}
	for _, h := range f.State.Playback {
		if h.App == "" || seenHeld[h.App] {
			continue
		}
		seenHeld[h.App] = true
		parts = append(parts, h.App)
	}
	if len(parts) == 0 {
		return ""
	}
	return "held: " + strings.Join(parts, ", ")
}

const statusApplyCommand = "sudo box apply"

const statusStoppedToCopy = "stopped: update interrupted"

// statusAppRows lists every instance the release runs, ready ones included: the
// image it is on, then its state, then what keeps it there. A row that is not
// ready names the command that shows why.
func statusAppRows(f statusFacts) []say.Row {
	rows := make([]say.Row, 0, len(f.Apps))
	for _, app := range f.Apps {
		row := say.Row{Mark: say.MarkNote, Name: app.Name, State: statusImageTag(app.Image)}
		// An app that keeps no accounts of its own and cannot sign in is not a fault to
		// read the log for: the receipt's row is the fix, and the same sentence apply
		// refuses with. A ready app is the sign-in proved, whatever the receipt says.
		step, detail, signInPending := wiring.SignInPending(f.Wiring.Steps, app.App)
		switch {
		case app.Updating:
			row.Facts = []string{"updating"}
		case app.StoppedToCopy:
			row.Mark, row.Facts = say.MarkNeeds, []string{statusStoppedToCopy}
			row.Command = statusFinishCommand(f)
		case app.Restoring:
			row.Mark, row.Facts = say.MarkNeeds, []string{"stopped: rollback interrupted"}
			row.Command = statusFinishCommand(f)
		case signInPending && !app.Ready:
			row.Mark, row.Facts = say.MarkNeeds, []string{"not ready: " + step + " is pending"}
			row.Why, row.Command = detail, statusFinishCommand(f)
		case app.Starting:
			row.Facts = []string{"starting"}
		case app.Scaled:
			row.Facts = []string{"scaled to zero"}
		case app.NoPod:
			row.Mark, row.Facts = say.MarkFailed, []string{"not ready: no pod"}
			row.Command = logsCommand(app.Name)
		case app.Ready:
			row.Facts = []string{statusReadyFact(app, f.Now)}
		default:
			row.Mark, row.Facts = say.MarkFailed, []string{statusNotReadyFact(app, f.Now, f.Booted)}
			row.Command = logsCommand(app.Name)
		}
		for _, fact := range []string{statusHold(f, app.App), statusPin(f, app.App), statusPlaybackFact(f, app.App)} {
			if fact != "" {
				row.Facts = append(row.Facts, fact)
			}
		}
		rows = append(rows, row)
	}
	// A playback hold outliving its app's row (an app that is not running) is
	// still a row here so status names every held app from update.json.
	shown := make(map[string]bool, len(f.Apps))
	for _, app := range f.Apps {
		shown[app.App] = true
	}
	for _, h := range f.State.Playback {
		if h.App == "" || shown[h.App] {
			continue
		}
		shown[h.App] = true
		rows = append(rows, say.Row{Mark: say.MarkNeeds, Name: h.App, Facts: []string{statusPlaybackFact(f, h.App)}})
	}
	// An app the values switch on that the release does not run is one box holds off,
	// and the receipt says why: the files keep what the person asked for.
	for _, wait := range statusWaitingApps(f) {
		rows = append(rows, say.Row{
			Mark: say.MarkNeeds, Name: wait.App, State: "waiting",
			Facts: []string{wait.Step + " is pending"}, Why: wait.Detail, Command: statusFinishCommand(f),
		})
	}
	return append(rows, statusOffRows(f)...)
}

// statusOffRows is the apps box turned off and nobody has turned on since. Information, not a
// problem: the exit code does not count one (#576).
func statusOffRows(f statusFacts) []say.Row {
	if f.AppsReason != "" {
		return nil
	}
	var rows []say.Row
	for _, off := range f.Off {
		if slices.ContainsFunc(f.Apps, func(app update.Instance) bool { return app.Name == off.Name }) {
			continue
		}
		row := say.Row{Mark: say.MarkNeeds, Name: off.Name, State: stateOff, Facts: []string{off.Fact}, Command: off.Command}
		if len(off.Log) > 0 {
			row.Command = "sudo " + logsCommand(off.Name)
		}
		rows = append(rows, row)
	}
	return rows
}

// statusWaitingApp is an app the values switch on and the release does not run
// because box has not proved its sign-in: it is held off rather than started to fail.
type statusWaitingApp struct {
	App, Step, Detail string
}

// statusWaitingApps is those apps, in name order.
func statusWaitingApps(f statusFacts) []statusWaitingApp {
	running := make(map[string]bool, len(f.Apps))
	for _, app := range f.Apps {
		running[app.App] = true
	}
	var out []statusWaitingApp
	for _, app := range f.Granted {
		if running[app] {
			continue
		}
		if step, detail, pending := wiring.SignInPending(f.Wiring.Steps, app); pending {
			out = append(out, statusWaitingApp{App: app, Step: step, Detail: detail})
		}
	}
	return out
}

// shellRunning is one toolbox pod `box shell` holds open: its name, and when box created
// it.
type shellRunning struct {
	Name  string
	Since time.Time
}

// statusShellRows is one line per open shell, under the apps it sits beside: a shell
// someone left running is a row, not a mystery.
func statusShellRows(f statusFacts) []say.Row {
	rows := make([]say.Row, 0, len(f.Shells))
	for _, shell := range f.Shells {
		rows = append(rows, say.Row{
			Mark:  say.MarkNote,
			Name:  shell.Name,
			Facts: []string{"shell pod, up " + say.Duration(f.Now.Sub(shell.Since))},
		})
	}
	return rows
}

// readShells is the open shells in one namespace: a pod that has ended is not one.
func readShells(ctx context.Context, cs kubernetes.Interface, namespace string) []shellRunning {
	list, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: shellRoleLabel + "=" + shellRole})
	if err != nil {
		return nil
	}
	out := make([]shellRunning, 0, len(list.Items))
	for _, pod := range list.Items {
		switch pod.Status.Phase {
		case corev1.PodSucceeded, corev1.PodFailed:
			continue
		}
		out = append(out, shellRunning{Name: pod.Name, Since: shellCreatedAt(pod)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// statusImageTag is a row's image column: the tag the app runs, or the digest
// when the image names only one, short enough for a column.
func statusImageTag(image snapshot.ImageRef) string {
	if image.Tag != "" {
		return image.Tag
	}
	if image.Digest == "" {
		return ""
	}
	hex := strings.TrimPrefix(image.Digest, "sha256:")
	if len(hex) > 8 {
		hex = hex[:8]
	}
	return "@sha256:" + hex
}

// statusPin is what a pinned app says at the end of its row: the tag it follows,
// or just that it is pinned when a digest freezes it.
func statusPin(f statusFacts, app string) string {
	p, ok := f.Pins[app]
	switch {
	case !ok:
		return ""
	case p.Tag != "" && p.Digest == "":
		return "pinned (follows " + p.Tag + ")"
	default:
		return "pinned"
	}
}

// statusHold is a held app's row ending, worded as the summary's held segment is.
func statusHold(f statusFacts, app string) string {
	for _, h := range f.Holds {
		if h.App == app {
			return "held: rolled back from " + h.Avoiding.Label()
		}
	}
	return ""
}

// statusPlaybackFact is a playback-held app's row ending, worded as the summary's
// held segment is: "held: update waiting for 1 stream until ..." or "held: update
// waiting until ... (pod changes beyond its image)".
func statusPlaybackFact(f statusFacts, app string) string {
	for _, h := range f.State.Playback {
		if h.App != app {
			continue
		}
		line := "held: update waiting"
		if !h.Whole && h.Streams > 0 {
			word := "streams"
			if h.Streams == 1 {
				word = "stream"
			}
			line = fmt.Sprintf("held: update waiting for %d %s", h.Streams, word)
		}
		if !h.Deadline.IsZero() {
			line += " until " + h.Deadline.Local().Format("Jan 2 15:04")
		}
		if h.Whole {
			reason := h.Reason
			if reason == "" {
				reason = "pod changes beyond its image"
			}
			line += " (" + reason + ")"
		}
		return line
	}
	return ""
}

// statusReadyFact is how long the pod has been ready, and how often its container
// restarted on the way there: a restarted ready app is information, not a problem.
func statusReadyFact(app update.Instance, now time.Time) string {
	line := "ready"
	if age := statusAge(app.Since, now); age != "" {
		line += " " + age
	}
	if app.Restarts > 0 {
		line += ", " + statusCount(int(app.Restarts), "restart")
	}
	return line
}

// statusNotReadyFact is why, from the container's own state and, when the pod waits for the
// box's login, from the init container that holds it there.
func statusNotReadyFact(app update.Instance, now, booted time.Time) string {
	switch {
	// Ahead of the restarts: a reboot counts as one, and nothing is restarting here.
	case app.LoginWaiting:
		return "not ready: " + app.LoginWait
	case app.RestartedByReboot(booted):
		line := "not ready: " + statusStarting(app.Reason)
		if app.LoginWait != "" {
			line += ", " + app.LoginWait
		}
		return line
	case app.Restarts > 0:
		line := fmt.Sprintf("not ready: restarting (%d×", app.Restarts)
		if !app.LastRestart.IsZero() {
			line += ", last " + statusAgo(app.LastRestart, now)
		}
		line += ")"
		if app.LoginWait != "" {
			line += ", " + app.LoginWait
		}
		return line
	case app.LoginWait != "":
		return "not ready: " + app.LoginWait
	case app.Reason != "":
		return "not ready: " + app.Reason
	default:
		return "not ready"
	}
}

// statusStarting is an app on its way up, or what its container waits on when that is not
// part of a normal start.
func statusStarting(reason string) string {
	switch reason {
	case "", "ContainerCreating", "PodInitializing":
		return "starting"
	default:
		return reason
	}
}

// statusWiringRow is the last run: when it ended, and what it did or where it
// stopped.
func statusWiringRow(f statusFacts) say.Row {
	row := say.Row{Name: "wiring"}
	switch {
	case f.WiringReason != "":
		row.Facts = []string{statusUnreadable(f.WiringReason)}
	case f.Wiring.Status == "ok":
		if n := statusWiringPending(f.Wiring); n > 0 {
			verb := "wait"
			if n == 1 {
				verb = "waits"
			}
			row.Mark = say.MarkNeeds
			row.Facts = []string{fmt.Sprintf("pending %s, %s %s on a person",
				statusAt(f.Wiring.FinishedAt), statusCount(n, "check"), verb)}
			break
		}
		row.Mark = say.MarkDone
		row.Facts = []string{"ok " + statusAt(f.Wiring.FinishedAt) + ", " + statusWiringDid(f.Wiring)}
	case f.Wiring.Status == "":
		row.Facts = []string{statusUnreadable("no wiring receipt")}
	default:
		row.Mark = say.MarkFailed
		row.Facts = []string{f.Wiring.Status + " " + statusAt(f.Wiring.FinishedAt) + ", " + statusWiringStopped(f.Wiring)}
	}
	return row
}

// statusWiringPending is how many checks wait on a person: the receipt is ok but
// not done until every one of them is.
func statusWiringPending(res wiring.Result) int {
	n := 0
	for _, step := range res.Steps {
		if step.Result == "pending" {
			n++
		}
	}
	return n
}

// statusWiringDid is what a passing run changed, folded to one clause.
func statusWiringDid(res wiring.Result) string {
	if n := res.Writes.Created + res.Writes.Updated; n > 0 {
		return statusCount(n, "write")
	}
	return "nothing to change"
}

// statusWiringStopped names the check a failed run stopped at.
func statusWiringStopped(res wiring.Result) string {
	for _, step := range res.Steps {
		if step.Result == "failed" {
			return step.Name
		}
	}
	if res.Error != "" {
		return res.Error
	}
	return "a check failed"
}

// statusStorageRow is both host paths on one line: what each holds, or where it
// could not be read. A granted mount gets a row of its own, below: it is another
// directory, not another root.
func statusStorageRow(f statusFacts) say.Row {
	row := say.Row{Name: "storage"}
	facts := make([]string, 0, len(f.Storage))
	for _, v := range f.Storage {
		if v.Mount != "" {
			continue
		}
		if v.Err != "" {
			facts = append(facts, v.Kind+" "+v.Path+" "+statusUnreadable(v.Err))
			continue
		}
		facts = append(facts, fmt.Sprintf("%s %s %s of %s (%d%%)",
			v.Kind, v.Path, space.Human(v.Used), space.Human(v.Total), v.Percent()))
	}
	if len(facts) == 0 {
		facts = []string{statusUnreadable("the grant names no storage")}
	}
	row.Facts = facts
	if statusStorageFull(f) {
		row.Mark = say.MarkNeeds
	}
	return row
}

// statusRootRows is the box root's row when its key is one bootstrap replaces.
// Information, not a problem: the exit code does not count it.
func statusRootRows(f statusFacts) []say.Row {
	if f.RootKey == "" {
		return nil
	}
	return []say.Row{{
		Mark: say.MarkNeeds, Name: "root CA", State: f.RootKey + " key",
		Facts: []string{"bootstrap replaces it with a P-384 root"}, Command: sudoBootstrap,
	}}
}

// statusMountRows is one row per granted mount: its name and the host directory it
// serves, and a problem when that directory is at the threshold.
func statusMountRows(f statusFacts) []say.Row {
	var rows []say.Row
	for _, v := range f.Storage {
		if v.Mount == "" {
			continue
		}
		row := say.Row{Name: "mount " + v.Mount, Facts: []string{v.Path}}
		if v.Err != "" {
			row.Facts = []string{v.Path + " " + statusUnreadable(v.Err)}
		} else if v.Full() {
			row.Mark = say.MarkNeeds
			row.Facts = []string{fmt.Sprintf("%s %s of %s (%d%%)",
				v.Path, space.Human(v.Used), space.Human(v.Total), v.Percent())}
		}
		rows = append(rows, row)
	}
	return rows
}

// statusStorageFull says whether any volume the row prints is at the problem
// threshold, which also makes the run exit 1.
func statusStorageFull(f statusFacts) bool {
	for _, v := range f.Storage {
		if v.Full() {
			return true
		}
	}
	return false
}

// statusCount is "1 write" and "3 writes": the regular ending, which is every noun
// the screen counts with.
func statusCount(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// statusAt is a moment in local time, to the minute.
func statusAt(at time.Time) string {
	if at.IsZero() {
		return "?"
	}
	return at.Local().Format("Jan 2 15:04")
}

// statusAge is how long something has been up: days once there are days, because an
// app ready for a week reads better than one that has been ready 168h.
func statusAge(since, now time.Time) string {
	if since.IsZero() {
		return ""
	}
	d := now.Sub(since)
	if d < 0 {
		d = 0
	}
	if days := int(d.Hours()) / 24; days >= 1 {
		return fmt.Sprintf("%dd", days)
	}
	return say.Duration(d)
}

// statusAgo is when something last happened, from now.
func statusAgo(at, now time.Time) string {
	d := now.Sub(at)
	if d < 0 {
		d = 0
	}
	if days := int(d.Hours()) / 24; days >= 1 {
		return fmt.Sprintf("%dd ago", days)
	}
	return say.Duration(d) + " ago"
}

// logsCommand is the command that shows why an app is not ready.
func logsCommand(instance string) string { return "box logs " + instance }

// statusFlags are status's flags, including the dev unit directory.
type statusFlags struct {
	record     *string
	grantPath  *string
	valuesPath *string
	kubeconfig *string
}

func addStatusFlags(fs *flag.FlagSet) *statusFlags {
	valuesDefault := ""
	if home, err := os.UserHomeDir(); err == nil {
		valuesDefault = seedbox.ValuesPath(home)
	}
	return &statusFlags{
		record:     fs.String("record", bootstrap.RecordPath, "the cluster record (default: "+bootstrap.RecordPath+")"),
		grantPath:  fs.String("grant", seedbox.GrantPath("root"), "the grant file (default: "+seedbox.GrantPath("root")+")"),
		valuesPath: fs.String("values", valuesDefault, valuesUsage),
		kubeconfig: fs.String("kubeconfig", "", "use this kubeconfig and no other"),
	}
}

func runStatus(ctx context.Context, args []string) {
	// --unit-dir is a dev switch: the unit location on another host.
	unitDir, args, err := takeDevFlag(args, "unit-dir")
	if err != nil {
		fatal(err, 2)
	}
	if unitDir == "" {
		unitDir = hostconf.UnitDir
	}
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	usageFor(fs, statusHelp)
	o := addStatusFlags(fs)
	if err := parseNoArgs(fs, "status", args); err != nil {
		fatal(err, 2)
	}
	out := &say.Plain{W: os.Stdout, Err: os.Stderr}
	os.Exit(statusRun(ctx, o, unitDir, out, statusSources{Cluster: clusterReader(o), StatFS: hostRoom, Booted: hostBooted}))
}

// statusRun is the command without its process: it writes the screen and answers
// with the exit code, so a test can read both.
func statusRun(ctx context.Context, o *statusFlags, unitDir string, out *say.Plain, src statusSources) int {
	facts, err := readStatus(ctx, o, unitDir, src)
	if err != nil {
		out.Error(present(err))
		return 2
	}
	statusScreen(facts, out)
	return statusCode(facts)
}

// statusSources are the two reads a test hands a fake: the cluster and the host's
// free space.
type statusSources struct {
	Cluster statusRead
	StatFS  statusFS
	// Booted is the host's boot time; zero when unknown.
	Booted func() time.Time
}

// statusFS is one path's total and available bytes, as statfs answers.
type statusFS func(path string) (total, free int64, err error)

// hostRoom is the host's statfs for one path.
func hostRoom(path string) (int64, int64, error) {
	info, err := setup.LinuxPathHost{}.StatFS(path)
	if err != nil {
		return 0, 0, err
	}
	return info.Total, info.Free, nil
}

// hostBooted is when this host booted, from the kernel's stat file.
func hostBooted() time.Time {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	return parseBooted(string(raw))
}

// parseBooted is the btime line of /proc/stat; zero when there is none.
func parseBooted(stat string) time.Time {
	for line := range strings.Lines(stat) {
		value, ok := strings.CutPrefix(line, "btime ")
		if !ok {
			continue
		}
		secs, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || secs <= 0 {
			return time.Time{}
		}
		return time.Unix(secs, 0)
	}
	return time.Time{}
}

// readStatus reads files and, under one deadline, the cluster.
func readStatus(ctx context.Context, o *statusFlags, unitDir string, src statusSources) (statusFacts, error) {
	facts := statusFacts{BoxVersion: version, Name: release.ReleaseName, Now: time.Now()}
	if src.Booted != nil {
		facts.Booted = src.Booted()
	}

	sb, err := seedbox.Load(*o.grantPath, *o.valuesPath)
	if err != nil {
		return facts, err
	}
	namespace, err := sb.Namespace()
	if err != nil {
		return facts, err
	}
	facts.Domain = grantDomain(sb)
	conf, _, err := hostconf.Load(hostconf.Path(*o.record))
	if err != nil {
		return facts, err
	}
	facts.Timer, facts.Interval, facts.HoldBox = conf.Timer, conf.Interval, conf.HoldBox
	facts.Guard, facts.GuardSet = conf.Guard, conf.GuardSet
	// A record that does not parse is still the fact; one box cannot open at all
	// is not evidence either way, so it is left alone.
	if _, found, _ := hostguard.ReadCannotFilter(guardStatePath()); found {
		facts.GuardCannot = true
	}
	facts.IPv6 = bootstrap.ReadIPv6Setup(bootstrap.IPv6SetupPath(*o.record))
	facts.Pins = valuePins(sb)
	facts.Granted = switchedOnApps(sb)
	if _, err := os.Stat(unitDir + string(os.PathSeparator) + hostconf.TimerFile); err == nil {
		facts.TimerInstalled = true
	}
	state, err := update.FileState{Path: update.FilePath(*o.record)}.Load()
	if err != nil {
		return facts, err
	}
	facts.State = state

	volumes, err := sb.Storage()
	if err != nil {
		return facts, err
	}
	facts.Storage = readStorage(volumes, src.StatFS)

	// Holds live beside the config root; no grant holds nothing.
	if root, err := update.ConfigRoot(sb); err == nil {
		holds, err := snapshot.LoadHolds(root)
		if err != nil {
			return facts, err
		}
		facts.Holds = holds
		if off, err := snapshot.LoadOff(root); err == nil {
			facts.Off = off
		}
	}

	// A failed cluster read is an answer; the other blocks still print.
	cluster, unreachable, err := readCluster(ctx, statusClusterTimeout, func(ctx context.Context) (clusterFacts, error) {
		return src.Cluster(ctx, namespace)
	})
	if err != nil {
		return facts, err
	}
	facts.Unreachable = unreachable
	if unreachable {
		facts.AppsReason, facts.WiringReason = "cluster not reachable", "cluster not reachable"
		return facts, nil
	}
	facts.Installed, facts.Failed = cluster.Release.ChartVersion, cluster.Failed
	if !cluster.Release.Unfinished.Running {
		facts.Unfinished = cluster.Release.Unfinished
	}
	facts.Apps, facts.AppsReason = cluster.Apps, cluster.AppsReason
	facts.Wiring, facts.WiringReason = cluster.Wiring, cluster.WiringReason
	facts.RootKey = cluster.RootKey
	return facts, nil
}

// statusStorage is one host volume: what statfs answered, or why it could not.
type statusStorage struct {
	Kind string
	// Mount is a granted mount's name, empty for the two roots.
	Mount string
	Path  string
	Used  int64
	Total int64
	Free  int64
	Err   string
}

// statusFullAt is where a volume is a problem: at or above this share used.
const statusFullAt = 90

// Percent is how much of the volume is used, as the screen prints it.
func (s statusStorage) Percent() int {
	if s.Total <= 0 {
		return 0
	}
	return int(math.Round(100 * float64(s.Used) / float64(s.Total)))
}

// Full says whether the volume is at the problem threshold.
func (s statusStorage) Full() bool {
	return s.Err == "" && s.Total > 0 && s.Percent() >= statusFullAt
}

// readStorage is the host's room for each volume, one statfs each. A volume it
// cannot read is that path's `?`: the other path still answers.
func readStorage(volumes []seedbox.Volume, statfs statusFS) []statusStorage {
	out := make([]statusStorage, 0, len(volumes))
	for _, v := range volumes {
		s := statusStorage{Kind: v.Kind, Mount: v.Mount, Path: v.Path}
		total, free, err := statfs(v.Path)
		switch {
		case err != nil:
			s.Err = statusClause(err)
		case total <= 0:
			s.Err = "the filesystem reports no room"
		default:
			s.Total, s.Free, s.Used = total, free, total-free
		}
		out = append(out, s)
	}
	return out
}

// switchedOnApps is the apps the values switch on, sorted: what the person asked for,
// which an app box holds off is not in the release to show.
func switchedOnApps(sb *seedbox.Seedbox) []string {
	apps, _ := sb.Values.Map()["apps"].(map[string]any)
	var out []string
	for app, entry := range apps {
		fields, _ := entry.(map[string]any)
		if on, _ := fields["enabled"].(bool); on {
			out = append(out, app)
		}
	}
	sort.Strings(out)
	return out
}

// clusterFacts is what one cluster read answers.
type clusterFacts struct {
	Release release.ReleaseState
	// Failed is the release when Helm does not read it as deployed.
	Failed *say.Subject
	// Apps is every instance; AppsReason is the block's clause when the list
	// could not be read.
	Apps       []update.Instance
	AppsReason string
	// Shells are the toolbox pods a `box shell` holds open.
	Shells []shellRunning
	// Wiring is the receipt; WiringReason is the block's clause when it could not
	// be read.
	Wiring       wiring.Result
	WiringReason string
	// RootKey is the anchor's key when bootstrap would replace it.
	RootKey string
}

// statusRead is the cluster read; a test hands it one that never answers.
type statusRead func(ctx context.Context, namespace string) (clusterFacts, error)

// clusterReader is the real read: the release from Helm, then one clientset for the
// workloads and the receipt, so all three share the caller's deadline.
func clusterReader(o *statusFlags) statusRead {
	return func(ctx context.Context, namespace string) (clusterFacts, error) {
		kc, err := resolveKubeconfig(*o.kubeconfig, *o.record)
		if err != nil {
			return clusterFacts{}, err
		}
		helm, err := release.NewHelmWithTimeout(kc, namespace, release.ReleaseName, statusClusterTimeout)
		if err != nil {
			return clusterFacts{}, err
		}
		var out clusterFacts
		out.Release, err = helm.State(ctx)
		// A failed release is a cluster that answered, and its subject is the answer.
		if failed, ok := say.SubjectOf(err); ok {
			out.Failed = &failed
		} else if err != nil {
			return clusterFacts{}, err
		}
		cs, err := kube.Clientset(kc)
		if err != nil {
			return clusterFacts{}, fmt.Errorf("cluster client for %s: %w", namespace, err)
		}
		out.Apps, err = update.NewWorkloadsFor(namespace, release.ReleaseName, cs).Instances(ctx)
		if err != nil {
			out.AppsReason = clientClause(err)
		}
		out.Shells = readShells(ctx, cs, namespace)
		out.Wiring, out.WiringReason = readWiring(ctx, cs, namespace)
		// A box without the anchor (Let's Encrypt) or one the read missed says nothing.
		if cm, err := cs.CoreV1().ConfigMaps(namespace).Get(ctx, platform.HostCAName, metav1.GetOptions{}); err == nil {
			out.RootKey = platform.AnchorKeyOutdated([]byte(cm.Data[platform.HostCAKey]))
		}
		return out, nil
	}
}

// readWiring is `<release>-wiring`'s status.json, parsed with the Job's own type.
func readWiring(ctx context.Context, cs kubernetes.Interface, namespace string) (wiring.Result, string) {
	cm, err := cs.CoreV1().ConfigMaps(namespace).Get(ctx, release.ReleaseName+"-wiring", metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return wiring.Result{}, "no wiring receipt"
	case err != nil:
		return wiring.Result{}, clientClause(err)
	}
	raw := cm.Data["status.json"]
	if strings.TrimSpace(raw) == "" {
		return wiring.Result{}, "no wiring receipt"
	}
	var res wiring.Result
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return wiring.Result{}, "the receipt is not status.json"
	}
	return res, ""
}

// clientClause is an API error as the one clause a block prints: the cause, never
// the object path the row already names.
func clientClause(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "the cluster did not answer in " + statusClusterTimeout.String()
	case apierrors.IsForbidden(err):
		return "not allowed to read it"
	case apierrors.IsUnauthorized(err):
		return "the kubeconfig is not accepted"
	case apierrors.IsNotFound(err):
		return "it is not there"
	default:
		return "can't read it"
	}
}

// statusClause is a host error as its one clause: a path error's cause, not its
// path.
func statusClause(err error) string {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err.Error()
	}
	return err.Error()
}

// statusClusterTimeout bounds the screen's one cluster read, all three of its
// requests together. Helm's release storage reads with a context of its own
// (context.Background()), so it is set as client-go's per-request timeout as well
// as this deadline: the deadline is what the read is judged by, the timeout is what
// stops a server that never answers.
const statusClusterTimeout = 10 * time.Second

// readCluster runs the one cluster read under the budget. A server that ran out of
// time is "cluster not reachable", not an error, so the rest of the screen still
// prints. A Ctrl-C stays an error -- it is not an answer about the cluster.
func readCluster(ctx context.Context, timeout time.Duration, read func(context.Context) (clusterFacts, error)) (clusterFacts, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	facts, err := read(ctx)
	switch {
	case err == nil:
		return facts, false, nil
	case errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.DeadlineExceeded):
		return clusterFacts{}, false, err
	default:
		return clusterFacts{}, true, nil
	}
}

// valuePin is one app's image pin as the values file writes it: a tag to follow, or
// a digest to freeze.
type valuePin struct {
	Tag    string
	Digest string
}

// valuePins is the apps the user's values file pins an image for. It is read from
// the values document itself, not from a chart's effective values, because status
// asks no registry.
func valuePins(sb *seedbox.Seedbox) map[string]valuePin {
	pins := map[string]valuePin{}
	apps, _ := sb.Values.Map()["apps"].(map[string]any)
	for app, entry := range apps {
		fields, _ := entry.(map[string]any)
		image, _ := fields["image"].(map[string]any)
		tag, _ := image["tag"].(string)
		digest, _ := image["digest"].(string)
		tag, digest = strings.TrimSpace(tag), strings.TrimSpace(digest)
		if tag == "" && digest == "" {
			continue
		}
		pins[app] = valuePin{Tag: tag, Digest: digest}
	}
	return pins
}
