package flood

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

// The fixtures under testdata are the database ghcr.io/jesec/flood:4.16.4 wrote when
// it was started with a rundir and driven through its own API: auth-none is a source
// with its login off, account one account with a qBittorrent connection, and
// account-two two accounts, the second on Transmission.
const planYAML = `
version: 2
apps:
  qbittorrent:
    kind: kubernetes
    source: qbittorrent
    config: /srv/apps/qbittorrent
    ports: [8081]
    paths: []
  flood:
    kind: kubernetes
    source: flood
    config: /srv/apps/flood
    ports: [3000]
    paths:
      - from: /srv/apps/flood
        to: /config
      - from: /downloads
        to: /data/downloads
      - from: /library
        to: /data/media
hosts: []
`

// setup copies a fixture into a writable directory, which is what apply stages.
func setup(t *testing.T, fixture string) rewrite.Input {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", fixture))); err != nil {
		t.Fatalf("copy the fixture: %v", err)
	}
	p, err := plan.Parse([]byte(planYAML))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return rewrite.Input{App: "flood", Dir: dir, Plan: p}
}

// TestOneAccountBecomesTheAccountFloodReadsWithoutALogin: the chart runs Flood with
// its own login off, so the source's one account's settings and feeds are what the
// box reads, and the row and its qBittorrent connection are gone.
func TestOneAccountBecomesTheAccountFloodReadsWithoutALogin(t *testing.T) {
	ctx := context.Background()
	in := setup(t, "account")
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("the fixture's paths are all under rules: %v %v", rep.Uncovered, rep.Unclassified)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatalf("Write: %v", err)
	}

	if _, err := os.Stat(filepath.Join(in.Dir, "db", "qwH6s7BUFEcPswiB")); !os.IsNotExist(err) {
		t.Errorf("the source's account directory is still there (%v), not moved", err)
	}
	if got := ruleDestinations(t, in.Dir, "db", noLoginAccount); got != "/data/downloads/Feeds" {
		t.Errorf("the rule's destination = %q, want the box's downloads path", got)
	}
	destinations, mounts := settingsPaths(t, in.Dir, "db", noLoginAccount)
	if destinations["feed"] != "/data/downloads/Feeds" || destinations[""] != "/data/downloads" {
		t.Errorf("torrentDestinations = %v, want both under /data/downloads", destinations)
	}
	if strings.Join(mounts, ",") != "/data/downloads" {
		t.Errorf("mountPoints = %v, want the box's downloads tree", mounts)
	}
	users, err := readStore(filepath.Join(in.Dir, "db", usersFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(users.docs) != 0 {
		t.Errorf("users.db still holds %d rows, want the account dropped: %v", len(users.docs), users.docs)
	}
	if len(rep.Changes) == 0 {
		t.Error("the report counted no change")
	}
	if len(rep.Notes) == 0 || !strings.Contains(strings.Join(rep.Notes, "\n"), "without a login") {
		t.Errorf("the report does not say where the account's data went: %v", rep.Notes)
	}
}

// TestASourceWithNoAccountsIsRewrittenWhereItIs: a source already run with its login
// off keeps its database where Flood put it; only the paths move.
func TestASourceWithNoAccountsIsRewrittenWhereItIs(t *testing.T) {
	ctx := context.Background()
	in := setup(t, "auth-none")
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() || len(rep.Notes) != 0 {
		t.Fatalf("a source with no accounts has nothing to move: blocked=%v notes=%v", rep.Blocked(), rep.Notes)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := ruleDestinations(t, in.Dir, "db", noLoginAccount); got != "/data/downloads/Feeds" {
		t.Errorf("the rule's destination = %q, want the box's downloads path", got)
	}
	if _, err := os.Stat(filepath.Join(in.Dir, "db", usersFile)); err != nil {
		t.Errorf("users.db is gone from a source that had no accounts: %v", err)
	}
}

// TestASecondAccountIsKeptAndNamed: Flood reads one account when its login is off, so
// two stay where they are and the report says they are not the one read. The
// qBittorrent connection goes; a client the box's Flood does not drive is left.
func TestASecondAccountIsKeptAndNamed(t *testing.T) {
	ctx := context.Background()
	in := setup(t, "account-two")
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("the fixture's paths are all under rules: %v %v", rep.Uncovered, rep.Unclassified)
	}
	notes := strings.Join(rep.Notes, "\n")
	if !strings.Contains(notes, "2 Flood accounts") {
		t.Errorf("the report does not say the two accounts are not read: %v", rep.Notes)
	}
	var left []string
	for _, l := range rep.Left {
		left = append(left, l.What)
	}
	if strings.Join(left, ",") != "Transmission" {
		t.Errorf("left = %v, want the one Transmission connection", left)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	for _, account := range []string{"qwH6s7BUFEcPswiB", "N8zGYFAgaqxlW2B4"} {
		if _, err := os.Stat(filepath.Join(in.Dir, "db", account)); err != nil {
			t.Errorf("account %s is gone: %v", account, err)
		}
	}
	users, err := readStore(filepath.Join(in.Dir, "db", usersFile))
	if err != nil {
		t.Fatal(err)
	}
	if len(users.docs) != 2 {
		t.Fatalf("users.db holds %d rows, want both accounts kept", len(users.docs))
	}
	for _, d := range users.docs {
		username, _ := d.val["username"].(string)
		client, has := d.val["client"]
		switch username {
		case "person":
			if has {
				t.Errorf("person's row still holds a client: %v", client)
			}
		case "other":
			if !has {
				t.Error("other's Transmission row lost its client: box does not drive one, but the row is as it was")
			}
		}
	}
}

// TestAnAccountRowWithNoDirectoryIsNotMoved: users.db can outlive the directory it
// names (a removed user's files are gone), and moving a directory that is not there
// would fail the run for nothing.
func TestAnAccountRowWithNoDirectoryIsNotMoved(t *testing.T) {
	ctx := context.Background()
	in := setup(t, "account")
	if err := os.RemoveAll(filepath.Join(in.Dir, "db", "qwH6s7BUFEcPswiB")); err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("a row with no directory is not a gap: %v", rep.Uncovered)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(in.Dir, "db", noLoginAccount)); !os.IsNotExist(err) {
		t.Errorf("a directory was made for a row with no data (%v)", err)
	}
}

// TestAnUncoveredDestinationStopsTheRun: a rule that saves outside the source's trees
// is a path only the operator can place, and Check names it before anything is
// written.
func TestAnUncoveredDestinationStopsTheRun(t *testing.T) {
	ctx := context.Background()
	in := setup(t, "auth-none")
	file := filepath.Join(in.Dir, "db", noLoginAccount, feedsFile)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(raw), "/downloads/Feeds", "/srv/other/Feeds", 1)
	if err := os.WriteFile(file, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Uncovered) != 1 || rep.Uncovered[0].Path != "/srv/other/Feeds" {
		t.Fatalf("Uncovered = %v, want the rule's destination", rep.Uncovered)
	}
	if _, err := (rewriter{}).Write(ctx, in); err == nil {
		t.Fatal("Write succeeded on an uncovered destination")
	}
	after, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != edited {
		t.Error("the failed run wrote to the staged copy")
	}
}

// TestAnUncoveredMountPointIsLeftAndNamed: a mount Flood lists is not a destination,
// so one the box lacks is carried as stored and named, not a refusal.
func TestAnUncoveredMountPointIsLeftAndNamed(t *testing.T) {
	ctx := context.Background()
	in := setup(t, "auth-none")
	file := filepath.Join(in.Dir, "db", noLoginAccount, settingsFile)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(raw), `"mountPoints","data":["/downloads","/library"]`, `"mountPoints","data":["/downloads","/mnt/other"]`, 1)
	if edited == string(raw) {
		t.Fatalf("the fixture's mountPoints moved shape: %s", raw)
	}
	if err := os.WriteFile(file, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("a mount point the box lacks is not a refusal: %v", rep.Uncovered)
	}
	var names []string
	for _, l := range rep.Left {
		names = append(names, l.What)
	}
	if strings.Join(names, ",") != "/mnt/other" {
		t.Errorf("Left = %v, want the mount point the box does not have", names)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// TestCheckWritesNothing: Check is the pass apply shows before its confirm, so the
// staged copy must be byte for byte what it was.
func TestCheckWritesNothing(t *testing.T) {
	ctx := context.Background()
	in := setup(t, "account")
	before := snapshot(t, in.Dir)
	if _, err := (rewriter{}).Check(ctx, in); err != nil {
		t.Fatal(err)
	}
	if after := snapshot(t, in.Dir); after != before {
		t.Errorf("Check changed the staged copy:\n--- before\n%s\n--- after\n%s", before, after)
	}
}

// ruleDestinations is every rule's destination in one account's feeds store.
func ruleDestinations(t *testing.T, dir, dbDir, account string) string {
	t.Helper()
	s, err := readStore(filepath.Join(dir, dbDir, account, feedsFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range s.docs {
		if kind, _ := d.val["type"].(string); kind == "rule" {
			dest, _ := d.val["destination"].(string)
			return dest
		}
	}
	t.Fatalf("no rule in %s's feeds", account)
	return ""
}

// settingsPaths is one account's saved destinations and mount points.
func settingsPaths(t *testing.T, dir, dbDir, account string) (map[string]string, []string) {
	t.Helper()
	s, err := readStore(filepath.Join(dir, dbDir, account, settingsFile))
	if err != nil {
		t.Fatal(err)
	}
	destinations := map[string]string{}
	var mounts []string
	for _, d := range s.docs {
		name, _ := d.val["id"].(string)
		switch name {
		case settingDestinations:
			data, _ := d.val["data"].(map[string]any)
			for tag, value := range data {
				destinations[tag], _ = value.(string)
			}
		case settingMounts:
			data, _ := d.val["data"].([]any)
			for _, value := range data {
				str, _ := value.(string)
				mounts = append(mounts, str)
			}
		}
	}
	return destinations, mounts
}

// snapshot is every file's path, mode and bytes, for a pass that must not write.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		out.WriteString(rel)
		if d.IsDir() {
			out.WriteString("/\n")
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out.Write(raw)
		out.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}
