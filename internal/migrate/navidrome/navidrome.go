// Package navidrome rewrites the music paths a migrated Navidrome stored in its
// database: the one library's root, every track's file, an album's embedded-art
// backing file, an imported playlist's .m3u and an artwork row's source file. The
// users, their playlists, play counts and stars are keys and counters, so they
// stay as they are. 0.65.0 keeps the music root in `library.path` rather than in
// its config (persistence/library_repository.go:146-162 at v0.65.0: StoreMusicFolder
// syncs that row from MusicFolder on every start), so this is the only place the
// folder is stored. Check writes nothing; Write makes exactly what Check reported,
// in one transaction.
package navidrome

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

func init() {
	rewrite.Register("navidrome", rewriter{})
}

const (
	// dbFile is the database relative to the data folder, which is the chart's
	// config directory (ND_DATAFOLDER=/config): consts/consts.go:14 at v0.65.0
	// names navidrome.db in DataFolder.
	dbFile = "navidrome.db"

	libraryTable  = "library"
	libraryPath   = "path"
	libraryRemote = "remote_path"
	// remote path is the folder as a client sees it, empty for a plain install
	// (model/library.go:18 at v0.65.0); it is rewritten only where a source set one.
	mediaFileTable    = "media_file"
	mediaFilePath     = "path"
	albumTable        = "album"
	albumEmbedArtPath = "embed_art_path"
	// embed_art_path is the audio file an album's cover was read from, empty on rows
	// the artwork tables have since taken over (model/album.go:24 at v0.65.0).
	playlistTable = "playlist"
	playlistPath  = "path"
	// path is an imported .m3u's own file; empty for a playlist made in the UI
	// (model/playlist.go:34 at v0.65.0).
	artworkTable        = "item_artwork"
	artworkSourcePath   = "source_path"
	artworkKeyKind      = "item_kind"
	artworkKeyItem      = "item_id"
	artworkKeyImageType = "image_type"
	// source_path backs a folder or embedded image (model/artwork.go:57-58 at v0.65.0).
)

type rewriter struct{}

// edit is one row's new value: the columns that identify it and the path column it
// holds. Both are constants in this file, never a stored value.
type edit struct {
	table, column string
	where         []whereValue
	value         string
}

type whereValue struct {
	column string
	value  any
}

type analysis struct {
	app     string
	in      rewrite.Input
	changes map[string]int // "media_file.path" -> count
	uncover []plan.Uncovered
	edits   []edit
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
	// leave a library whose root and tracks disagree, so nothing is written.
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
	for _, t := range []struct {
		table   string
		columns []string
		keys    []string
	}{
		{libraryTable, []string{libraryPath, libraryRemote}, []string{"id"}},
		{mediaFileTable, []string{mediaFilePath}, []string{"id"}},
		{albumTable, []string{albumEmbedArtPath}, []string{"id"}},
		{playlistTable, []string{playlistPath}, []string{"id"}},
		{artworkTable, []string{artworkSourcePath}, []string{artworkKeyKind, artworkKeyItem, artworkKeyImageType}},
	} {
		if err := a.table(ctx, db, t.table, t.columns, t.keys); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// table reads every row of one table and the path columns it holds; a null or
// empty value is a row with nothing stored there, which is not a gap.
func (a *analysis) table(ctx context.Context, db *sql.DB, table string, columns, keys []string) error {
	//nolint:gosec // the table and column names are constants in this file
	query := fmt.Sprintf("SELECT %s FROM %s", strings.Join(append(append([]string{}, keys...), columns...), ", "), table)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		strs := make([]sql.NullString, len(keys)+len(columns))
		ptrs := make([]any, len(strs))
		for i := range strs {
			ptrs[i] = &strs[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return fmt.Errorf("read %s: %w", table, err)
		}
		where := make([]whereValue, len(keys))
		for i := range keys {
			where[i] = whereValue{column: keys[i], value: strs[i].String}
		}
		for i, column := range columns {
			stored := strs[len(keys)+i]
			if !stored.Valid || strings.TrimSpace(stored.String) == "" {
				continue
			}
			next, ok := a.rewritePath(table+"."+column, stored.String)
			if !ok {
				continue
			}
			a.edits = append(a.edits, edit{table: table, column: column, where: where, value: next})
			a.changes[table+"."+column]++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read %s: %w", table, err)
	}
	return nil
}

// rewritePath maps one stored path; ok is false when it is not an absolute path or
// already where the rule wants it.
func (a *analysis) rewritePath(where, stored string) (string, bool) {
	if !strings.HasPrefix(stored, "/") {
		return stored, false
	}
	next, covered := a.in.Plan.Rewrite(a.app, stored)
	if !covered {
		a.uncover = append(a.uncover, plan.Uncovered{App: a.app, File: dbFile, Key: where, Path: stored})
		return stored, false
	}
	if next == stored {
		return stored, false
	}
	return next, true
}

// report renders the pass in a stable order.
func (a *analysis) report() rewrite.Report {
	rep := rewrite.Report{App: a.app, Uncovered: a.uncover}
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
// library and tracks disagree on where the music is.
func (a *analysis) apply(ctx context.Context, db *sql.DB) error {
	if len(a.edits) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin %s: %w", dbFile, err)
	}
	defer tx.Rollback() //nolint:errcheck // a committed transaction rolls back to a no-op
	for _, e := range a.edits {
		conds := make([]string, len(e.where))
		args := make([]any, 0, len(e.where)+1)
		args = append(args, e.value)
		for i, w := range e.where {
			conds[i] = w.column + " = ?"
			args = append(args, w.value)
		}
		//nolint:gosec // the table and columns are constants in this file, never a stored value
		stmt := fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s", e.table, e.column, strings.Join(conds, " AND "))
		if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
			return fmt.Errorf("update %s.%s: %w", e.table, e.column, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s: %w", dbFile, err)
	}
	return nil
}
