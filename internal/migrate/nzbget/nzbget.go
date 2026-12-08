// Package nzbget rewrites the paths an NZBGet source stored. Its whole state is
// one flat nzbget.conf: the download root and its two children, and every
// category's directory; the news servers, the queue and the history are not paths
// the chart's data contract moves. The chart seals the three roots before the app
// starts, so this moves them for a coherent staged config and covers what the chart
// cannot: each category's own directory.
package nzbget

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/nzbconf"
)

func init() { rewrite.Register("nzbget", rewriter{}) }

// configName is NZBGet's one settings file, the path the image passes as
// --configfile (apps/nzbget/entrypoint.sh:3,50 in home-operations/containers at
// 26.3.0).
const configName = "nzbget.conf"

// pathKeys are the paths in the file that are the person's data, and so go
// through the plan's table: the two downloads roots the chart seals, and the
// unpack password file, which is state a snapshot carries beside the config
// (daemon/main/Options.cpp at v26.3, InitDefaults).
var pathKeys = []string{"DestDir", "InterDir", "UnpackPassFile"}

// imagePaths are the settings of the image's own install, each with the value the
// chart's image holds: apps/nzbget/nzbget.conf in home-operations/containers at
// 26.3.0, and the fixups the chart's defaults init makes over it
// (charts/s5n/templates/workloads.yaml:486-500). None of them is the person's
// data, so a source's value is replaced, never moved: a source image that keeps
// its web UI elsewhere (/app/nzbget/webui on linuxserver, /usr/share/nzbget/webui
// on a distribution package) leaves an NZBGet that is Ready and answers 503.
//
// MainDir is the config claim the chart seals on every start; the queue, the
// incoming nzbs, the scripts, the log and the lock follow it through ${MainDir},
// so a source's own spelling of those needs no edit and its absolute one does.
// DaemonUsername is the account the image's own process is run as, which is not
// the source's account.
var imagePaths = []struct{ key, image string }{
	{"MainDir", "/config"},
	{"WebDir", "${AppDir}/webui"},
	{"ConfigTemplate", "${AppDir}/webui/nzbget.conf.template"},
	{"ScriptDir", "${MainDir}/scripts"},
	{"NzbDir", "${MainDir}/nzb"},
	{"QueueDir", "${MainDir}/queue"},
	{"TempDir", "${MainDir}/tmp"},
	{"LockFile", "${MainDir}/nzbget.lock"},
	{"LogFile", "${MainDir}/nzbget.log"},
	{"CertStore", "${AppDir}/cacert.pem"},
	{"UnrarCmd", "unrar"},
	{"SevenZipCmd", "7z"},
	{"DaemonUsername", "root"},
	{"RequiredDir", ""},
}

type rewriter struct{}

func (rewriter) Check(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(in, false)
}

func (rewriter) Write(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(in, true)
}

func run(in rewrite.Input, write bool) (rewrite.Report, error) {
	rep := rewrite.Report{App: in.App}
	path := filepath.Join(in.Dir, configName)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			rep.Notes = append(rep.Notes, configName+" is not in the staged config; nothing to rewrite in it")
			return rep, nil
		}
		return rep, fmt.Errorf("nzbget: %w", err)
	}
	f, err := nzbconf.Parse(raw)
	if err != nil {
		return rep, fmt.Errorf("nzbget: %s: %w", configName, err)
	}

	counts := map[[2]string]int{}
	note := func(where string) { counts[[2]string{where, "path"}]++ }
	for _, key := range pathKeys {
		if err := rewriteKey(in, f, &rep, note, key, key); err != nil {
			return rep, err
		}
	}
	// A category's directory is joined onto DestDir when a job is post-processed,
	// so it is a path of its own; the name never changes. A relative one already
	// follows DestDir and the plan leaves it alone.
	seen := map[string]bool{}
	for _, key := range f.Keys() {
		index, ok := nzbconf.CategoryIndex(key)
		if !ok || !strings.EqualFold(key, nzbconf.CategoryKey(index, "DestDir")) {
			continue
		}
		if seen[strings.ToLower(key)] {
			continue
		}
		seen[strings.ToLower(key)] = true
		if err := rewriteKey(in, f, &rep, note, key, key); err != nil {
			return rep, err
		}
	}
	// Then the image's own: a source image keeps its UI, its unpackers and its
	// account elsewhere, and the box runs this one.
	for _, p := range imagePaths {
		cur, ok := f.Get(p.key)
		if !ok || cur == p.image {
			// A key the file lacks is the binary's own default, which is the
			// image's value already.
			continue
		}
		if err := f.Set(p.key, p.image); err != nil {
			return rep, fmt.Errorf("nzbget: %s: %w", configName, err)
		}
		note(p.key)
		rep.Notes = append(rep.Notes, fmt.Sprintf("%s is the image's own, and this box runs the chart's image: %s → %s", p.key, cur, p.image))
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
		return rep, fmt.Errorf("nzbget: the plan does not settle every path; nothing was written")
	}
	if !write || len(counts) == 0 {
		return rep, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return rep, fmt.Errorf("nzbget: %w", err)
	}
	if err := atomicfile.Write(path, f.Bytes(), info.Mode()); err != nil {
		return rep, fmt.Errorf("nzbget: %w", err)
	}
	return rep, nil
}

// rewriteKey moves one stored path through the app's table; one no rule covers is
// a gap, which stops the write pass. A relative path is covered by the plan
// unchanged: it means "under the root", which the root's own rewrite follows.
func rewriteKey(in rewrite.Input, f *nzbconf.File, rep *rewrite.Report, note func(where string), key, where string) error {
	value, ok := f.Get(key)
	if !ok || strings.TrimSpace(value) == "" {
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
	if err := f.Set(key, moved); err != nil {
		return fmt.Errorf("nzbget: %s: %w", configName, err)
	}
	note(where)
	return nil
}
