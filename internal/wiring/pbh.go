package wiring

import (
	"context"
	"fmt"
	"strings"

	"github.com/swizzin/s5n/internal/apps"
)

// wirePbh waits for PeerBanHelper, removes a recorded Transmission downloader and
// writes its qBittorrent one.
//
// PeerBanHelper reads qBittorrent's Web API for peers to ban, so that is the one
// downloader it gets: the chart wires it to no other client, and the Transmission
// one an earlier run recorded is removed below. Its id is a key in its own config,
// and PBH answers HEALTHY only once the downloader's own login works.
func (r *Runner) wirePbh(ctx context.Context, res *Result, st *wiringState) error {
	c, timeout := r.Config, st.timeout
	owned := st.owned
	token, err := ReadSecret(c.Pbh.TokenFile)
	if err != nil {
		return r.ensure(res, "pbh/credentials", apps.Unchanged, err)
	}
	p := apps.NewPbh(c.Pbh.URL, token)
	r.logf("waiting for PeerBanHelper at %s", c.Pbh.URL)
	if err := p.WaitReady(ctx, timeout); err != nil {
		return r.ensure(res, "pbh/ready", apps.Unchanged, pbhReady(err))
	}
	detail := c.Pbh.URL
	if version, verr := p.Version(ctx); verr == nil && version != "" {
		detail = fmt.Sprintf("%s (version=%s)", detail, version)
	}
	r.okStep(res, "pbh/ready", detail)

	// PBH v9.7 dropped its Transmission module, so a downloader this Job recorded
	// there is the Job's to take away; one it never created is the person's and is
	// left alone (AGENTS.md invariant 11).
	if id := owned.PbhTransmissionID(); id != "" {
		if err := r.removePbhTransmission(ctx, res, p, id, owned); err != nil {
			return err
		}
	}
	if c.Qbittorrent == nil {
		// Nothing to point it at: saying so beats a step that never runs.
		if err := r.ensure(res, "pbh/downloader", apps.Skipped, nil); err != nil {
			return err
		}
	} else {
		err := r.ensurePbhDownloader(ctx, res, p, apps.PbhDownloaderSpec{
			ID:   "qbittorrent",
			Type: apps.PbhQbittorrent,
			Name: qbitClientName,
			// Owned as empty: PBH reads qBittorrent's API without a login.
			Endpoint: strings.TrimRight(c.Qbittorrent.URL, "/"),
			Username: "",
			Password: "",
		}, "pbh/downloader/qbittorrent", timeout, owned.PbhDownloaderID(), owned.SetPbhDownloaderID)
		if err != nil {
			return err
		}
	}
	return nil
}
