// Package calibreweb rewrites the paths a Calibre-Web source stored, so the
// library the box serves is the directory its shelves and users already point
// at. Everything it knows is app.db at the config root: one `settings` row and
// the users (accounts.go). The app migrates that database itself on its first start.
package calibreweb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

func init() { rewrite.Register("calibre-web", rewriter) }

// dbName is the app's settings database (cps/config_sql.py:58 at 0.6.27).
const dbName = "app.db"

// livePaths are the columns a running app reads a directory from: the library
// and the split library a book is saved into.
var livePaths = []string{"config_calibre_dir", "config_calibre_split_dir"}

// logPaths are the app's two log files. An empty one is its own default in its config
// directory (cps/logger.py:34-35 and 104-117 at 0.6.28), and a stock install stores that
// default as a full path into the old server (cps/config_sql.py:94-96).
var logPaths = []string{"config_logfile", "config_access_logfile"}

// imagePaths are the columns naming programs the chart's image does not ship:
// its build has no Calibre and no ebook-convert (the variant's comment), and a
// path into the source image is a conversion that would fail on every book.
var imagePaths = []string{"config_binariesdir", "config_converterpath", "config_kepubifypath", "config_rarfile_location"}

// tlsPaths are the app's own listener's certificate and key. The Gateway
// terminates TLS in front of it, so the files are gone with the source image and
// the app never serves https itself.
var tlsPaths = []string{"config_certfile", "config_keyfile"}

var rewriter rewrite.Pass = run

// edit is one column set back to the value the rewrite chose.
type edit struct {
	table  string
	column string
	id     int64
	value  sql.NullString
}

// run is both passes: gather the edits, then (Write only) apply them, so the two
// reports stay identical.
func run(ctx context.Context, in rewrite.Input, write bool) (rep rewrite.Report, err error) {
	rep.App = in.App
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	path := filepath.Join(in.Dir, dbName)
	if _, statErr := os.Stat(path); statErr != nil {
		if os.IsNotExist(statErr) {
			rep.Notes = append(rep.Notes, dbName+" is not in the staged config; the chart's init makes a fresh library and sign-in")
			return rep, nil
		}
		return rep, fmt.Errorf("calibre-web: %w", statErr)
	}
	db, err := open(ctx, path, write)
	if err != nil {
		return rep, err
	}
	defer db.Close()

	columns, err := sqlitedb.Columns(ctx, db, "settings")
	if err != nil {
		return rep, fmt.Errorf("calibre-web: read %s: %w", "settings", err)
	}
	if len(columns) == 0 {
		rep.Notes = append(rep.Notes, dbName+" has no settings table; nothing to rewrite in it")
		return rep, nil
	}
	row, err := readSettings(ctx, db, columns)
	if err != nil {
		return rep, err
	}
	var edits []edit
	if row != nil {
		row.rewrite(in, &rep)
		edits = row.edits
	}
	accountEdits, err := accounts(ctx, db, in, &rep)
	if err != nil {
		return rep, err
	}
	edits = append(edits, accountEdits...)

	if write && rep.Blocked() {
		return rep, fmt.Errorf("calibre-web: the plan does not settle every stored path; nothing was written")
	}
	if !write {
		return rep, nil
	}
	for _, e := range edits {
		if err := e.apply(ctx, db); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

func (r *settingsRow) rewrite(in rewrite.Input, rep *rewrite.Report) {
	r.rewritePaths(in, rep)
	r.resetLogPaths(in)
	r.dropImagePaths()
	r.dropTLSPaths()
	if len(r.droppedImage) > 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf(
			"%s name programs this image does not ship, so they are cleared and conversion stays off",
			strings.Join(r.droppedImage, ", ")))
	}
	if len(r.droppedTLS) > 0 {
		rep.Notes = append(rep.Notes,
			"its own listener's certificate and key are cleared: the box's Gateway is the one that serves https")
	}
	rep.Changes = r.sortedChanges()
}

// rewritePath maps one stored directory through the plan. A relative path is the
// app's own directory and needs no rule.
func rewritePath(in rewrite.Input, stored string) (string, bool) {
	if in.Plan == nil {
		return stored, false
	}
	return in.Plan.Rewrite(in.App, stored)
}

func open(ctx context.Context, path string, write bool) (*sql.DB, error) {
	if write {
		return sqlitedb.OpenReadWrite(ctx, path)
	}
	return sqlitedb.OpenReadOnly(ctx, path)
}

func (e edit) apply(ctx context.Context, db *sql.DB) error {
	res, err := db.ExecContext(ctx, fmt.Sprintf(`UPDATE %q SET %s = ? WHERE id = ?`, e.table, e.column), e.value, e.id)
	if err != nil {
		return fmt.Errorf("calibre-web: %s.%s: %w", e.table, e.column, err)
	}
	if n, err := res.RowsAffected(); err == nil && n != 1 {
		return fmt.Errorf("calibre-web: %s.%s: updated %d rows, want 1", e.table, e.column, n)
	}
	return nil
}

// settingsRow is the app's single settings row and the edits decided so far.
type settingsRow struct {
	id           int64
	values       map[string]sql.NullString
	columns      map[string]bool
	edits        []edit
	changes      []rewrite.Change
	droppedImage []string
	droppedTLS   []string
}

// split reports whether the library is split in two directories.
func (r *settingsRow) split() bool {
	v, ok := r.values["config_calibre_split"]
	if !ok || !v.Valid {
		return false
	}
	return v.String == "1" || strings.EqualFold(v.String, "true")
}

// rewritePaths moves every live directory through the plan; one it cannot place is
// the operator's to settle.
func (r *settingsRow) rewritePaths(in rewrite.Input, rep *rewrite.Report) {
	split := r.split()
	for _, column := range livePaths {
		if column == "config_calibre_split_dir" && !split {
			// A split library the app does not use is not a live path.
			continue
		}
		cur, ok := r.values[column]
		if !ok || !cur.Valid || strings.TrimSpace(cur.String) == "" {
			continue
		}
		next, covered := rewritePath(in, cur.String)
		if !covered {
			rep.Uncovered = append(rep.Uncovered, plan.Uncovered{
				App: in.App, File: dbName, Key: "settings." + column, Path: cur.String,
			})
			continue
		}
		if next != cur.String {
			r.set(column, next, "path")
		}
	}
}

func (r *settingsRow) resetLogPaths(in rewrite.Input) {
	for _, column := range logPaths {
		if next, covered := rewritePath(in, r.values[column].String); covered {
			if r.values[column].String != "" {
				r.set(column, next, "path")
			}
			continue
		}
		r.clear(column)
	}
}

// dropImagePaths clears the columns naming programs the image does not ship.
func (r *settingsRow) dropImagePaths() {
	for _, column := range imagePaths {
		if r.clear(column) {
			r.droppedImage = append(r.droppedImage, column)
		}
	}
}

// dropTLSPaths clears the app's own listener certificate and key: the Gateway
// terminates TLS.
func (r *settingsRow) dropTLSPaths() {
	for _, column := range tlsPaths {
		if r.clear(column) {
			r.droppedTLS = append(r.droppedTLS, column)
		}
	}
}

// clear makes one column empty when it held something, and reports whether it did.
func (r *settingsRow) clear(column string) bool {
	cur, ok := r.values[column]
	if !ok || !cur.Valid || strings.TrimSpace(cur.String) == "" {
		return false
	}
	r.set(column, "", "dropped")
	return true
}

// set is one column's new value; only a difference is an edit, so a second pass
// over a written copy has nothing to report.
func (r *settingsRow) set(column, value, what string) {
	cur, ok := r.values[column]
	if ok && cur.Valid && cur.String == value {
		return
	}
	r.values[column] = sql.NullString{String: value, Valid: true}
	r.edits = append(r.edits, edit{table: "settings", column: column, id: r.id, value: r.values[column]})
	r.changes = append(r.changes, rewrite.Change{File: dbName, Where: "settings." + column, What: what, Count: 1})
}

// changes is the report's list, in one order however the columns are read.
func (r *settingsRow) sortedChanges() []rewrite.Change {
	out := append([]rewrite.Change(nil), r.changes...)
	sort.Slice(out, func(i, j int) bool { return out[i].Where < out[j].Where })
	return out
}

// readSettings is the row with the columns the file actually has: a source
// older than a column must not refuse the run.
func readSettings(ctx context.Context, db *sql.DB, columns map[string]bool) (*settingsRow, error) {
	var wanted []string
	for _, c := range slices.Concat(livePaths, logPaths, imagePaths, tlsPaths) {
		if columns[c] {
			wanted = append(wanted, c)
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	if columns["config_calibre_split"] {
		wanted = append(wanted, "config_calibre_split")
	}
	var id int64
	query := fmt.Sprintf(`SELECT id, %s FROM settings LIMIT 1`, strings.Join(wanted, ", "))
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("calibre-web: read settings: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	values := make([]sql.NullString, len(wanted))
	dest := []any{&id}
	for i := range values {
		dest = append(dest, &values[i])
	}
	if err := rows.Scan(dest...); err != nil {
		return nil, fmt.Errorf("calibre-web: read settings: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	row := &settingsRow{id: id, values: map[string]sql.NullString{}, columns: columns}
	for i, c := range wanted {
		row.values[c] = values[i]
	}
	return row, nil
}
