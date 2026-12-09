// Package jackett rewrites a Jackett source's ServerConfig.json for the box.
//
// The settings file is the app's own: it holds the port, the URL prefix, the
// listen bind, the dashboard password, the update switch and the blackhole
// directory. The box decides all of them but one (the blackhole directory is the
// operator's, moved by the plan like any other stored path), so this package sets
// them as the chart's init container does, and reads them back in Check exactly as
// Write changes them.
//
// The API key and Indexers/ are never touched: they are the indexer list a person
// migrated, and the key every Torznab feed URL carries. Nothing here wires an
// indexer into an Arr -- on the source, a person added each feed by hand, and the
// same feed goes into an Arr or Prowlarr by hand on the box.
package jackett

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/jackconf"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func init() { rewrite.Register("jackett", rewriter{}) }

// configName is the app's settings file under its data folder (internal/jackconf).
const configName = jackconf.ServerConfig

// indexerDir is where the app keeps one JSON file per configured indexer
// (ConfigurationService.GetIndexerConfigDir, src/Jackett.Common/Services/ConfigurationService.cs:245
// at v0.25.97).
const indexerDir = "Jackett/Indexers"

type rewriter struct{}

func (rewriter) Check(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(ctx, in, false)
}

func (rewriter) Write(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(ctx, in, true)
}

func run(ctx context.Context, in rewrite.Input, write bool) (rewrite.Report, error) {
	rep := rewrite.Report{App: in.App}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	file := filepath.Join(in.Dir, filepath.FromSlash(configName))
	raw, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			rep.Notes = append(rep.Notes, configName+" is not in the staged config: the app writes one at its first start, and the box sets its port and URL base then")
			return rep, nil
		}
		return rep, fmt.Errorf("jackett: %w", err)
	}
	keys := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &keys); err != nil {
		return rep, fmt.Errorf("jackett: %s is not the JSON the app writes: %w", configName, err)
	}
	ep, ok := in.Targets[in.App]
	if !ok || ep.Port == 0 {
		return rep, fmt.Errorf("jackett: the box knows no port for %s, so the file's port cannot be set to the chart's", in.App)
	}

	counts := map[[2]string]int{}
	note := func(where, what string) { counts[[2]string{where, what}]++ }
	set := func(key string, value any, where, what string) error {
		stored, present := keys[key]
		if present && sameValue(stored, value) {
			return nil
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("jackett: %s: %w", key, err)
		}
		keys[key] = encoded
		note(where, what)
		return nil
	}

	if err := set("Port", ep.Port, "Port", "port"); err != nil {
		return rep, err
	}
	if err := set("BasePathOverride", prefix(ep.URLBase), "BasePathOverride", "url base"); err != nil {
		return rep, err
	}
	if err := set("BaseUrlOverride", "", "BaseUrlOverride", "url base"); err != nil {
		return rep, err
	}
	// The dashboard login is the box's login: an empty password makes the app's own
	// prompt sign the person in (internal/jackconf).
	if err := set("AdminPassword", "", "AdminPassword", "own login"); err != nil {
		return rep, err
	}
	if err := set("UpdateDisabled", true, "UpdateDisabled", "update check"); err != nil {
		return rep, err
	}
	if err := rewriteBlackhole(in, keys, &rep, note); err != nil {
		return rep, err
	}

	indexers := countIndexers(in.Dir)
	if indexers > 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf("carried its API key and %s; add each one's Torznab feed to an Arr by hand, as on the source", indexerCount(indexers)))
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
		return rep, fmt.Errorf("jackett: the plan does not settle every path; nothing was written")
	}
	if !write || len(counts) == 0 {
		return rep, nil
	}
	out, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		return rep, fmt.Errorf("jackett: %s: %w", configName, err)
	}
	out = append(out, '\n')
	info, err := os.Stat(file)
	if err != nil {
		return rep, fmt.Errorf("jackett: %w", err)
	}
	if err := atomicfile.Write(file, out, info.Mode()); err != nil {
		return rep, fmt.Errorf("jackett: %w", err)
	}
	return rep, nil
}

// rewriteBlackhole moves a stored blackhole directory through the plan. A file
// that holds none writes none: Jackett makes the directory itself when a person
// grabs to it.
func rewriteBlackhole(in rewrite.Input, keys map[string]json.RawMessage, rep *rewrite.Report, note func(where, what string)) error {
	raw, present := keys["BlackholeDir"]
	if !present {
		return nil
	}
	var stored string
	if err := json.Unmarshal(raw, &stored); err != nil {
		return fmt.Errorf("jackett: BlackholeDir is %s, not a path", raw)
	}
	if stored == "" {
		return nil
	}
	moved, covered := stored, false
	// A blackhole already on the box's own downloads tree needs no rule: it is the
	// tree every stored path is moving to, and a second pass reads its own work.
	if stored == jackconf.Downloads || strings.HasPrefix(stored, jackconf.Downloads+"/") {
		covered = true
	} else if in.Plan != nil {
		moved, covered = in.Plan.Rewrite(in.App, stored)
	}
	if !covered {
		rep.Uncovered = append(rep.Uncovered, plan.Uncovered{App: in.App, File: configName, Key: "BlackholeDir", Path: stored})
		return nil
	}
	if moved == stored {
		return nil
	}
	encoded, err := json.Marshal(moved)
	if err != nil {
		return fmt.Errorf("jackett: BlackholeDir: %w", err)
	}
	keys["BlackholeDir"] = encoded
	note("BlackholeDir", "path")
	return nil
}

// sameValue reports whether a key already holds value: the chart writes a key only
// when the file disagrees, so a second pass changes nothing.
func sameValue(stored json.RawMessage, value any) bool {
	want, err := json.Marshal(value)
	if err != nil {
		return false
	}
	var a, b any
	if err := json.Unmarshal(stored, &a); err != nil {
		return false
	}
	if err := json.Unmarshal(want, &b); err != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// prefix is a base path the app stores: one leading slash and none after.
func prefix(base string) string {
	base = strings.TrimSpace(base)
	if base == "" || base == "/" {
		return ""
	}
	return "/" + strings.Trim(base, "/")
}

// countIndexers is how many configured indexers the staged tree holds: the app
// writes one .json per indexer and a .bak beside it as it saves.
func countIndexers(dir string) int {
	entries, err := os.ReadDir(filepath.Join(dir, filepath.FromSlash(indexerDir)))
	if err != nil {
		return 0
	}
	n := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		n++
	}
	return n
}

// indexerCount is the count as the report says it.
func indexerCount(n int) string {
	if n == 1 {
		return "1 indexer"
	}
	return fmt.Sprintf("%d indexers", n)
}
