package wiring

import (
	"context"
	"fmt"
	"strings"

	"github.com/swizzin/s5n/internal/apps"
)

// wireBazarrs reconciles every Bazarr instance: the Arr pair it reads, then the media
// servers the release runs. It runs after Jellyfin and Plex because it needs their
// key, their libraries, or their claim state.
func (r *Runner) wireBazarrs(ctx context.Context, res *Result, owned *OwnedRecord, plexIdentity *apps.Identity, plex *apps.Plex) error {
	for _, bz := range r.Config.Bazarrs {
		key, err := ReadSecret(bz.APIKeyFile)
		if err != nil {
			return r.ensure(res, bz.Name+"/credentials", apps.Unchanged, err)
		}
		b := apps.NewBazarr(bz.URL, bz.URLBase, key)
		r.logf("waiting for %s at %s%s", bz.Name, bz.URL, bz.URLBase)
		if err := b.WaitReady(ctx, timeoutDuration(r.Config.TimeoutSeconds)); err != nil {
			return r.ensure(res, bz.Name+"/ready", apps.Unchanged, err)
		}
		r.okStep(res, bz.Name+"/ready", bz.URL+bz.URLBase)
		for _, side := range []struct {
			kind string
			cfg  *BazarrSide
		}{{sideSonarr, bz.Sonarr}, {sideRadarr, bz.Radarr}} {
			name := bz.Name + "/" + side.kind
			spec := apps.SubtitleSource{Kind: side.kind}
			if side.cfg != nil {
				apiKey, err := ReadSecret(side.cfg.APIKeyFile)
				if err != nil {
					return r.ensure(res, name, apps.Unchanged, err)
				}
				spec.Enabled = true
				spec.Host = side.cfg.Host
				spec.Port = side.cfg.Port
				spec.URLBase = side.cfg.URLBase
				spec.APIKey = apiKey
			}
			result, err := b.EnsureSource(ctx, spec)
			if err := r.ensureResult(res, name, result, err); err != nil {
				return err
			}
		}
		if r.Config.Jellyfin != nil {
			if err := r.wireBazarrJellyfin(ctx, res, owned, bz, b); err != nil {
				return err
			}
		}
		if r.Config.Plex != nil {
			if err := r.wireBazarrPlex(ctx, res, owned, bz, b, plexIdentity, plex); err != nil {
				return err
			}
		}
	}
	return nil
}

// wireBazarrJellyfin points one Bazarr at the server this release made and at the
// libraries that hold its own Arrs' media. Without a session there is no key to copy,
// so the row is pending with the same sentence the Jellyfin login uses.
func (r *Runner) wireBazarrJellyfin(ctx context.Context, res *Result, owned *OwnedRecord, bz BazarrConfig, b *apps.Bazarr) error {
	name := bz.Name + "/jellyfin"
	if r.jellyfinKey == "" {
		detail := r.jellyfinKeyReason
		if detail == "" {
			detail = "Jellyfin's API key is not available this run: the server's login step did not finish"
		}
		res.Steps = append(res.Steps, Step{Name: name, Result: stepPending, Detail: detail})
		r.stepLog(name, stepPending+" (no Jellyfin key)")
		return nil
	}
	movie, series, err := r.bazarrJellyfinLibraries(bz)
	if err != nil {
		return r.ensure(res, name, apps.Unchanged, err)
	}
	result, err := b.EnsureJellyfin(ctx, apps.SubtitleServer{
		URL:             r.Config.Jellyfin.URL,
		APIKey:          r.jellyfinKey,
		MovieLibraries:  movie,
		SeriesLibraries: series,
	})
	if err == nil {
		// The key is copied into the app's own settings; the fingerprint is the only
		// form of it owned.json carries.
		owned.SetBazarrJellyfinKeyFingerprint(bz.Name, apps.SecretFingerprint(r.jellyfinKey))
	}
	return r.ensureResult(res, name, withNote(result, "libraries: "+subtitleLibraryNames(append(append([]apps.SubtitleLibrary{}, movie...), series...))), err)
}

// wireBazarrPlex points one Bazarr at Plex with the release Secret's token, once the
// server is claimed and the token proven. An unclaimed server refuses every token, so
// that state is pending, the same as Tautulli's row.
func (r *Runner) wireBazarrPlex(ctx context.Context, res *Result, owned *OwnedRecord, bz BazarrConfig, b *apps.Bazarr, plexIdentity *apps.Identity, plex *apps.Plex) error {
	name := bz.Name + "/plex"
	token, haveToken, err := ReadOptionalSecret(bz.PlexTokenFile)
	if err != nil {
		return r.ensure(res, name, apps.Unchanged, err)
	}
	pendingReason, pendingShort := "", ""
	switch {
	case plexIdentity == nil:
		pendingReason = plexNotDeployed
	case !haveToken:
		pendingReason = plexTokenMissing(plexIdentity, "Bazarr", r.Config.Rehearsal)
		pendingShort = noPlexToken
	default:
		if err := plex.VerifyToken(ctx, token); err != nil {
			detail, ok := plexTokenPending(plexIdentity, err, r.Config.Rehearsal)
			if !ok {
				return r.ensure(res, name, apps.Unchanged, err)
			}
			pendingReason, pendingShort = detail, plexNotClaimed
		}
	}
	if pendingReason != "" {
		res.Steps = append(res.Steps, Step{Name: name, Result: stepPending, Detail: pendingReason})
		r.stepLog(name, stepPending+" ("+pendingShort+")")
		return nil
	}
	host, port, err := hostPort(r.Config.Plex.URL)
	if err != nil {
		return r.ensure(res, name, apps.Unchanged, err)
	}
	sections, err := plex.Sections(ctx, token)
	if err != nil {
		return r.ensure(res, name, apps.Unchanged, err)
	}
	movie, series, missing := r.bazarrPlexSections(bz, sections)
	result, err := b.EnsurePlex(ctx, apps.SubtitlePlex{
		Host:             host,
		Port:             port,
		Token:            token,
		MovieLibraries:   movie,
		SeriesLibraries:  series,
		KnownFingerprint: owned.BazarrPlexTokenFingerprint(bz.Name),
	})
	if err == nil {
		// Only after the write was accepted: a fingerprint for a write nothing took
		// would hide a rotation.
		owned.SetBazarrPlexTokenFingerprint(bz.Name, apps.PlexTokenFingerprint(token))
	}
	return r.ensureResult(res, name, withNote(result, plexLibrariesNote(movie, series, missing)), err)
}

// bazarrJellyfinLibraries picks the libraries that hold one Bazarr instance's Arrs'
// media: the Sonarr side is the series library, the Radarr side the movie one, and a
// 4K Bazarr's sides are the 4K instances. The live names and ids are what Bazarr
// stores; the config's name is only a fallback for the id.
func (r *Runner) bazarrJellyfinLibraries(bz BazarrConfig) (movie, series []apps.SubtitleLibrary, err error) {
	for _, side := range []struct {
		kind  string
		cfg   *BazarrSide
		movie bool
	}{{sideSonarr, bz.Sonarr, false}, {sideRadarr, bz.Radarr, true}} {
		if side.cfg == nil {
			continue
		}
		inst, ok := instanceForSide(*side.cfg, r.Config.Instances)
		if !ok {
			return nil, nil, fmt.Errorf("bazarr %s: its %s side names no Arr instance (%q)", bz.Name, side.kind, side.cfg.Instance)
		}
		want, ok := configuredJellyfinLibrary(r.Config.Jellyfin, inst)
		if !ok {
			return nil, nil, fmt.Errorf("bazarr %s: this release makes no Jellyfin library for %s", bz.Name, inst.Name)
		}
		live, ok := liveJellyfinLibrary(r.jellyfinLibs, want)
		if !ok {
			return nil, nil, fmt.Errorf("bazarr %s: Jellyfin has no library over %s", bz.Name, want.Path)
		}
		if !strings.EqualFold(live.CollectionType, want.CollectionType) {
			return nil, nil, fmt.Errorf("bazarr %s: Jellyfin's library %q over %s is a %q library, want %q",
				bz.Name, live.Name, want.Path, live.CollectionType, want.CollectionType)
		}
		if live.ItemID == "" {
			return nil, nil, fmt.Errorf("bazarr %s: Jellyfin's library %q has no id", bz.Name, live.Name)
		}
		ref := apps.SubtitleLibrary{Name: live.Name, ID: live.ItemID}
		if side.movie {
			movie = append(movie, ref)
		} else {
			series = append(series, ref)
		}
	}
	return movie, series, nil
}

// bazarrPlexSections names the Plex sections over one Bazarr instance's root folders.
// A folder with no section of the right type is returned as missing: the libraries
// are then left as they are and the row says so, because a partial list would refresh
// half the box.
func (r *Runner) bazarrPlexSections(bz BazarrConfig, sections []apps.Section) (movie, series, missing []string) {
	for _, side := range []struct {
		kind  string
		cfg   *BazarrSide
		ptype string
		movie bool
	}{{sideSonarr, bz.Sonarr, "show", false}, {sideRadarr, bz.Radarr, "movie", true}} {
		if side.cfg == nil {
			continue
		}
		inst, ok := instanceForSide(*side.cfg, r.Config.Instances)
		if !ok {
			missing = append(missing, side.cfg.Instance)
			continue
		}
		title, ok := plexSectionFor(sections, inst.RootFolder, side.ptype)
		if !ok {
			missing = append(missing, inst.RootFolder)
			continue
		}
		if side.movie {
			movie = append(movie, title)
		} else {
			series = append(series, title)
		}
	}
	return movie, series, missing
}

// instanceForSide finds the Arr instance a Bazarr side reads: the chart names it
// explicitly, and a config from before it did falls back to the Service name.
func instanceForSide(side BazarrSide, instances []Instance) (Instance, bool) {
	want := side.Instance
	if want == "" {
		want = side.Host
	}
	for _, inst := range instances {
		if inst.Name == want {
			return inst, true
		}
	}
	return Instance{}, false
}

// configuredJellyfinLibrary is the library this release makes for one instance: the
// entry the chart keyed by the instance name, or one over its root folder.
func configuredJellyfinLibrary(c *JellyfinConfig, inst Instance) (JellyfinLibrary, bool) {
	if c == nil {
		return JellyfinLibrary{}, false
	}
	for _, lib := range c.Libraries {
		if lib.Instance == inst.Name || strings.TrimRight(lib.Path, "/") == strings.TrimRight(inst.RootFolder, "/") {
			return lib, true
		}
	}
	return JellyfinLibrary{}, false
}

// liveJellyfinLibrary finds the server's library over a configured path. Adoption is
// by location, so a migrated server's own name is what comes back.
func liveJellyfinLibrary(live []apps.Library, want JellyfinLibrary) (apps.Library, bool) {
	for _, l := range live {
		for _, loc := range l.Locations {
			if strings.TrimRight(loc, "/") == strings.TrimRight(want.Path, "/") {
				return l, true
			}
		}
	}
	return apps.Library{}, false
}

// plexSectionFor names the section over one root folder, of the type the Arr writes.
func plexSectionFor(sections []apps.Section, rootFolder, wantType string) (string, bool) {
	for _, s := range sections {
		if !strings.EqualFold(s.Type, wantType) {
			continue
		}
		for _, loc := range s.Locations {
			if strings.TrimRight(loc, "/") == strings.TrimRight(rootFolder, "/") {
				return s.Title, true
			}
		}
	}
	return "", false
}

// subtitleLibraryNames lists the libraries one Bazarr instance got, for the receipt.
func subtitleLibraryNames(libraries []apps.SubtitleLibrary) string {
	names := make([]string, 0, len(libraries))
	for _, lib := range libraries {
		names = append(names, lib.Name)
	}
	return strings.Join(names, ", ")
}

// plexLibrariesNote is what the Plex row says about the sections it found and the
// folders it could not name.
func plexLibrariesNote(movie, series, missing []string) string {
	var parts []string
	found := append(append([]string{}, series...), movie...)
	if len(found) > 0 {
		parts = append(parts, "libraries: "+strings.Join(found, ", "))
	}
	if len(missing) > 0 {
		parts = append(parts, "left unset: no Plex section holds "+strings.Join(missing, " or "))
	}
	return strings.Join(parts, "; ")
}

// withNote gives an EnsureResult the receipt's library sentence while keeping the
// change it made ("created (libraries: TV)").
func withNote(result apps.EnsureResult, note string) apps.EnsureResult {
	if note == "" {
		return result
	}
	if result.Note != "" {
		result.Note += "; " + note
		return result
	}
	result.Note = result.Change.String() + " (" + note + ")"
	return result
}
