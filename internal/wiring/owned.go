package wiring

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// OwnedRecord is the owned.json key in the wiring ConfigMap: the evidence of which
// Arr client or Prowlarr application the Job created or adopted. Ownership is by id,
// because a rename in the app's UI is the user's business (AGENTS.md invariant 11).
type OwnedRecord struct {
	Version     int                    `json:"version"`
	Arr         map[string]ArrOwned    `json:"arr,omitempty"`
	Prowlarr    ProwlarrOwned          `json:"prowlarr,omitempty"`
	Tautulli    *TautulliOwned         `json:"tautulli,omitempty"`
	Maintainerr *MaintainerrOwned      `json:"maintainerr,omitempty"`
	Qui         *QuiOwned              `json:"qui,omitempty"`
	Autobrr     *AutobrrOwned          `json:"autobrr,omitempty"`
	Pbh         *PbhOwned              `json:"pbh,omitempty"`
	Seerr       map[string]SeerrOwned  `json:"seerr,omitempty"`
	Bazarr      map[string]BazarrOwned `json:"bazarr,omitempty"`
}

// BazarrOwned is what the Job copied into a Bazarr that the app will not report back:
// the Jellyfin API key and the Plex token, which Bazarr stores in its own settings
// (the Plex one encrypted in place). Only the fingerprints are kept, never either
// secret (AGENTS.md invariant 7).
type BazarrOwned struct {
	JellyfinKeyFingerprint string `json:"jellyfinKeyFingerprint,omitempty"`
	PlexTokenFingerprint   string `json:"plexTokenFingerprint,omitempty"`
}

// SeerrOwned is the one thing the Job leaves in a Seerr that the app cannot show it set:
// that this Job initialized that instance. Seerr's own initialized flag says a Seerr is
// set up, not who did it, and a person who deletes the admin it made must not have a
// whole setup written under them on the next run.
//
// Servers records the Arr entries this Job created or adopted, keyed by the Arr
// instance's name, with the sha256 of the key last written: Seerr answers the key
// itself, and the fingerprint keeps the record a fact about a rotation rather than a
// copy of the Secret. A recorded id of 0 is Seerr's first entry, so presence in the map
// is what says the id is ours.
type SeerrOwned struct {
	Initialized bool                        `json:"initialized,omitempty"`
	Servers     map[string]SeerrServerOwned `json:"servers,omitempty"`
}

// SeerrServerOwned is one Arr server entry in a Seerr instance.
type SeerrServerOwned struct {
	ID          int    `json:"id"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// PbhOwned is what the Job owns in PeerBanHelper: one downloader per torrent client
// the release runs, recorded by the string id in PBH's own config. No fingerprint:
// neither holds a secret.
//
// Downloader is qBittorrent's id and is the key a recorded box already carries;
// renaming it would forget an owned downloader on upgrade.
type PbhOwned struct {
	Downloader   string `json:"downloader,omitempty"`
	Transmission string `json:"transmission,omitempty"`
}

// QuiOwned is what the Job owns in qui, whose instance is registered with the account
// the chart owns (docs/box.md). Its qBittorrent login is empty, so only the Arr rows
// carry fingerprints: qui never answers a stored key
// (internal/models/arr_instance.go marks it json:"-"), so the sha256 of the Arr key is
// the only way a rotation is visible.
type QuiOwned struct {
	Instance        int               `json:"instance,omitempty"`
	ArrInstances    map[string]int    `json:"arrInstances,omitempty"`
	ArrFingerprints map[string]string `json:"arrFingerprints,omitempty"`
}

// AutobrrOwned is what the Job owns in autobrr: one client per Arr instance plus
// qBittorrent, each by id and with a fingerprint of the secret last written, which
// autobrr never returns. A changed fingerprint means a stale copy.
type AutobrrOwned struct {
	Clients      map[string]int    `json:"clients,omitempty"`
	Fingerprints map[string]string `json:"fingerprints,omitempty"`
}

// TautulliOwned is what the Job last wrote that the app will not read back:
// Tautulli lists PMS_TOKEN among its do-not-download keys, so get_settings answers
// null and this fingerprint is the only way a rotated token is visible. It is never
// the token itself (AGENTS.md invariant 7), and it lives in owned.json because that
// record fails closed.
type TautulliOwned struct {
	PlexTokenFingerprint string `json:"plexTokenFingerprint,omitempty"`
}

// MaintainerrOwned is what the Job last wrote that the app will not read back:
// Maintainerr masks plex_auth_token, so this fingerprint is the only way a rotation
// is visible -- never the token itself (AGENTS.md invariant 7).
type MaintainerrOwned struct {
	PlexTokenFingerprint string `json:"plexTokenFingerprint,omitempty"`
}

// ArrOwned is what the Job owns on one Arr instance: the qBittorrent client and,
// when the release runs them, the SABnzbd, NZBGet, Transmission and rTorrent ones.
// None stores a credential the Job can read back, so there is no fingerprint.
type ArrOwned struct {
	DownloadClient int `json:"downloadClient,omitempty"`
	Sabnzbd        int `json:"sabnzbd,omitempty"`
	Nzbget         int `json:"nzbget,omitempty"`
	Transmission   int `json:"transmission,omitempty"`
	Rtorrent       int `json:"rtorrent,omitempty"`
	Deluge         int `json:"deluge,omitempty"`
}

// ProwlarrOwned is what the Job owns in Prowlarr: one application per Arr instance,
// by id, with the sha256 of the Arr key it was written with. Prowlarr answers a mask,
// so the fingerprint is what makes a rotation visible.
type ProwlarrOwned struct {
	Applications map[string]int    `json:"applications,omitempty"`
	Fingerprints map[string]string `json:"fingerprints,omitempty"`
}

// NewOwnedRecord returns an empty record for a run with nothing to adopt yet.
func NewOwnedRecord() *OwnedRecord {
	return &OwnedRecord{
		Version:  1,
		Arr:      map[string]ArrOwned{},
		Prowlarr: ProwlarrOwned{Applications: map[string]int{}, Fingerprints: map[string]string{}},
		Autobrr:  &AutobrrOwned{Clients: map[string]int{}, Fingerprints: map[string]string{}},
		Pbh:      &PbhOwned{},
	}
}

// ParseOwnedRecord decodes owned.json. Empty input is not an error: it is a fresh
// release's ConfigMap before the first successful run.
func ParseOwnedRecord(raw []byte) (*OwnedRecord, error) {
	rec := NewOwnedRecord()
	if len(bytes.TrimSpace(raw)) == 0 {
		return rec, nil
	}
	if err := json.Unmarshal(raw, rec); err != nil {
		return nil, fmt.Errorf("parse owned.json: %w", err)
	}
	if rec.Arr == nil {
		rec.Arr = map[string]ArrOwned{}
	}
	if rec.Prowlarr.Applications == nil {
		rec.Prowlarr.Applications = map[string]int{}
	}
	if rec.Prowlarr.Fingerprints == nil {
		rec.Prowlarr.Fingerprints = map[string]string{}
	}
	if rec.Autobrr == nil {
		rec.Autobrr = &AutobrrOwned{}
	}
	if rec.Autobrr.Clients == nil {
		rec.Autobrr.Clients = map[string]int{}
	}
	if rec.Autobrr.Fingerprints == nil {
		rec.Autobrr.Fingerprints = map[string]string{}
	}
	if rec.Qui != nil {
		if rec.Qui.ArrInstances == nil {
			rec.Qui.ArrInstances = map[string]int{}
		}
		if rec.Qui.ArrFingerprints == nil {
			rec.Qui.ArrFingerprints = map[string]string{}
		}
	}
	return rec, nil
}

// ArrDownloadClientID returns the recorded id for an Arr instance's download
// client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrDownloadClientID(instance string) int {
	return o.Arr[instance].DownloadClient
}

// SetArrDownloadClientID records the id of the download client the Job
// created or adopted for an Arr instance.
func (o *OwnedRecord) SetArrDownloadClientID(instance string, id int) {
	if o.Arr == nil {
		o.Arr = map[string]ArrOwned{}
	}
	rec := o.Arr[instance]
	rec.DownloadClient = id
	o.Arr[instance] = rec
}

// ArrSabnzbdClientID returns the recorded id for an Arr instance's SABnzbd
// download client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrSabnzbdClientID(instance string) int {
	return o.Arr[instance].Sabnzbd
}

// SetArrSabnzbdClientID records the id of the SABnzbd client the Job created or
// adopted for an Arr instance.
func (o *OwnedRecord) SetArrSabnzbdClientID(instance string, id int) {
	if o.Arr == nil {
		o.Arr = map[string]ArrOwned{}
	}
	rec := o.Arr[instance]
	rec.Sabnzbd = id
	o.Arr[instance] = rec
}

// ArrNzbgetClientID returns the recorded id for an Arr instance's NZBGet
// download client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrNzbgetClientID(instance string) int {
	return o.Arr[instance].Nzbget
}

// SetArrNzbgetClientID records the id of the NZBGet client the Job created or
// adopted for an Arr instance.
func (o *OwnedRecord) SetArrNzbgetClientID(instance string, id int) {
	if o.Arr == nil {
		o.Arr = map[string]ArrOwned{}
	}
	rec := o.Arr[instance]
	rec.Nzbget = id
	o.Arr[instance] = rec
}

// ArrTransmissionClientID returns the recorded id for an Arr instance's
// Transmission download client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrTransmissionClientID(instance string) int {
	return o.Arr[instance].Transmission
}

// SetArrTransmissionClientID records the id of the Transmission client the Job
// created or adopted for an Arr instance.
func (o *OwnedRecord) SetArrTransmissionClientID(instance string, id int) {
	if o.Arr == nil {
		o.Arr = map[string]ArrOwned{}
	}
	rec := o.Arr[instance]
	rec.Transmission = id
	o.Arr[instance] = rec
}

// ArrRtorrentClientID returns the recorded id for an Arr instance's rTorrent
// download client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrRtorrentClientID(instance string) int {
	return o.Arr[instance].Rtorrent
}

// SetArrRtorrentClientID records the id of the rTorrent client the Job created or
// adopted for an Arr instance.
func (o *OwnedRecord) SetArrRtorrentClientID(instance string, id int) {
	if o.Arr == nil {
		o.Arr = map[string]ArrOwned{}
	}
	rec := o.Arr[instance]
	rec.Rtorrent = id
	o.Arr[instance] = rec
}

// ArrDelugeClientID returns the recorded id for an Arr instance's Deluge download
// client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrDelugeClientID(instance string) int {
	return o.Arr[instance].Deluge
}

// SetArrDelugeClientID records the id of the Deluge client the Job created or adopted
// for an Arr instance.
func (o *OwnedRecord) SetArrDelugeClientID(instance string, id int) {
	if o.Arr == nil {
		o.Arr = map[string]ArrOwned{}
	}
	rec := o.Arr[instance]
	rec.Deluge = id
	o.Arr[instance] = rec
}

// ProwlarrApplicationID returns the recorded id for an Arr instance's
// Prowlarr application, or 0 when nothing is recorded.
func (o *OwnedRecord) ProwlarrApplicationID(instance string) int {
	return o.Prowlarr.Applications[instance]
}

// SetProwlarrApplicationID records the id of the Prowlarr application the Job
// created or adopted for an Arr instance, keeping the key fingerprint recorded
// beside it.
func (o *OwnedRecord) SetProwlarrApplicationID(instance string, id int) {
	if o.Prowlarr.Applications == nil {
		o.Prowlarr.Applications = map[string]int{}
	}
	o.Prowlarr.Applications[instance] = id
}

// ProwlarrApplicationFingerprint returns the fingerprint of the Arr API key the
// application was last written and proven with, or "" when no successful write
// is on record.
func (o *OwnedRecord) ProwlarrApplicationFingerprint(instance string) string {
	return o.Prowlarr.Fingerprints[instance]
}

// SetProwlarrApplicationFingerprint records the fingerprint of the Arr key just
// written and proved with Prowlarr's own test endpoint. Call it only after it
// succeeded.
func (o *OwnedRecord) SetProwlarrApplicationFingerprint(instance, fingerprint string) {
	if o.Prowlarr.Fingerprints == nil {
		o.Prowlarr.Fingerprints = map[string]string{}
	}
	o.Prowlarr.Fingerprints[instance] = fingerprint
}

// TautulliPlexTokenFingerprint returns the fingerprint of the Plex server token
// last written and proven into Tautulli's PMS link, or "" when no successful
// write is on record (a first run, or an install predating this record).
func (o *OwnedRecord) TautulliPlexTokenFingerprint() string {
	if o.Tautulli == nil {
		return ""
	}
	return o.Tautulli.PlexTokenFingerprint
}

// SetTautulliPlexTokenFingerprint records the fingerprint of the token just written
// and proved. Call it only after that succeeded: one stored for a write the app did
// not accept would hide a rotation.
func (o *OwnedRecord) SetTautulliPlexTokenFingerprint(fingerprint string) {
	if o.Tautulli == nil {
		o.Tautulli = &TautulliOwned{}
	}
	o.Tautulli.PlexTokenFingerprint = fingerprint
}

// MaintainerrPlexTokenFingerprint returns the fingerprint of the Plex server token
// last written and proven into Maintainerr's connection, or "" when no successful
// write is on record.
func (o *OwnedRecord) MaintainerrPlexTokenFingerprint() string {
	if o.Maintainerr == nil {
		return ""
	}
	return o.Maintainerr.PlexTokenFingerprint
}

// SetMaintainerrPlexTokenFingerprint records the fingerprint of the Plex server
// token the Job just wrote and had Maintainerr prove. Call it only after that
// succeeded.
func (o *OwnedRecord) SetMaintainerrPlexTokenFingerprint(fingerprint string) {
	if o.Maintainerr == nil {
		o.Maintainerr = &MaintainerrOwned{}
	}
	o.Maintainerr.PlexTokenFingerprint = fingerprint
}

// QuiInstanceID returns the recorded qui instance id, or 0 when nothing is
// recorded (a first run, or an install predating this record).
func (o *OwnedRecord) QuiInstanceID() int {
	if o.Qui == nil {
		return 0
	}
	return o.Qui.Instance
}

// SetQuiInstanceID records the id of the instance the Job created or adopted.
func (o *OwnedRecord) SetQuiInstanceID(id int) {
	if o.Qui == nil {
		o.Qui = &QuiOwned{}
	}
	o.Qui.Instance = id
}

// QuiArrInstanceID returns the recorded id for one Arr instance's row in qui, or
// 0 when nothing is recorded.
func (o *OwnedRecord) QuiArrInstanceID(instance string) int {
	if o.Qui == nil {
		return 0
	}
	return o.Qui.ArrInstances[instance]
}

// SetQuiArrInstanceID records the id of the Arr row the Job created or adopted
// for one instance, keeping the key fingerprint recorded beside it.
func (o *OwnedRecord) SetQuiArrInstanceID(instance string, id int) {
	if o.Qui == nil {
		o.Qui = &QuiOwned{}
	}
	if o.Qui.ArrInstances == nil {
		o.Qui.ArrInstances = map[string]int{}
	}
	o.Qui.ArrInstances[instance] = id
}

// QuiArrInstanceFingerprint returns the fingerprint of the Arr API key one row
// in qui was last written and proven with, or "" when no successful write is on
// record.
func (o *OwnedRecord) QuiArrInstanceFingerprint(instance string) string {
	if o.Qui == nil {
		return ""
	}
	return o.Qui.ArrFingerprints[instance]
}

// SetQuiArrInstanceFingerprint records the fingerprint of the Arr key just written
// into a qui row and proved with qui's own test. Call it only after it succeeded.
func (o *OwnedRecord) SetQuiArrInstanceFingerprint(instance, fingerprint string) {
	if o.Qui == nil {
		o.Qui = &QuiOwned{}
	}
	if o.Qui.ArrFingerprints == nil {
		o.Qui.ArrFingerprints = map[string]string{}
	}
	o.Qui.ArrFingerprints[instance] = fingerprint
}

// AutobrrClientID returns the recorded id for one autobrr download client, or 0
// when nothing is recorded.
func (o *OwnedRecord) AutobrrClientID(name string) int {
	if o.Autobrr == nil {
		return 0
	}
	return o.Autobrr.Clients[name]
}

// SetAutobrrClientID records the id of the download client the Job created or
// adopted under that name.
func (o *OwnedRecord) SetAutobrrClientID(name string, id int) {
	if o.Autobrr == nil {
		o.Autobrr = &AutobrrOwned{}
	}
	if o.Autobrr.Clients == nil {
		o.Autobrr.Clients = map[string]int{}
	}
	o.Autobrr.Clients[name] = id
}

// AutobrrClientFingerprint returns the fingerprint of the secret last written
// and proven into one autobrr download client, or "" when no successful write
// is on record.
func (o *OwnedRecord) AutobrrClientFingerprint(name string) string {
	if o.Autobrr == nil {
		return ""
	}
	return o.Autobrr.Fingerprints[name]
}

// SetAutobrrClientFingerprint records the fingerprint of the secret just written and
// proved with autobrr's own test. Call it only after it succeeded.
func (o *OwnedRecord) SetAutobrrClientFingerprint(name, fingerprint string) {
	if o.Autobrr == nil {
		o.Autobrr = &AutobrrOwned{}
	}
	if o.Autobrr.Fingerprints == nil {
		o.Autobrr.Fingerprints = map[string]string{}
	}
	o.Autobrr.Fingerprints[name] = fingerprint
}

// BazarrJellyfinKeyFingerprint returns the fingerprint of the Jellyfin key last written
// into one Bazarr instance, or "" when none is recorded.
func (o *OwnedRecord) BazarrJellyfinKeyFingerprint(instance string) string {
	if o.Bazarr == nil {
		return ""
	}
	return o.Bazarr[instance].JellyfinKeyFingerprint
}

// SetBazarrJellyfinKeyFingerprint records the fingerprint of the Jellyfin key just
// written. Call it only after the app accepted the settings.
func (o *OwnedRecord) SetBazarrJellyfinKeyFingerprint(instance, fingerprint string) {
	if o.Bazarr == nil {
		o.Bazarr = map[string]BazarrOwned{}
	}
	rec := o.Bazarr[instance]
	rec.JellyfinKeyFingerprint = fingerprint
	o.Bazarr[instance] = rec
}

// BazarrPlexTokenFingerprint returns the fingerprint of the Plex token last written
// into one Bazarr instance, or "" when none is recorded.
func (o *OwnedRecord) BazarrPlexTokenFingerprint(instance string) string {
	if o.Bazarr == nil {
		return ""
	}
	return o.Bazarr[instance].PlexTokenFingerprint
}

// SetBazarrPlexTokenFingerprint records the fingerprint of the Plex token just written
// and accepted. Call it only after that succeeded.
func (o *OwnedRecord) SetBazarrPlexTokenFingerprint(instance, fingerprint string) {
	if o.Bazarr == nil {
		o.Bazarr = map[string]BazarrOwned{}
	}
	rec := o.Bazarr[instance]
	rec.PlexTokenFingerprint = fingerprint
	o.Bazarr[instance] = rec
}

// SeerrInitialized reports whether an earlier run of this Job set one Seerr instance up,
// by the instance's name.
func (o *OwnedRecord) SeerrInitialized(instance string) bool {
	return o.Seerr[instance].Initialized
}

// SetSeerrInitialized records that this run initialized one instance. Call it only after
// the app answered the initialize call.
func (o *OwnedRecord) SetSeerrInitialized(instance string) {
	if o.Seerr == nil {
		o.Seerr = map[string]SeerrOwned{}
	}
	rec := o.Seerr[instance]
	rec.Initialized = true
	o.Seerr[instance] = rec
}

// SeerrServer returns the recorded Arr server entry for one Seerr instance, its id, its
// fingerprint, and whether it is on record at all (Seerr's first id is 0).
func (o *OwnedRecord) SeerrServer(instance, arr string) (id int, fingerprint string, recorded bool) {
	rec, ok := o.Seerr[instance].Servers[arr]
	return rec.ID, rec.Fingerprint, ok
}

// SetSeerrServer records the Arr server entry the Job created or adopted, with the
// fingerprint of the key just proven. Call it only after the write succeeded.
func (o *OwnedRecord) SetSeerrServer(instance, arr string, id int, fingerprint string) {
	if o.Seerr == nil {
		o.Seerr = map[string]SeerrOwned{}
	}
	rec := o.Seerr[instance]
	if rec.Servers == nil {
		rec.Servers = map[string]SeerrServerOwned{}
	}
	rec.Servers[arr] = SeerrServerOwned{ID: id, Fingerprint: fingerprint}
	o.Seerr[instance] = rec
}

// PbhDownloaderID returns the recorded downloader id, or "" when nothing is
// recorded (a first run, or an install predating this record).
func (o *OwnedRecord) PbhDownloaderID() string {
	if o.Pbh == nil {
		return ""
	}
	return o.Pbh.Downloader
}

// SetPbhDownloaderID records the downloader the Job created or adopted.
func (o *OwnedRecord) SetPbhDownloaderID(id string) {
	if o.Pbh == nil {
		o.Pbh = &PbhOwned{}
	}
	o.Pbh.Downloader = id
}

// PbhTransmissionID returns the recorded Transmission downloader id, or "" when
// nothing is recorded.
func (o *OwnedRecord) PbhTransmissionID() string {
	if o.Pbh == nil {
		return ""
	}
	return o.Pbh.Transmission
}

// SetPbhTransmissionID records the Transmission downloader the Job created or
// adopted.
func (o *OwnedRecord) SetPbhTransmissionID(id string) {
	if o.Pbh == nil {
		o.Pbh = &PbhOwned{}
	}
	o.Pbh.Transmission = id
}
