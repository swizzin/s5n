// Package jellyfin rewrites the media paths a migrated Jellyfin stored: the rows in
// data/jellyfin.db -- BaseItems.Path (Entities/BaseItemEntity.cs) and BaseItems.Data,
// the JSON blob holding a library's roots (MediaBrowser.Model/Configuration/
// LibraryOptions.cs, PathInfos) -- and the files each library keeps its own options
// in, root/default/<name>/, which is what the server serves a library from (the
// data directory is JELLYFIN_DATA_DIR, so these sit beside config/ and data/). Paths under the app's own /config, /cache
// and /tmp are its state, left alone and not gaps. Check writes nothing; Write
// makes exactly what Check reported, in one transaction.
package jellyfin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/mediaroot"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

func init() {
	rewrite.Register("jellyfin", sqlitedb.Rewriter(func(rewrite.Input) string { return dbFile }, analyse))
}

const (
	// dbFile is the database relative to the config directory, whose
	// JELLYFIN_DATA_DIR is /config.
	dbFile = "data/jellyfin.db"
	// baseItems is the entity's own mapped table name (BaseItemEntity.cs).
	baseItems = "BaseItems"
	// pathColumn and dataColumn are the two columns it writes, named as the
	// entity's properties are.
	pathColumn = "Path"
	dataColumn = "Data"
)

// internalPrefixes hold the app's own state (the root folder row is
// /config/root, transcodes go to the cache): not media, so skipped before the
// plan is asked, even if a rule would cover them.
var internalPrefixes = []string{"/config", "/cache", "/tmp"}

// edit is one row's new value, keyed by the row's own id.
type edit struct {
	id    string
	value string
}

type analysis struct {
	app       string
	in        rewrite.Input
	changes   map[string]int // "BaseItems.Path" -> count
	uncover   []plan.Uncovered
	pathEdits []edit
	dataEdits []edit
	// libraryEdits are whole-file rewrites of a library's own options, and
	// fileChanges counts them per file for the report.
	libraryEdits []fileEdit
	fileChanges  []fileChange
	notes        []string
}

// fileChange is one library file's count, in the report's shape.
type fileChange struct {
	file, where string
	count       int
}

// fileEdit is one library file as it will be, and the bytes it had: the options
// XML and a .mblink are not databases, so each is written back whole.
type fileEdit struct {
	file    string // relative to the staged config, for the report
	rewrote string
}

func analyse(ctx context.Context, in rewrite.Input, db *sql.DB) (sqlitedb.Analysis, error) {
	a, err := analyseRows(ctx, in, db)
	if err != nil {
		return nil, err
	}
	if err := a.libraries(in); err != nil {
		return nil, err
	}
	if err := a.network(in); err != nil {
		return nil, err
	}
	return a, nil
}

// analyseRows reads every row once and decides what to write, the same code in
// both passes, so Write can only make what Check reported.
func analyseRows(ctx context.Context, in rewrite.Input, db *sql.DB) (*analysis, error) {
	a := &analysis{app: in.App, in: in, changes: map[string]int{}}
	rows, err := db.QueryContext(ctx, "SELECT Id, "+pathColumn+", "+dataColumn+" FROM "+baseItems)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", baseItems, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var path, data sql.NullString
		if err := rows.Scan(&id, &path, &data); err != nil {
			return nil, fmt.Errorf("read %s: %w", baseItems, err)
		}
		if path.Valid {
			if next, ok := rewritePath(in, a, baseItems+"."+pathColumn, path.String); ok {
				a.pathEdits = append(a.pathEdits, edit{id: id, value: next})
				a.changes[baseItems+"."+pathColumn]++
			}
		}
		if data.Valid && strings.TrimSpace(data.String) != "" {
			next, changed, err := rewriteJSON(in, a, baseItems+"."+dataColumn, data.String)
			if err != nil {
				return nil, fmt.Errorf("%s.%s row %s: %w", baseItems, dataColumn, id, err)
			}
			if changed {
				a.dataEdits = append(a.dataEdits, edit{id: id, value: next})
				a.changes[baseItems+"."+dataColumn]++
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", baseItems, err)
	}
	return a, nil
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

// libraries reads every library's own options: the options.xml the server builds a
// library from and the .mblink naming the directory it is. The database's copy is
// rebuilt from these, so a run that edited only the database leaves every library
// on the source's paths -- the server answers /Library/VirtualFolders from here.
func (a *analysis) libraries(in rewrite.Input) error {
	edits, uncovered, err := mediaroot.Analyse(in)
	if err != nil {
		return fmt.Errorf("jellyfin: %w", err)
	}
	for _, u := range uncovered {
		if strings.HasSuffix(u.File, ".mblink") && path.Base(u.File) != path.Base(path.Dir(u.File))+".mblink" {
			a.notes = append(a.notes, mediaroot.Note(u))
			continue
		}
		a.uncover = append(a.uncover, u)
	}
	for _, e := range edits {
		a.libraryEdits = append(a.libraryEdits, fileEdit{file: e.File, rewrote: e.Rewrote})
		a.fileChanges = append(a.fileChanges, fileChange{file: e.File, where: e.Where, count: e.Count})
	}
	return nil
}

const networkFile = "config/network.xml"

var (
	certificatePath = regexp.MustCompile(`<CertificatePath>[^<]+</CertificatePath>`)
	baseURL         = regexp.MustCompile(`<BaseUrl>[^<]+</BaseUrl>`)
)

func (a *analysis) network(in rewrite.Input) error {
	raw, err := os.ReadFile(filepath.Join(in.Dir, filepath.FromSlash(networkFile)))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("jellyfin: %s: %w", networkFile, err)
	}
	rewrote := string(raw)
	for _, setting := range []string{"RequireHttps", "EnableHttps"} {
		rewrote = strings.ReplaceAll(rewrote, "<"+setting+">true</"+setting+">", "<"+setting+">false</"+setting+">")
	}
	rewrote = certificatePath.ReplaceAllString(rewrote, "<CertificatePath />")
	if rewrote != string(raw) {
		a.notes = append(a.notes, "jellyfin: its own HTTPS is turned off, because box serves it over HTTPS")
	}
	if at := baseURL.ReplaceAllString(rewrote, "<BaseUrl />"); at != rewrote {
		rewrote = at
		a.notes = append(a.notes, "jellyfin: its base URL is removed, because box gives it a name of its own")
	}
	if rewrote != string(raw) {
		a.libraryEdits = append(a.libraryEdits, fileEdit{file: networkFile, rewrote: rewrote})
	}
	return nil
}

// writeLibraries writes back every library file this pass rewrote, after the
// database: a file that fails leaves the run's other half on disk, which the next
// run reads as it is.
func (a *analysis) writeLibraries() error {
	for _, e := range a.libraryEdits {
		path := filepath.Join(a.in.Dir, filepath.FromSlash(e.file))
		if err := os.WriteFile(path, []byte(e.rewrote), 0o644); err != nil { //nolint:forbidigo // the staged copy of a file the app wrote
			return fmt.Errorf("jellyfin: write %s: %w", e.file, err)
		}
	}
	return nil
}

// Report renders the pass in a stable order.
func (a *analysis) Report() rewrite.Report {
	rep := rewrite.Report{App: a.app, Uncovered: a.uncover, Notes: a.notes, KeepsPassword: mediaroot.SetUp(a.in.Dir)}
	where := make([]string, 0, len(a.changes))
	for k := range a.changes {
		where = append(where, k)
	}
	sort.Strings(where)
	for _, k := range where {
		rep.Changes = append(rep.Changes, rewrite.Change{File: dbFile, Where: k, What: "path", Count: a.changes[k]})
	}
	for _, fc := range a.fileChanges {
		rep.Changes = append(rep.Changes, rewrite.Change{File: fc.file, Where: fc.where, What: "path", Count: fc.count})
	}
	sort.Slice(rep.Uncovered, func(i, j int) bool { return rep.Uncovered[i].String() < rep.Uncovered[j].String() })
	return rep
}

// Apply writes the rows in one transaction and then the library files: half a
// rewrite is a database whose items and library disagree.
func (a *analysis) Apply(ctx context.Context, db *sql.DB) error {
	if len(a.pathEdits)+len(a.dataEdits) > 0 {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin %s: %w", dbFile, err)
		}
		defer tx.Rollback() //nolint:errcheck // a committed transaction rolls back to a no-op
		for _, e := range a.pathEdits {
			//nolint:gosec // the table and column are constants in this file, never a stored value
			if _, err := tx.ExecContext(ctx, "UPDATE "+baseItems+" SET "+pathColumn+" = ? WHERE Id = ?", e.value, e.id); err != nil {
				return fmt.Errorf("update %s.%s row %s: %w", baseItems, pathColumn, e.id, err)
			}
		}
		for _, e := range a.dataEdits {
			//nolint:gosec // the table and column are constants in this file, never a stored value
			if _, err := tx.ExecContext(ctx, "UPDATE "+baseItems+" SET "+dataColumn+" = ? WHERE Id = ?", e.value, e.id); err != nil {
				return fmt.Errorf("update %s.%s row %s: %w", baseItems, dataColumn, e.id, err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit %s: %w", dbFile, err)
		}
	}
	return a.writeLibraries()
}
