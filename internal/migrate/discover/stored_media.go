package discover

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

const (
	appJellyfin = "jellyfin"
	appEmby     = "emby"
)

// jellyfinStoredPaths reads the library roots and item paths Jellyfin stored in
// data/jellyfin.db: BaseItems.Path and the PathInfos inside BaseItems.Data.
func (d *discovery) jellyfinStoredPaths(ctx context.Context, in *instance) ([]string, error) {
	return d.sqliteStoredPaths(ctx, in, "data/jellyfin.db", func(ctx context.Context, db *sql.DB) ([]string, error) {
		if ok, err := sqlitedb.HasTable(ctx, db, "BaseItems"); err != nil || !ok {
			return nil, err
		}
		rows, err := db.QueryContext(ctx, "SELECT Path, Data FROM BaseItems")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var p, data sql.NullString
			if err := rows.Scan(&p, &data); err != nil {
				return nil, err
			}
			if p.Valid {
				out = append(out, p.String)
			}
			if data.Valid && data.String != "" {
				out = append(out, jsonPathInfos([]byte(data.String))...)
			}
		}
		return out, rows.Err()
	})
}

// embyStoredPaths reads the library roots and item paths Emby stored in
// data/library.db: MediaItems.Path and the LibraryOptions PathInfos in
// ItemExtradata.Value.
func (d *discovery) embyStoredPaths(ctx context.Context, in *instance) ([]string, error) {
	return d.sqliteStoredPaths(ctx, in, "data/library.db", func(ctx context.Context, db *sql.DB) ([]string, error) {
		var out []string
		if ok, err := sqlitedb.HasTable(ctx, db, "MediaItems"); err != nil {
			return nil, err
		} else if ok {
			rows, err := db.QueryContext(ctx, "SELECT Path FROM MediaItems WHERE Path IS NOT NULL")
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var p string
				if err := rows.Scan(&p); err != nil {
					rows.Close()
					return nil, err
				}
				out = append(out, p)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			rows.Close()
		}
		if ok, err := sqlitedb.HasTable(ctx, db, "ItemExtradata"); err != nil {
			return nil, err
		} else if !ok {
			return out, nil
		}
		rows, err := db.QueryContext(ctx, `
			SELECT e.Value
			FROM ItemExtradata e
			JOIN ItemExtradataTypes t ON t.ExtradataTypeId = e.ExtradataTypeId
			WHERE t.Name = 'LibraryOptions'`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var value sql.NullString
			if err := rows.Scan(&value); err != nil {
				return nil, err
			}
			if value.Valid && value.String != "" {
				out = append(out, jsonPathInfos([]byte(value.String))...)
			}
		}
		return out, rows.Err()
	})
}

// sqliteStoredPaths copies one app's database and reads paths from the copy: a
// live SQLite file can change underneath a reader.
func (d *discovery) sqliteStoredPaths(ctx context.Context, in *instance, rel string, read func(context.Context, *sql.DB) ([]string, error)) ([]string, error) {
	tmp, err := os.MkdirTemp(d.opt.TempDir, "discover-") //nolint:forbidigo // a 0700 directory under a random name: mkdir is atomic, nothing can be planted
	if err != nil {
		return nil, fmt.Errorf("copy %s's database: %w", in.name, err)
	}
	defer os.RemoveAll(tmp) //nolint:forbidigo // the 0700 directory this run made under a random name
	copyPath := filepath.Join(tmp, filepath.Base(rel))
	if err := copyDatabase(appConfig{d: d, dir: in.configDir}, rel, copyPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) || err.Error() == "nothing to copy" {
			return nil, nil
		}
		return nil, fmt.Errorf("%s's %s: %w", in.name, rel, err)
	}
	db, err := sqlitedb.OpenReadOnly(ctx, copyPath)
	if err != nil {
		return nil, fmt.Errorf("%s's database: %w", in.name, err)
	}
	defer db.Close()
	paths, err := read(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("%s's %s: %w", in.name, rel, err)
	}
	return paths, nil
}

// jsonPathInfos is every absolute Path in a library options JSON blob.
func jsonPathInfos(raw []byte) []string {
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	var out []string
	collectJSONStrings(doc, []string{"Path"}, &out)
	return out
}
