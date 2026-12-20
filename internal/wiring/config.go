// Package wiring is the idempotent post-install step: it connects qBittorrent, the
// Arrs and Prowlarr, proves the /data hardlink contract, and records what it
// verified in a ConfigMap.
//
// It is swizzin's install.sh as a reconciler: every step reads the live state,
// changes only what differs, and proves the result; a second run on an unchanged
// release performs zero writes, which the e2e asserts.
package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/apps"
	"github.com/swizzin/s5n/internal/seed"
)

// The field names the component blocks share: both the JSON key the chart writes
// and the name a validation error prints.
const (
	fieldURL          = "url"
	fieldURLBase      = "urlBase"
	fieldAPIKeyFile   = "apiKeyFile"
	fieldPasswordFile = "passwordFile"
	fieldTokenFile    = "tokenFile"
	fieldName         = "name"
)

// Config is rendered by the chart into /etc/s5n/wiring/wiring.json. It contains no
// secrets: every credential is a file reference into the mounted Secret.
type Config struct {
	Namespace string `json:"namespace"`
	ConfigMap string `json:"configMap"`
	// Domain is the box's public domain (gateway.host), which a pending row names in
	// a URL a person can open; empty is a plain install that matches any host.
	Domain         string              `json:"domain,omitempty"`
	TimeoutSeconds int                 `json:"timeoutSeconds"`
	Qbittorrent    *QbitConfig         `json:"qbittorrent,omitempty"`
	Prowlarr       *ProwlarrConfig     `json:"prowlarr,omitempty"`
	Plex           *PlexConfig         `json:"plex,omitempty"`
	Tautulli       *TautulliConfig     `json:"tautulli,omitempty"`
	Seerrs         []SeerrConfig       `json:"seerrs,omitempty"`
	Maintainerr    *MaintainerrConfig  `json:"maintainerr,omitempty"`
	Qui            *QuiConfig          `json:"qui,omitempty"`
	Sabnzbd        *SabnzbdConfig      `json:"sabnzbd,omitempty"`
	Nzbget         *NzbgetConfig       `json:"nzbget,omitempty"`
	Transmission   *TransmissionConfig `json:"transmission,omitempty"`
	Rtorrent       *RtorrentConfig     `json:"rtorrent,omitempty"`
	Deluge         *DelugeConfig       `json:"deluge,omitempty"`
	Autobrr        *AutobrrConfig      `json:"autobrr,omitempty"`
	Pbh            *PbhConfig          `json:"pbh,omitempty"`
	Jellyfin       *JellyfinConfig     `json:"jellyfin,omitempty"`
	Navidrome      *NavidromeConfig    `json:"navidrome,omitempty"`
	Instances      []Instance          `json:"instances"`
	Bazarrs        []BazarrConfig      `json:"bazarrs,omitempty"`
	// Routes is the web route state of the apps whose public address this Job can
	// print, by catalog name: false is an app the Gateway does not publish
	// (apps.<app>.route), so no address is given out for it. The chart renders an
	// entry for each running app among this package's routed apps; an app missing
	// here is not published.
	Routes map[string]bool `json:"routes,omitempty"`
	// Rehearsal is a box rehearsing a migration, which has no internet: a Plex claim
	// cannot happen there, so its rows wait for the real run.
	Rehearsal bool `json:"rehearsal,omitempty"`
}

// published reports whether people reach one app through the box. An address the
// Job would hand out for an app whose route is off is a 404: Seerr's own links and
// the receipt name it only when the app is published.
func (c *Config) published(app string) bool {
	return c.Routes[app]
}

// JellyfinConfig carries what the Job needs to make the server usable: the
// person's account, the automation account, the proxies the server honours, and the
// libraries the Arrs write into.
//
// None of this can be sealed into a file before the app starts: users, API keys and
// libraries are rows in data/jellyfin.db, and the first-run wizard is an API. The
// chart's init container completes it inside the pod, and the Job checks it.
//
// Username is the account root's login admits, and UserPasswordFile is the first-run
// administrator's password, needed once to make the box's own account.
type JellyfinConfig struct {
	URL              string            `json:"url"`
	Username         string            `json:"username"`
	UserPasswordFile string            `json:"userPasswordFile"`
	BoxPasswordFile  string            `json:"boxPasswordFile"`
	KnownProxies     []string          `json:"knownProxies,omitempty"`
	Libraries        []JellyfinLibrary `json:"libraries,omitempty"`
}

// JellyfinLibrary is one virtual folder: the Arr instance it is for (the key the
// receipt's row uses), the name a person reads in Jellyfin, its collection type, and
// the directory itself (created by the data-contract step).
type JellyfinLibrary struct {
	Instance       string `json:"instance"`
	Name           string `json:"name"`
	CollectionType string `json:"collectionType"`
	Path           string `json:"path"`
}

// QuiConfig points at qui's API. PasswordFile is the release Secret's qui-password,
// which qui's init container writes into the app's user table on every start. No API
// key is minted: qui issues one only to a session, and the Job can open one.

// NavidromeConfig points at the music server. The account is the box login's; its
// password is the release Secret's navidrome-user-password, which a header-made account
// does not have until the Job writes it (see internal/apps.Navidrome).
type NavidromeConfig struct {
	URL          string `json:"url"`
	Username     string `json:"username"`
	PasswordFile string `json:"passwordFile"`
}
type QuiConfig struct {
	URL          string `json:"url"`
	URLBase      string `json:"urlBase"`
	Username     string `json:"username"`
	PasswordFile string `json:"passwordFile"`
}

// AutobrrConfig points at autobrr's API, with the same account arrangement as qui's.
type AutobrrConfig struct {
	URL          string `json:"url"`
	URLBase      string `json:"urlBase"`
	Username     string `json:"username"`
	PasswordFile string `json:"passwordFile"`
}

// PbhConfig points at PeerBanHelper's WebAPI. TokenFile is the release Secret's
// pbh-token, which is PBH's own WebUI token: the chart gives the app the same value
// through its environment, and the Job sends it as a Bearer header.
type PbhConfig struct {
	URL       string `json:"url"`
	TokenFile string `json:"tokenFile"`
}

// PlexConfig points at Plex. There is no API key: /identity answers unauthenticated
// on every build, claimed or not (see internal/apps.Plex).
type PlexConfig struct {
	URL string `json:"url"`
}

// TautulliConfig points at Tautulli. APIKeyFile is seeded by the tautulli seed
// init container, because the Job has no mount into Tautulli's /config.
//
// PlexTokenFile is the optional Plex server token the PMS link uses: absent means
// "no token yet", which makes the link pending rather than configuring Tautulli
// against a Plex that trusts the pod network.
type TautulliConfig struct {
	URL           string `json:"url"`
	APIKeyFile    string `json:"apiKeyFile"`
	PlexTokenFile string `json:"plexTokenFile"`
}

// MaintainerrConfig points at Maintainerr's API and at the Plex token its connection
// uses.
//
// URLBase is the prefix the chart serves it under, and every route carries it:
// Maintainerr applies BASE_PATH to its API and its health route alike
// (templates/workloads.yaml). PlexTokenFile is the same file Tautulli reads, and
// optional the same way.
type MaintainerrConfig struct {
	URL           string `json:"url"`
	URLBase       string `json:"urlBase"`
	PlexTokenFile string `json:"plexTokenFile"`
}

// The media servers a Seerr is set up against. Seerr talks to exactly one, and which
// one decides who its first admin is (catalog.yaml's seerr entry).
const (
	mediaServerPlex     = "plex"
	mediaServerJellyfin = "jellyfin"
)

// The catalog names the chart keys Routes by, for the addresses this package prints.
const (
	appSeerr    = "seerr"
	appJellyfin = "jellyfin"
	appSabnzbd  = "sabnzbd"
)

// SeerrConfig is one Seerr instance and the media server it is set up against.
//
// PublicURL is where a person opens Seerr: its bundle loads assets from the site
// root, so the chart serves it at <instance>.<domain> (catalog.yaml's `exposure: host`).
//
// MediaServer decides whether the Job can make that admin itself: on Jellyfin it is
// the person's own server account, whose password is in the release Secret; on Plex
// only an interactive sign-in creates one, which is a person's. Seerr's own API key,
// which SettingsFile holds, acts as that first administrator; the instance writes it
// at first start (server/lib/settings/index.ts at v3.5.2) and answers X-Api-Key with it.
type SeerrConfig struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	PublicURL string `json:"publicUrl"`
	// SettingsFile is the instance's settings.json on the config claim, where it keeps
	// its own API key and the media server it is set up against.
	SettingsFile string `json:"settingsFile"`
	// MediaServer is the server this instance is set up against: plex or jellyfin.
	MediaServer string `json:"mediaServer"`
	// MediaServerURL is where people reach that server (https://jellyfin.<domain>):
	// Seerr stores it as the Jellyfin external URL its links are built from.
	MediaServerURL string `json:"mediaServerUrl,omitempty"`
}

// QbitConfig points at the qBittorrent WebUI. It carries no credential: the WebUI
// skips its login for the release's addresses (internal/qbtconf; docs/box.md,
// "Logins").
//
// SavePath is /data/downloads; a category with no save path of its own downloads
// into <SavePath>/<category>, which is what a migrated category already has.
type QbitConfig struct {
	URL      string `json:"url"`
	SavePath string `json:"savePath"`
}

// ProwlarrConfig points at Prowlarr. SelfURL is Prowlarr's own address as the Arrs
// reach it, which it hands to each application. SavePath is /data/downloads, where the
// Job makes Prowlarr's own download category.
type ProwlarrConfig struct {
	URL        string `json:"url"`
	URLBase    string `json:"urlBase"`
	SelfURL    string `json:"selfUrl"`
	APIKeyFile string `json:"apiKeyFile"`
	SavePath   string `json:"savePath"`
}

// SabnzbdConfig points at SABnzbd. SavePath is where a finished job is left for an
// Arr to import, DownloadDir where it is unpacked. Both are on /data, so SAB's move
// is a rename and the import a hardlink.
type SabnzbdConfig struct {
	URL         string `json:"url"`
	URLBase     string `json:"urlBase"`
	APIKeyFile  string `json:"apiKeyFile"`
	SavePath    string `json:"savePath"`
	DownloadDir string `json:"downloadDir"`
}

// NzbgetConfig points at NZBGet. It carries no credential: the chart seals the
// control login empty, and the app asks for one only when a password is set.
type NzbgetConfig struct {
	URL string `json:"url"`
}

// TransmissionConfig points at Transmission. It carries no credential: the chart
// seals rpc-authentication-required false. URLBase is the prefix the route keeps,
// which the init container writes as the daemon's rpc-url.
type TransmissionConfig struct {
	URL     string `json:"url"`
	URLBase string `json:"urlBase"`
}

// RtorrentConfig points at the filter's arrs listener for rTorrent. It carries no
// credential: the daemon's XML-RPC has none, and the filter is what bounds the methods
// the Arrs may call.
type RtorrentConfig struct {
	URL string `json:"url"`
}

// DelugeConfig points at Deluge's web UI and the release Secret's password for it. The
// JSON API is what every Arr's own Deluge client signs in to, and the route keeps
// /deluge, which the init container writes as web.conf's base.
//
// The daemon fields are the same app's RPC endpoint: autobrr's Deluge downloader speaks
// that protocol with the account named in autobrrPasswordFile, and a release without
// autobrr has no such file and no such downloader.
type DelugeConfig struct {
	URL                 string `json:"url"`
	URLBase             string `json:"urlBase"`
	PasswordFile        string `json:"passwordFile"`
	DaemonHost          string `json:"daemonHost,omitempty"`
	DaemonPort          int    `json:"daemonPort,omitempty"`
	AutobrrPasswordFile string `json:"autobrrPasswordFile,omitempty"`
}

// BazarrConfig is one Bazarr instance and the Arr pair it reads: upstream keeps one
// Sonarr and one Radarr per instance (bazarr/app/config.py at v1.6.2: the sonarr.*
// and radarr.* sections), so a 4K pair is a second pod. A side with no Arr is nil
// and turned off: one left pointing at nothing is a search that never runs.
//
// PlexTokenFile is the release Secret's plex-token, the same file Tautulli reads; it
// may be absent, in which case the plex row is pending rather than tokenless.
type BazarrConfig struct {
	Name          string      `json:"name"`
	URL           string      `json:"url"`
	URLBase       string      `json:"urlBase"`
	APIKeyFile    string      `json:"apiKeyFile"`
	PlexTokenFile string      `json:"plexTokenFile,omitempty"`
	Sonarr        *BazarrSide `json:"sonarr,omitempty"`
	Radarr        *BazarrSide `json:"radarr,omitempty"`
}

// BazarrSide is one Arr a Bazarr instance reads: the Service it dials, the Arr's key,
// and the instance those name (the chart's own instance name, which is how this Bazarr's
// media-server libraries are matched).
type BazarrSide struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	URLBase    string `json:"urlBase"`
	APIKeyFile string `json:"apiKeyFile"`
	Instance   string `json:"instance,omitempty"`
}

// Instance is one Arr instance (sonarr, sonarr-4k, radarr, ...).
//
// Category is its library directory (/data/media/<category>), DownloadCategory its
// qBittorrent category (/data/downloads/<downloadCategory>). They are equal on a
// fresh box; a migrated one keeps the source's download category, because box never
// moves torrents.
type Instance struct {
	Name             string    `json:"name"`
	Kind             apps.Kind `json:"kind"`
	URL              string    `json:"url"`
	URLBase          string    `json:"urlBase"`
	APIKeyFile       string    `json:"apiKeyFile"`
	Category         string    `json:"category"`
	DownloadCategory string    `json:"downloadCategory"`
	SavePath         string    `json:"savePath"`
	RootFolder       string    `json:"rootFolder"`
	// Is4K is the instance's library in the chart's 4K suffix, which Seerr needs to
	// tell a 4K server from the HD one it sits beside.
	Is4K bool `json:"is4k,omitempty"`
}

// Load reads and validates the rendered config.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read wiring config: %w", err)
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = 300
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// validate checks the rendered config. An empty app list is valid: a seedbox can be
// installed with apps off, and a release with no Arr and no qBittorrent has nothing
// to reconcile. The Job is a Helm hook, so refusing it fails the release and `box
// apply` waits on a receipt that can never come.
func (c *Config) validate() error {
	for i, inst := range c.Instances {
		if err := validateInstance(i, inst); err != nil {
			return err
		}
	}
	if c.Qbittorrent != nil {
		if err := requireFields("qbittorrent", map[string]string{
			fieldURL: c.Qbittorrent.URL,
		}); err != nil {
			return err
		}
	}
	if c.Sabnzbd != nil {
		if err := requireFields("sabnzbd", map[string]string{
			fieldURL: c.Sabnzbd.URL, fieldURLBase: c.Sabnzbd.URLBase, fieldAPIKeyFile: c.Sabnzbd.APIKeyFile,
			"savePath": c.Sabnzbd.SavePath, "downloadDir": c.Sabnzbd.DownloadDir,
		}); err != nil {
			return err
		}
	}
	if c.Nzbget != nil && c.Nzbget.URL == "" {
		return fmt.Errorf("nzbget: url is empty")
	}
	if c.Transmission != nil {
		if err := requireFields("transmission", map[string]string{
			fieldURL: c.Transmission.URL, fieldURLBase: c.Transmission.URLBase,
		}); err != nil {
			return err
		}
	}
	if c.Rtorrent != nil && c.Rtorrent.URL == "" {
		return fmt.Errorf("rtorrent: url is empty")
	}
	if c.Deluge != nil {
		if err := requireFields("deluge", map[string]string{
			fieldURL: c.Deluge.URL, fieldURLBase: c.Deluge.URLBase, fieldPasswordFile: c.Deluge.PasswordFile,
		}); err != nil {
			return err
		}
		if c.Deluge.AutobrrPasswordFile != "" && (c.Deluge.DaemonHost == "" || c.Deluge.DaemonPort == 0) {
			return fmt.Errorf("deluge: autobrrPasswordFile needs the daemonHost and daemonPort its account is written for")
		}
	}
	if c.Prowlarr != nil {
		if err := requireFields("prowlarr", map[string]string{
			fieldURL: c.Prowlarr.URL, "selfUrl": c.Prowlarr.SelfURL, fieldAPIKeyFile: c.Prowlarr.APIKeyFile,
			"savePath": c.Prowlarr.SavePath,
		}); err != nil {
			return err
		}
	}
	if c.Plex != nil && c.Plex.URL == "" {
		return fmt.Errorf("plex: url is empty")
	}
	if c.Tautulli != nil {
		if err := validateTautulli(c.Tautulli, c.Plex); err != nil {
			return err
		}
	}
	for i, s := range c.Seerrs {
		if err := validateSeerr(i, s, c.Jellyfin); err != nil {
			return err
		}
	}
	if c.Qui != nil {
		if err := requireFields("qui", map[string]string{
			fieldURL: c.Qui.URL, fieldURLBase: c.Qui.URLBase, "username": c.Qui.Username,
			fieldPasswordFile: c.Qui.PasswordFile,
		}); err != nil {
			return err
		}
	}
	if c.Autobrr != nil {
		if err := requireFields("autobrr", map[string]string{
			fieldURL: c.Autobrr.URL, fieldURLBase: c.Autobrr.URLBase, "username": c.Autobrr.Username,
			fieldPasswordFile: c.Autobrr.PasswordFile,
		}); err != nil {
			return err
		}
	}
	if c.Maintainerr != nil {
		if err := requireFields("maintainerr", map[string]string{
			fieldURL: c.Maintainerr.URL, fieldURLBase: c.Maintainerr.URLBase,
		}); err != nil {
			return err
		}
		// It acts on one media server, Plex or Jellyfin. The Job connects Plex; a
		// Jellyfin box's is set up in Maintainerr's own UI (catalog.yaml).
		if c.Plex == nil && c.Jellyfin == nil {
			return fmt.Errorf("maintainerr is configured but neither plex nor jellyfin is")
		}
	}
	if c.Pbh != nil {
		if err := requireFields("pbh", map[string]string{
			fieldURL: c.Pbh.URL, fieldTokenFile: c.Pbh.TokenFile,
		}); err != nil {
			return err
		}
	}
	if c.Navidrome != nil {
		if err := requireFields("navidrome", map[string]string{
			fieldURL: c.Navidrome.URL, "username": c.Navidrome.Username, "passwordFile": c.Navidrome.PasswordFile,
		}); err != nil {
			return err
		}
	}
	if c.Jellyfin != nil {
		if err := requireFields("jellyfin", map[string]string{
			fieldURL: c.Jellyfin.URL, "username": c.Jellyfin.Username,
			"userPasswordFile": c.Jellyfin.UserPasswordFile, "boxPasswordFile": c.Jellyfin.BoxPasswordFile,
		}); err != nil {
			return err
		}
		for i, l := range c.Jellyfin.Libraries {
			if err := requireFields(fmt.Sprintf("jellyfin libraries[%d]", i), map[string]string{
				"instance": l.Instance, fieldName: l.Name, "collectionType": l.CollectionType, "path": l.Path,
			}); err != nil {
				return err
			}
			switch l.CollectionType {
			case "movies", "tvshows", "music":
			default:
				return fmt.Errorf("jellyfin libraries[%d] (%s): %q is not a collection type Jellyfin has (movies, tvshows, music)", i, l.Name, l.CollectionType)
			}
		}
	}
	for i, b := range c.Bazarrs {
		if err := validateBazarr(i, b); err != nil {
			return err
		}
	}
	// Categories drive qBittorrent save paths; two instances sharing a name but
	// not a path would fight over the same downloads.
	if err := validateCategories(c.Instances); err != nil {
		return err
	}
	return c.validateRoutes()
}

// validateRoutes requires the chart's route state for each running app whose
// public address the Job prints, and no entry for an app the config does not run.
func (c *Config) validateRoutes() error {
	running := map[string]bool{
		appSeerr:    len(c.Seerrs) > 0,
		appJellyfin: c.Jellyfin != nil,
		appSabnzbd:  c.Sabnzbd != nil,
	}
	for app, on := range running {
		if !on {
			continue
		}
		if _, ok := c.Routes[app]; !ok {
			return fmt.Errorf("routes: %s is missing", app)
		}
	}
	for app := range c.Routes {
		if !running[app] {
			return fmt.Errorf("routes: %s is set but the config does not run it", app)
		}
	}
	return nil
}

// hasDownloadClient reports whether the release runs a client the Job connects to
// Prowlarr, which is also when Prowlarr's own download directory is needed.
func (c *Config) hasDownloadClient() bool {
	return c.Qbittorrent != nil || c.Sabnzbd != nil || c.Nzbget != nil ||
		c.Transmission != nil || c.Rtorrent != nil || c.Deluge != nil
}

// validateSeerr checks one Seerr instance and the server it is set up against: the fields
// the Job reads, and that a Jellyfin-mode instance has the server it signs in to.
func validateSeerr(index int, s SeerrConfig, jellyfin *JellyfinConfig) error {
	where := fmt.Sprintf("seerrs[%d] (%s)", index, s.Name)
	if err := requireFields(where, map[string]string{
		fieldName: s.Name, fieldURL: s.URL, "publicUrl": s.PublicURL, "settingsFile": s.SettingsFile,
		"mediaServer": s.MediaServer,
	}); err != nil {
		return err
	}
	switch s.MediaServer {
	case mediaServerPlex:
	case mediaServerJellyfin:
		if err := requireFields(where, map[string]string{"mediaServerUrl": s.MediaServerURL}); err != nil {
			return err
		}
		if jellyfin == nil {
			return fmt.Errorf("%s: mediaServer is jellyfin and jellyfin is not deployed, so this Seerr has no server to sign its owner in to", where)
		}
	default:
		return fmt.Errorf("%s: mediaServer is %q, and a Seerr is set up against one server: plex or jellyfin", where, s.MediaServer)
	}
	return nil
}

// validateInstance checks one Arr instance: a kind the Job can register, and every
// field it registers set.
func validateInstance(index int, inst Instance) error {
	if !inst.Kind.Valid() {
		return fmt.Errorf("instance %d: unknown kind %q", index, inst.Kind)
	}
	return requireFields(fmt.Sprintf("instance %q", inst.Name), map[string]string{
		"name": inst.Name, "url": inst.URL, fieldAPIKeyFile: inst.APIKeyFile,
		"category": inst.Category, "downloadCategory": inst.DownloadCategory,
		"savePath": inst.SavePath, "rootFolder": inst.RootFolder,
	})
}

// validateBazarr checks one Bazarr instance and that it has at least one Arr to read:
// one with neither would run and do nothing.
func validateBazarr(index int, b BazarrConfig) error {
	where := fmt.Sprintf("bazarrs[%d] (%s)", index, b.Name)
	if err := requireFields(where, map[string]string{
		"name": b.Name, fieldURL: b.URL, fieldURLBase: b.URLBase, fieldAPIKeyFile: b.APIKeyFile,
	}); err != nil {
		return err
	}
	if b.Sonarr == nil && b.Radarr == nil {
		return fmt.Errorf("%s: has no sonarr and no radarr to read, so it would fetch subtitles for nothing", where)
	}
	for name, side := range map[string]*BazarrSide{"sonarr": b.Sonarr, "radarr": b.Radarr} {
		if side == nil {
			continue
		}
		if err := requireFields(where+" "+name, map[string]string{
			"host": side.Host, "port": strconv.Itoa(side.Port), fieldURLBase: side.URLBase,
			fieldAPIKeyFile: side.APIKeyFile,
		}); err != nil {
			return err
		}
	}
	return nil
}

// validateTautulli checks the fields the Tautulli steps need, and that Plex exists.
func validateTautulli(t *TautulliConfig, plex *PlexConfig) error {
	if err := requireFields("tautulli", map[string]string{
		"url": t.URL, "apiKeyFile": t.APIKeyFile,
	}); err != nil {
		return err
	}
	if plex == nil {
		return fmt.Errorf("tautulli is configured but plex is not")
	}
	return nil
}

// validateCategories refuses one download category pointing at two save paths: both
// instances would write into the same downloads.
func validateCategories(instances []Instance) error {
	seen := map[string]string{}
	for _, inst := range instances {
		if prev, ok := seen[inst.DownloadCategory]; ok && prev != inst.SavePath {
			return fmt.Errorf("category %q is used with two save paths (%s, %s)", inst.DownloadCategory, prev, inst.SavePath)
		}
		seen[inst.DownloadCategory] = inst.SavePath
	}
	return nil
}

// requireFields reports the first empty field, named with its component.
func requireFields(component string, fields map[string]string) error {
	for field, value := range fields {
		if value == "" {
			return fmt.Errorf("%s: %s is empty", component, field)
		}
	}
	return nil
}

// ReadSecret reads a secret file, tolerating one trailing newline (seed.ReadSecret).
func ReadSecret(path string) (string, error) { return seed.ReadSecret(path) }

// ReadOptionalSecret reads a secret file that may legitimately be absent.
//
// An unconfigured path, a missing file or an empty one all mean "not supplied yet".
// Any other read error is returned: a credential that cannot be read must never
// degrade into configuring the app without it.
func ReadOptionalSecret(path string) (string, bool, error) {
	if path == "" {
		return "", false, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read secret %s: %w", path, err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", false, nil
	}
	return s, true, nil
}

// Context returns a context bounded by the config's timeout.
func (c *Config) Context(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, timeoutDuration(c.TimeoutSeconds))
}
