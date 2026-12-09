// Package navidrome rewrites the music paths a migrated Navidrome stored in its
// database, which 0.65.0 keeps in two shapes. The one library row's root and an
// imported playlist's file are stored whole; every track, and so the album's
// embedded-art path, are stored relative to their library's root
// (model/mediafile.go:257-258 at v0.65.0: AbsolutePath joins LibraryPath with Path,
// and model/mediafile.go:531-539: EmbedArtPath is the track's own Path). So the root
// moves and the tracks are resolved against it, rewritten by the plan and made
// relative again -- which is what carries a track through a rule that maps a
// subdirectory of the source's tree. Users, stars, play counts and playlists are keys
// and counters and are left as they are. Check writes nothing; Write makes exactly
// what Check reported, in one transaction.
package navidrome

import (
	"context"
	"database/sql"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strconv"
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
	mediaFileLibrary  = "library_id"
	albumTable        = "album"
	albumEmbedArtPath = "embed_art_path"
	// embed_art_path is the audio file an album's cover was read from: the track's
	// own relative path, empty on rows the artwork tables have since taken over
	// (model/mediafile.go:531-539, model/album.go:24 at v0.65.0).
	playlistTable = "playlist"
	playlistPath  = "path"
	// path is an imported .m3u's own file, made absolute from the library folder it
	// was found in (core/playlists/parse_nsp.go:18-32 at v0.65.0); empty for a
	// playlist made in the UI (model/playlist.go:34).
	artworkTable        = "item_artwork"
	artworkSourcePath   = "source_path"
	artworkKeyKind      = "item_kind"
	artworkKeyItem      = "item_id"
	artworkKeyImageType = "image_type"
	// source_path backs a folder or embedded image, and is the backing file's whole
	// path (core/artwork/resolve.go:540 at v0.65.0: lib.Abs(path)).
)

type rewriter struct{}

// edit is one row's new value: the table and column it is in, the columns that
// identify the row and their values. All of the names are constants in this file,
// never a stored value.
type edit struct {
	table, column string
	where         []whereValue
	value         string
}

type whereValue struct {
	column string
	value  any
}

// root is one library's directory as the source stored it and as the box keeps it.
type root struct {
	from, to string
}

type analysis struct {
	app     string
	in      rewrite.Input
	roots   map[int]root
	changes map[string]int // "media_file.path" -> count
	uncover []plan.Uncovered
	edits   []edit
	// outside counts the tracks a rule maps somewhere besides the library's own
	// root: a relative path cannot name them there, so they are left as stored.
	outside int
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

// analyseRows reads every row once and decides what to write, the same code in both
// passes, so Write can only make what Check reported.
func analyseRows(ctx context.Context, in rewrite.Input, db *sql.DB) (*analysis, error) {
	a := &analysis{app: in.App, in: in, changes: map[string]int{}, roots: map[int]root{}}
	if err := a.libraries(ctx, db); err != nil {
		return nil, err
	}
	if err := a.mediaFiles(ctx, db); err != nil {
		return nil, err
	}
	if err := a.albums(ctx, db); err != nil {
		return nil, err
	}
	if err := a.absolute(ctx, db, playlistTable, playlistPath, []string{"id"}); err != nil {
		return nil, err
	}
	if err := a.absolute(ctx, db, artworkTable, artworkSourcePath, []string{artworkKeyKind, artworkKeyItem, artworkKeyImageType}); err != nil {
		return nil, err
	}
	return a, nil
}

// libraries reads the one row a library's root is in, rewrites it and keeps the pair
// for the rows stored relative to it.
func (a *analysis) libraries(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT id, "+libraryPath+", "+libraryRemote+" FROM "+libraryTable+" ORDER BY id")
	if err != nil {
		return fmt.Errorf("read %s: %w", libraryTable, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, stored, remote sql.NullString
		if err := rows.Scan(&id, &stored, &remote); err != nil {
			return fmt.Errorf("read %s: %w", libraryTable, err)
		}
		if !id.Valid {
			continue
		}
		next, ok := a.rewriteAbsolute(libraryTable+"."+libraryPath, stored.String)
		if !ok {
			continue
		}
		n, err := strconv.Atoi(id.String)
		if err != nil {
			return fmt.Errorf("%s id %q: %w", libraryTable, id.String, err)
		}
		from := stored.String
		to := next
		if next == stored.String {
			// The rule already points where the row does (a second run): the pair is
			// what the tracks are resolved against either way.
			to = stored.String
		} else {
			a.edit(libraryTable, libraryPath, []whereValue{{column: "id", value: id.String}}, next)
		}
		a.roots[n] = root{from: strings.TrimSuffix(from, "/"), to: strings.TrimSuffix(to, "/")}
		// The client's own view of the same folder is only written when a source
		// set one, and it is a whole path as well.
		if strings.TrimSpace(remote.String) != "" {
			if next, ok := a.rewriteAbsolute(libraryTable+"."+libraryRemote, remote.String); ok {
				a.edit(libraryTable, libraryRemote, []whereValue{{column: "id", value: id.String}}, next)
			}
		}
	}
	return rows.Err()
}

// mediaFiles resolves every track against its library's root, rewrites the whole path
// and stores it relative to the root the library has now.
func (a *analysis) mediaFiles(ctx context.Context, db *sql.DB) error {
	return a.relative(ctx, db, mediaFileTable, mediaFilePath, []string{"id"})
}

// albums does the same for the track an album's cover was read from.
func (a *analysis) albums(ctx context.Context, db *sql.DB) error {
	return a.relative(ctx, db, albumTable, albumEmbedArtPath, []string{"id"})
}

// relative rewrites one table's paths, which 0.65.0 stores relative to the row's
// library root. A library the plan does not place is skipped: its own row is the gap
// the run stops on.
func (a *analysis) relative(ctx context.Context, db *sql.DB, table, column string, keys []string) error {
	//nolint:gosec // the table and column names are constants in this file
	query := fmt.Sprintf("SELECT %s, %s, %s FROM %s", strings.Join(keys, ", "), mediaFileLibrary, column, table)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		values := make([]sql.NullString, len(keys)+2)
		ptrs := make([]any, len(values))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return fmt.Errorf("read %s: %w", table, err)
		}
		stored := values[len(values)-1]
		id, err := strconv.Atoi(values[len(values)-2].String)
		if err != nil {
			continue
		}
		r, known := a.roots[id]
		if !known || strings.TrimSpace(stored.String) == "" {
			continue
		}
		where := make([]whereValue, len(keys))
		for i := range keys {
			where[i] = whereValue{column: keys[i], value: values[i].String}
		}
		next, ok := a.rewriteRelative(table+"."+column, r, stored.String)
		if !ok {
			continue
		}
		a.edit(table, column, where, next)
	}
	return rows.Err()
}

// absolute rewrites one table's paths, which are stored whole.
func (a *analysis) absolute(ctx context.Context, db *sql.DB, table, column string, keys []string) error {
	//nolint:gosec // the table and column names are constants in this file
	query := fmt.Sprintf("SELECT %s, %s FROM %s", strings.Join(keys, ", "), column, table)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return fmt.Errorf("read %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		values := make([]sql.NullString, len(keys)+1)
		ptrs := make([]any, len(values))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return fmt.Errorf("read %s: %w", table, err)
		}
		stored := values[len(values)-1]
		if !stored.Valid || strings.TrimSpace(stored.String) == "" {
			continue
		}
		next, ok := a.rewriteAbsolute(table+"."+column, stored.String)
		if !ok {
			continue
		}
		where := make([]whereValue, len(keys))
		for i := range keys {
			where[i] = whereValue{column: keys[i], value: values[i].String}
		}
		a.edit(table, column, where, next)
	}
	return rows.Err()
}

func (a *analysis) edit(table, column string, where []whereValue, value string) {
	a.edits = append(a.edits, edit{table: table, column: column, where: where, value: value})
	a.changes[table+"."+column]++
}

// rewriteAbsolute maps one whole path; ok is false when it is not absolute or already
// where the rule wants it.
func (a *analysis) rewriteAbsolute(where, stored string) (string, bool) {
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

// rewriteRelative maps one path stored against a library's root: the whole path is
// rewritten by the plan, and what lands under the library's new root is stored
// relative to it again. A row a rule sends outside that root cannot be spelled
// relatively; it is left as stored and counted, because the next scan drops it.
func (a *analysis) rewriteRelative(where string, r root, stored string) (string, bool) {
	absolute := path.Join(r.from, stored)
	next, covered := a.in.Plan.Rewrite(a.app, absolute)
	if !covered {
		a.uncover = append(a.uncover, plan.Uncovered{App: a.app, File: dbFile, Key: where, Path: absolute})
		return stored, false
	}
	if next == absolute {
		return stored, false
	}
	rel, ok := strings.CutPrefix(next, r.to+"/")
	if !ok {
		a.outside++
		return stored, false
	}
	if rel == stored {
		return stored, false
	}
	return rel, true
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
	if a.outside > 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf("%d stored tracks are outside the library after the rewrite and stay as stored: the plan maps them elsewhere, and a relative path cannot name them", a.outside))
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
