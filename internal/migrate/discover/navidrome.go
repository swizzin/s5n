package discover

// navidrome.go is what discovery reads off a Navidrome source beyond its port: the
// one library's root. Navidrome stores it in `library.path` and nowhere else, so a
// plan that only knew the mount would send the library to the mount's own
// directory, where the films are too.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// navidromeApp is the catalog's name for it, which is also its instance name.
const navidromeApp = "navidrome"

// navidromeMusicDir is the chart's music folder, under the data claim: the same
// directory Lidarr's music category is, so the two read one tree
// (charts/s5n/templates/workloads.yaml, apps.navidrome).
const navidromeMusicDir = "/data/media/music"

// navidromeMusicFolder reads the source's music root, as the app saw it in its
// pod. The row is the app's own answer: StoreMusicFolder rewrites it from
// MusicFolder on every start (persistence/library_repository.go:146-162 at
// v0.65.0), and a multi-library source keeps one row per library. The database is
// copied first, as an Arr's is: discovery changes nothing in the source.
func (d *discovery) navidromeMusicFolder(ctx context.Context, in *instance) (string, bool, error) {
	tmp, err := os.MkdirTemp(d.opt.TempDir, "discover-") //nolint:forbidigo // a 0700 directory under a random name: mkdir is atomic, nothing can be planted
	if err != nil {
		return "", false, fmt.Errorf("copy %s's database: %w", in.name, err)
	}
	defer os.RemoveAll(tmp) //nolint:forbidigo // the 0700 directory this run made under a random name
	copyPath := filepath.Join(tmp, "navidrome.db")
	if err := copyDatabase(appConfig{d: d, dir: in.configDir}, "navidrome.db", copyPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("%s keeps no readable navidrome.db under %s: discovery reads its music folder from it (%w)", in.name, in.configDir, err)
	}
	db, err := sqlitedb.OpenReadOnly(ctx, copyPath)
	if err != nil {
		return "", false, fmt.Errorf("%s's database: %w", in.name, err)
	}
	defer db.Close()
	folder, err := queryMusicFolder(ctx, db)
	if err != nil {
		return "", false, fmt.Errorf("%s's navidrome.db: %w", in.name, err)
	}
	if folder == "" {
		return "", false, nil
	}
	return folder, true, nil
}

// queryMusicFolder reads the oldest library's root; a database from before the
// library table has none, and the caller falls back to the app's environment.
func queryMusicFolder(ctx context.Context, db *sql.DB) (string, error) {
	found, err := hasTable(ctx, db, "library")
	if err != nil || !found {
		return "", err
	}
	var folder sql.NullString
	err = db.QueryRowContext(ctx, `SELECT path FROM library ORDER BY id LIMIT 1`).Scan(&folder)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(folder.String), nil
}

// navidromeRules is the library root's rule onto the chart's music folder, when a
// rule is left to make. The mount rule alone would take it to the directory the
// mount maps to (/data/media), which also holds the films.
func (d *discovery) navidromeRules(in *instance) []plan.PathRule {
	folder := in.musicFolder
	if folder == "" {
		return nil
	}
	if folder == navidromeMusicDir {
		// A source box already migrated: the root is where box keeps it, and the
		// rule is an identity, so a second pass does not stop on its own work.
		return []plan.PathRule{{From: folder, To: folder}}
	}
	return []plan.PathRule{{From: folder, To: navidromeMusicDir}}
}
