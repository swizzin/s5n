// Package flood rewrites the paths and client connections Flood stores in its
// database. The database is a directory of NeDB files, JSON documents one per line
// under the rundir (config.ts:21-40 at v4.16.4: dbPath is <rundir>/db): users.db,
// then one directory per account holding settings/settings.db and
// settings/feeds.db. Flood with its own login off reads that one account named
// _config and ignores users.db (server/models/Users.ts:170-193), which is how the
// chart runs it, so a source's single account becomes that account.
package flood

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/safefs"
)

func init() { rewrite.Register("flood", rewriter{}) }

const (
	dbDir = "db"
	// usersFile is the account table, one directory per account named by its _id
	// (server/models/Users.ts:30 at v4.16.4).
	usersFile = "users.db"
	// The two stores an account owns; both hang off its directory
	// (settingService.ts:21 and feedService.ts:19 at v4.16.4).
	settingsFile = "settings/settings.db"
	feedsFile    = "settings/feeds.db"
	// noLoginAccount is the account Flood reads with auth=none, users.db ignored.
	noLoginAccount = "_config"

	// settingDestinations and settingMounts are settings.db's path-valued keys:
	// the tags' destinations and the mounts its file list shows.
	settingDestinations = "torrentDestinations"
	settingMounts       = "mountPoints"

	// clientQBittorrent is the client type the box's flags supply.
	clientQBittorrent = "qBittorrent"

	// whatPath is one change of a stored path, which the report counts as paths.
	whatPath = "path"
)

type rewriter struct{}

// Check reads the database and reports what it would change, writing nothing.
func (rewriter) Check(_ context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(in, false)
}

// Write makes exactly the changes Check reported, in the staged copy only.
func (rewriter) Write(_ context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(in, true)
}

// edit is one file to replace, and the mode its source file has.
type edit struct {
	file string // relative to Dir
	out  []byte
	mode fs.FileMode
}

// move is one rename inside Dir: an account's directory onto the one Flood reads
// without a login.
type move struct{ from, to string }

// work is what both passes decide, so Write cannot drift from its Check.
type work struct {
	edits []edit
	moves []move
}

func run(in rewrite.Input, write bool) (rewrite.Report, error) {
	rep := rewrite.Report{App: in.App}
	if in.Plan == nil {
		return rep, fmt.Errorf("flood: the plan is missing, so no stored path can be settled")
	}
	w, err := decide(in, &rep)
	if err != nil {
		return rep, err
	}
	if !write {
		return rep, nil
	}
	if rep.Blocked() {
		return rep, fmt.Errorf("flood: the plan does not settle every path; nothing was written")
	}
	// The move first: every edit below is named by where the file ends up, and the
	// account Flood reads is the directory a stored destination lives in.
	for _, m := range w.moves {
		if err := moveDir(in.Dir, m); err != nil {
			return rep, err
		}
	}
	for _, e := range w.edits {
		full := filepath.Join(in.Dir, filepath.FromSlash(e.file))
		if err := atomicfile.Write(full, e.out, e.mode); err != nil {
			return rep, fmt.Errorf("flood: %w", err)
		}
	}
	return rep, nil
}

// moveDir renames inside the staged copy through a handle on it, never by path.
func moveDir(dir string, m move) error {
	tree, err := safefs.OpenAt(dir)
	if err != nil {
		return fmt.Errorf("flood: %w", err)
	}
	defer tree.Close()
	if err := tree.Root().Rename(filepath.FromSlash(m.from), filepath.FromSlash(m.to)); err != nil {
		return fmt.Errorf("flood: move %s to %s: %w", m.from, m.to, tree.Err(m.to, err))
	}
	return nil
}

// doc is one NeDB document: its value and the bytes it came from, so a line this
// pass does not change is written back exactly as the app left it.
type doc struct {
	raw []byte
	val map[string]any
}

// store is one NeDB file read whole: the index lines, kept verbatim, and the live
// documents after the deletion markers are applied.
type store struct {
	meta []byte
	docs []doc
	// absent is a file the app never wrote, which is an empty store.
	absent bool
	mode   fs.FileMode
}

// readStore reads one NeDB file. A missing file is an empty store rather than an
// error: Flood creates each of them on its first save.
func readStore(file string) (store, error) {
	var s store
	raw, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			s.absent = true
			s.mode = 0o600
			return s, nil
		}
		return s, err
	}
	info, err := os.Stat(file)
	if err != nil {
		return s, err
	}
	s.mode = info.Mode().Perm()

	var deleted = map[string]bool{}
	var pending []doc
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		val, err := decodeObject(line)
		if err != nil {
			return s, err
		}
		if index, ok := val["$$indexCreated"]; ok && len(val) == 1 {
			if _, isObject := index.(map[string]any); isObject {
				s.meta = append(s.meta, line...)
				s.meta = append(s.meta, '\n')
				continue
			}
		}
		if _, ok := val["$$deleted"]; ok {
			if id, ok := val["_id"].(string); ok {
				deleted[id] = true
			}
			continue
		}
		pending = append(pending, doc{raw: line, val: val})
	}
	for _, d := range pending {
		if id, ok := d.val["_id"].(string); ok && deleted[id] {
			continue
		}
		s.docs = append(s.docs, d)
	}
	return s, nil
}

// decodeObject reads one JSON object, keeping numbers as the text the app wrote.
func decodeObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var val map[string]any
	if err := dec.Decode(&val); err != nil {
		return nil, err
	}
	return val, nil
}

// decide is every change one pass makes, in a stable order.
func decide(in rewrite.Input, rep *rewrite.Report) (work, error) {
	var w work
	db := filepath.Join(in.Dir, dbDir)
	entries, err := os.ReadDir(db)
	if err != nil {
		if os.IsNotExist(err) {
			rep.Notes = append(rep.Notes, dbDir+" is not in the staged config: Flood had never written its database, so there is nothing to carry")
			return w, nil
		}
		return w, fmt.Errorf("flood: %w", err)
	}
	users, err := readStore(filepath.Join(db, usersFile))
	if err != nil {
		return w, fmt.Errorf("flood: %s: %w", usersFile, err)
	}
	accounts := userDocs(users)
	moveOne, err := accountToMove(db, accounts)
	if err != nil {
		return w, err
	}
	rewriteUsers(rep, &w, users, moveOne)
	if moveOne != "" {
		w.moves = append(w.moves, move{from: path.Join(dbDir, moveOne), to: path.Join(dbDir, noLoginAccount)})
		rep.Notes = append(rep.Notes, fmt.Sprintf("moved %s's settings and feeds to the account Flood reads without a login; its Flood account is not carried, because the box's login is the only one", accountName(accounts)))
	} else if len(accounts) > 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf("kept %d Flood accounts' settings and feeds: box runs Flood without accounts, so they are not read", len(accounts)))
	}
	for _, id := range accountDirs(entries) {
		label := path.Join(dbDir, id)
		if id == moveOne {
			label = path.Join(dbDir, noLoginAccount)
		}
		if err := rewriteAccount(in, rep, &w, filepath.Join(db, id), label); err != nil {
			return w, err
		}
	}
	return w, nil
}

// accountToMove is the one account a source with a single one has: the account
// Flood reads with its own login off. A source that already has that account keeps
// its layout, and two accounts cannot both become it.
func accountToMove(db string, accounts []doc) (string, error) {
	if len(accounts) != 1 {
		return "", nil
	}
	id, _ := accounts[0].val["_id"].(string)
	if id == "" || id == noLoginAccount {
		return "", nil
	}
	info, err := os.Stat(filepath.Join(db, id))
	if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("flood: %w", err)
	}
	if err != nil || !info.IsDir() {
		// A row with no directory carries no data to move: the row is all there is.
		return "", nil
	}
	if _, err := os.Stat(filepath.Join(db, noLoginAccount)); err != nil {
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("flood: %w", err)
		}
		return id, nil
	}
	return "", nil
}

// accountDirs is every account directory in the database, sorted, the no-login one
// included: each is a place paths can be stored.
func accountDirs(entries []os.DirEntry) []string {
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids
}

// rewriteUsers drops the qBittorrent connection the box's flags replace, and the
// row of the account that is moving, then files users.db if anything changed.
func rewriteUsers(rep *rewrite.Report, w *work, users store, moveOne string) {
	changed := false
	kept := make([]doc, 0, len(users.docs))
	for _, d := range users.docs {
		if !isUser(d) {
			kept = append(kept, d)
			continue
		}
		username, _ := d.val["username"].(string)
		if id, _ := d.val["_id"].(string); moveOne != "" && id == moveOne {
			changed = true
			rep.Changes = append(rep.Changes, rewrite.Change{File: usersFile, Where: "account " + username, What: "dropped", Count: 1})
			continue
		}
		dropped, left := dropClient(d, username)
		if dropped {
			changed = true
			rep.Changes = append(rep.Changes, rewrite.Change{File: usersFile, Where: "client " + username, What: "dropped", Count: 1})
		}
		if left != nil {
			rep.Left = append(rep.Left, *left)
		}
		kept = append(kept, d)
	}
	if !changed {
		return
	}
	users.docs = kept
	w.edits = append(w.edits, edit{file: path.Join(dbDir, usersFile), out: render(users), mode: users.mode})
}

// encode is one document back as JSON, with numbers as the app wrote them.
func encode(val map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(val); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// render puts a store back together: its index lines and one line per document.
func render(s store) []byte {
	var out bytes.Buffer
	out.Write(s.meta)
	for _, d := range s.docs {
		raw, err := encode(d.val)
		if err != nil {
			raw = d.raw
		}
		out.Write(raw)
		out.WriteByte('\n')
	}
	return out.Bytes()
}

// isUser is one account row: the index lines and every other marker have no
// username.
func isUser(d doc) bool {
	_, ok := d.val["username"].(string)
	return ok
}

// userDocs is the live account rows.
func userDocs(s store) []doc {
	out := make([]doc, 0, len(s.docs))
	for _, d := range s.docs {
		if isUser(d) {
			out = append(out, d)
		}
	}
	return out
}

// accountName is the name the report says the account by.
func accountName(accounts []doc) string {
	if len(accounts) != 1 {
		return "the source's accounts"
	}
	name, _ := accounts[0].val["username"].(string)
	return name
}

// dropClient removes the qBittorrent connection a user row holds, which the box's
// flags replace, and reports a client Flood cannot drive as left.
func dropClient(d doc, username string) (bool, *rewrite.Left) {
	client, ok := d.val["client"].(map[string]any)
	if !ok {
		return false, nil
	}
	if kind, _ := client["client"].(string); kind == clientQBittorrent {
		delete(d.val, "client")
		return true, nil
	}
	kind, _ := client["client"].(string)
	return false, &rewrite.Left{
		File:  usersFile,
		Where: "client " + username,
		What:  kind,
		Why:   "the box's Flood drives qBittorrent",
		Detail: fmt.Sprintf("%s's Flood account is stored with a %s connection; box runs Flood without accounts, "+
			"pointed at its own qBittorrent, so the row is carried as stored and the connection is not used", username, kind),
	}
}

// rewriteAccount rewrites one account's saved paths: the RSS rules' destinations
// and the destinations and mounts settings.db remembers.
func rewriteAccount(in rewrite.Input, rep *rewrite.Report, w *work, dir, label string) error {
	if err := rewriteFeeds(in, rep, w, filepath.Join(dir, feedsFile), path.Join(label, feedsFile)); err != nil {
		return err
	}
	return rewriteSettings(in, rep, w, filepath.Join(dir, settingsFile), path.Join(label, settingsFile))
}

// rewriteFeeds rewrites a rule's destination. A relative one is already what the
// client is told and comes back unchanged.
func rewriteFeeds(in rewrite.Input, rep *rewrite.Report, w *work, file, label string) error {
	s, err := readStore(file)
	if err != nil {
		return fmt.Errorf("flood: %s: %w", label, err)
	}
	if s.absent {
		return nil
	}
	moved := 0
	for i := range s.docs {
		d := &s.docs[i]
		if kind, _ := d.val["type"].(string); kind != "rule" {
			continue
		}
		dest, ok := d.val["destination"].(string)
		if !ok || dest == "" {
			continue
		}
		out, covered := in.Plan.Rewrite(in.App, dest)
		if !covered {
			rep.Uncovered = append(rep.Uncovered, plan.Uncovered{App: in.App, File: label, Key: "destination", Path: dest})
			continue
		}
		if out != dest {
			d.val["destination"] = out
			moved++
		}
	}
	if moved > 0 {
		w.edits = append(w.edits, edit{file: label, out: render(s), mode: s.mode})
		rep.Changes = append(rep.Changes, rewrite.Change{File: label, Where: "rule destination", What: whatPath, Count: moved})
	}
	return nil
}

// rewriteSettings rewrites the two path-valued settings. A destination is a place
// the client saves to, so one the plan does not cover stops the run; a mount point
// is only a directory Flood lists, so it is left and named.
func rewriteSettings(in rewrite.Input, rep *rewrite.Report, w *work, file, label string) error {
	s, err := readStore(file)
	if err != nil {
		return fmt.Errorf("flood: %s: %w", label, err)
	}
	if s.absent {
		return nil
	}
	destinations, mounts := 0, 0
	for i := range s.docs {
		d := &s.docs[i]
		switch name, _ := d.val["id"].(string); name {
		case settingDestinations:
			destinations += rewriteDestinations(in, rep, d, label)
		case settingMounts:
			mounts += rewriteMounts(in, rep, d, label)
		}
	}
	if destinations+mounts > 0 {
		w.edits = append(w.edits, edit{file: label, out: render(s), mode: s.mode})
	}
	if destinations > 0 {
		rep.Changes = append(rep.Changes, rewrite.Change{File: label, Where: settingDestinations, What: whatPath, Count: destinations})
	}
	if mounts > 0 {
		rep.Changes = append(rep.Changes, rewrite.Change{File: label, Where: settingMounts, What: whatPath, Count: mounts})
	}
	return nil
}

// rewriteDestinations rewrites torrentDestinations' values, by tag. Each is a place
// the client saves to, so one no rule covers stops the run.
func rewriteDestinations(in rewrite.Input, rep *rewrite.Report, d *doc, label string) int {
	data, ok := d.val["data"].(map[string]any)
	if !ok {
		return 0
	}
	tags := make([]string, 0, len(data))
	for tag := range data {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	moved := 0
	for _, tag := range tags {
		stored, ok := data[tag].(string)
		if !ok || stored == "" {
			continue
		}
		out, covered := in.Plan.Rewrite(in.App, stored)
		if !covered {
			rep.Uncovered = append(rep.Uncovered, plan.Uncovered{
				App: in.App, File: label, Key: settingDestinations + "[" + tag + "]", Path: stored,
			})
			continue
		}
		if out != stored {
			data[tag] = out
			moved++
		}
	}
	return moved
}

// rewriteMounts rewrites the mounts Flood lists. A mount is a directory its file
// list shows, not a destination, so one the box lacks is carried and named.
func rewriteMounts(in rewrite.Input, rep *rewrite.Report, d *doc, label string) int {
	data, ok := d.val["data"].([]any)
	if !ok {
		return 0
	}
	moved := 0
	for i, value := range data {
		stored, ok := value.(string)
		if !ok || stored == "" {
			continue
		}
		out, covered := in.Plan.Rewrite(in.App, stored)
		if !covered {
			rep.Left = append(rep.Left, rewrite.Left{
				File:  label,
				Where: fmt.Sprintf("%s[%d]", settingMounts, i),
				What:  stored,
				Why:   "a mount point this box does not have",
				Detail: fmt.Sprintf("Flood lists %s among the mounts it browses; the box mounts the data "+
					"and config roots, so the entry is carried as stored", stored),
			})
			continue
		}
		if out != stored {
			data[i] = out
			moved++
		}
	}
	return moved
}
