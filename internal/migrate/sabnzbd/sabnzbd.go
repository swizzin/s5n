// Package sabnzbd rewrites the paths SABnzbd stored and switches its own web
// login off. Server credentials are never touched: a server password is stored
// obfuscated ("!!!encoded!!!" + hexlify, sabnzbd/config.py:1224-1240), so a
// rewrite would re-encode a secret this package never reads. The chart seals the
// download directories (internal/sabconf); this covers everything else.
package sabnzbd

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/pickle"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/sabconf"
)

func init() { rewrite.Register("sabnzbd", rewriter) }

// configName is SABnzbd's one settings file, in the directory the image passes as
// --config-file (apps/sabnzbd/entrypoint.sh in home-operations/containers).
const configName = "sabnzbd.ini"

// https://github.com/sabnzbd/sabnzbd/blob/5.2.0/sabnzbd/constants.py#L43-L44
const (
	queueName    = "queue10.sab"
	postprocName = "postproc2.sab"
)

const chartDownloadDir = "/data/downloads/incomplete"

// The keys this package reads, all in [misc] (sabnzbd/cfg.py at 5.1.3).
const (
	sectionMisc    = "misc"
	keyCompleteDir = "complete_dir"
	keyDownloadDir = "download_dir"
	keyScriptDir   = "script_dir"
	keyBackupDir   = "nzb_backup_dir"
	keyAdminDir    = "admin_dir"
	keyUsername    = "username"
	keyPassword    = "password"
)

var rewriter rewrite.Pass = run

func run(_ context.Context, in rewrite.Input, write bool) (rewrite.Report, error) {
	rep := rewrite.Report{App: in.App}
	file := filepath.Join(in.Dir, configName)
	raw, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			rep.Notes = append(rep.Notes, configName+" is not in the staged config; nothing to rewrite in it")
			return rep, nil
		}
		return rep, fmt.Errorf("sabnzbd: %w", err)
	}
	f, err := sabconf.Parse(raw)
	if err != nil {
		return rep, fmt.Errorf("sabnzbd: %s: %w", configName, err)
	}

	rep.Left = append(rep.Left, unfinished(in, f)...)

	counts := map[[2]string]int{}
	note := func(where, what string) { counts[[2]string{where, what}]++ }
	if err := rewritePaths(in, f, &rep, note); err != nil {
		return rep, err
	}
	loginOff, err := switchLoginOff(f, note)
	if err != nil {
		return rep, err
	}
	if loginOff {
		rep.Notes = append(rep.Notes, "its own login is switched off; you sign in through the box")
	}

	for key, n := range counts {
		rep.Changes = append(rep.Changes, rewrite.Change{File: configName, Where: key[0], What: key[1], Count: n})
	}
	sort.Slice(rep.Changes, func(i, j int) bool {
		if rep.Changes[i].Where != rep.Changes[j].Where {
			return rep.Changes[i].Where < rep.Changes[j].Where
		}
		return rep.Changes[i].What < rep.Changes[j].What
	})

	if write && rep.Blocked() {
		return rep, fmt.Errorf("sabnzbd: the plan does not settle every path; nothing was written")
	}
	if !write || len(counts) == 0 {
		return rep, nil
	}
	info, err := os.Stat(file)
	if err != nil {
		return rep, fmt.Errorf("sabnzbd: %w", err)
	}
	if err := atomicfile.Write(file, f.Bytes(), info.Mode()); err != nil {
		return rep, fmt.Errorf("sabnzbd: %w", err)
	}
	return rep, nil
}

// unfinished names the downloads SABnzbd may not find on s5n. Since 3.5 each job stores its
// own absolute folder, so moving the folder does not bring the job back:
// https://github.com/sabnzbd/sabnzbd/blob/5.2.0/sabnzbd/nzb/object.py#L203
func unfinished(in rewrite.Input, f *sabconf.File) []rewrite.Left {
	stored, _ := f.Get(sectionMisc, keyDownloadDir)
	stored = strings.TrimSpace(stored)
	source, _ := plan.ExpandHome(in.Plan.Apps[in.App].Home, stored)
	moved, _ := in.Plan.Rewrite(in.App, source)
	stays := path.Clean(moved) == chartDownloadDir
	if stays && path.Clean(source) == chartDownloadDir {
		return nil
	}
	admin, _ := f.Get(sectionMisc, keyAdminDir)
	if admin = strings.TrimSpace(admin); admin == "" {
		admin = "admin"
	}
	where := path.Join(admin, queueName)
	n, err := unfinishedJobs(in.Dir, admin)
	if err != nil {
		detail := "box can't read SABnzbd's queue, so any unfinished downloads in it may not move. Check its queue on s5n"
		if in.Rehearsal {
			detail = "box can't read SABnzbd's queue, so any unfinished downloads in it may not move. Let them finish before you migrate, or check its queue on s5n after"
		}
		return []rewrite.Left{{File: where, Where: "queue", What: "its queue", Why: "box can't read it", Detail: detail}}
	}
	if n == 0 {
		return nil
	}
	count, them, they := fmt.Sprintf("%d unfinished downloads", n), "them", "they"
	if n == 1 {
		count, them, they = "1 unfinished download", "it", "it"
	}
	left := rewrite.Left{File: where, Where: "queue", What: count, Why: they + " won't be in its queue on s5n",
		Detail: fmt.Sprintf("%s in SABnzbd's queue won't move. Add %s again on s5n", count, them)}
	if in.Rehearsal {
		left.Detail = fmt.Sprintf("%s in SABnzbd's queue won't move. Let %s finish before you migrate, or add %s again on s5n after", count, them, them)
	}
	if stays {
		// Before 3.5 a job's folder follows download_dir:
		// https://github.com/sabnzbd/sabnzbd/blob/3.4.2/sabnzbd/nzbstuff.py
		left.Why = they + " may not be in its queue on s5n"
		left.Detail = fmt.Sprintf("%s in SABnzbd's queue may not move. Check its queue on s5n", count)
		if in.Rehearsal {
			left.Detail = fmt.Sprintf("%s in SABnzbd's queue may not move. Let %s finish before you migrate, or check its queue on s5n after", count, them)
		}
	}
	return []rewrite.Left{left}
}

func unfinishedJobs(dir, admin string) (int, error) {
	if !filepath.IsLocal(admin) {
		return 0, fmt.Errorf("%s is outside the settings folder", admin)
	}
	jobs := map[string]bool{}
	for _, file := range []struct {
		name string
		job  func(string) bool
	}{
		// A queued job is <folder>/<id>: https://github.com/sabnzbd/sabnzbd/blob/5.2.0/sabnzbd/nzbqueue.py#L268
		{queueName, func(v string) bool { return strings.Contains(v, "/") }},
		// One being unpacked is a whole job in 4.x and <folder>/__ADMIN__/<file> since:
		// https://github.com/sabnzbd/sabnzbd/blob/5.2.0/sabnzbd/postproc.py#L163
		{postprocName, func(v string) bool {
			return strings.HasPrefix(v, "SABnzbd_nzo_") || strings.Contains(v, "/__ADMIN__/")
		}},
	} {
		raw, err := os.ReadFile(filepath.Join(dir, admin, file.name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return 0, err
		}
		values, err := pickle.Strings(raw)
		if err != nil {
			return 0, err
		}
		for _, v := range values {
			if file.job(v) {
				jobs[v] = true
			}
		}
	}
	return len(jobs), nil
}

// rewritePaths moves every stored path through the app's table; one no rule
// covers is a gap, which stops the write pass.
func rewritePaths(in rewrite.Input, f *sabconf.File, rep *rewrite.Report, note func(where, what string)) error {
	for _, key := range []string{keyCompleteDir, keyDownloadDir, keyScriptDir, keyBackupDir} {
		if err := rewritePath(in, f, rep, note, sectionMisc, key, sectionMisc+"/"+key); err != nil {
			return err
		}
	}
	// A category's directory is joined onto complete_dir when a job is
	// post-processed, so it is a path of its own; the name never changes.
	for _, name := range f.Children("categories") {
		where := "categories," + name
		if err := rewritePath(in, f, rep, note, where, "dir", where+"/dir"); err != nil {
			return err
		}
	}
	return nil
}

func rewritePath(in rewrite.Input, f *sabconf.File, rep *rewrite.Report, note func(where, what string), section, key, where string) error {
	value, ok := f.Get(section, key)
	value = strings.TrimSpace(value)
	if !ok || value == "" {
		return nil
	}
	moved, covered := in.Plan.Rewrite(in.App, value)
	if !covered {
		rep.Uncovered = append(rep.Uncovered, plan.Uncovered{App: in.App, File: configName, Key: where, Path: value})
		return nil
	}
	if moved == value {
		return nil
	}
	if err := f.Set(section, key, moved); err != nil {
		return fmt.Errorf("sabnzbd: %s: %w", configName, err)
	}
	note(where, "path")
	return nil
}

// switchLoginOff clears the two settings that make SABnzbd ask for its own
// password (sabnzbd/interface.py:358-361 at 5.1.3, check_login); it reports
// whether anything changed, so the report says so once.
func switchLoginOff(f *sabconf.File, note func(where, what string)) (bool, error) {
	changed := false
	for _, key := range []string{keyUsername, keyPassword} {
		value, ok := f.Get(sectionMisc, key)
		if !ok || value == "" {
			continue
		}
		if err := f.Set(sectionMisc, key, ""); err != nil {
			return false, fmt.Errorf("sabnzbd: %s: %w", configName, err)
		}
		note(sectionMisc+"/"+key, "own login")
		changed = true
	}
	return changed, nil
}
