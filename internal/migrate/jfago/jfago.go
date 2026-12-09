// Package jfago repoints a migrated jfa-go at the box's Jellyfin.
//
// The state that matters is not in config.ini but in the badger store beside it
// (<data>/db, storage.go:108-113 and main.go:316 at v0.6.0), which the snapshot
// carries whole: the invite codes, the profiles and the users it made keep their
// keys, so a link it handed out before the move still opens after it. What the
// chart owns in config.ini -- the prefix, the port, the Jellyfin it dials and the
// public name an invite link is built from -- is what this rewrites, in the same
// spelling the app's own ini writer uses. The [jellyfin] credential is left as the
// source stored it: the chart's init container writes the release Secret's before
// the app's first start (internal/jfaconf), and a rewriter holds no credential.
package jfago

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/jfaconf"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func init() { rewrite.Register("jfa-go", rewriter{}) }

// configName is the app's settings file under its data directory.
const configName = "config.ini"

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
	file := filepath.Join(in.Dir, configName)
	raw, err := os.ReadFile(file)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			rep.Notes = append(rep.Notes, configName+" is not in the staged config: the app writes one at its first start, and the chart's init container sets its prefix and Jellyfin then")
			return rep, nil
		}
		return rep, fmt.Errorf("jfa-go: %w", err)
	}
	ep, ok := in.Targets[in.App]
	if !ok || ep.Port == 0 {
		return rep, fmt.Errorf("jfa-go: the box knows no endpoint for %s, so the file's prefix and port cannot be set to the chart's", in.App)
	}
	// The app has one media server and the catalog says it is Jellyfin, so there is
	// no address to classify: the field is the server, and the box's own is the
	// answer (unlike a URL in a config that may name any app, this one cannot).
	jf, sole := in.Sole("jellyfin")
	if !sole {
		return rep, fmt.Errorf("jfa-go: this box runs no single Jellyfin, and the app creates its accounts on one")
	}
	settings := jfaconf.Settings{
		URLBase:        ep.URLBase,
		Port:           ep.Port,
		JellyfinServer: in.Targets[jf].URL(),
	}
	if domain := domainOf(in); domain != "" {
		settings.PublicURL = "https://" + domain + ep.URLBase
		// Jellyfin is served at a name of its own (catalog.yaml, `exposure: host`).
		settings.JellyfinPublic = "https://jellyfin." + domain
	}
	if err := settings.Validate(); err != nil {
		return rep, fmt.Errorf("jfa-go: %w", err)
	}
	if jfaconf.Get(raw, "jellyfin", "type") == "emby" {
		rep.Notes = append(rep.Notes, "the source invited people onto an Emby server; this box runs Jellyfin, and jfa-go now creates Jellyfin accounts")
	}
	out, changes := jfaconf.Seal(raw, settings)
	for _, c := range changes {
		rep.Changes = append(rep.Changes, rewrite.Change{File: configName, Where: c.Section + "/" + c.Key, What: what(c.Key)})
	}
	if len(changes) == 0 {
		return rep, nil
	}
	rep.Notes = append(rep.Notes, "its invites, users and profiles are in the db store the snapshot carried, so the invite codes it handed out stay valid")
	if !write {
		return rep, nil
	}
	if err := atomicfile.Write(file, out, 0o600); err != nil {
		return rep, fmt.Errorf("jfa-go: %w", err)
	}
	return rep, nil
}

// domainOf is the name the box is served at, which a public invite link needs. An
// absent domain (a rehearsal, or a source that could not say) leaves the public
// fields alone rather than writing an address with no name.
func domainOf(in rewrite.Input) string {
	if in.Plan == nil {
		return ""
	}
	return in.Plan.Domain
}

// what is the word the plan shows for one key.
func what(key string) string {
	switch key {
	case "url_base":
		return "url base"
	case "port":
		return "port"
	case "server":
		return "Jellyfin address"
	case "public_server", "jfa_url", "redirect_url":
		return "public url"
	case "username", "password":
		return "account"
	case "type":
		return "server type"
	}
	return key
}
