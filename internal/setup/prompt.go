package setup

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/settingsdirs"
)

// ErrCancelled says the operator stopped: Ctrl-D, "q", or the prompter's own
// gesture. Nothing has been written, and box prints "oh heck, nvm", not an error.
var ErrCancelled = errors.New("cancelled")

// Prompter is `box configure`'s whole UI and the seam a terminal UI replaces without
// touching the flow: the order, defaults, validation and writes all live above it,
// so a TUI only renders. LinePrompt is the reference; another implementation must
// keep the same contract, returning ErrCancelled for its cancel gesture and never
// echoing a Secret.
type Prompter interface {
	// Input asks for one line of text. Validate is the flow's rule: a prompter
	// shows its error and asks again rather than deciding.
	Input(f Input) (string, error)
	// Secret asks for a value that must not appear on screen. Optional means an
	// empty answer is fine.
	Secret(f Secret) (string, error)
	// Confirm asks yes or no; Default is the answer to an empty line.
	Confirm(f Confirm) (bool, error)
	// Select picks exactly one option, by value.
	Select(f Select) (string, error)
	// MultiSelect picks any number of options, starting from Selected.
	MultiSelect(f MultiSelect) ([]string, error)
	// Note shows a block of text: what init found, not a question.
	Note(text string) error
}

// Stepper is an optional extension: a prompter that shows progress hears which
// piece of the flow the next answer belongs to, before it asks. Nothing is decided
// by it.
type Stepper interface {
	// Step is the step the next field belongs to, out of this run's total, and its
	// question as a line of chrome. The field still carries its own label.
	Step(n, total int, question string)
}

// Sectioner is an optional extension: a prompter with a header hears the section
// its questions belong to before the first of them, so a page under a flow that
// drew another section's header names this one.
type Sectioner interface {
	Section(name string)
}

// PathChecker is an optional extension for the path report, the one thing init
// shows that is more than a line of text: a prompter that can style it gets the
// structure instead of Note(check.Text()).
type PathChecker interface {
	ShowPathCheck(check PathCheck) error
}

// Input is one line of free text. Key is the values path it answers, so an error
// names which answer is wrong.
type Input struct {
	Key      string
	Prompt   string
	Help     string
	Default  string
	Validate func(string) error
	// Record is a note a prompter with a transcript shows beside the answer, in
	// parentheses ("web login"), so the line says which of two accounts it is.
	// LinePrompt has no record to annotate and ignores it.
	Record string
}

// Secret is one line that must not be echoed. Optional allows an empty answer;
// without it, an empty line is asked again.
type Secret struct {
	Key      string
	Prompt   string
	Help     string
	Optional bool
	// Empty is what a prompter's record line says when an optional answer was left
	// blank, in place of the hidden value: "none", "box makes one". The line
	// prompt prints no record and ignores it.
	Empty string
}

// Confirm is one yes/no question. Default is what an empty line takes, and the
// button a terminal UI focuses first.
type Confirm struct {
	Prompt  string
	Default bool
	// Affirmative and Negative label the two buttons; empty is the prompter's own
	// "yes" and "no". The line prompt always prints y/n.
	Affirmative string
	Negative    string
}

// Option is one entry of a Select or MultiSelect.
type Option struct {
	Value string
	Label string
	Help  string
}

// Select is one choice out of Options; Default is the value an empty answer
// takes, and Help an optional line under the question.
type Select struct {
	Key     string
	Prompt  string
	Help    string
	Options []Option
	Default string
}

// MultiSelect is any number of choices: Selected is what a re-run shows preselected,
// Min the smallest acceptable answer (0 means any).
type MultiSelect struct {
	Key      string
	Prompt   string
	Options  []Option
	Selected []string
	Min      int
}

// PathHost is the host filesystem as init sees it: the probes the path report is
// built from and the two writes it may make. An interface, so the flow runs against
// a fixture and no test touches a real host path.
type PathHost interface {
	// Stat reports one path. A missing path is fs.ErrNotExist, not a failure: init's
	// job is to notice it.
	Stat(path string) (FileInfo, error)
	// Lstat reports one path without following a symlink: box never reads through a
	// link when it walks a seedbox's files (docs/box.md), so the target's owner is
	// never taken for the box's.
	Lstat(path string) (FileInfo, error)
	// StatFS reports the free space of the filesystem holding path.
	StatFS(path string) (FSInfo, error)
	// MountInfo lists the host's mounts, the way /proc/self/mountinfo does.
	MountInfo() ([]Mount, error)
	// ReadDir lists at most max entries, plus whether there are more: the cap keeps
	// the "what is already there" summary cheap on a tree with a million files.
	ReadDir(path string, max int) ([]DirEntry, bool, error)
	// CanWrite asks the kernel whether uid:gid can write and search root as a pod
	// would, or name inside it when name is not empty: the modes, groups, ACLs and a
	// read-only mount all count. A link at name is unknown, and unknown never refuses.
	CanWrite(root, name string, uid, gid int) Access
	// MakeRoot makes a root that is not there yet, and reports whether it made one:
	// the nearest directory that exists is opened once and every level below it is
	// made inside that handle, and the root itself is given to uid:gid.
	MakeRoot(path string, uid, gid int) (bool, error)
	// Owned is whether box could anchor its writes on dir: the rule safefs.OpenOwned
	// applies, so a question refuses what the write after it would refuse, before a
	// person has answered the rest.
	Owned(dir string, uid int) error
	// Resolve is the path a name really has: the links in the part of it that is there
	// followed and the part that is not re-appended. A name that is or passes through a
	// link is answered once, so nothing below it works in a path the kernel would take
	// somewhere else.
	Resolve(path string) (string, error)
	// Own does a settings-directory plan under root: a missing directory created, one
	// with another owner given to uid:gid, every name resolved from a handle on root.
	Own(root string, plan settingsdirs.Plan, uid, gid int) (created, given []string, err error)
	// Users reads the host's passwd entries for the default tree's account lookup.
	Users() ([]homeguard.User, error)
	// HomeBase reads the configured HOME base for a new account.
	HomeBase() (HomeBase, error)
	// HomeProblem refuses a directory that is a passwd home or holds account markers.
	HomeProblem(dir string) string
	// MakeUserRoot makes the default tree's per-user directory root:gid, 0750.
	MakeUserRoot(path string, gid int) (bool, error)
}

// FileInfo is what init needs from a stat: directory, link, owner.
type FileInfo struct {
	IsDir bool
	// Symlink is set by Lstat for a path that is itself a link; Stat never sets it.
	Symlink bool
	Mode    fs.FileMode
	UID     int
	GID     int
}

// FSInfo is the free space of one filesystem.
type FSInfo struct {
	Free  int64
	Total int64
}

// Mount is one entry of /proc/self/mountinfo, reduced to what the report says.
type Mount struct {
	Major, Minor int
	Point        string
	FSType       string
	Source       string
}

// MajorMinor is the device in the one column a path row has for it: the kernel's
// own major:minor, since a device node's name is not in the table.
func (m Mount) MajorMinor() string {
	if m.Point == "" {
		return "-"
	}
	return fmt.Sprintf("%d:%d", m.Major, m.Minor)
}

// DirEntry is one name in a directory, with the size a file adds to the summary.
type DirEntry struct {
	Name  string
	IsDir bool
	Size  int64
}
