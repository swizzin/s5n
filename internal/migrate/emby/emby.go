// Package emby rewrites the media paths a migrated Emby stored in data/library.db:
// MediaItems.Path, every item's own path, and ItemExtradata.Value, the JSON holding
// a collection folder's LibraryOptions and the PathInfos the server serves a library
// from. 4.10.3.0 keeps both there and no library options file
// (testdata/emby-4.10.3.0.db is a database it wrote), so there is nothing in
// root/default to read. Paths under the app's own /config, /cache and /tmp are its
// state, left alone and not gaps. Check writes nothing; Write makes exactly what
// Check reported, in one transaction.
package emby

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

func init() {
	rewrite.Register("emby", rewriter{})
}

const (
	// dbFile is the database relative to the config directory, which is Emby's
	// programdata (-programdata /config, apps/emby/entrypoint.sh:19 at 7af34cc1).
	dbFile = "data/library.db"
	// mediaItems is the table an item's own path is in (MediaItems.Path); its Id is
	// the key the extradata rows use.
	mediaItems = "MediaItems"
	// libraryOptions is the ExtradataTypes name a collection folder's own options
	// are stored under; the type id is the app's to choose, so the row is read by
	// name.
	libraryOptions = "LibraryOptions"
	// pathColumn is the column the item's path is written to.
	pathColumn = "Path"
)

// internalPrefixes hold the app's own state (the programdata is /config, so its
// caches and playlists are too): not media, so skipped before the plan is asked,
// even if a rule would cover them.
var internalPrefixes = []string{"/config", "/cache", "/tmp"}

type rewriter struct{}

// edit is one item row's new value, keyed by the row's own id.
type edit struct {
	id    int64
	value string
}

// extraEdit is one extradata row's new value: an item has at most one of each
// type, and both columns are the row's key.
type extraEdit struct {
	item  int64
	kind  int64
	value string
}

type analysis struct {
	app        string
	in         rewrite.Input
	changes    map[string]int // "MediaItems.Path" -> count
	uncover    []plan.Uncovered
	itemEdits  []edit
	extraEdits []extraEdit
	notes      []string
}

func (r rewriter) Check(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	db, err := sqlitedb.OpenReadOnly(ctx, filepath.Join(in.Dir, dbFile))
	if err != nil {
		return rewrite.Report{}, err
	}
	defer db.Close()
	a, err := analyseRows(ctx, in, db)
	if err != nil {
		return rewrite.Report{}, err
	}
	return a.report(), nil
}

func (r rewriter) Write(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	db, err := sqlitedb.OpenReadWrite(ctx, filepath.Join(in.Dir, dbFile))
	if err != nil {
		return rewrite.Report{}, err
	}
	defer db.Close()
	a, err := analyseRows(ctx, in, db)
	if err != nil {
		return rewrite.Report{}, err
	}
	// A gap means the plan does not say where a path goes; writing the rest would
	// leave a database that disagrees with itself, so nothing is written.
	if len(a.uncover) > 0 {
		return a.report(), fmt.Errorf("%s: %d stored paths have no rule in the plan; nothing was written", dbFile, len(a.uncover))
	}
	if err := a.apply(ctx, db); err != nil {
		return rewrite.Report{}, err
	}
	return a.report(), nil
}

// analyseRows reads every row once and decides what to write, the same code in
// both passes, so Write can only make what Check reported.
func analyseRows(ctx context.Context, in rewrite.Input, db *sql.DB) (*analysis, error) {
	a := &analysis{app: in.App, in: in, changes: map[string]int{}}
	if err := a.items(ctx, db); err != nil {
		return nil, err
	}
	if err := a.libraries(ctx, db); err != nil {
		return nil, err
	}
	return a, nil
}

// items reads every row that holds a path: the app leaves the path of an item it
// does not store on disk (a collection folder's own row) null.
func (a *analysis) items(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT Id, "+pathColumn+" FROM "+mediaItems+" WHERE "+pathColumn+" IS NOT NULL")
	if err != nil {
		return fmt.Errorf("read %s: %w", mediaItems, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var stored string
		if err := rows.Scan(&id, &stored); err != nil {
			return fmt.Errorf("read %s: %w", mediaItems, err)
		}
		next, ok := rewritePath(a.in, a, mediaItems+"."+pathColumn, stored)
		if !ok {
			continue
		}
		a.itemEdits = append(a.itemEdits, edit{id: id, value: next})
		a.changes[mediaItems+"."+pathColumn]++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read %s: %w", mediaItems, err)
	}
	return nil
}

// libraries reads every collection folder's own options: a library's roots are in
// the LibraryOptions JSON, and the server answers /Library/VirtualFolders from it.
func (a *analysis) libraries(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `
		SELECT e.ItemId, e.ExtradataTypeId, e.Value
		FROM ItemExtradata e
		JOIN ItemExtradataTypes t ON t.ExtradataTypeId = e.ExtradataTypeId
		WHERE t.Name = ?`, libraryOptions)
	if err != nil {
		return fmt.Errorf("read the %s rows: %w", libraryOptions, err)
	}
	defer rows.Close()
	for rows.Next() {
		var e extraEdit
		if err := rows.Scan(&e.item, &e.kind, &e.value); err != nil {
			return fmt.Errorf("read the %s rows: %w", libraryOptions, err)
		}
		next, changed, err := rewriteJSON(a.in, a, "ItemExtradata.Value", e.value)
		if err != nil {
			return fmt.Errorf("%s row %d: %w", libraryOptions, e.item, err)
		}
		if !changed {
			continue
		}
		e.value = next
		a.extraEdits = append(a.extraEdits, e)
		a.changes["ItemExtradata.Value"]++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the %s rows: %w", libraryOptions, err)
	}
	return nil
}

// rewritePath maps one stored path; ok is false when it is not media (internal,
// relative, empty) or already where the rule wants it.
func rewritePath(in rewrite.Input, a *analysis, where, stored string) (string, bool) {
	if strings.TrimSpace(stored) == "" || !filepath.IsAbs(stored) {
		return stored, false
	}
	for _, prefix := range internalPrefixes {
		if stored == prefix || strings.HasPrefix(stored, prefix+"/") {
			return stored, false
		}
	}
	next, covered := in.Plan.Rewrite(in.App, stored)
	if !covered {
		a.uncover = append(a.uncover, plan.Uncovered{App: in.App, File: dbFile, Key: where, Path: stored})
		return stored, false
	}
	if next == stored {
		return stored, false
	}
	return next, true
}

// rewriteJSON rewrites every string in a JSON document that is an absolute path,
// keeping the document's shape: only the strings change.
func rewriteJSON(in rewrite.Input, a *analysis, where, document string) (string, bool, error) {
	var doc any
	if err := json.Unmarshal([]byte(document), &doc); err != nil {
		// A column that is not JSON is the app's own data, not this package's.
		return document, false, nil
	}
	changed := false
	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case string:
			next, ok := rewritePath(in, a, where, t)
			if ok {
				changed = true
				return next
			}
			return t
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
			return t
		case map[string]any:
			for k := range t {
				t[k] = walk(t[k])
			}
			return t
		}
		return v
	}
	walk(doc)
	if !changed {
		return document, false, nil
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return document, false, err
	}
	return string(out), true, nil
}

// report renders the pass in a stable order.
func (a *analysis) report() rewrite.Report {
	rep := rewrite.Report{App: a.app, Uncovered: a.uncover, Notes: a.notes}
	where := make([]string, 0, len(a.changes))
	for k := range a.changes {
		where = append(where, k)
	}
	sort.Strings(where)
	for _, k := range where {
		rep.Changes = append(rep.Changes, rewrite.Change{File: dbFile, Where: k, What: "path", Count: a.changes[k]})
	}
	sort.Slice(rep.Uncovered, func(i, j int) bool { return rep.Uncovered[i].String() < rep.Uncovered[j].String() })
	return rep
}

// apply writes the rows in one transaction: half a rewrite is a database whose
// items and libraries disagree.
func (a *analysis) apply(ctx context.Context, db *sql.DB) error {
	if len(a.itemEdits)+len(a.extraEdits) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin %s: %w", dbFile, err)
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction rolls back to a no-op
	for _, e := range a.itemEdits {
		//nolint:gosec // the table and column are constants in this file, never a stored value
		if _, err := tx.ExecContext(ctx, "UPDATE "+mediaItems+" SET "+pathColumn+" = ? WHERE Id = ?", e.value, e.id); err != nil {
			return fmt.Errorf("update %s.%s row %d: %w", mediaItems, pathColumn, e.id, err)
		}
	}
	for _, e := range a.extraEdits {
		//nolint:gosec // the table and column are constants in this file, never a stored value
		if _, err := tx.ExecContext(ctx, "UPDATE ItemExtradata SET Value = ? WHERE ItemId = ? AND ExtradataTypeId = ?", e.value, e.item, e.kind); err != nil {
			return fmt.Errorf("update ItemExtradata.Value row %d: %w", e.item, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s: %w", dbFile, err)
	}
	return nil
}
