package main

// lock.go is the one place a command's lock is decided: what it takes before it
// runs, which grant names its config root, and what it says when the lock is busy.
// A command that writes takes the lock shared, so writers still run beside each
// other; `box preset` takes it exclusive.

import (
	"errors"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/boxlock"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/update"
)

// The lines a busy lock leaves: the command that holds it, and the way out.
const (
	presetBusyLine = "box preset is running: try again when it ends"
	writerBusyLine = "another box command is running: try again when it ends"
)

// The command names this table spells that no other file does yet, including
// `preset`, which another change adds to the dispatch.
const (
	bootstrapCmd = "bootstrap"
	initCmd      = "init"
	applyCmd     = "apply"
	updateCmd    = "update"
	rollbackCmd  = "rollback"
	statusCmd    = "status"
	presetCmd    = "preset"
	hostGuardCmd = "host-guard"
)

// commandLocks is every command's decision. A command that writes is shared; one
// that only reads takes none.
var commandLocks = map[string]boxlock.Mode{
	bootstrapCmd: boxlock.ModeShared,
	configureCmd: boxlock.ModeShared,
	initCmd:      boxlock.ModeShared,
	applyCmd:     boxlock.ModeShared,
	updateCmd:    boxlock.ModeShared,
	rollbackCmd:  boxlock.ModeShared,
	pinCommand:   boxlock.ModeShared,
	unpinCommand: boxlock.ModeShared,
	migrateCmd:   boxlock.ModeShared,
	presetCmd:    boxlock.ModeExclusive,
	statusCmd:    boxlock.ModeNone,
	// The timer runs host-guard, which writes the host's packet filter and no
	// seedbox file: there is no config root to lock.
	hostGuardCmd: boxlock.ModeNone,
}

// heldLock keeps this run's lock reachable for as long as the process lives: an
// unreachable *os.File is closed by its finalizer, which would drop the flock
// before the command had finished.
var heldLock *boxlock.Lock

// takeCommandLock takes the lock a command runs under. A non-empty busy line is
// the refusal to print, and code the exit it takes; the command does not run. A
// nil lock and no line is a command that takes none, or a host with no grant yet.
func takeCommandLock(command string, args []string) (lock *boxlock.Lock, busy string, code int, err error) {
	mode, ok := commandLockMode(command, args)
	if !ok || mode == boxlock.ModeNone {
		return nil, "", 0, nil
	}
	// Help and a dry run change nothing, so neither waits for a writer.
	if helpRequested(args) || flagOn(args, "dry-run") {
		return nil, "", 0, nil
	}
	configRoot, ok := configRootOf(grantFromArgs(args))
	if !ok {
		return nil, "", 0, nil
	}
	l, err := take(configRoot, mode)
	if errors.Is(err, boxlock.ErrBusy) {
		if mode == boxlock.ModeExclusive {
			return nil, writerBusyLine, 1, nil
		}
		// Shared locks nest, so only the exclusive holder can refuse a writer:
		// the next timer wake tries again, every other command stops.
		if command == updateCmd && flagOn(args, "timer") {
			return nil, presetBusyLine, 0, nil
		}
		return nil, presetBusyLine, 1, nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	return l, "", 0, nil
}

// take waits for no lock: both calls return ErrBusy rather than block.
func take(configRoot string, mode boxlock.Mode) (*boxlock.Lock, error) {
	if mode == boxlock.ModeExclusive {
		return boxlock.Exclusive(configRoot)
	}
	return boxlock.Shared(configRoot)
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
		return boxlock.ModeShared, true
	}
	return boxlock.ModeNone, true
}

// grantFromArgs finds the grant a command will read: --grant or -grant, in
// either spelling, last one wins. The default is the one root's commands use.
func grantFromArgs(args []string) string {
	path := seedbox.GrantPath("root")
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--grant" || arg == "-grant":
			if i+1 < len(args) {
				path = args[i+1]
				i++
			}
		case strings.HasPrefix(arg, "--grant="):
			path = strings.TrimPrefix(arg, "--grant=")
		case strings.HasPrefix(arg, "-grant="):
			path = strings.TrimPrefix(arg, "-grant=")
		}
	}
	return path
}

// configRootOf reads the grant's config root. A grant that is absent, unparseable
// or names no config path is no lock: the command itself reports the grant.
func configRootOf(grantPath string) (string, bool) {
	sb, err := seedbox.Load(grantPath, "")
	if err != nil {
		return "", false
	}
	root, err := update.ConfigRoot(sb)
	if err != nil || root == "" {
		return "", false
	}
	return root, true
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
