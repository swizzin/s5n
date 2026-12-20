package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/apps"
)

// The two Arrs a Bazarr instance reads, named as the app names its sections.
const (
	sideSonarr = "sonarr"
	sideRadarr = "radarr"
)

// The Plex-dependent rows share these two states, so a new one cannot word them
// differently.
const (
	plexNotDeployed = "plex is not deployed in this release"
	noPlexToken     = "no Plex token"
	plexNotClaimed  = "plex is not claimed"
)

// qbitClientName is what every app's own connection to qBittorrent is called, and
// the name the Job writes when it creates the object.
const qbitClientName = "qBittorrent"

// sabClientName is what SABnzbd is called in an Arr's download client list, beside
// qBittorrent's: two clients of different protocols.
const sabClientName = "SABnzbd"

// The protocol names an Arr's and Prowlarr's download client spec carries.
const (
	protocolUsenet  = "usenet"
	protocolTorrent = "torrent"
)

// nzbClientName is what NZBGet is called in an Arr's download client list, as
// Sonarr, Radarr and Lidarr name it.
const nzbClientName = "NZBGet"

// trClientName is what Transmission is called in an Arr's download client list, as
// Sonarr, Radarr and Lidarr name it.
const trClientName = "Transmission"

// trClientPriority is the last place in an Arr's order: priority 1 is what the Arr
// picks first, 50 last (DownloadClientProvider.cs:50-53 at v5.0.0.3041), so the
// person's existing grabs keep going to qBittorrent until they change it.
const trClientPriority = 50

// rtClientName is what rTorrent is called in an Arr's download client list and in
// autobrr's: each spells it as its own UI does.
const rtClientName = "rTorrent"

// rtClientPriority is below qBittorrent and above Transmission: qBittorrent is the
// chart's first grab target, and a box that turns rTorrent on still leaves the order
// it had for the other two.
const rtClientPriority = 40

// dlClientName is what Deluge is called in an Arr's download client list, as Sonarr,
// Radarr and Lidarr name it (DelugeSettings.cs at each pinned tag).
const dlClientName = "Deluge"

// delClientPriority is Transmission's place: the second torrent client never outranks
// qBittorrent, so a person's existing grabs keep going there.
const delClientPriority = trClientPriority

// prowlarrCategory is the category of a grab made from Prowlarr's own search page,
// and the directory the clients that take one save it under (/data/downloads/prowlarr).
// Prowlarr defaults every client to it (Download/Clients/*/*Settings.cs at v3.2.0.5840).
const prowlarrCategory = "prowlarr"

// The keys owned.json records a Prowlarr download client under: one per client the
// release runs, not one per Arr instance.
const (
	prowlarrClientQBittorrent  = "qbittorrent"
	prowlarrClientSabnzbd      = "sabnzbd"
	prowlarrClientNzbget       = "nzbget"
	prowlarrClientTransmission = "transmission"
	prowlarrClientRtorrent     = "rtorrent"
	prowlarrClientDeluge       = "deluge"
)

// maintainerrPlexStep is the receipt row for Maintainerr's Plex connection.
const maintainerrPlexStep = "maintainerr/plex"

// Writes counts the application objects the run changed. Directories are reported
// per step instead, because a directory is not an owned object. The e2e asserts a
// second run reports zero created and zero updated.
type Writes struct {
	Created   int `json:"created"`
	Updated   int `json:"updated"`
	Unchanged int `json:"unchanged"`
}

// Step is one line of the receipt. Drift lists owned fields that had been changed on
// the live object and were restored; a secret field is never represented in it.
type Step struct {
	Name   string             `json:"name"`
	Result string             `json:"result"` // ok | skipped | failed
	Detail string             `json:"detail,omitempty"`
	Drift  []apps.FieldChange `json:"drift,omitempty"`
}

// Result is the whole receipt, published into the wiring ConfigMap. OwnedRecord is
// published separately as owned.json, so it is excluded here.
type Result struct {
	Status          string          `json:"status"` // ok | failed
	StartedAt       time.Time       `json:"startedAt"`
	FinishedAt      time.Time       `json:"finishedAt"`
	DurationSeconds float64         `json:"durationSeconds"`
	Writes          Writes          `json:"writes"`
	Steps           []Step          `json:"steps"`
	Hardlinks       []HardlinkCheck `json:"hardlinks,omitempty"`
	Error           string          `json:"error,omitempty"`
	OwnedRecord     *OwnedRecord    `json:"-"`
}

// Runner executes the wiring. Log receives human-readable progress lines.
type Runner struct {
	Config  Config
	Log     io.Writer
	Publish func(ctx context.Context, data map[string]string) error
	Now     func() time.Time
	// HardlinkCheck is injectable so tests can avoid a real filesystem proof.
	HardlinkCheck func(savePath, rootFolder string) *HardlinkCheck
	// ContractRetry bounds how long qBittorrent gets to settle on the data
	// contract; zero means 90 seconds.
	ContractRetry time.Duration
	// LoadOwned reads owned.json from the wiring ConfigMap, nil with no error when
	// the key or ConfigMap is absent. Injectable, so unit tests need no cluster;
	// nil means every run adopts by name.
	LoadOwned func(ctx context.Context) ([]byte, error)
	// jellyfinKey is the API key this run signed in with and minted or read back, and
	// jellyfinLibraries the server's libraries after their step: what every Bazarr
	// instance is pointed at. jellyfinKeyReason says why there is no key (a server
	// box holds no password for).
	jellyfinKey       string
	jellyfinKeyReason string
	jellyfinLibs      []apps.Library
}

// wiringState is what the ordered steps of one run share: the owned record, the
// download clients the Arrs and Prowlarr are given, the Arr keys Prowlarr and the
// indexers copy, and the Plex server the apps that attach to it read.
type wiringState struct {
	owned   *OwnedRecord
	timeout time.Duration
	arrKeys map[string]string
	clients []downloadClient

	plexIdentity *apps.Identity
	plex         *apps.Plex
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) logf(format string, args ...any) {
	if r.Log != nil {
		fmt.Fprintf(r.Log, format+"\n", args...)
	}
}

// stepLog is one line per check: the check's name and what it cost. box reads the
// newest line and shows it beside a spinner.
func (r *Runner) stepLog(name, detail string) {
	r.logf("%s: %s", name, detail)
}

func (r *Runner) contractRetry() time.Duration {
	if r.ContractRetry > 0 {
		return r.ContractRetry
	}
	return 90 * time.Second
}

func (r *Runner) hardlink() func(string, string) *HardlinkCheck {
	if r.HardlinkCheck != nil {
		return r.HardlinkCheck
	}
	return CheckHardlink
}

// Run performs the wiring and always returns a receipt; a non-nil error means the
// release is not wired correctly.
func (r *Runner) Run(ctx context.Context) (*Result, error) {
	res := &Result{Status: "ok", StartedAt: r.now()}
	err := r.work(ctx, res)
	if err != nil {
		res.Status = "failed"
		res.Error = err.Error()
	}
	res.FinishedAt = r.now()
	res.DurationSeconds = res.FinishedAt.Sub(res.StartedAt).Seconds()

	if r.Publish != nil {
		if perr := r.publish(ctx, res); perr != nil {
			if err == nil {
				res.Status = "failed"
				res.Error = fmt.Sprintf("publish wiring result: %v", perr)
				err = fmt.Errorf("%s", res.Error)
			}
			r.stepLog("publish", "failed: "+perr.Error())
		}
	}
	r.logf("%s (%.1fs, %d created / %d updated / %d unchanged)",
		strings.ToUpper(res.Status), res.DurationSeconds, res.Writes.Created, res.Writes.Updated, res.Writes.Unchanged)
	return res, err
}

// ensure records a reconciling step: it counts the write and turns an error into
// the run's failure.
func (r *Runner) ensure(res *Result, name string, change apps.Change, err error) error {
	if err != nil {
		res.Steps = append(res.Steps, Step{Name: name, Result: "failed", Detail: err.Error()})
		r.stepLog(name, "failed: "+err.Error())
		return fmt.Errorf("%s: %w", name, err)
	}
	switch change {
	case apps.Created:
		res.Writes.Created++
	case apps.Updated:
		res.Writes.Updated++
	case apps.Skipped:
		res.Steps = append(res.Steps, Step{Name: name, Result: stepSkipped})
		r.stepLog(name, stepSkipped)
		return nil
	default:
		res.Writes.Unchanged++
	}
	res.Steps = append(res.Steps, Step{Name: name, Result: "ok", Detail: change.String()})
	r.stepLog(name, change.String())
	return nil
}

// ensureResult is ensure's counterpart for an owned object: it records drift and a
// recreated object's previous id on top of counting the write.
func (r *Runner) ensureResult(res *Result, name string, result apps.EnsureResult, err error) error {
	if err != nil {
		res.Steps = append(res.Steps, Step{Name: name, Result: "failed", Detail: err.Error()})
		r.stepLog(name, "failed: "+err.Error())
		return fmt.Errorf("%s: %w", name, err)
	}
	switch result.Change {
	case apps.Created:
		res.Writes.Created++
	case apps.Updated:
		res.Writes.Updated++
	case apps.Skipped:
		res.Steps = append(res.Steps, Step{Name: name, Result: stepSkipped})
		r.stepLog(name, stepSkipped)
		return nil
	default:
		res.Writes.Unchanged++
	}
	detail := result.Change.String()
	switch {
	case result.Recreated && result.PreviousStringID != "":
		detail = fmt.Sprintf("recreated (previous id %s)", result.PreviousStringID)
	case result.Recreated:
		detail = fmt.Sprintf("recreated (previous id %d)", result.PreviousID)
	case result.Note != "":
		detail = result.Note
	}
	step := Step{Name: name, Result: "ok", Detail: detail, Drift: result.Drift}
	res.Steps = append(res.Steps, step)
	if len(result.Drift) > 0 {
		r.stepLog(name, fmt.Sprintf("%s (%d fields restored)", detail, len(result.Drift)))
	} else {
		r.stepLog(name, detail)
	}
	return nil
}

// ensurePbhDownloader writes one downloader, waits for PBH's own HEALTHY verdict, and
// records its id only after that. HEALTHY is the proof the downloader logged in with
// what was written.
func (r *Runner) ensurePbhDownloader(ctx context.Context, res *Result, p *apps.Pbh, spec apps.PbhDownloaderSpec, step string, timeout time.Duration, ownedID string, record func(string)) error {
	result, err := p.EnsureDownloader(ctx, spec, ownedID)
	if err == nil {
		var status string
		if status, err = p.WaitHealthy(ctx, result.StringID, timeout); err != nil {
			err = fmt.Errorf("pbh downloader %q is %s: %w", result.StringID, status, err)
		}
	}
	if err == nil && result.StringID != "" {
		record(result.StringID)
	}
	return r.ensureResult(res, step, result, err)
}

// removePbhTransmission deletes the Transmission downloader an earlier run recorded and
// clears the record: PBH v9.7 dropped the module, so one left in ERROR is the Job's to
// take away, and its health is never asked for. The row says so through Note.
func (r *Runner) removePbhTransmission(ctx context.Context, res *Result, p *apps.Pbh, id string, owned *OwnedRecord) error {
	err := p.RemoveDownloader(ctx, id)
	if err == nil {
		owned.SetPbhTransmissionID("")
	}
	return r.ensureResult(res, "pbh/downloader/transmission",
		apps.EnsureResult{Change: apps.Updated, Note: "removed: PeerBanHelper no longer drives Transmission"}, err)
}

// loadOwned reads owned.json. An absent or unparsable record falls back to an empty
// one, which makes every lookup adopt by name; note says why.
//
// A failed read is different and stops the run: adopting by name after an API blip
// would miss a renamed object, create a duplicate, and record the duplicate's id.
func (r *Runner) loadOwned(ctx context.Context) (rec *OwnedRecord, note string, err error) {
	if r.LoadOwned == nil {
		// Ownership tracking is not wired up at all (e.g. --no-publish).
		return NewOwnedRecord(), "", nil
	}
	raw, err := r.LoadOwned(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("read owned.json: %w", err)
	}
	if raw == nil {
		return NewOwnedRecord(), "no owned.json yet: adopting existing objects by name", nil
	}
	rec, perr := ParseOwnedRecord(raw)
	if perr != nil {
		r.logf("owned.json: %v; falling back to adoption by name", perr)
		return NewOwnedRecord(), "owned.json unreadable: adopting existing objects by name", nil
	}
	return rec, "", nil
}

// okStep records a check that has no desired-state diff of its own.
func (r *Runner) okStep(res *Result, name, detail string) {
	res.Steps = append(res.Steps, Step{Name: name, Result: "ok", Detail: detail})
	r.stepLog(name, "ok ("+detail+")")
}

// readyClient is a download client the run only has to see answering before the
// Arrs dial it.
type readyClient interface {
	WaitReady(ctx context.Context, timeout time.Duration) error
	Version(ctx context.Context) (string, error)
}

// waitClient waits for a readyClient at rawURL, recording <id>/url and <id>/ready,
// and returns the host and port the Arrs dial.
func (r *Runner) waitClient(ctx context.Context, res *Result, st *wiringState, id, name, rawURL string, cl readyClient) (string, int, error) {
	host, port, err := hostPort(rawURL)
	if err != nil {
		return "", 0, r.ensure(res, id+"/url", apps.Unchanged, err)
	}
	r.logf("waiting for %s at %s", name, rawURL)
	if err := cl.WaitReady(ctx, st.timeout); err != nil {
		return "", 0, r.ensure(res, id+"/ready", apps.Unchanged, err)
	}
	version, _ := cl.Version(ctx)
	r.okStep(res, id+"/ready", version)
	return host, port, nil
}

func (r *Runner) work(ctx context.Context, res *Result) error {
	c := r.Config
	timeout := timeoutDuration(c.TimeoutSeconds)

	r.logf("s5n wiring: %d Arr instance(s), qBittorrent=%v, Prowlarr=%v",
		len(c.Instances), c.Qbittorrent != nil, c.Prowlarr != nil)

	// Ownership (AGENTS.md invariant 11): only an object whose id is recorded here is
	// ours to update, drift-correct or recreate.
	owned, note, err := r.loadOwned(ctx)
	if err != nil {
		// res.OwnedRecord stays nil, so the receipt is published without an
		// owned.json key and the record already in the ConfigMap is left alone.
		return r.ensure(res, "wiring/owned", apps.Unchanged, err)
	}
	res.OwnedRecord = owned
	if note != "" {
		r.okStep(res, "wiring/owned", note)
	}

	st := &wiringState{owned: owned, timeout: timeout}

	// The data directories before any app step: the Arr root-folder step rejects a
	// library path that does not exist, so this makes an empty data path possible at
	// all.
	if err := r.wireDataDirs(res); err != nil {
		return err
	}
	// Prowlarr's own category, which no Arr instance brings into being: a grab from
	// its search page saves into it, and Transmission and rTorrent dial that path.
	if err := r.wireProwlarrDir(res); err != nil {
		return err
	}

	// Every app calls qBittorrent with an empty username and password: the WebUI
	// skips its login for the release's addresses (docs/box.md, "Logins"), so no
	// app's database holds a credential.
	if c.Qbittorrent != nil {
		if err := r.wireQbittorrent(ctx, res, st); err != nil {
			return err
		}
	}

	// SABnzbd is the second download client: the same categories, each with its
	// directory under complete_dir. It comes before the Arrs, because an Arr's client
	// test dials SAB and its category has to exist by then.
	if c.Sabnzbd != nil {
		if err := r.wireSabnzbd(ctx, res, st); err != nil {
			return err
		}
	}

	// NZBGet is the other usenet client: like SABnzbd it comes before the Arrs,
	// because an Arr's client test dials it.
	if c.Nzbget != nil {
		if err := r.wireNzbget(ctx, res, st); err != nil {
			return err
		}
	}

	// Transmission is the second torrent client: like the usenet clients it comes
	// before the Arrs, because an Arr's client test dials it.
	if c.Transmission != nil {
		if err := r.wireTransmission(ctx, res, st); err != nil {
			return err
		}
	}

	// rTorrent is the third torrent client, behind the chart's method filter: the Arrs
	// dial its arrs listener, which is also what proves the daemon answers.
	if c.Rtorrent != nil {
		if err := r.wireRtorrent(ctx, res, st); err != nil {
			return err
		}
	}

	// Deluge is the torrent client with a login of its own: its web UI's
	// password is the Secret's, and reading the daemon's version through it is the proof
	// that the credential the Arrs are about to get works.
	if c.Deluge != nil {
		if err := r.wireDeluge(ctx, res, st); err != nil {
			return err
		}
	}

	// Every Arr gets the same qBittorrent, its own category, its root folder and
	// hardlink imports. The Arr keys are collected for Prowlarr.
	if err := r.wireArrs(ctx, res, st); err != nil {
		return err
	}

	if c.Prowlarr != nil {
		if err := r.wireProwlarr(ctx, res, st); err != nil {
			return err
		}
	}

	// qui and autobrr keep their own user tables and hand out an API key only to a
	// session (docs/box.md). The chart gives each a password in the release Secret
	// and an init container that writes it at every start; the Job opens a session
	// with it. A rejected login is the one state an operator must fix by hand.
	if c.Qui != nil {
		if err := r.wireQui(ctx, res, st); err != nil {
			return err
		}
	}
	if c.Autobrr != nil {
		if err := r.wireAutobrr(ctx, res, st); err != nil {
			return err
		}
	}

	if c.Pbh != nil {
		if err := r.wirePbh(ctx, res, st); err != nil {
			return err
		}
	}

	// Prove every distinct download/library pair: one claim is not one filesystem,
	// and a disk mounted inside it passes a tv check while turning every 4K import
	// into a copy.
	if err := r.wireHardlinkProof(res); err != nil {
		return err
	}

	// Jellyfin, before Plex: both are media servers, and this one's account is
	// the only thing here that has to exist before a person can open the app.
	if c.Jellyfin != nil {
		if err := r.wireJellyfin(ctx, res, c.Jellyfin); err != nil {
			return err
		}
	}

	// Plex, then the two apps that attach to it (docs/architecture.md's catalog order). A missing
	// or failed claim token leaves Plex unclaimed -- /identity still answers, so that
	// is not a failure -- and the media rows report pending. Tautulli's PMS link uses
	// the release Secret's plex-token, which is independent of the claim token.
	if c.Plex != nil {
		if err := r.wirePlex(ctx, res, st); err != nil {
			return err
		}
	}

	// Bazarr reads one Sonarr and one Radarr each, so a box with an HD and a 4K pair
	// runs one per pair. It comes after Jellyfin and Plex: its media-server sections
	// need the server's key, libraries, or claim state. A side this box runs no Arr
	// for is switched off rather than left pointing at a Service that does not answer.
	if len(c.Bazarrs) > 0 {
		if err := r.wireBazarrs(ctx, res, st.owned, st.plexIdentity, st.plex); err != nil {
			return err
		}
	}

	if c.Tautulli != nil {
		if err := r.wireTautulli(ctx, res, st); err != nil {
			return err
		}
	}

	if c.Maintainerr != nil {
		if err := r.wireMaintainerr(ctx, res, st); err != nil {
			return err
		}
	}

	if c.Navidrome != nil {
		if err := r.wireNavidrome(ctx, res, c.Navidrome); err != nil {
			return err
		}
	}

	if len(c.Seerrs) > 0 {
		if err := r.wireSeerrs(ctx, res, st.owned, &c, st.arrKeys); err != nil {
			return err
		}
	}

	if r.Publish != nil {
		r.okStep(res, "publish", c.ConfigMap)
	}
	return nil
}

// publish writes status.json and the summary into the wiring ConfigMap, surviving an
// expired context: a failed run is when the receipt matters.
func (r *Runner) publish(ctx context.Context, res *Result) error {
	data, err := Render(res)
	if err != nil {
		return err
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return r.Publish(pctx, data)
}

// Render builds the ConfigMap payload. owned.json is written with status.json and
// summary.txt in the same Upsert, including on a failed run.
func Render(res *Result) (map[string]string, error) {
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode result: %w", err)
	}
	out := map[string]string{
		"status.json": string(b),
		"summary.txt": Summary(res),
	}
	if res.OwnedRecord != nil {
		ob, err := json.MarshalIndent(res.OwnedRecord, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("encode owned record: %w", err)
		}
		out["owned.json"] = string(ob)
	}
	return out, nil
}

// Summary renders the receipt as lines a human can read with kubectl.
func Summary(res *Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "s5n wiring: %s at %s (%.1fs)\n", res.Status, res.FinishedAt.UTC().Format(time.RFC3339), res.DurationSeconds)
	fmt.Fprintf(&b, "writes: %d created, %d updated, %d unchanged\n", res.Writes.Created, res.Writes.Updated, res.Writes.Unchanged)
	for _, s := range res.Steps {
		fmt.Fprintf(&b, "  %-38s %-7s %s\n", s.Name, s.Result, s.Detail)
		for _, d := range s.Drift {
			fmt.Fprintf(&b, "      %s\n", d.Display())
		}
	}
	if res.Error != "" {
		fmt.Fprintf(&b, "error: %s\n", res.Error)
	}
	return b.String()
}

// rehearsalWait is the last clause of a row that needs plex.tv on a rehearsal box: it
// has no internet, so the claim or the sign-in waits for the real run.
const rehearsalWait = "a rehearsal has no internet, so this waits for the real run"

// rehearsalTail ends such a row's sentence: the instruction on a real box, and the wait
// for the real run on a rehearsal one.
func rehearsalTail(rehearsal bool, instruction string) string {
	if rehearsal {
		return rehearsalWait
	}
	return instruction
}

// plexClaimDetail is the plex/claim row's pending sentence. The Seerr-owner consequence
// is said only when Seerr is in the release.
func plexClaimDetail(rehearsal, seerr bool) string {
	switch {
	case rehearsal:
		return "Plex is not claimed yet: " + rehearsalWait
	case seerr:
		return "Plex is not claimed yet: until it is, whoever signs in to Seerr first becomes its owner. Claim it at https://plex.tv/claim"
	}
	return "no claim token (or it expired before Plex started): Plex is not signed in to a Plex.tv account"
}

// plexTokenPending says a Plex token cannot be used because the server is not
// signed in to plex.tv at all: it refuses every token until claimed, so a 401 there
// is the claim's absence.
//
// A claimed server that rejects the token is a credential error, and the caller
// stops the run.
func plexTokenPending(ident *apps.Identity, err error, rehearsal bool) (string, bool) {
	var rejected *apps.TokenRejectedError
	if ident == nil || ident.Claimed || !errors.As(err, &rejected) {
		return "", false
	}
	return "Plex is not claimed yet, so it refuses every server token: " +
		rehearsalTail(rehearsal, "claim it at https://plex.tv/claim, then run box apply"), true
}

// plexTokenMissing is the receipt's reason for a Plex-dependent row with no token,
// and it says what the person's part is: box supplies the token on every apply, so a
// claimed server only waits for the next run.
func plexTokenMissing(ident *apps.Identity, app string, rehearsal bool) string {
	if ident != nil && ident.Claimed {
		return "no plex-token in the release Secret: box reads it from Plex on the next apply"
	}
	return "Plex is not claimed yet: " +
		rehearsalTail(rehearsal, "claim it at https://plex.tv/claim, then apply again to connect "+app)
}

// pbhReady names the one refusal PBH's readiness can produce: it answers 403 to
// everything when the Bearer token is not its WebUI token.
func pbhReady(err error) error {
	if !apps.IsForbidden(err) {
		return err
	}
	return fmt.Errorf("%w: PeerBanHelper refused the release Secret's pbh-token, so its WebUI token is something else", err)
}

// loginFailed turns an app's credential refusal into the sentence an operator can
// act on. Both apps take their password from the Secret only at pod start, so a
// password changed inside the running app is a pod that has not restarted. The Job
// names the cause and the command rather than restarting pods itself.
func loginFailed(err error, workload string) error {
	var rejected *apps.LoginRejectedError
	if !errors.As(err, &rejected) {
		return err
	}
	return fmt.Errorf("%s rejected the account %q: its password was changed inside the app since that pod started, so it no longer matches the release Secret's. Restart it to put the Secret's password back: kubectl rollout restart statefulset/%s",
		workload, rejected.Username, workload)
}

// sabServerPage is where SABnzbd adds a news server (sabnzbd/interface.py:736 at
// 5.1.3), on the box's own domain when it has one. A plain install that matches any
// host gets the path, which is the same page under whatever name it is opened at.
func sabServerPage(domain string) string {
	page := "/sabnzbd/config/server/"
	if strings.TrimSpace(domain) == "" {
		return page
	}
	return "https://" + strings.TrimRight(domain, "/") + page
}

// hostPort splits a service URL into the host and port an Arr should dial.
func hostPort(raw string) (string, int, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, fmt.Errorf("parse url %q: %w", raw, err)
	}
	host := u.Hostname()
	if host == "" {
		return "", 0, fmt.Errorf("url %q has no host", raw)
	}
	port := 80
	if u.Port() != "" {
		if port, err = strconv.Atoi(u.Port()); err != nil {
			return "", 0, fmt.Errorf("url %q has an invalid port: %w", raw, err)
		}
	} else if u.Scheme == "https" {
		port = 443
	}
	return host, port, nil
}
