package apply

// journal.go is the write-ahead record of every move a migration makes: the
// home moves, the contract and library renames, the Syncthing folders and the
// ~/data link. It is written root-owned and 0600 before the first rename, and
// each phase change is fsynced through one atomic replace, so a crash at any
// point leaves enough on disk to resume or roll back without guessing.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/safefs"
)

// journalFileName is the one file in a plan's journal directory.
const journalFileName = "journal.json"

// Journal phases for a rename entry.
const (
	journalPlanned    = "planned"
	journalDone       = "done"
	journalRollback   = "rollback"
	journalRolledBack = "rolledback"
)

// Journal link phases.
const (
	linkPlanned  = "planned"
	linkCreated  = "created"
	linkRollback = "rollback"
	linkRemoved  = "removed"
)

// JournalEntry is one directory rename the migration performs: where it starts,
// where it lands, the filesystem id checked before the rename, and how far it
// got.
type JournalEntry struct {
	Kind   string `json:"kind"`
	From   string `json:"from"`
	To     string `json:"to"`
	Device uint64 `json:"device"`
	Phase  string `json:"phase"`
	// Key is the State.Renamed key the rename records, when it has one.
	Key string `json:"key,omitempty"`
}

// JournalLink is the ~/data symlink a home-move migration creates: its path,
// the data root it points at, whether this run created it, and its phase.
type JournalLink struct {
	Path    string `json:"path"`
	Target  string `json:"target"`
	Created bool   `json:"created,omitempty"`
	Phase   string `json:"phase"`
}

// Journal is `<config>/.box/migrate/<plan-id>/journal.json`: the plan digest and
// every move planned before the first rename, plus any directories the run
// created.
type Journal struct {
	Plan        string         `json:"plan"`
	Entries     []JournalEntry `json:"entries,omitempty"`
	Link        *JournalLink   `json:"link,omitempty"`
	CreatedDirs []string       `json:"createdDirs,omitempty"`
	// RemovedDirs are empty parent directories the library renames removed,
	// which rollback recreates before reversing those renames.
	RemovedDirs []string `json:"removedDirs,omitempty"`
}

// journalPath names a plan's journal beside its state record: the same config
// root resolver State and snapshots use, so tests and hosts find one file.
func journalPath(configRoot, id string) string {
	return filepath.Join(stateDir(configRoot, id), journalFileName)
}

// journalName is that journal named inside the config root's handle.
func journalName(id string) string {
	return path.Join(stateName(id), journalFileName)
}

// journalRef is one plan's journal through the config root's handle: every read
// and write goes through that handle, so a .box swapped for a link cannot steer
// the journal out of the config root, and messages name the host path.
type journalRef struct {
	config *safefs.Anchor
	name   string
	path   string
}

// journalFor resolves a plan's journal under the config root it belongs to.
func journalFor(config *safefs.Anchor, configRoot, id string) journalRef {
	return journalRef{config: config, name: journalName(id), path: journalPath(configRoot, id)}
}

// load reads a plan's journal. A missing journal is nil, not an error: plans
// without homeMoves never write one, and older runs have State alone.
func (r journalRef) load() (*Journal, error) { return loadJournal(r.config, r.name) }

// save replaces a plan's journal atomically through the config root's handle.
func (r journalRef) save(j *Journal) error { return saveJournal(r.config, r.name, j) }

// journalOpened is a test seam: it runs after the journal's file is opened and
// before its fd is checked and read, so a test can replace the path and prove
// the checks and read use the one opened file.
var journalOpened = func() {}

// loadJournal opens a plan's journal through the config root's handle, checks
// the opened fd's type, owner and mode, and reads that same fd. A missing
// journal is nil, not an error: plans without homeMoves never write one, and
// older runs have State alone.
func loadJournal(config *safefs.Anchor, name string) (*Journal, error) {
	jpath := config.Path(name)
	// O_NOFOLLOW refuses a link at the journal name; O_NONBLOCK keeps a planted
	// fifo from blocking before the fd's type is checked.
	f, err := config.Root().OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if errors.Is(err, syscall.ELOOP) || strings.Contains(err.Error(), "path escapes from parent") {
			return nil, fmt.Errorf("%s is a symbolic link: a migration journal must be root's own file", jpath)
		}
		return nil, fmt.Errorf("read the migration journal %s: %w", jpath, config.Err(name, err))
	}
	defer f.Close()
	journalOpened()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read the migration journal %s: %w", jpath, config.Err(name, err))
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file: a migration journal must be root's own file", jpath)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
		return nil, fmt.Errorf("%s is not owned by the user running box: a migration journal must be root's own file", jpath)
	}
	if info.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("%s is mode %04o: a migration journal must be 0600", jpath, info.Mode().Perm())
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read the migration journal %s: %w", jpath, config.Err(name, err))
	}
	var j Journal
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, fmt.Errorf("%s: %w; a half-written migration journal cannot be trusted, so inspect it before this plan runs again", jpath, err)
	}
	return &j, nil
}

// saveJournal replaces a plan's journal atomically: 0600, the file fsynced,
// renamed into place, then the directory fsynced. Box runs as root, so the
// file and the directory it makes are root's; atomicfile's WriteInAs keeps the
// owner explicit.
func saveJournal(config *safefs.Anchor, name string, j *Journal) error {
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return fmt.Errorf("record the migration journal %s: %w", config.Path(name), err)
	}
	dir := path.Dir(name)
	if err := config.Root().MkdirAll(dir, 0o700); err != nil { //nolint:forbidigo // the migration journal lives under the config root's state tree, beside the plan's record
		return fmt.Errorf("create the migration journal directory %s: %w", config.Path(dir), config.Err(dir, err))
	}
	if err := atomicfile.WriteInAs(config.Root(), name, append(raw, '\n'), 0o600, 0, 0); err != nil {
		return fmt.Errorf("write the migration journal %s: %w", config.Path(name), err)
	}
	return nil
}

// journalEntryLabel names an entry the way a refusal or report reads it.
func journalEntryLabel(e JournalEntry) string {
	return e.From + " -> " + e.To
}

func (j *Journal) removed(e JournalEntry) bool {
	return e.Phase == journalDone && slices.Contains(j.RemovedDirs, e.To)
}

func (j *Journal) wentHome(e JournalEntry) bool {
	for _, h := range j.Entries {
		if h.Kind == moveKindHome && h.Phase == journalRolledBack && strings.HasPrefix(e.From, h.To+"/") {
			return true
		}
	}
	return false
}

func (j *Journal) needsBack(dir string) bool {
	for _, e := range j.Entries {
		if e.Phase != journalRolledBack && (e.To == dir || strings.HasPrefix(e.From, dir+"/")) {
			return true
		}
	}
	return false
}
