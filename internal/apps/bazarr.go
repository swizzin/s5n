package apps

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The two media-server sections and the form's own boolean spelling, written once.
const (
	sectionJellyfin = "jellyfin"
	sectionPlex     = "plex"
	formTrue        = "true"
	formFalse       = "false"
)

// Bazarr is one Bazarr instance's API. Upstream keeps exactly one Sonarr and one
// Radarr (bazarr/app/config.py at v1.6.2: the sonarr.* and radarr.* sections), so a
// 4K library is a second Bazarr pod.
//
// Every call is a partial form POST to /api/system/settings, as the settings page
// sends: only the posted keys are written (bazarr/api/system/settings.py:122), so
// the operator's settings survive. It authenticates with X-API-KEY, which the chart
// seeds (internal/bazconf).
type Bazarr struct {
	client  *Client
	urlBase string
	// postTimeout bounds the settings POST. Bazarr saves and then restarts its
	// live-sync connection inside the same request, looping until it connects
	// (bazarr/app/signalr_client.py at v1.6.2). The write happens first, so a lost
	// answer is a saved setting: the run reads it back.
	postTimeout time.Duration
}

// NewBazarr builds a client for one instance. urlBase is where the chart serves it,
// and the app must be configured with it before it starts: its routes register under
// it (bazarr/app/server.py:21-22).
func NewBazarr(baseURL, urlBase, apiKey string) *Bazarr {
	c := NewClient(baseURL, nil)
	c.Header.Set("X-API-KEY", apiKey)
	return &Bazarr{
		client:      c,
		urlBase:     strings.TrimRight(urlBase, "/"),
		postTimeout: 30 * time.Second,
	}
}

// api is one endpoint, under the instance's own prefix.
func (b *Bazarr) api(path string) string { return b.urlBase + "/api" + path }

// SubtitleSource is one Arr Bazarr keeps: the side and the address it reads.
//
// Enabled false means this box runs no such Arr: the side's own switch is turned off
// and nothing else is written, so a stale address never stays live.
type SubtitleSource struct {
	// Kind is the app's own section name: "sonarr" or "radarr".
	Kind string
	// Enabled is the app's general.use_<kind> switch.
	Enabled bool
	// Host is the in-release Service name, and Port its port.
	Host string
	Port int
	// URLBase is the path the Arr is served under (/sonarr), the app's base URL.
	URLBase string
	// APIKey is the Arr's key, read from the release Secret by the caller.
	APIKey string
}

// SubtitleLibrary is one media-server library a refresh may name: the title the
// server gave it, and the id its API keys items by.
//
// Jellyfin refreshes by id and shows the title (bazarr/jellyfin/operations.py
// at v1.6.2: movie_library_ids searches /Items, movie_library is the settings page's
// label); Plex refreshes by title alone (bazarr/plex/operations.py:197)
type SubtitleLibrary struct {
	Name string
	ID   string
}

// SubtitleServer is one media server Bazarr refreshes after a subtitle is written.
//
// A list left empty is a side this box has no Arr for: the field is not written, so
// the operator's setting survives, but that side's refresh is switched on by the Arr
// side's own switch anyway.
type SubtitleServer struct {
	// URL is the in-release Service address (http://jellyfin:8096).
	URL string
	// APIKey is the server's key.
	APIKey string
	// MovieLibraries and SeriesLibraries are the libraries that hold this Bazarr
	// instance's Arrs' media, in the order the caller matched them.
	MovieLibraries  []SubtitleLibrary
	SeriesLibraries []SubtitleLibrary
}

// SubtitlePlex is the Plex connection Bazarr refreshes.
//
// Bazarr encrypts plex.apikey in place the first time it connects
// (bazarr/plex/operations.py:55-58 at v1.6.2), so the value it reports afterwards is
// not the token: KnownFingerprint is the fingerprint of the token last written and
// proven, which is what makes a rotation visible.
type SubtitlePlex struct {
	Host string
	Port int
	// Token is the release Secret's plex-token.
	Token string
	// MovieLibraries and SeriesLibraries are Plex section titles.
	MovieLibraries  []string
	SeriesLibraries []string
	// KnownFingerprint is the fingerprint of the token last written, or "".
	KnownFingerprint string
}

// WaitReady waits for the app. /api/system/ping is deliberately unauthenticated
// (bazarr/api/system/ping.py at v1.6.2), and is the chart's readiness path too.
func (b *Bazarr) WaitReady(ctx context.Context, timeout time.Duration) error {
	return Retry(ctx, timeout, func(ctx context.Context) error {
		var body Item
		if err := b.client.Get(ctx, b.api("/system/ping"), &body); err != nil {
			return err
		}
		if strings.EqualFold(body.Str("status"), "OK") {
			return nil
		}
		return fmt.Errorf("ping answered %v, want status OK", body["status"])
	})
}

// Settings reads the whole document, one key per section, unmasked: Bazarr is not an
// Arr, so the comparison can be exact.
func (b *Bazarr) Settings(ctx context.Context) (Item, error) {
	var s Item
	if err := b.client.Get(ctx, b.api("/system/settings"), &s); err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	return s, nil
}

// EnsureSource makes one side match the release and proves it did.
//
// The owned fields are the app's own form names: general.use_<kind> and, for a side
// this box runs, <kind>.ip, .port, .base_url, .apikey and .ssl. They are the
// release's, because a side left pointing elsewhere never runs. Everything else in
// the app -- languages, providers, scoring -- is the person's.
func (b *Bazarr) EnsureSource(ctx context.Context, spec SubtitleSource) (EnsureResult, error) {
	if spec.Kind != "sonarr" && spec.Kind != "radarr" {
		return EnsureResult{}, fmt.Errorf("bazarr: %q is not a subtitle source this app has (sonarr, radarr)", spec.Kind)
	}
	if spec.Enabled && (spec.Host == "" || spec.Port == 0) {
		return EnsureResult{}, fmt.Errorf("bazarr %s: an enabled side needs a host and a port", spec.Kind)
	}
	return b.ensure(ctx, sourceFields(spec))
}

// EnsureJellyfin points Bazarr at this release's Jellyfin server and the libraries
// that hold the instance's Arrs' media, and switches the after-download refresh on.
//
// The owned fields are general.use_jellyfin and jellyfin.url, .apikey,
// .movie_library, .movie_library_ids, .series_library, .series_library_ids,
// .update_movie_library and .update_series_library (bazarr/app/config.py:116,
// :290-298 at v1.6.2). refresh_method is the operator's.
func (b *Bazarr) EnsureJellyfin(ctx context.Context, spec SubtitleServer) (EnsureResult, error) {
	if spec.URL == "" || spec.APIKey == "" {
		return EnsureResult{}, fmt.Errorf("bazarr jellyfin: a URL and an API key are both needed")
	}
	if len(spec.MovieLibraries) == 0 && len(spec.SeriesLibraries) == 0 {
		return EnsureResult{}, fmt.Errorf("bazarr jellyfin: no library holds this instance's Arrs' media")
	}
	return b.ensure(ctx, jellyfinFields(spec))
}

// EnsurePlex points Bazarr at this release's Plex server, with the Secret's token,
// and names the sections that hold the instance's Arrs' media.
//
// The owned fields are general.use_plex and plex.ip, .port, .ssl, .apikey,
// .auth_method, .movie_library, .series_library, .update_movie_library and
// .update_series_library (bazarr/app/config.py:115, :259-276 at v1.6.2). The rest of
// the Plex section -- the OAuth fields, the migration bookkeeping -- is the person's.
func (b *Bazarr) EnsurePlex(ctx context.Context, spec SubtitlePlex) (EnsureResult, error) {
	if spec.Host == "" || spec.Port == 0 || spec.Token == "" {
		return EnsureResult{}, fmt.Errorf("bazarr plex: a host, a port and a token are all needed")
	}
	live, err := b.Settings(ctx)
	if err != nil {
		return EnsureResult{}, err
	}
	want := plexFields(spec)
	// Bazarr keeps the key encrypted after its first connection, and the ciphertext is
	// salted: the fingerprint, not the value, says whether this is still our token.
	raw, _ := nestedValue(live, sectionPlex, "apikey_encrypted")
	encrypted, _ := raw.(bool)
	if encrypted && spec.KnownFingerprint != "" && spec.KnownFingerprint == SecretFingerprint(spec.Token) {
		want = withoutSecret(want, sectionPlex, "apikey")
	}
	drift := driftOf(live, want)
	if len(drift) == 0 {
		return EnsureResult{Change: Unchanged}, nil
	}
	skip := map[string]bool{}
	if encrypted {
		// The app reports its own ciphertext for a field the run just wrote in
		// plain text; there is nothing to compare it with.
		skip["plex.apikey"] = true
	}
	return b.save(ctx, want, drift, skip)
}

// ensure is the write-read-prove cycle every server section shares.
func (b *Bazarr) ensure(ctx context.Context, want []field) (EnsureResult, error) {
	live, err := b.Settings(ctx)
	if err != nil {
		return EnsureResult{}, err
	}
	drift := driftOf(live, want)
	if len(drift) == 0 {
		return EnsureResult{Change: Unchanged}, nil
	}
	return b.save(ctx, want, drift, nil)
}

// save posts the wanted fields and proves the read-back. skipSecret names secret
// fields whose reported value is a ciphertext, so the read cannot compare it.
func (b *Bazarr) save(ctx context.Context, want []field, drift []FieldChange, skipSecret map[string]bool) (EnsureResult, error) {
	form := url.Values{}
	for _, f := range want {
		for _, v := range f.form {
			form.Add(f.name, v)
		}
	}
	lost, err := b.postSettings(ctx, form)
	if err != nil {
		return EnsureResult{}, err
	}
	// The app answered, or its answer was lost to its sync loop. Either way the
	// next read says what the settings are: a write accepted and not applied stops
	// here.
	after, err := b.Settings(ctx)
	if err != nil {
		return EnsureResult{}, err
	}
	for _, f := range want {
		name := f.section + "." + f.field
		if f.secret && skipSecret[name] {
			continue
		}
		got, ok := nestedValue(after, f.section, f.field)
		if ok && sameBazarrValue(got, f.value) {
			continue
		}
		if f.secret {
			return EnsureResult{}, fmt.Errorf("bazarr: the app accepted the settings but still reports %s = (set)", name)
		}
		return EnsureResult{}, fmt.Errorf("bazarr: the app accepted the settings but still reports %s = %s", name, displayValue(got, ok))
	}
	note := ""
	if lost {
		note = "saved; the app held the answer while it reconnected"
	}
	return EnsureResult{Change: Updated, Drift: drift, Note: note}, nil
}

// driftOf is every wanted field whose live value differs; nil is a second run.
func driftOf(live Item, want []field) []FieldChange {
	var drift []FieldChange
	for _, f := range want {
		name := f.section + "." + f.field
		got, ok := nestedValue(live, f.section, f.field)
		if ok && sameBazarrValue(got, f.value) {
			continue
		}
		if f.secret {
			// A rotated key is a change like any other, but the receipt never
			// prints one.
			drift = append(drift, FieldChange{Field: name, Secret: true, Present: !emptyValue(got, ok)})
			continue
		}
		old := ""
		if ok {
			old = formatValue(got)
		}
		drift = append(drift, FieldChange{Field: name, Old: old, New: formatValue(f.value)})
	}
	return drift
}

// withoutSecret drops one secret field from a want list: the live ciphertext is this
// token, so the field is neither compared nor rewritten.
func withoutSecret(want []field, section, name string) []field {
	out := make([]field, 0, len(want))
	for _, f := range want {
		if f.section == section && f.field == name {
			continue
		}
		out = append(out, f)
	}
	return out
}

// field is one owned setting in both shapes: the typed value for GET's JSON and the
// form's own keys and values.
type field struct {
	section string
	field   string
	name    string // the form key, settings-<section>-<field>
	value   any    // typed, for the comparison with GET's JSON
	form    []string
	secret  bool
}

// sourceFields is the field list for one side; a disabled side has one: its switch.
func sourceFields(spec SubtitleSource) []field {
	use := field{
		section: "general", field: "use_" + spec.Kind, value: spec.Enabled,
		form: []string{strconv.FormatBool(spec.Enabled)},
	}
	use.name = "settings-general-" + use.field
	if !spec.Enabled {
		return []field{use}
	}
	base := strings.TrimRight(spec.URLBase, "/")
	if base == "" {
		base = "/"
	}
	out := []field{use}
	for _, f := range []struct {
		name   string
		value  any
		form   string
		secret bool
	}{
		{"ip", spec.Host, spec.Host, false},
		{"port", spec.Port, strconv.Itoa(spec.Port), false},
		{"base_url", base, base, false},
		{"apikey", spec.APIKey, spec.APIKey, true},
		{"ssl", false, formFalse, false},
	} {
		out = append(out, field{
			section: spec.Kind, field: f.name, name: "settings-" + spec.Kind + "-" + f.name,
			value: f.value, form: []string{f.form}, secret: f.secret,
		})
	}
	return out
}

// jellyfinFields is the Jellyfin section: the server, its key, the libraries that
// hold this instance's media and the two refresh switches.
func jellyfinFields(spec SubtitleServer) []field {
	out := []field{
		{section: "general", field: "use_jellyfin", name: "settings-general-use_jellyfin", value: true, form: []string{formTrue}},
		{section: sectionJellyfin, field: "url", name: "settings-jellyfin-url", value: spec.URL, form: []string{spec.URL}},
		{section: sectionJellyfin, field: "apikey", name: "settings-jellyfin-apikey", value: spec.APIKey, form: []string{spec.APIKey}, secret: true},
	}
	if len(spec.MovieLibraries) > 0 {
		names, ids := libraryColumns(spec.MovieLibraries)
		out = append(out,
			listField(sectionJellyfin, "movie_library", names),
			listField(sectionJellyfin, "movie_library_ids", ids),
		)
	}
	if len(spec.SeriesLibraries) > 0 {
		names, ids := libraryColumns(spec.SeriesLibraries)
		out = append(out,
			listField(sectionJellyfin, "series_library", names),
			listField(sectionJellyfin, "series_library_ids", ids),
		)
	}
	return append(out,
		field{section: sectionJellyfin, field: "update_movie_library", name: "settings-jellyfin-update_movie_library", value: true, form: []string{formTrue}},
		field{section: sectionJellyfin, field: "update_series_library", name: "settings-jellyfin-update_series_library", value: true, form: []string{formTrue}},
	)
}

// plexFields is the Plex connection and the refresh it exists for.
func plexFields(spec SubtitlePlex) []field {
	out := []field{
		{section: "general", field: "use_plex", name: "settings-general-use_plex", value: true, form: []string{formTrue}},
		{section: sectionPlex, field: "ip", name: "settings-plex-ip", value: spec.Host, form: []string{spec.Host}},
		{section: sectionPlex, field: "port", name: "settings-plex-port", value: spec.Port, form: []string{strconv.Itoa(spec.Port)}},
		{section: sectionPlex, field: "ssl", name: "settings-plex-ssl", value: false, form: []string{formFalse}},
		{section: sectionPlex, field: "apikey", name: "settings-plex-apikey", value: spec.Token, form: []string{spec.Token}, secret: true},
		// The token is a server token, not an OAuth sign-in: apikey is the mode
		// bazarr/plex/operations.py:35-58 reads it in.
		{section: sectionPlex, field: "auth_method", name: "settings-plex-auth_method", value: "apikey", form: []string{"apikey"}},
	}
	if len(spec.MovieLibraries) > 0 {
		out = append(out, listField(sectionPlex, "movie_library", spec.MovieLibraries))
	}
	if len(spec.SeriesLibraries) > 0 {
		out = append(out, listField(sectionPlex, "series_library", spec.SeriesLibraries))
	}
	return append(out,
		field{section: sectionPlex, field: "update_movie_library", name: "settings-plex-update_movie_library", value: true, form: []string{formTrue}},
		field{section: sectionPlex, field: "update_series_library", name: "settings-plex-update_series_library", value: true, form: []string{formTrue}},
	)
}

// listField is one of the setting page's repeated fields: save_settings keeps a list
// whose last component is in array_keys (bazarr/app/config.py:583-599, 718-720 at
// v1.6.2).
func listField(section, name string, values []string) field {
	return field{
		section: section, field: name, name: "settings-" + section + "-" + name,
		value: values, form: values,
	}
}

// libraryColumns splits libraries into the names and ids Bazarr stores side by side.
func libraryColumns(libraries []SubtitleLibrary) (names, ids []string) {
	for _, lib := range libraries {
		names = append(names, lib.Name)
		ids = append(ids, lib.ID)
	}
	return names, ids
}

// sameBazarrValue compares a live JSON value with a wanted one, treating a decoded
// JSON list and the []string the caller built as the same list.
func sameBazarrValue(got, want any) bool {
	wantList, ok := want.([]string)
	if !ok {
		return SameValue(got, want)
	}
	gotRaw, ok := got.([]any)
	if !ok || len(gotRaw) != len(wantList) {
		return false
	}
	for i, wantItem := range wantList {
		gotItem, ok := gotRaw[i].(string)
		if !ok || gotItem != wantItem {
			return false
		}
	}
	return true
}

// emptyValue reports whether a live value is what the app reports for "unset".
func emptyValue(got any, ok bool) bool {
	return !ok || formatValue(got) == ""
}

// displayValue renders a live value for an error, naming a missing one rather than
// printing an empty string.
func displayValue(got any, ok bool) string {
	if !ok {
		return "(absent)"
	}
	return formatValue(got)
}

// postSettings sends the form and treats a lost answer as what it is: the write
// happens first, so a timeout is proven by reading the settings back.
func (b *Bazarr) postSettings(ctx context.Context, form url.Values) (lost bool, err error) {
	postCtx, cancel := context.WithTimeout(ctx, b.postTimeout)
	defer cancel()
	_, err = b.client.PostForm(postCtx, b.api("/system/settings"), form, nil)
	if err == nil {
		return false, nil
	}
	if !IsTimeout(err) {
		return false, fmt.Errorf("save settings: %w", err)
	}
	// The app saved, then held the request open while its live-sync connection came
	// up. The read after this decides, naming the field.
	return true, nil
}

// nestedValue reads settings[section][field].
func nestedValue(settings Item, section, field string) (any, bool) {
	sec, ok := settings[section].(map[string]any)
	if !ok {
		return nil, false
	}
	v, ok := sec[field]
	return v, ok
}
