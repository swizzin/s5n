package discover

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

const (
	appJellyfin = "jellyfin"
	appEmby     = "emby"

	libraryRootRel = "root/default"
)

// jellyfinStoredPaths reads the library roots and item paths Jellyfin stored in
// data/jellyfin.db: BaseItems.Path and the PathInfos inside BaseItems.Data.
func (d *discovery) jellyfinStoredPaths(ctx context.Context, in *instance) ([]string, error) {
	return d.withLibraryRoots(ctx, in, "data/jellyfin.db", func(ctx context.Context, db *sql.DB) ([]string, error) {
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
	return d.withLibraryRoots(ctx, in, "data/library.db", func(ctx context.Context, db *sql.DB) ([]string, error) {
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

// withLibraryRoots adds the folders in root/default to what the database holds:
// a Jellyfin before 10.11 keeps its items in another table.
// https://github.com/jellyfin/jellyfin/blob/v10.10.0/MediaBrowser.Controller/Entities/CollectionFolder.cs GetLibraryOptionsPath
func (d *discovery) withLibraryRoots(ctx context.Context, in *instance, rel string, read func(context.Context, *sql.DB) ([]string, error)) ([]string, error) {
	out, err := d.sqliteStoredPaths(ctx, in, rel, read)
	if err != nil {
		return nil, err
	}
	tree, err := in.config.Open(d.opt.Config)
	if err != nil {
		return out, nil
	}
	defer tree.Close()
	libraries, err := tree.ReadDir(libraryRootRel)
	if err != nil {
		return out, nil
	}
	for _, lib := range libraries {
		if !lib.IsDir() {
			continue
		}
		if in.kind == plan.Swizzin {
			out = append(out, d.linkedFolders(in, tree, path.Join(libraryRootRel, lib.Name()))...)
		}
		raw, ok, err := d.configFile(in, path.Join(libraryRootRel, lib.Name(), "options.xml"))
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var options struct {
			Paths []string `xml:"PathInfos>MediaPathInfo>Path"`
		}
		if err := xml.Unmarshal(raw, &options); err != nil {
			d.note("%s's library file %s/%s/options.xml can't be read (%v), so box can't tell which folders it uses", in.name, libraryRootRel, lib.Name(), err)
			continue
		}
		out = append(out, options.Paths...)
	}
	return out, nil
}

func (d *discovery) linkedFolders(in *instance, tree ConfigReader, library string) []string {
	files, err := tree.ReadDir(library)
	if err != nil {
		return nil
	}
	var out []string
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".mblink") {
			continue
		}
		raw, ok, err := d.configFile(in, path.Join(library, f.Name()))
		if err != nil || !ok {
			continue
		}
		folder := strings.TrimSpace(string(raw))
		if !path.IsAbs(folder) {
			continue
		}
		if _, err := d.swizzinLstat(folder); err == nil {
			out = append(out, folder)
		}
	}
	return out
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
	if err := copyDatabase(d.appConfig(in), rel, copyPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) || err.Error() == nothingToCopy {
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
