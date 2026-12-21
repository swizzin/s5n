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
	"io/fs"
	"os"
	"path/filepath"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/safefs"
)

// journalRoot is where box keeps one journal per plan, beside the snapshots.
// A custom snapshot path still journals here: the journal is a host record,
// not part of the archive.
const journalRoot = "/var/lib/s5n/migrate"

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

// Journal is `<root>/<plan-id>/journal.json`: the plan digest and every move
// planned before the first rename, plus any directories the run created.
type Journal struct {
	Plan        string         `json:"plan"`
	Entries     []JournalEntry `json:"entries,omitempty"`
	Link        *JournalLink   `json:"link,omitempty"`
	CreatedDirs []string       `json:"createdDirs,omitempty"`
	// RemovedDirs are empty parent directories the library renames removed,
	// which rollback recreates before reversing those renames.
	RemovedDirs []string `json:"removedDirs,omitempty"`
}

// JournalPath is where a plan's journal lives, keyed by the plan's digest so a
// rollback given the snapshot finds the same file.
func JournalPath(planBytes []byte) string {
	return filepath.Join(journalRoot, PlanID(planBytes), journalFileName)
}

// journalPathFor is the journal path this run uses: the fixed host path unless
// a test injected its own.
func journalPathFor(env Env, id string) string {
	if env.JournalPath != "" {
		return env.JournalPath
	}
	return filepath.Join(journalRoot, id, journalFileName)
}

// loadJournal reads a plan's journal. A missing journal is nil, not an error:
// plans without renames never write one, and older runs have State alone.
func loadJournal(path string) (*Journal, error) {
	dir, base := filepath.Dir(path), filepath.Base(path)
	if _, err := os.Lstat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the migration journal %s: %w", path, err)
	}
	anchor, err := safefs.OpenAnchor(dir)
	if err != nil {
		return nil, fmt.Errorf("read the migration journal %s: %w", path, err)
	}
	defer anchor.Close()
	info, err := anchor.Root().Lstat(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the migration journal %s: %w", path, anchor.Err(base, err))
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symbolic link: a migration journal must be root's own file", path)
	}
	raw, err := anchor.Root().ReadFile(base)
	if err != nil {
		return nil, fmt.Errorf("read the migration journal %s: %w", path, anchor.Err(base, err))
	}
	var j Journal
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, fmt.Errorf("%s: %w; a half-written migration journal cannot be trusted, so inspect it before this plan runs again", path, err)
	}
	return &j, nil
}

// saveJournal replaces a plan's journal atomically: 0600, the file fsynced,
// renamed into place, then the directory fsynced. Box runs as root, so the
// file and the directory it makes are root's; atomicfile's WriteInAs keeps the
// owner explicit.
func saveJournal(path string, j *Journal) error {
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return fmt.Errorf("record the migration journal %s: %w", path, err)
	}
	dir, base := filepath.Dir(path), filepath.Base(path)
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:forbidigo // the migration journal is root's own path under /var/lib/s5n/migrate, never the seedbox user's tree
		return fmt.Errorf("create the migration journal directory %s: %w", dir, err)
	}
	anchor, err := safefs.OpenAnchor(dir)
	if err != nil {
		return fmt.Errorf("open the migration journal directory %s: %w", dir, err)
	}
	defer anchor.Close()
	if err := atomicfile.WriteInAs(anchor.Root(), base, append(raw, '\n'), 0o600, 0, 0); err != nil {
		return fmt.Errorf("write the migration journal %s: %w", path, err)
	}
	return nil
}

// journalEntryLabel names an entry the way a refusal or report reads it.
func journalEntryLabel(e JournalEntry) string {
	return e.From + " -> " + e.To
}
