// Package nzbhydra2 rewrites an NZBHydra2 source's nzbhydra.yml for the box.
//
// The settings file is the app's whole configuration: the port, the URL prefix,
// the login type, the update check, the API key, the users and the indexers. The
// box decides all of them but three (the key, the users and the indexers are the
// person's), so this package sets them as the chart's init container does and
// reads them back in Check exactly as Write changes them.
//
// The indexers are never touched or copied anywhere: on the source, a person added
// each feed to an Arr by hand, and the same feed goes into an Arr on the box.
package nzbhydra2

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/nzhconf"
)

func init() { rewrite.Register("nzbhydra2", rewriter{}) }

// configName is the app's settings file under its data folder (internal/nzhconf).
const configName = nzhconf.Config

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
		return rep, fmt.Errorf("nzbhydra2: %w", err)
	}
	ep, ok := in.Targets[in.App]
	if !ok || ep.Port == 0 {
		return rep, fmt.Errorf("nzbhydra2: the box knows no port for %s, so the file's port cannot be set to the chart's", in.App)
	}
	out, changes, err := nzhconf.Ensure(raw, nzhconf.Settings{Port: ep.Port, URLBase: ep.URLBase})
	if err != nil {
		return rep, fmt.Errorf("nzbhydra2: %w", err)
	}
	for _, c := range changes {
		rep.Changes = append(rep.Changes, rewrite.Change{File: configName, Where: c.Key, What: c.What, Count: 1})
	}
	if n := nzhconf.Indexers(raw); n > 0 {
		keyed := ""
		if _, ok := nzhconf.APIKey(raw); ok {
			keyed = "its API key and "
		}
		rep.Notes = append(rep.Notes, fmt.Sprintf("carried %s%s; add each one's Newznab feed to an Arr by hand, as on the source", keyed, indexerCount(n)))
	}
	if !write || len(changes) == 0 {
		return rep, nil
	}
	info, err := os.Stat(file)
	if err != nil {
		return rep, fmt.Errorf("nzbhydra2: %w", err)
	}
	if err := atomicfile.Write(file, out, info.Mode()); err != nil {
		return rep, fmt.Errorf("nzbhydra2: %w", err)
	}
	return rep, nil
}

// indexerCount is the count as the report says it.
func indexerCount(n int) string {
	if n == 1 {
		return "1 indexer"
	}
	return fmt.Sprintf("%d indexers", n)
}
