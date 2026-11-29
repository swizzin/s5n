package wiring

// Maintainerr is wired to Plex like Tautulli, with the release Secret's plex-token
// through its settings API. The fake answers the shapes apps/maintainerr.go reads at
// v3.33.0, and Plex accepts exactly the Secret's token.

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// A fresh Maintainerr gets the token, the connection, then the app's own test.
// Manual mode stops it re-discovering a plex.direct address the pod cannot reach.
func TestWiringConnectsMaintainerrToPlex(t *testing.T) {
	r, f := newMediaHarness(t, true)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if s := step(res, "maintainerr/ready"); s == nil || s.Result != "ok" {
		t.Fatalf("maintainerr/ready = %+v", s)
	}
	if s := step(res, "maintainerr/plex"); s == nil || s.Result != "ok" || s.Detail != "created" {
		t.Fatalf("maintainerr/plex = %+v, want ok/created", s)
	}
	if f.maintainerToken != mediaPlexToken {
		t.Fatalf("Maintainerr holds %q, want the release Secret's plex-token", f.maintainerToken)
	}
	// The release's own Plex address, which is what the other rows use too.
	wantHost, wantPort, err := hostPort(r.Config.Plex.URL)
	if err != nil {
		t.Fatal(err)
	}
	if f.maintainerrSettings.PlexHostname != wantHost || f.maintainerrSettings.PlexPort != wantPort || f.maintainerrSettings.PlexSSL != 0 {
		t.Fatalf("Maintainerr's connection is %+v, want %s:%d over plain HTTP", f.maintainerrSettings, wantHost, wantPort)
	}
	if f.maintainerrSettings.PlexManualMode != 1 || f.maintainerrSettings.MediaServerType != "plex" {
		t.Fatalf("Maintainerr's connection is %+v, want manual mode and the plex media server", f.maintainerrSettings)
	}
	// Nothing about the token reaches the receipt, which anyone in the namespace
	// can read.
	noTokenAnywhere(t, res, mediaPlexToken)
}

// A second run is a no-op: the app masks the token, so the fingerprint in
// owned.json says the Secret's token is already there.
func TestWiringMaintainerrSecondRunWritesNothing(t *testing.T) {
	r, f := newMediaHarness(t, true)
	ctx := context.Background()
	if _, err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
	saves, patches := f.maintainerrSaves, f.maintainerrPatches
	res, err := r.Run(ctx)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(res))
	}
	if s := step(res, "maintainerr/plex"); s == nil || s.Detail != "unchanged" {
		t.Fatalf("maintainerr/plex on the second run = %+v, want unchanged", s)
	}
	if f.maintainerrSaves != saves || f.maintainerrPatches != patches {
		t.Fatalf("the second run wrote: %d saves (%d), %d patches (%d)",
			f.maintainerrSaves, saves, f.maintainerrPatches, patches)
	}
	// And the fingerprint is a fingerprint: sha256-hex, never the token.
	var rec OwnedRecord
	if err := json.Unmarshal([]byte(f.cm["owned.json"]), &rec); err != nil {
		t.Fatalf("owned.json: %v", err)
	}
	if got, want := rec.MaintainerrPlexTokenFingerprint(), apps.PlexTokenFingerprint(mediaPlexToken); got != want {
		t.Fatalf("fingerprint = %q, want %q", got, want)
	}
	if strings.Contains(f.cm["owned.json"], mediaPlexToken) {
		t.Fatal("owned.json carries the token itself")
	}
}

// No token is a pending row with the reason and the fix, never a tokenless
// connection.
func TestWiringMaintainerrPendingWithoutToken(t *testing.T) {
	r, f := newMediaHarness(t, true)
	r.Config.Maintainerr.PlexTokenFile = t.TempDir() + "/plex-token" // absent
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	s := step(res, "maintainerr/plex")
	if s == nil || s.Result != "pending" {
		t.Fatalf("maintainerr/plex = %+v, want pending", s)
	}
	const want = "no plex-token in the release Secret: box reads it from Plex on the next apply"
	if s.Detail != want {
		t.Fatalf("maintainerr/plex detail = %q, want %q", s.Detail, want)
	}
	if f.maintainerrSaves != 0 || f.maintainerrPatches != 0 {
		t.Fatalf("Maintainerr was written without a token: %d saves, %d patches", f.maintainerrSaves, f.maintainerrPatches)
	}
}

// An unclaimed server supplies no token: the row names the claim as the person's
// part.
func TestWiringMaintainerrPendingWithoutTokenOnAnUnclaimedServer(t *testing.T) {
	r, f := newMediaHarness(t, false)
	r.Config.Maintainerr.PlexTokenFile = t.TempDir() + "/plex-token" // absent
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	s := step(res, "maintainerr/plex")
	if s == nil || s.Result != "pending" {
		t.Fatalf("maintainerr/plex = %+v, want pending", s)
	}
	const want = "Plex is not claimed yet: claim it at https://plex.tv/claim, then apply again to connect Maintainerr"
	if s.Detail != want {
		t.Fatalf("maintainerr/plex detail = %q, want %q", s.Detail, want)
	}
	if f.maintainerrSaves != 0 || f.maintainerrPatches != 0 {
		t.Fatalf("Maintainerr was written without a token: %d saves, %d patches", f.maintainerrSaves, f.maintainerrPatches)
	}
}

// Without Plex the row says so.
func TestWiringMaintainerrPendingWithoutPlex(t *testing.T) {
	r, f := newMediaHarness(t, true)
	r.Config.Plex = nil
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	s := step(res, "maintainerr/plex")
	if s == nil || s.Result != "pending" || s.Detail != "plex is not deployed in this release" {
		t.Fatalf("maintainerr/plex = %+v, want the pending row about Plex", s)
	}
	if s := step(res, "maintainerr/ready"); s != nil {
		t.Fatal("Maintainerr was contacted with no Plex to connect it to")
	}
	if f.maintainerrSaves != 0 || f.maintainerrPatches != 0 {
		t.Fatalf("Maintainerr was written with no Plex in the release")
	}
}

// A rotated token is pushed again: the recorded fingerprint is the difference the
// masking app lets the Job see.
func TestWiringMaintainerrNoticesARotatedPlexToken(t *testing.T) {
	r, f := newMediaHarness(t, true)
	ctx := context.Background()
	if _, err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
	const rotated = mediaPlexToken + "-rotated"
	if err := os.WriteFile(f.tokenFile, []byte(rotated+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.acceptToken = rotated
	res, err := r.Run(ctx)
	if err != nil {
		t.Fatalf("run after rotation: %v\n%s", err, Summary(res))
	}
	if s := step(res, "maintainerr/plex"); s == nil || s.Detail != "updated" {
		t.Fatalf("maintainerr/plex after rotation = %+v, want updated", s)
	}
	if f.maintainerToken != rotated {
		t.Fatalf("Maintainerr holds %q, want the rotated token", f.maintainerToken)
	}
	noTokenAnywhere(t, res, rotated)
}

// A token Plex refuses stops the run before Maintainerr is written: no app is
// configured against a server that refuses every request.
func TestWiringMaintainerrRejectedTokenFailsFirst(t *testing.T) {
	r, f := newMediaHarness(t, true)
	f.acceptToken = "something-else"
	res, err := r.Run(context.Background())
	if err == nil {
		t.Fatalf("run succeeded with a token Plex rejects\n%s", Summary(res))
	}
	if f.maintainerrSaves != 0 || f.maintainerrPatches != 0 {
		t.Fatalf("Maintainerr was written with a token Plex rejects")
	}
}

// A box with Jellyfin and no Plex runs Maintainerr: its server is set up in the app's own
// UI, so the Job says it skipped that and the run goes on.
func TestWiringSkipsMaintainerrsPlexStepOnAJellyfinBox(t *testing.T) {
	r, f := newMediaHarness(t, true)
	media := &jellyfinNoAccount{}
	srv := httptest.NewServer(media.handler())
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	userPassword := dir + "/jellyfin-user-password"
	boxPassword := dir + "/jellyfin-box-password"
	for _, p := range []struct{ path, value string }{
		{userPassword, "person-secret-4b1d\n"},
		{boxPassword, "box-secret-4b1d\n"},
	} {
		if err := os.WriteFile(p.path, []byte(p.value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The same release without Plex, and without the two apps that need one.
	r.Config.Plex = nil
	r.Config.Tautulli = nil
	r.Config.Seerrs = nil
	r.Config.Jellyfin = &JellyfinConfig{
		URL: srv.URL, Username: "alice",
		UserPasswordFile: userPassword, BoxPasswordFile: boxPassword,
	}

	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("a Jellyfin box failed the whole Job: %v\n%s", err, Summary(res))
	}
	if res.Status != "ok" {
		t.Fatalf("receipt status = %q, want ok\n%s", res.Status, Summary(res))
	}
	s := step(res, "maintainerr/plex")
	if s == nil || s.Result != stepSkipped {
		t.Fatalf("maintainerr/plex = %+v, want skipped on a box with no Plex", s)
	}
	if !strings.Contains(s.Detail, "Maintainerr's own UI") {
		t.Fatalf("the skipped row does not say where its server is set up: %q", s.Detail)
	}
	if f.maintainerrSaves != 0 || f.maintainerrPatches != 0 {
		t.Fatalf("Maintainerr was written with no Plex to connect: %d saves, %d patches", f.maintainerrSaves, f.maintainerrPatches)
	}
}
