package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"
)

// fieldUseSSL is Seerr's own spelling of the scheme switch, shared by every Arr route.
const fieldUseSSL = "useSsl"

// Seerr is the request front end for a media server: Plex on a box that runs Plex,
// Jellyfin on one that does not.
//
// Every /api/v1/settings endpoint needs an admin session or the instance's own API
// key. On Plex the first admin exists only after an interactive sign-in through a
// browser: a claim token authenticates the server to plex.tv, not an account into
// Seerr. The instance writes its own API key to its settings at first start, and that
// key acts as user 1, the admin the sign-in makes; the Job reads it and sends it as
// X-Api-Key. On Jellyfin the admin is the person's own Jellyfin account, whose password
// is in the release Secret, so the Job signs in, enables the libraries and initializes
// in the order the setup page does.
type Seerr struct {
	client *Client
}

// NewSeerr builds a client for the readiness wait and the public read.
func NewSeerr(baseURL string) *Seerr {
	return &Seerr{client: NewClient(baseURL, nil)}
}

// UseAPIKey sends Seerr's own API key on every later request. The instance writes that
// key to its settings at first start and it acts as user 1, the administrator
// (server/middleware/auth.ts at v3.5.2), which is the only way into a Plex one: its
// admin is a person's browser sign-in and the Job holds no session for it.
func (s *Seerr) UseAPIKey(key string) {
	s.client.Header.Set("X-Api-Key", key)
}

// Public is the part of Seerr's public settings the Job reads. Initialized is "an
// admin exists": POST /api/v1/settings/initialize sets it after the first sign-in
// (server/lib/settings/index.ts at v3.5.2), and a migrated Seerr brings it true.
type Public struct {
	Initialized bool `json:"initialized"`
	// MediaServerType is settings.main.mediaServerType: set by the first sign-in, before
	// initialize, so a setup cut off between the two still says which server it chose.
	MediaServerType int `json:"mediaServerType"`
}

// Seerr's MediaServerType (server/constants/server.ts at v3.5.2). An older Seerr that
// does not send the field reads as 0, which is treated like NOT_CONFIGURED.
const (
	SeerrServerPlex     = 1
	SeerrServerJellyfin = 2
	SeerrServerEmby     = 3
)

// SeerrLibrary is one library Seerr synced from the media server: the server's own
// key, the title it shows, and whether Seerr scans it.
type SeerrLibrary struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// SeerrArrSpec is one Sonarr or Radarr server entry the Job keeps in Seerr: the
// address Seerr dials, the key it authenticates with, and the root folder and profile
// the entry is written for.
type SeerrArrSpec struct {
	Kind       Kind
	Name       string
	Host       string
	Port       int
	URLBase    string
	APIKey     string
	RootFolder string
	Is4K       bool
}

// SeerrProfile is one quality profile Seerr's own connection test reports.
type SeerrProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// SeerrRootFolder is one root folder the test reports: the Arr's own id and path.
type SeerrRootFolder struct {
	ID   int    `json:"id"`
	Path string `json:"path"`
}

// SeerrArrProbe is what POST /settings/<arr>/test answers: the profiles and root
// folders the Arr reports, read through the key Seerr was given.
type SeerrArrProbe struct {
	Profiles    []SeerrProfile    `json:"profiles"`
	RootFolders []SeerrRootFolder `json:"rootFolders"`
}

// arrPath is one Arr's settings route: Seerr has one per kind, never a Lidarr one
// (server/routes/settings/sonarr.ts and radarr.ts at v3.5.2).
func arrPath(kind Kind) (string, error) {
	switch kind {
	case Sonarr:
		return "/api/v1/settings/sonarr", nil
	case Radarr:
		return "/api/v1/settings/radarr", nil
	}
	return "", fmt.Errorf("Seerr has no %s server entry", kind)
}

// arrServers lists the servers Seerr holds for one Arr kind.
func (s *Seerr) arrServers(ctx context.Context, kind Kind) ([]Item, error) {
	path, err := arrPath(kind)
	if err != nil {
		return nil, err
	}
	var out []Item
	return out, s.client.Get(ctx, path, &out)
}

// testArr asks Seerr to dial one Arr, which is the proof the address and key work
// before anything is written, as the Arr's own download-client test is. It also
// answers the root folders and profiles the entry must name.
func (s *Seerr) testArr(ctx context.Context, spec SeerrArrSpec) (SeerrArrProbe, error) {
	path, err := arrPath(spec.Kind)
	if err != nil {
		return SeerrArrProbe{}, err
	}
	body := map[string]any{
		"hostname":  spec.Host,
		fieldPort:   spec.Port,
		fieldAPIKey: spec.APIKey,
		fieldUseSSL: false,
	}
	if spec.URLBase != "" {
		body["baseUrl"] = spec.URLBase
	}
	var out SeerrArrProbe
	return out, s.client.Post(ctx, path+"/test", body, &out)
}

// EnsureArr makes one Sonarr or Radarr server entry match the spec and proves the
// connection with Seerr's own test endpoint before saving it.
//
// recorded makes an id authoritative: Seerr's first entry has id 0, so the id alone
// cannot say "none". An id that is no longer in Seerr is recreated. Nothing recorded
// adopts the entry at the spec's address, then one with the spec's name (a migration
// leaves the operator's name); the rest is the person's.
func (s *Seerr) EnsureArr(ctx context.Context, spec SeerrArrSpec, ownedID int, recorded bool) (EnsureResult, error) {
	path, err := arrPath(spec.Kind)
	if err != nil {
		return EnsureResult{}, err
	}
	probe, err := s.testArr(ctx, spec)
	if err != nil {
		return EnsureResult{}, fmt.Errorf("test %s server %q: %w", spec.Kind, spec.Name, err)
	}
	profile, ok := firstSeerrProfile(probe.Profiles)
	if !ok {
		return EnsureResult{}, fmt.Errorf("seerr's test of %s %s reports no quality profile", spec.Kind, spec.RootFolder)
	}
	folder, ok := seerrRootFolder(probe.RootFolders, spec.RootFolder)
	if !ok {
		return EnsureResult{}, fmt.Errorf("seerr's test of %s does not report the root folder %s", spec.Kind, spec.RootFolder)
	}

	list, err := s.arrServers(ctx, spec.Kind)
	if err != nil {
		return EnsureResult{}, fmt.Errorf("list %s servers: %w", spec.Kind, err)
	}
	cur, found, recreated, previousID, err := locateSeerrArr(list, spec, ownedID, recorded)
	if err != nil {
		return EnsureResult{}, err
	}

	fields := []ownedField{
		{"hostname", spec.Host, false},
		{fieldPort, spec.Port, false},
		{fieldUseSSL, false, false},
		{"baseUrl", spec.URLBase, false},
		{fieldAPIKey, spec.APIKey, true},
		{"activeProfileId", profile.ID, false},
		{"activeProfileName", profile.Name, false},
		{"activeDirectory", folder.Path, false},
		{"is4k", spec.Is4K, false},
		{"isDefault", true, false},
	}

	var desired Item
	var drift []FieldChange
	change := Created
	if found {
		desired, drift = overlayOwned(cur, fields)
		desired["id"] = cur["id"]
		if len(drift) > 0 {
			change = Updated
		} else {
			change = Unchanged
		}
	} else {
		desired = newSeerrArr(spec.Kind)
		desired["name"] = spec.Name
		for _, f := range fields {
			desired.setOwned(f.name, f.value)
		}
	}

	// The test above proved the connection; saving is the same shape Seerr's own form
	// sends, and the id it answers is what the record keeps.
	var out Item
	switch change {
	case Created:
		if err := s.client.Post(ctx, path, desired, &out); err != nil {
			return EnsureResult{}, fmt.Errorf("create %s server %q: %w", spec.Kind, spec.Name, err)
		}
		desired = out
	case Updated:
		// The id goes in the path only: Seerr checks the body against its OpenAPI
		// spec, where id is read-only, and refuses an entry that carries it.
		body := maps.Clone(desired)
		delete(body, "id")
		if err := s.client.Put(ctx, fmt.Sprintf("%s/%d", path, desired.Int("id")), body, &out); err != nil {
			return EnsureResult{}, fmt.Errorf("update %s server %q: %w", spec.Kind, spec.Name, err)
		}
	}
	return EnsureResult{Change: change, ID: desired.Int("id"), Drift: drift, Recreated: recreated, PreviousID: previousID}, nil
}

// newSeerrArr is a server entry with the fields Seerr's form starts from: the two
// Arrs' own settings, and the switches nobody here decided.
func newSeerrArr(kind Kind) Item {
	item := Item{
		"tags":          []any{},
		"animeTags":     []any{},
		"overrideRule":  []any{},
		"syncEnabled":   true,
		"preventSearch": false,
		"tagRequests":   false,
	}
	if kind == Sonarr {
		item["seriesType"] = "standard"
		item["animeSeriesType"] = "anime"
		item["enableSeasonFolders"] = false
		item["monitorNewItems"] = "all"
	} else {
		item["minimumAvailability"] = "released"
	}
	return item
}

// locateSeerrArr finds the entry the Job owns: a recorded id is authoritative, and with
// nothing recorded the entry dialling the spec's address is adopted, then one with the
// spec's name. Two at that address are a refusal: nothing says which one box means.
func locateSeerrArr(list []Item, spec SeerrArrSpec, ownedID int, recorded bool) (Item, bool, bool, int, error) {
	if recorded {
		for _, item := range list {
			if item.Int("id") == ownedID {
				return item, true, false, 0, nil
			}
		}
		return nil, false, true, ownedID, nil
	}
	var same []Item
	for _, item := range list {
		if item.Str("hostname") == spec.Host && item.Int(fieldPort) == spec.Port {
			same = append(same, item)
		}
	}
	switch len(same) {
	case 0:
	case 1:
		return same[0], true, false, 0, nil
	default:
		return nil, false, false, 0, fmt.Errorf("Seerr has %d %s servers at %s:%d (ids %d and %d); remove all but one, this box can own only one",
			len(same), spec.Kind, spec.Host, spec.Port, same[0].Int("id"), same[1].Int("id"))
	}
	if item, ok := FindByName(list, spec.Name); ok {
		return item, true, false, 0, nil
	}
	return nil, false, false, 0, nil
}

// firstSeerrProfile is the lowest id an Arr reports: the app's own first choice, the same
// rule EnsureRootFolder uses for a fresh root folder.
func firstSeerrProfile(profiles []SeerrProfile) (SeerrProfile, bool) {
	var best SeerrProfile
	for _, p := range profiles {
		if p.ID < 0 {
			continue
		}
		if best.Name == "" || p.ID < best.ID {
			best = p
		}
	}
	return best, best.Name != ""
}

// seerrRootFolder picks the root folder the instance's library is under. A path the
// Arr reports is the one entry field Seerr hands to the Arr as rootFolderPath, so it
// must be the Arr's own spelling.
func seerrRootFolder(folders []SeerrRootFolder, path string) (SeerrRootFolder, bool) {
	want := strings.TrimRight(path, "/")
	for _, f := range folders {
		if strings.TrimRight(f.Path, "/") == want {
			return f, true
		}
	}
	return SeerrRootFolder{}, false
}

// Settings reads /api/v1/settings/public, the one endpoint Seerr answers without a
// session.
func (s *Seerr) Settings(ctx context.Context) (Public, error) {
	var out Public
	err := s.client.Get(ctx, "/api/v1/settings/public", &out)
	return out, err
}

// Ping is the readiness probe: public settings answer once the server and database
// are up, whether or not an admin exists.
func (s *Seerr) Ping(ctx context.Context) error {
	_, err := s.Settings(ctx)
	return err
}

// WaitReady blocks until Seerr answers or timeout passes.
func (s *Seerr) WaitReady(ctx context.Context, timeout time.Duration) error {
	return Retry(ctx, timeout, s.Ping)
}

// LoginJellyfin signs in through POST /api/v1/auth/jellyfin as a Jellyfin account,
// and keeps the session cookie the answer sets.
//
// With no users and no media server configured Seerr makes that account user 1 with
// an administrator's permissions, records the server it reached and mints the Jellyfin
// API token it uses there (server/routes/auth.ts at v3.5.2), which is the whole reason
// the account has to be an administrator on the server. host and port are the server as
// Seerr dials it: the Service, not the address a person's browser uses.
func (s *Seerr) LoginJellyfin(ctx context.Context, username, password, host string, port int) error {
	// Seerr's own spelling: "hostname" is the server it reaches, not the address it serves.
	body := map[string]any{
		fieldUsername: username,
		fieldPassword: password,
		"serverType":  SeerrServerJellyfin,
	}
	// An empty host is a Seerr that already recorded its server: it refuses a second
	// address ("Jellyfin hostname already configured", auth.ts:283) and signs in against
	// the one it has.
	if host != "" {
		body["hostname"] = host
		body[fieldPort] = port
		body["urlBase"] = ""
		body[fieldUseSSL] = false
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode seerr sign-in: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.client.BaseURL+"/api/v1/auth/jellyfin", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	// 401 is the server refusing the password, 403 an account that cannot own a Seerr
	// (NOT_ADMIN): both are the person's to settle, and the caller reports them pending.
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &SeerrSignInRefusedError{Username: username, Code: seerrMessage(data)}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &HTTPError{Method: http.MethodPost, URL: req.URL.String(), Status: resp.StatusCode, Body: string(data)}
	}
	cookie := sessionCookie(resp.Header)
	if cookie == "" {
		return fmt.Errorf("POST %s: Seerr answered %d without a session cookie", req.URL, resp.StatusCode)
	}
	s.client.Header.Set("Cookie", cookie)
	return nil
}

// SyncLibraries asks Seerr to read the media server's libraries again, and returns
// what it now lists. A library already in Seerr keeps the enabled flag it had.
func (s *Seerr) SyncLibraries(ctx context.Context) ([]SeerrLibrary, error) {
	var out []SeerrLibrary
	// No body and no content type: the endpoint takes none, and the API's own request
	// validator is strict about a body an operation does not declare.
	err := s.client.send(ctx, http.MethodPost, "/api/v1/settings/jellyfin/library/sync", "", nil, &out, nil)
	return out, err
}

// SetLibraryEnabled turns one synced library on or off, by the server's own key.
func (s *Seerr) SetLibraryEnabled(ctx context.Context, id string, enabled bool) error {
	return s.client.Put(ctx, "/api/v1/settings/jellyfin/library/"+id, map[string]bool{fieldEnabled: enabled}, nil)
}

// SetExternalHostname stores where people reach the media server: Seerr builds the
// links it shows -- and the reset-password page -- from it, and it is the one setting
// the setup page's configuration step exists for.
func (s *Seerr) SetExternalHostname(ctx context.Context, url string) error {
	return s.client.Post(ctx, "/api/v1/settings/jellyfin", map[string]string{"externalHostname": url}, nil)
}

// Initialize marks the instance set up, which is what makes Seerr leave its setup page
// for the request page. It needs the admin session.
func (s *Seerr) Initialize(ctx context.Context) error {
	return s.client.send(ctx, http.MethodPost, "/api/v1/settings/initialize", "", nil, nil, nil)
}

// SeerrSignInRefusedError is Seerr refusing the Jellyfin account: the server answered
// the password in the release Secret with INVALID_CREDENTIALS, or the account is not an
// administrator there (NOT_ADMIN). It carries Seerr's own code and never the password.
type SeerrSignInRefusedError struct {
	Username string
	Code     string
}

func (e *SeerrSignInRefusedError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("Seerr refused the Jellyfin account %q", e.Username)
	}
	return fmt.Sprintf("Seerr refused the Jellyfin account %q: %s", e.Username, e.Code)
}

// seerrMessage reads Seerr's error body, which is {"message": "<code>", "errors": ""}
// (server/index.ts's error handler at v3.5.2). It is the app's own spelling of why.
func seerrMessage(body []byte) string {
	var out struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return ""
	}
	return out.Message
}

// sessionCookie is the name=value of the session Seerr set. express-session's default
// name is connect.sid, and the first cookie is the session when a proxy adds none.
func sessionCookie(h http.Header) string {
	for _, line := range h.Values("Set-Cookie") {
		pair := strings.TrimSpace(strings.SplitN(line, ";", 2)[0])
		name, _, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(name) == "" {
			continue
		}
		if name == "connect.sid" {
			return pair
		}
	}
	for _, line := range h.Values("Set-Cookie") {
		pair := strings.TrimSpace(strings.SplitN(line, ";", 2)[0])
		if name, _, ok := strings.Cut(pair, "="); ok && strings.TrimSpace(name) != "" {
			return pair
		}
	}
	return ""
}
