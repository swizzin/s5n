package main

// lock.go is the one place a command's lock is decided: what it takes before it
// runs, which grant names its config root, and what it says when the lock is busy.
// One command that writes runs at a time. Root's own lock is the authoritative one,
// and the seedbox user's is a courtesy root waits for and then goes without.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/boxlock"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/update"
)

const (
	busyLine = "another box command is running: try again when it ends"
	// busyReason is what a skipped timer wake records.
	busyReason = "another box command was running"
	// busyWait outlasts a timer wake that has nothing to do.
	busyWait = 30 * time.Second
)

// The command names this table spells that no other file does.
const (
	bootstrapCmd = "bootstrap"
	initCmd      = "init"
	applyCmd     = "apply"
	updateCmd    = "update"
	rollbackCmd  = "rollback"
	statusCmd    = "status"
	hostGuardCmd = "host-guard"
)

// commandLocks is every command's decision: one that only reads takes no lock.
var commandLocks = map[string]boxlock.Mode{
	bootstrapCmd:  boxlock.ModeWriter,
	configureCmd:  boxlock.ModeWriter,
	initCmd:       boxlock.ModeWriter,
	applyCmd:      boxlock.ModeWriter,
	updateCmd:     boxlock.ModeWriter,
	rollbackCmd:   boxlock.ModeWriter,
	pinCommand:    boxlock.ModeWriter,
	unpinCommand:  boxlock.ModeWriter,
	migrateCmd:    boxlock.ModeWriter,
	presetCommand: boxlock.ModeExclusive,
	installCmd:    boxlock.ModeWriter,
	removeCmd:     boxlock.ModeWriter,
	allowCmd:      boxlock.ModeWriter,
	disallowCmd:   boxlock.ModeWriter,
	statusCmd:     boxlock.ModeNone,
	logsCmd:       boxlock.ModeNone,
	// A shell writes no host file: it creates a pod in the release and deletes it.
	shellCommand: boxlock.ModeNone,
	// The timer runs host-guard, which writes the host's packet filter and no
	// seedbox file: there is no config root to lock.
	hostGuardCmd:  boxlock.ModeNone,
	enableIPv6Cmd: boxlock.ModeWriter,
	chpasswdCmd:   boxlock.ModeWriter,
}

// commandLockHost is the host a command's lock is taken on: this run's euid, root's
// lock directory, and where the courtesy wait's lines go. A test sets it, because a
// test is not root and cannot make root's own directory.
var commandLockHost = func() boxlock.Host {
	return boxlock.Host{
		Root: os.Geteuid() == 0,
		Dir:  boxlock.RootDir,
		UID:  0,
		Warn: func(line string) { fmt.Fprintln(os.Stderr, line) },
	}
}

// heldLock keeps this run's lock reachable for as long as the process lives: an
// unreachable *os.File is closed by its finalizer, which would drop the flock
// before the command had finished.
var heldLock *boxlock.Lock

// takeCommandLock takes the lock a command runs under. A non-empty busy line is
// the refusal to print, and code the exit it takes; the command does not run. A
// nil lock and no line is a command that takes none, or a host with no grant yet.
func takeCommandLock(ctx context.Context, command string, args []string) (lock *boxlock.Lock, busy string, code int, err error) {
	mode, ok := commandLockMode(command, args)
	if !ok || mode == boxlock.ModeNone {
		return nil, "", 0, nil
	}
	// Help, a dry run and a check change nothing, so none waits for a writer.
	if helpRequested(args) || flagOn(args, "dry-run") || (command == updateCmd && flagOn(args, "check")) {
		return nil, "", 0, nil
	}
	configRoot, uid, ok := configRootOf(grantFromArgs(args))
	if !ok {
		return nil, "", 0, nil
	}
	host := commandLockHost()
	timer := command == updateCmd && flagOn(args, "timer")
	if !timer {
		host.Wait = busyWait
	}
	l, err := host.Take(ctx, configRoot, uid, mode)
	if errors.Is(err, boxlock.ErrBusy) {
		// The next timer wake tries again; every other command stops.
		if timer {
			// A user's lock is not recorded: their box is not this record's.
			if host.Root {
				if serr := recordSkip(args, busyReason); serr != nil {
					warnLock(host, "the skipped check is not recorded: "+serr.Error())
				}
			}
			return nil, busyLine, 0, nil
		}
		return nil, busyLine, 1, nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	return l, "", 0, nil
}

// withoutLock lets go of this run's lock while run starts another box, which takes the
// lock itself, and takes it again after.
func withoutLock(ctx context.Context, command string, args []string, run func() error) error {
	if heldLock == nil {
		return run()
	}
	_ = heldLock.Close()
	heldLock = nil
	runErr := run()
	lock, busy, _, err := takeCommandLock(ctx, command, args)
	heldLock = lock
	if busy != "" {
		err = errors.New(busy)
	}
	return errors.Join(runErr, err)
}

// newHelm is the release client. It may clear what a killed run left when this run
// is the only one.
func newHelm(kubeconfig, namespace string) (*release.Helm, error) {
	h, err := release.NewHelm(kubeconfig, namespace, release.ReleaseName)
	if err != nil {
		return nil, err
	}
	h.Alone = heldLock.Alone()
	return h, nil
}

func unfinishedRollbacks(ctx context.Context, w *update.Workloads) ([]update.Unfinished, error) {
	apps, err := w.Unfinished(ctx)
	if err != nil || len(apps) == 0 {
		return nil, err
	}
	if !heldLock.Alone() {
		return nil, fmt.Errorf("%s's rollback may still be running. Try again when it ends", apps[0].App)
	}
	return apps, nil
}

func refuseUnfinished(ctx context.Context, w *update.Workloads) error {
	apps, err := w.Unfinished(ctx)
	if err != nil || len(apps) == 0 {
		return err
	}
	return fmt.Errorf("%s's rollback was interrupted. Run `sudo box apply` first", apps[0].App)
}

func resumeKilled(ctx context.Context, kubeconfig, namespace string, opts release.Options, out say.Reporter) (finished bool, err error) {
	w, err := update.NewWorkloads(kubeconfig, namespace, release.ReleaseName)
	if err != nil {
		return false, err
	}
	unfinished, err := unfinishedRollbacks(ctx, w)
	if err != nil {
		return false, err
	}
	if !heldLock.Alone() {
		return false, nil
	}
	rb := &update.Rollback{Holds: update.FileHolds{}}
	var rows []say.Row
	for _, u := range unfinished {
		if err := rb.Finish(ctx, w, opts, u); err != nil {
			return false, fmt.Errorf("couldn't finish %s's rollback, so it is still stopped: %w", u.App, err)
		}
		rows = append(rows, say.Row{Mark: say.MarkDone, Name: u.App, Facts: []string{"settings restored to finish the rollback"}})
	}
	apps, err := w.StartStopped(ctx)
	if err != nil {
		return false, err
	}
	for _, app := range apps {
		rows = append(rows, say.Row{Mark: say.MarkDone, Name: app, Facts: []string{"started again", "an earlier command was interrupted"}})
	}
	if len(rows) > 0 {
		out.Rows(rows)
	}
	return len(unfinished) > 0, nil
}

func sayLeftStopped(ctx context.Context, kubeconfig, namespace string, out say.Reporter) {
	if heldLock.Alone() {
		return
	}
	w, err := update.NewWorkloads(kubeconfig, namespace, release.ReleaseName)
	if err != nil {
		return
	}
	apps, err := w.LeftStopped(ctx)
	if err != nil || len(apps) == 0 {
		return
	}
	rows := make([]say.Row, 0, len(apps))
	for _, app := range apps {
		rows = append(rows, say.Row{Mark: say.MarkNeeds, Name: app,
			Facts: []string{statusStoppedToCopy}, Command: statusApplyCommand})
	}
	out.Rows(rows)
}

func finishRollbacks(ctx context.Context, o *applyFlags, recordPath, kubeconfig, namespace string, resolver setup.Resolver, yes bool, out say.Reporter) ([]update.Unfinished, error) {
	w, err := update.NewWorkloads(kubeconfig, namespace, release.ReleaseName)
	if err != nil {
		return nil, err
	}
	apps, err := unfinishedRollbacks(ctx, w)
	if err != nil {
		return nil, err
	}
	if len(apps) == 0 {
		_, err := resumeKilled(ctx, kubeconfig, namespace, o.options(), out)
		return nil, err
	}
	installed := *o
	installed.chart = &chartFlags{repo: o.chart.repo, version: new(string)}
	installed.finishing = true
	_, err = applyRoot(ctx, &installed, recordPath, resolver, yes, out, nil)
	return apps, err
}

// recordSkip says in update.json that this wake ran no check because another command
// held the lock; a later completed check clears it.
func recordSkip(args []string, reason string) error {
	path := update.FilePath(flagValue(args, "record", bootstrap.RecordPath))
	store := update.FileState{Path: path}
	state, err := store.Load()
	if err != nil {
		return err
	}
	state.Skipped = &update.Skip{At: time.Now(), Reason: reason}
	return store.Save(state)
}

// warnLock prints one line through the host, which a test leaves quiet or captures.
func warnLock(host boxlock.Host, line string) {
	if host.Warn != nil {
		host.Warn(line)
	}
}

// commandLockMode is one command's decision, with `migrate` answering per
// subcommand: discover reads and takes none, apply and cutover write.
func commandLockMode(command string, args []string) (boxlock.Mode, bool) {
	mode, ok := commandLocks[command]
	if !ok {
		return boxlock.ModeNone, false
	}
	if command != migrateCmd {
		return mode, true
	}
	if len(args) == 0 || isHelpCommand(args[0]) {
		return boxlock.ModeNone, true
	}
	switch args[0] {
	case migrateDiscoverCmd:
		return boxlock.ModeNone, true
	case migrateApplyCmd, migrateCutoverCmd:
		return boxlock.ModeWriter, true
	}
	return boxlock.ModeNone, true
}

// grantFromArgs finds the grant a command will read: --grant or -grant, in
// either spelling, last one wins. The default is the one root's commands use.
func grantFromArgs(args []string) string {
	return seedbox.TranslatePath(flagValue(args, "grant", seedbox.DefaultFiles().Grant))
}

// flagValue finds one flag's value in the arguments, either dash count, bare or
// =value, last one wins; a flag with no value keeps what came before it.
func flagValue(args []string, name, value string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--"+name || arg == "-"+name:
			if i+1 < len(args) {
				value = args[i+1]
				i++
			}
		case strings.HasPrefix(arg, "--"+name+"="):
			value = strings.TrimPrefix(arg, "--"+name+"=")
		case strings.HasPrefix(arg, "-"+name+"="):
			value = strings.TrimPrefix(arg, "-"+name+"=")
		}
	}
	return value
}

// configRootOf reads the grant's config root and the user who owns it. A grant that
// is absent, unparseable or names no config path is no lock: the command itself
// reports the grant.
func configRootOf(grantPath string) (root string, uid int, ok bool) {
	sb, err := seedbox.Load(grantPath, "")
	if err != nil {
		return "", 0, false
	}
	root, err = update.ConfigRoot(sb)
	if err != nil || root == "" {
		return "", 0, false
	}
	uid, ok = sb.Owner()
	if !ok && os.Geteuid() != 0 {
		// A user's command locks a tree it owns; only root needs the grant's answer.
		uid, ok = os.Geteuid(), true
	}
	return root, uid, ok
}

// helpRequested reports a help flag anywhere in the arguments, which changes
// nothing whether or not a writer holds the lock.
func helpRequested(args []string) bool {
	for _, arg := range args {
		if isHelpFlag(arg) {
			return true
		}
	}
	return false
}

// flagOn reads one unregistered boolean flag from the arguments: either dash
// count, bare or =true/false, last one wins.
func flagOn(args []string, name string) bool {
	set := false
	for _, arg := range args {
		switch {
		case arg == "--"+name || arg == "-"+name:
			set = true
		case strings.HasPrefix(arg, "--"+name+"=") || strings.HasPrefix(arg, "-"+name+"="):
			value := arg[strings.Index(arg, "=")+1:]
			if b, err := strconv.ParseBool(value); err == nil {
				set = b
			}
		}
	}
	return set
}
