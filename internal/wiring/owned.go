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
// by id, with the sha256 of the Arr key it was written with, and one download client
// per client the release runs, by id. Prowlarr answers a mask, so the fingerprint is
// what makes a rotation visible.
type ProwlarrOwned struct {
	Applications    map[string]int    `json:"applications,omitempty"`
	Fingerprints    map[string]string `json:"fingerprints,omitempty"`
	DownloadClients map[string]int    `json:"downloadClients,omitempty"`
}

// at is p's value, or T's zero value when p is nil.
func at[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// ensure returns *p, allocating a zero T when nil.
func ensure[T any](p **T) *T {
	if *p == nil {
		*p = new(T)
	}
	return *p
}

// allocMap gives *m an empty map when it is nil.
func allocMap[K comparable, V any](m *map[K]V) {
	if *m == nil {
		*m = map[K]V{}
	}
}

// put stores v under k, allocating *m when nil.
func put[K comparable, V any](m *map[K]V, k K, v V) {
	allocMap(m)
	(*m)[k] = v
}

// edit replaces m[k] with fn's result, allocating *m when nil.
func edit[K comparable, V any](m *map[K]V, k K, fn func(*V)) {
	allocMap(m)
	v := (*m)[k]
	fn(&v)
	(*m)[k] = v
}

// NewOwnedRecord returns an empty record for a run with nothing to adopt yet.
func NewOwnedRecord() *OwnedRecord {
	return &OwnedRecord{
		Version:  1,
		Arr:      map[string]ArrOwned{},
		Prowlarr: ProwlarrOwned{Applications: map[string]int{}, Fingerprints: map[string]string{}, DownloadClients: map[string]int{}},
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
	allocMap(&rec.Arr)
	allocMap(&rec.Prowlarr.Applications)
	allocMap(&rec.Prowlarr.Fingerprints)
	allocMap(&rec.Prowlarr.DownloadClients)
	ensure(&rec.Autobrr)
	allocMap(&rec.Autobrr.Clients)
	allocMap(&rec.Autobrr.Fingerprints)
	if rec.Qui != nil {
		allocMap(&rec.Qui.ArrInstances)
		allocMap(&rec.Qui.ArrFingerprints)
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
	edit(&o.Arr, instance, func(rec *ArrOwned) { rec.DownloadClient = id })
}

// ArrSabnzbdClientID returns the recorded id for an Arr instance's SABnzbd
// download client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrSabnzbdClientID(instance string) int {
	return o.Arr[instance].Sabnzbd
}

// SetArrSabnzbdClientID records the id of the SABnzbd client the Job created or
// adopted for an Arr instance.
func (o *OwnedRecord) SetArrSabnzbdClientID(instance string, id int) {
	edit(&o.Arr, instance, func(rec *ArrOwned) { rec.Sabnzbd = id })
}

// ArrNzbgetClientID returns the recorded id for an Arr instance's NZBGet
// download client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrNzbgetClientID(instance string) int {
	return o.Arr[instance].Nzbget
}

// SetArrNzbgetClientID records the id of the NZBGet client the Job created or
// adopted for an Arr instance.
func (o *OwnedRecord) SetArrNzbgetClientID(instance string, id int) {
	edit(&o.Arr, instance, func(rec *ArrOwned) { rec.Nzbget = id })
}

// ArrTransmissionClientID returns the recorded id for an Arr instance's
// Transmission download client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrTransmissionClientID(instance string) int {
	return o.Arr[instance].Transmission
}

// SetArrTransmissionClientID records the id of the Transmission client the Job
// created or adopted for an Arr instance.
func (o *OwnedRecord) SetArrTransmissionClientID(instance string, id int) {
	edit(&o.Arr, instance, func(rec *ArrOwned) { rec.Transmission = id })
}

// ArrRtorrentClientID returns the recorded id for an Arr instance's rTorrent
// download client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrRtorrentClientID(instance string) int {
	return o.Arr[instance].Rtorrent
}

// SetArrRtorrentClientID records the id of the rTorrent client the Job created or
// adopted for an Arr instance.
func (o *OwnedRecord) SetArrRtorrentClientID(instance string, id int) {
	edit(&o.Arr, instance, func(rec *ArrOwned) { rec.Rtorrent = id })
}

// ArrDelugeClientID returns the recorded id for an Arr instance's Deluge download
// client, or 0 when nothing is recorded.
func (o *OwnedRecord) ArrDelugeClientID(instance string) int {
	return o.Arr[instance].Deluge
}

// SetArrDelugeClientID records the id of the Deluge client the Job created or adopted
// for an Arr instance.
func (o *OwnedRecord) SetArrDelugeClientID(instance string, id int) {
	edit(&o.Arr, instance, func(rec *ArrOwned) { rec.Deluge = id })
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
	put(&o.Prowlarr.Applications, instance, id)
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
	put(&o.Prowlarr.Fingerprints, instance, fingerprint)
}

// ProwlarrDownloadClientID returns the recorded id for one of Prowlarr's download
// clients, or 0 when nothing is recorded.
func (o *OwnedRecord) ProwlarrDownloadClientID(name string) int {
	return o.Prowlarr.DownloadClients[name]
}

// SetProwlarrDownloadClientID records the id of the download client the Job created or
// adopted in Prowlarr.
func (o *OwnedRecord) SetProwlarrDownloadClientID(name string, id int) {
	put(&o.Prowlarr.DownloadClients, name, id)
}

// TautulliPlexTokenFingerprint returns the fingerprint of the Plex server token
// last written and proven into Tautulli's PMS link, or "" when no successful
// write is on record (a first run, or an install predating this record).
func (o *OwnedRecord) TautulliPlexTokenFingerprint() string {
	return at(o.Tautulli).PlexTokenFingerprint
}

// SetTautulliPlexTokenFingerprint records the fingerprint of the token just written
// and proved. Call it only after that succeeded: one stored for a write the app did
// not accept would hide a rotation.
func (o *OwnedRecord) SetTautulliPlexTokenFingerprint(fingerprint string) {
	ensure(&o.Tautulli).PlexTokenFingerprint = fingerprint
}

// MaintainerrPlexTokenFingerprint returns the fingerprint of the Plex server token
// last written and proven into Maintainerr's connection, or "" when no successful
// write is on record.
func (o *OwnedRecord) MaintainerrPlexTokenFingerprint() string {
	return at(o.Maintainerr).PlexTokenFingerprint
}

// SetMaintainerrPlexTokenFingerprint records the fingerprint of the Plex server
// token the Job just wrote and had Maintainerr prove. Call it only after that
// succeeded.
func (o *OwnedRecord) SetMaintainerrPlexTokenFingerprint(fingerprint string) {
	ensure(&o.Maintainerr).PlexTokenFingerprint = fingerprint
}

// QuiInstanceID returns the recorded qui instance id, or 0 when nothing is
// recorded (a first run, or an install predating this record).
func (o *OwnedRecord) QuiInstanceID() int {
	return at(o.Qui).Instance
}

// SetQuiInstanceID records the id of the instance the Job created or adopted.
func (o *OwnedRecord) SetQuiInstanceID(id int) {
	ensure(&o.Qui).Instance = id
}

// QuiArrInstanceID returns the recorded id for one Arr instance's row in qui, or
// 0 when nothing is recorded.
func (o *OwnedRecord) QuiArrInstanceID(instance string) int {
	return at(o.Qui).ArrInstances[instance]
}

// SetQuiArrInstanceID records the id of the Arr row the Job created or adopted
// for one instance, keeping the key fingerprint recorded beside it.
func (o *OwnedRecord) SetQuiArrInstanceID(instance string, id int) {
	q := ensure(&o.Qui)
	put(&q.ArrInstances, instance, id)
}

// QuiArrInstanceFingerprint returns the fingerprint of the Arr API key one row
// in qui was last written and proven with, or "" when no successful write is on
// record.
func (o *OwnedRecord) QuiArrInstanceFingerprint(instance string) string {
	return at(o.Qui).ArrFingerprints[instance]
}

// SetQuiArrInstanceFingerprint records the fingerprint of the Arr key just written
// into a qui row and proved with qui's own test. Call it only after it succeeded.
func (o *OwnedRecord) SetQuiArrInstanceFingerprint(instance, fingerprint string) {
	q := ensure(&o.Qui)
	put(&q.ArrFingerprints, instance, fingerprint)
}

// AutobrrClientID returns the recorded id for one autobrr download client, or 0
// when nothing is recorded.
func (o *OwnedRecord) AutobrrClientID(name string) int {
	return at(o.Autobrr).Clients[name]
}

// SetAutobrrClientID records the id of the download client the Job created or
// adopted under that name.
func (o *OwnedRecord) SetAutobrrClientID(name string, id int) {
	a := ensure(&o.Autobrr)
	put(&a.Clients, name, id)
}

// AutobrrClientFingerprint returns the fingerprint of the secret last written
// and proven into one autobrr download client, or "" when no successful write
// is on record.
func (o *OwnedRecord) AutobrrClientFingerprint(name string) string {
	return at(o.Autobrr).Fingerprints[name]
}

// SetAutobrrClientFingerprint records the fingerprint of the secret just written and
// proved with autobrr's own test. Call it only after it succeeded.
func (o *OwnedRecord) SetAutobrrClientFingerprint(name, fingerprint string) {
	a := ensure(&o.Autobrr)
	put(&a.Fingerprints, name, fingerprint)
}

// BazarrJellyfinKeyFingerprint returns the fingerprint of the Jellyfin key last written
// into one Bazarr instance, or "" when none is recorded.
func (o *OwnedRecord) BazarrJellyfinKeyFingerprint(instance string) string {
	return o.Bazarr[instance].JellyfinKeyFingerprint
}

// SetBazarrJellyfinKeyFingerprint records the fingerprint of the Jellyfin key just
// written. Call it only after the app accepted the settings.
func (o *OwnedRecord) SetBazarrJellyfinKeyFingerprint(instance, fingerprint string) {
	edit(&o.Bazarr, instance, func(rec *BazarrOwned) { rec.JellyfinKeyFingerprint = fingerprint })
}

// BazarrPlexTokenFingerprint returns the fingerprint of the Plex token last written
// into one Bazarr instance, or "" when none is recorded.
func (o *OwnedRecord) BazarrPlexTokenFingerprint(instance string) string {
	return o.Bazarr[instance].PlexTokenFingerprint
}

// SetBazarrPlexTokenFingerprint records the fingerprint of the Plex token just written
// and accepted. Call it only after that succeeded.
func (o *OwnedRecord) SetBazarrPlexTokenFingerprint(instance, fingerprint string) {
	edit(&o.Bazarr, instance, func(rec *BazarrOwned) { rec.PlexTokenFingerprint = fingerprint })
}

// SeerrInitialized reports whether an earlier run of this Job set one Seerr instance up,
// by the instance's name.
func (o *OwnedRecord) SeerrInitialized(instance string) bool {
	return o.Seerr[instance].Initialized
}

// SetSeerrInitialized records that this run initialized one instance. Call it only after
// the app answered the initialize call.
func (o *OwnedRecord) SetSeerrInitialized(instance string) {
	edit(&o.Seerr, instance, func(rec *SeerrOwned) { rec.Initialized = true })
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
	edit(&o.Seerr, instance, func(rec *SeerrOwned) {
		put(&rec.Servers, arr, SeerrServerOwned{ID: id, Fingerprint: fingerprint})
	})
}

// PbhDownloaderID returns the recorded downloader id, or "" when nothing is
// recorded (a first run, or an install predating this record).
func (o *OwnedRecord) PbhDownloaderID() string {
	return at(o.Pbh).Downloader
}

// SetPbhDownloaderID records the downloader the Job created or adopted.
func (o *OwnedRecord) SetPbhDownloaderID(id string) {
	ensure(&o.Pbh).Downloader = id
}

// PbhTransmissionID returns the recorded Transmission downloader id, or "" when
// nothing is recorded.
func (o *OwnedRecord) PbhTransmissionID() string {
	return at(o.Pbh).Transmission
}

// SetPbhTransmissionID records the Transmission downloader the Job created or
// adopted.
func (o *OwnedRecord) SetPbhTransmissionID(id string) {
	ensure(&o.Pbh).Transmission = id
}
