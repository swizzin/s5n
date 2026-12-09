package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/apps"
)

// wireSeerrs waits for every Seerr instance and leaves each in the one state this release
// can reach: an admin that is the person's own media-server account, the libraries this
// release made switched on, the instance initialized, and every Arr this release runs
// registered as the server that answers its requests.
//
// Which server an instance is set up against decides how much of that is the Job's. Plex
// creates its first admin only from an interactive sign-in through a browser, so there the
// run asks for that sign-in and, once it has happened, writes the Arr servers through the
// instance's own API key, which acts as that admin; Jellyfin's admin is an account the Job
// already holds the password of (`wireJellyfin` ran first), so there it does the setup the
// setup page would. A box with both servers runs one Seerr per server, each at its own
// name and with its own settings.
func (r *Runner) wireSeerrs(ctx context.Context, res *Result, owned *OwnedRecord, c *Config, arrKeys map[string]string) error {
	for i := range c.Seerrs {
		if err := r.wireSeerr(ctx, res, owned, c, c.Seerrs[i], arrKeys); err != nil {
			return err
		}
	}
	return nil
}

// wireSeerr reconciles one instance. Its rows are named after the instance, so a box with
// one Seerr prints the rows it always has (`seerr/ready`, `seerr/plex`).
func (r *Runner) wireSeerr(ctx context.Context, res *Result, owned *OwnedRecord, c *Config, sc SeerrConfig, arrKeys map[string]string) error {
	seerr := apps.NewSeerr(sc.URL)
	r.logf("waiting for %s at %s", sc.Name, sc.URL)
	if err := seerr.WaitReady(ctx, timeoutDuration(c.TimeoutSeconds)); err != nil {
		return r.ensure(res, sc.Name+"/ready", apps.Unchanged, err)
	}
	r.okStep(res, sc.Name+"/ready", sc.URL)
	public, err := seerr.Settings(ctx)
	if err != nil {
		return r.ensure(res, sc.Name+"/settings", apps.Unchanged, err)
	}
	if sc.MediaServer == mediaServerJellyfin {
		return r.seerrJellyfin(ctx, res, owned, c, sc, seerr, public, arrKeys)
	}
	// Every settings endpoint needs an authenticated admin, and the only way to create
	// Seerr's first admin on Plex is an interactive sign-in through a browser: a claim
	// token authenticates the server to plex.tv, not an account into Seerr. So this run
	// reads whether an admin exists: without one, the rows ask for that sign-in; with
	// one, the Arr servers are reconciled below.
	if !public.Initialized {
		res.Steps = append(res.Steps, Step{Name: sc.Name + "/plex", Result: stepPending,
			Detail: "Seerr has no admin account yet: " +
				rehearsalTail(c.Rehearsal, c.seerrSignIn(sc))})
		r.stepLog(sc.Name+"/plex", "pending (needs one interactive Plex sign-in)")
		// The instance holds its API key from first start, but no admin exists for it to
		// act as until that sign-in, so the Arr entries wait for it; the rows say which
		// sign-in clears them.
		r.seerrArrsPending(res, c, sc, func(inst Instance) string {
			return fmt.Sprintf("Seerr has no admin account yet, so the Job cannot write its %s server: %s",
				seerrArrLabel(inst), rehearsalTail(c.Rehearsal,
					"sign in once at "+sc.PublicURL+" with Plex; the Job writes it after the first sign-in"))
		})
		return nil
	}
	return r.seerrPlexArrs(ctx, res, owned, c, sc, seerr, public, arrKeys)
}

// seerrPlexArrs registers the Arrs in a Plex-mode Seerr that has its admin. Plex has no
// account the Job can sign in as, but Seerr's own API key acts as user 1, the admin that
// sign-in made (server/middleware/auth.ts at v3.5.2). So the Arr edges reconcile on every
// run through the same writer the Jellyfin setup uses.
//
// A Seerr someone pointed at another media server is not this release's Plex instance:
// its servers are the person's, and the Job writes none.
func (r *Runner) seerrPlexArrs(ctx context.Context, res *Result, owned *OwnedRecord, c *Config, sc SeerrConfig, seerr *apps.Seerr, public apps.Public, arrKeys map[string]string) error {
	if len(seerrArrInstances(c)) == 0 {
		return nil
	}
	switch public.MediaServerType {
	case apps.SeerrServerJellyfin, apps.SeerrServerEmby:
		r.seerrArrsPending(res, c, sc, func(inst Instance) string {
			return fmt.Sprintf("this Seerr signs people in through another media server, so the Job cannot write its %s server", seerrArrLabel(inst))
		})
		return nil
	}
	key, err := seerrAPIKey(sc.SettingsFile)
	if err != nil {
		return r.ensure(res, sc.Name+"/apikey", apps.Unchanged, err)
	}
	seerr.UseAPIKey(key)
	return r.wireSeerrArrs(ctx, res, owned, c, sc, seerr, arrKeys)
}

// seerrAPIKey reads the key Seerr writes to its settings on first start: main.apiKey,
// which its middleware treats as user 1, the instance's first administrator
// (server/lib/settings/index.ts and server/middleware/auth.ts at v3.5.2).
func seerrAPIKey(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read Seerr's settings %s: %w", path, err)
	}
	var settings struct {
		Main struct {
			APIKey string `json:"apiKey"`
		} `json:"main"`
	}
	if err := json.Unmarshal(b, &settings); err != nil {
		return "", fmt.Errorf("parse Seerr's settings %s: %w", path, err)
	}
	if settings.Main.APIKey == "" {
		return "", fmt.Errorf("seerr's settings %s hold no API key", path)
	}
	return settings.Main.APIKey, nil
}

// seerrSignIn is the one thing a person does on a Plex-mode Seerr. An unpublished
// Seerr has no address through the box, so the row names the route to turn on
// rather than an address that answers 404.
func (c *Config) seerrSignIn(sc SeerrConfig) string {
	if c.published(appSeerr) {
		return fmt.Sprintf("sign in once at %s with Plex; the first account to sign in becomes Seerr's admin", sc.PublicURL)
	}
	return "turn its route on (apps.seerr.route) and sign in once with Plex; the first account to sign in becomes Seerr's admin"
}

// seerrJellyfin is the Jellyfin-mode setup, in the order the setup page makes it: sign
// in as the person's server account (which makes it user 1), sync the server's
// libraries and switch on the ones this release made, store the address people reach
// the server at, and initialize. The Arr servers are a reference rather than the setup,
// so they are reconciled on every run whose Seerr this Job set up and still has.
//
// A Seerr that is already initialized and that this Job did not set up is the person's:
// a migrated Seerr brought its settings and an admin whose password box does not hold,
// so signing in there would at best create a second, non-admin user. The rows say the
// Arr entries are theirs rather than writing with an account the Job does not own.
func (r *Runner) seerrJellyfin(ctx context.Context, res *Result, owned *OwnedRecord, c *Config, sc SeerrConfig, seerr *apps.Seerr, public apps.Public, arrKeys map[string]string) error {
	name := sc.Name
	arrs := seerrArrInstances(c)
	ours := owned.SeerrInitialized(name)
	setup := !public.Initialized && !ours
	switch {
	case public.Initialized:
		r.okStep(res, name+"/setup", "already initialized: left as it is")
	case ours:
		res.Steps = append(res.Steps, Step{Name: name + "/setup", Result: stepSkipped,
			Detail: "this Job initialized this Seerr in an earlier run and does not set it up again: sign in to it to make an admin"})
		r.stepLog(name+"/setup", stepSkipped+" (initialized by an earlier run)")
	}
	// A Seerr this Job did not set up has no account here whose rights it knows, and
	// signing in with the person's Jellyfin account would make a stranger of the Job.
	if !setup && (!public.Initialized || !ours) {
		if !public.Initialized {
			r.seerrArrsPending(res, c, sc, func(inst Instance) string {
				return fmt.Sprintf("this Job set this Seerr up earlier and does not sign in to it again, so its %s server was left as it is: sign in to Seerr and check it", seerrArrLabel(inst))
			})
		} else {
			r.seerrArrsPending(res, c, sc, func(inst Instance) string {
				return fmt.Sprintf("Seerr was set up before this Job, which does not sign in to it, so its %s server is the person's: check it in Seerr's settings", seerrArrLabel(inst))
			})
		}
		return nil
	}
	if !setup && len(arrs) == 0 {
		return nil
	}

	password, err := ReadSecret(c.Jellyfin.UserPasswordFile)
	if err != nil {
		return r.ensure(res, name+"/login", apps.Unchanged, err)
	}
	host, port, err := hostPort(c.Jellyfin.URL)
	if err != nil {
		return r.ensure(res, name+"/login", apps.Unchanged, err)
	}
	switch public.MediaServerType {
	case apps.SeerrServerPlex, apps.SeerrServerEmby:
		// Someone chose another server on Seerr's own setup page and did not finish it:
		// Seerr refuses a Jellyfin sign-in from then on, and the choice is theirs.
		if setup {
			server := map[int]string{apps.SeerrServerPlex: "Plex", apps.SeerrServerEmby: "Emby"}[public.MediaServerType]
			res.Steps = append(res.Steps, Step{Name: name + "/setup", Result: stepPending,
				Detail: fmt.Sprintf("this Seerr was set up for %s on its own setup page and nobody finished it: finish it there, or reset its settings so the Job can set it up for this release's Jellyfin", server)})
			r.stepLog(name+"/setup", stepPending+" (set up for "+server+")")
		}
		r.seerrArrsPending(res, c, sc, func(inst Instance) string {
			return fmt.Sprintf("this Seerr signs people in through another media server, so the Job cannot write its %s server", seerrArrLabel(inst))
		})
		return nil
	case apps.SeerrServerJellyfin:
		// An earlier run signed in and stopped before initialize: Seerr keeps the server it
		// recorded and refuses a second address, so sign in against that one.
		host, port = "", 0
	}
	if err := seerr.LoginJellyfin(ctx, c.Jellyfin.Username, password, host, port); err != nil {
		var refused *apps.SeerrSignInRefusedError
		if !errors.As(err, &refused) {
			return r.ensure(res, name+"/login", apps.Unchanged, err)
		}
		// The account is the person's, on their server: a password changed there is
		// their fix, not a broken release (the same rule as jellyfinNoSession).
		res.Steps = append(res.Steps, Step{Name: name + "/login", Result: stepPending,
			Detail: seerrSignInDetail(refused, c.Jellyfin.Username)})
		r.stepLog(name+"/login", stepPending+" ("+refused.Code+")")
		r.seerrArrsPending(res, c, sc, func(inst Instance) string {
			return fmt.Sprintf("Seerr refused the sign-in, so its %s server was left as it is", seerrArrLabel(inst))
		})
		return nil
	}
	r.okStep(res, name+"/login", c.Jellyfin.Username)

	if !setup {
		return r.wireSeerrArrs(ctx, res, owned, c, sc, seerr, arrKeys)
	}
	if err := r.seerrLibraries(ctx, res, c, name, seerr); err != nil {
		return err
	}
	if !c.published(appJellyfin) {
		// The route is off, so the address the chart would name is a 404: Seerr keeps
		// the server it recorded and builds its links from that.
		res.Steps = append(res.Steps, Step{Name: name + "/media-server", Result: stepSkipped,
			Detail: "apps.jellyfin.route is off, so Seerr was given no address for the server"})
		r.stepLog(name+"/media-server", stepSkipped+" (jellyfin is not published)")
	} else {
		if err := seerr.SetExternalHostname(ctx, sc.MediaServerURL); err != nil {
			return r.ensure(res, name+"/media-server", apps.Unchanged, err)
		}
		r.okStep(res, name+"/media-server", sc.MediaServerURL)
	}
	if err := seerr.Initialize(ctx); err != nil {
		return r.ensure(res, name+"/initialize", apps.Unchanged, err)
	}
	// Recorded only now: a setup recorded for an initialize nothing accepted would stop
	// every later run from finishing it.
	owned.SetSeerrInitialized(name)
	if err := r.ensure(res, name+"/initialize", apps.Created, nil); err != nil {
		return err
	}
	return r.wireSeerrArrs(ctx, res, owned, c, sc, seerr, arrKeys)
}

// wireSeerrArrs registers every Arr this release runs as the server that answers a
// Seerr's requests. Each entry is proven with Seerr's own connection test before it is
// written, and an existing entry keeps everything but the fields that name the
// reference: its name, its tags and its switches stay the person's.
func (r *Runner) wireSeerrArrs(ctx context.Context, res *Result, owned *OwnedRecord, c *Config, sc SeerrConfig, seerr *apps.Seerr, arrKeys map[string]string) error {
	for _, inst := range seerrArrInstances(c) {
		key := arrKeys[inst.Name]
		if key == "" {
			return r.ensure(res, sc.Name+"/"+inst.Name, apps.Unchanged,
				fmt.Errorf("instance %q: no API key was read for it", inst.Name))
		}
		host, port, err := hostPort(inst.URL)
		if err != nil {
			return r.ensure(res, sc.Name+"/"+inst.Name, apps.Unchanged, err)
		}
		id, _, recorded := owned.SeerrServer(sc.Name, inst.Name)
		result, err := seerr.EnsureArr(ctx, apps.SeerrArrSpec{
			Kind:       apps.Kind(inst.Kind),
			Name:       seerrArrName(inst),
			Host:       host,
			Port:       port,
			URLBase:    inst.URLBase,
			APIKey:     key,
			RootFolder: inst.RootFolder,
			Is4K:       inst.Is4K,
		}, id, recorded)
		if err == nil {
			// Only after Seerr's own test and the write succeeded: a fingerprint
			// recorded for a write nothing accepted would hide a rotation.
			owned.SetSeerrServer(sc.Name, inst.Name, result.ID, apps.SecretFingerprint(key))
		}
		if err := r.ensureResult(res, sc.Name+"/"+inst.Name, result, err); err != nil {
			return err
		}
	}
	return nil
}

// seerrArrsPending is the receipt of an Arr edge this run cannot write, one row per
// Arr, each with the sentence its own case gives.
func (r *Runner) seerrArrsPending(res *Result, c *Config, sc SeerrConfig, detail func(Instance) string) {
	for _, inst := range seerrArrInstances(c) {
		name := sc.Name + "/" + inst.Name
		res.Steps = append(res.Steps, Step{Name: name, Result: stepPending, Detail: detail(inst)})
		r.stepLog(name, stepPending)
	}
}

// seerrArrInstances is the Arrs a Seerr can answer a request from: Sonarr for series and
// Radarr for films. Lidarr has no Seerr server type.
func seerrArrInstances(c *Config) []Instance {
	var out []Instance
	for _, inst := range c.Instances {
		switch inst.Kind {
		case string(apps.Sonarr), string(apps.Radarr):
			out = append(out, inst)
		}
	}
	return out
}

// seerrArrLabel is what a receipt row calls one Arr, as a person reads it there.
func seerrArrLabel(inst Instance) string {
	if inst.Kind == string(apps.Radarr) {
		return "Radarr"
	}
	return "Sonarr"
}

// seerrArrName is the server name a new entry gets: the app's name, and the instance's
// suffix when it has one, so a 4K pair reads as two servers rather than two "Sonarr"s.
func seerrArrName(inst Instance) string {
	base := seerrArrLabel(inst)
	suffix := strings.TrimPrefix(inst.Name, inst.Kind+"-")
	switch suffix {
	case "":
		return base
	case "4k":
		return base + " 4K"
	}
	return base + " " + suffix
}

// seerrLibraries syncs the server's libraries into Seerr and switches on the ones this
// release made. Seerr keeps an enabled flag per library it already knows, so a library
// the person switched off stays off.
//
// One enabled library is the setup page's own condition for finishing: with none, the
// request page would show nothing and the instance is not set up at all.
func (r *Runner) seerrLibraries(ctx context.Context, res *Result, c *Config, name string, seerr *apps.Seerr) error {
	step := name + "/libraries"
	libraries, err := seerr.SyncLibraries(ctx)
	if err != nil {
		return r.ensure(res, step, apps.Unchanged, err)
	}
	wanted := map[string]bool{}
	for _, lib := range c.Jellyfin.Libraries {
		wanted[lib.Name] = true
		// A migrated server keeps the name it had; the live library is what Seerr's
		// sync reports, so both names are what this release made.
		if live, ok := liveJellyfinLibrary(r.jellyfinLibs, lib); ok {
			wanted[live.Name] = true
		}
	}
	var enabled, left []string
	for _, lib := range libraries {
		if !wanted[lib.Name] {
			left = append(left, lib.Name)
			continue
		}
		if !lib.Enabled {
			if err := seerr.SetLibraryEnabled(ctx, lib.ID, true); err != nil {
				return r.ensure(res, step, apps.Unchanged, err)
			}
		}
		enabled = append(enabled, lib.Name)
	}
	if len(enabled) == 0 {
		return r.ensure(res, step, apps.Unchanged, fmt.Errorf(
			"seerr's library sync lists %s and this release's Jellyfin libraries are %s, so nothing would be enabled and the request page would show nothing",
			quoted(nameList(libraries)), quoted(libraryNames(c.Jellyfin.Libraries))))
	}
	detail := strings.Join(enabled, ", ")
	if len(left) > 0 {
		// Not a failure: a migrated server keeps libraries this release does not make,
		// and enabling them is the person's choice.
		detail = fmt.Sprintf("%s (left off: %s)", detail, strings.Join(left, ", "))
	}
	r.okStep(res, step, detail)
	return nil
}

// seerrSignInDetail is the receipt's sentence for a Jellyfin account Seerr would not
// sign in. Seerr's code decides which of the two states it is.
func seerrSignInDetail(refused *apps.SeerrSignInRefusedError, username string) string {
	switch refused.Code {
	case "INVALID_CREDENTIALS":
		return fmt.Sprintf("Seerr cannot sign %q in to Jellyfin: that account's password is not the release Secret's jellyfin-user-password. Set it in Jellyfin, then apply again", username)
	case "NOT_ADMIN":
		return fmt.Sprintf("Seerr needs %q to be an administrator of Jellyfin: make that account an administrator there, then apply again", username)
	default:
		return fmt.Sprintf("Seerr refused %q: %s. Check the account in Jellyfin, then apply again", username, refused.Code)
	}
}

// nameList names the libraries a sync returned, for a refusal that compares them.
func nameList(libraries []apps.SeerrLibrary) []string {
	names := make([]string, 0, len(libraries))
	for _, lib := range libraries {
		names = append(names, lib.Name)
	}
	return names
}

// libraryNames names the libraries this release asked the server for.
func libraryNames(libraries []JellyfinLibrary) []string {
	names := make([]string, 0, len(libraries))
	for _, lib := range libraries {
		names = append(names, lib.Name)
	}
	return names
}

// quoted is a list as one clause, with "(none)" for a list that is empty: a server
// whose sync lists nothing is a server with no libraries, not a name mismatch.
func quoted(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}
