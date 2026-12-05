// Package netronome carries a Netronome source's database.
//
// Everything a person set up lives in one SQLite database: accounts, results,
// schedules, saved iperf servers, packet-loss and DNS monitors, notification
// channels, and the theme and dashboard settings kept as app_settings rows (the
// migrations under internal/database/migrations/sqlite at v0.17.0). No table holds
// a path, and no table holds an address of another app in the release: the host and
// url columns are the operator's own targets on the internet -- speed_tests.server_host,
// saved_iperf_servers.host, packet_loss_monitors.host, dns_monitors.host,
// monitor_agents.url, notification_channels.url and speedtest_servers.url -- which
// no plan rule can mean. So the database travels exactly as it is, with the WAL
// companions its writer left beside it (internal/database/database.go:253), and
// config.toml does not travel at all: the chart writes it, and the settings it holds
// (listen address, port, base URL, the login switched off, update checks) are the
// box's.
//
// The source's login goes unanswered without touching the accounts: a whitelist
// covering every address is read before any session or user row
// (internal/server/auth.go:492, :606, :705 at v0.17.0), so its users are carried
// for the history they own and nobody is asked for a password at the box.
package netronome

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

func init() { rewrite.Register("netronome", rewriter{}) }

const (
	configName = "config.toml"
	dbName     = "netronome.db"
	// configPath is the chart's config claim, which a source that ran the chart
	// itself names in database.path.
	configPath = "/config"
)

// countedTables are the tables the report says what a source holds, in the
// order a person reads them.
const (
	tableUsers      = "users"
	tableSpeedTests = "speed_tests"
	tableSchedules  = "schedules"
)

var countedTables = []string{tableUsers, tableSpeedTests, tableSchedules}

var rowLabels = map[string][2]string{
	tableUsers:      {"user", "users"},
	tableSpeedTests: {"speed test", "speed tests"},
	tableSchedules:  {"schedule", "schedules"},
}

type rewriter struct{}

// Check reads the database and reports what it holds, writing nothing.
func (rewriter) Check(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(ctx, in, false)
}

// Write makes exactly the changes Check reported, in the staged copy only.
func (rewriter) Write(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(ctx, in, true)
}

func run(ctx context.Context, in rewrite.Input, write bool) (rewrite.Report, error) {
	rep := rewrite.Report{App: in.App}
	if err := ctx.Err(); err != nil {
		return rep, err
	}

	settings, haveConfig, err := readConfig(filepath.Join(in.Dir, configName))
	if err != nil {
		return rep, fmt.Errorf("netronome: %s: %w", configName, err)
	}
	if haveConfig {
		rep.Changes = append(rep.Changes, rewrite.Change{File: configName, Where: "file", What: "dropped", Count: 1})
		rep.Notes = append(rep.Notes, "config.toml is not carried: the chart writes the listen address, port, URL base and login, so its speed-test, GeoIP, Tailscale and agent settings revert to the defaults")
	}
	if settings.Type != "" && !strings.EqualFold(settings.Type, "sqlite") {
		return rep, fmt.Errorf("netronome: %s names a %s database, and box runs the SQLite one the chart configures, so its users, results and schedules are not a file this migration can carry", configName, settings.Type)
	}
	dbPath, err := databasePath(in.Dir, settings.Path)
	if err != nil {
		return rep, err
	}
	rows, found, err := readDatabase(ctx, dbPath)
	if err != nil {
		return rep, err
	}
	if !found {
		rep.Notes = append(rep.Notes, dbName+" is not in the staged config, so there is no database to carry and the box starts on an empty one")
	} else {
		rep.Notes = append(rep.Notes, "carried its database: "+rowsText(rows))
		rep.Notes = append(rep.Notes, "its users are kept, and its own login is switched off; you sign in through the box")
	}

	// The chart's config points at /config/netronome.db, so a source that named
	// its database something else is renamed, with what its writer left beside it.
	rename := found && filepath.Base(dbPath) != dbName
	if rename {
		rel, err := filepath.Rel(in.Dir, dbPath)
		if err != nil {
			return rep, fmt.Errorf("netronome: %w", err)
		}
		rep.Changes = append(rep.Changes, rewrite.Change{
			File: filepath.ToSlash(rel), Where: "database", What: "file name", Count: 1,
		})
	}
	if !write {
		return rep, nil
	}

	if rename {
		if err := carryDatabase(dbPath, filepath.Join(in.Dir, dbName)); err != nil {
			return rep, err
		}
	}
	if haveConfig {
		//nolint:forbidigo // a name in the staged copy this run made
		if err := os.Remove(filepath.Join(in.Dir, configName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return rep, fmt.Errorf("netronome: remove %s: %w", configName, err)
		}
	}
	return rep, nil
}

// settings is the two keys this package reads out of config.toml.
type settings struct {
	Type string
	Path string
}

// readConfig reads [database] type and path. A file that is not there is a source
// that never ran generate-config, and the app's own defaults apply.
func readConfig(file string) (settings, bool, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return settings{}, false, nil
		}
		return settings{}, false, err
	}
	var s settings
	table := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			// A comment after the name is still TOML, and the keys below belong to
			// the table the name spells.
			if end := strings.IndexByte(line, ']'); end > 1 {
				table = strings.TrimSpace(line[1:end])
			}
			continue
		}
		if table != "database" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "type":
			s.Type = tomlValue(value)
		case "path":
			s.Path = tomlValue(value)
		}
	}
	return s, true, nil
}

// tomlValue is a value without its quotes and any comment after it: a path may
// hold a '#' and a comment may hold anything.
func tomlValue(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 0 && (value[0] == '"' || value[0] == '\'') {
		if end := strings.IndexByte(value[1:], value[0]); end >= 0 {
			return value[1 : 1+end]
		}
		return value[1:]
	}
	if i := strings.IndexByte(value, '#'); i >= 0 {
		value = value[:i]
	}
	return strings.TrimSpace(value)
}

// databasePath is the database the source's config names, inside the staged copy.
// A relative path is resolved from the config file's own directory, as the app
// resolves it (internal/config/config.go:352 at v0.17.0).
func databasePath(dir, stored string) (string, error) {
	stored = strings.TrimSpace(stored)
	if stored == "" {
		stored = dbName
	}
	if path.IsAbs(stored) {
		under, ok := strings.CutPrefix(path.Clean(stored), configPath+"/")
		if !ok {
			return "", fmt.Errorf("netronome: %s names its database at %s, which is outside the config directory this migration carries: move it into that directory and take a new snapshot, or the box would start without its users, results and schedules", configName, stored)
		}
		stored = under
	}
	rel := path.Clean(stored)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("netronome: %s names its database at %q, which is not a file inside the config directory", configName, stored)
	}
	return filepath.Join(dir, filepath.FromSlash(rel)), nil
}

// readDatabase counts what the database holds. found is false when there is no
// file: a source that never ran one has no history to carry.
func readDatabase(ctx context.Context, file string) (rows map[string]int, found bool, err error) {
	if _, err := os.Stat(file); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("netronome: %w", err)
	}
	db, err := sqlitedb.OpenReadOnly(ctx, file)
	if err != nil {
		return nil, false, fmt.Errorf("netronome: %w", err)
	}
	defer db.Close()
	present, err := tables(ctx, db)
	if err != nil {
		return nil, false, err
	}
	rows = map[string]int{}
	for _, table := range countedTables {
		if !present[table] {
			continue
		}
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			return nil, false, fmt.Errorf("netronome: count %s: %w", table, err)
		}
		rows[table] = n
	}
	return rows, true, nil
}

// tables is the database's tables, read once: an app older than a migration has
// fewer of them, and a count of one it lacks is not zero rows but no table.
func tables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, fmt.Errorf("netronome: read the schema: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("netronome: read the schema: %w", err)
		}
		out[name] = true
	}
	return out, rows.Err()
}

// rowsText is what the database holds, as one line of the report.
func rowsText(rows map[string]int) string {
	var parts []string
	for _, table := range countedTables {
		n := rows[table]
		if n == 0 {
			continue
		}
		label := rowLabels[table][1]
		if n == 1 {
			label = rowLabels[table][0]
		}
		parts = append(parts, fmt.Sprintf("%d %s", n, label))
	}
	if len(parts) == 0 {
		return "no user, result or schedule yet"
	}
	return strings.Join(parts, ", ")
}

// carryDatabase renames the database, and the WAL and shm a writer leaves beside
// it, to the name the chart's config points at.
func carryDatabase(from, to string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		//nolint:forbidigo // a name in the staged copy this run made
		if err := os.Rename(from+suffix, to+suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("netronome: carry %s: %w", filepath.Base(from+suffix), err)
		}
	}
	return nil
}
