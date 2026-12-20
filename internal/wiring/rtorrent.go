package wiring

import (
	"context"

	"github.com/swizzin/s5n/internal/apps"
)

// wireRtorrent waits for rTorrent behind the chart's method filter: the Arrs dial
// its arrs listener, which is also what proves the daemon answers.
func (r *Runner) wireRtorrent(ctx context.Context, res *Result, st *wiringState) error {
	host, port, err := r.waitClient(ctx, res, st, "rtorrent", "rTorrent", r.Config.Rtorrent.URL, apps.NewRtorrent(r.Config.Rtorrent.URL))
	if err != nil {
		return err
	}
	// rTorrent takes both: its category is a label set through d.custom1, and its
	// directory the instance's own /data/downloads/<category>, or Prowlarr's own
	// downloads path (Download/Clients/rTorrent/RTorrent.cs:86,106 at v5.0.0.3041;
	// RTorrentSettings.cs:55-58 at Prowlarr v3.2.0.5840). The urlBase is the app's
	// default "RPC2", the path the filter answers.
	spec := func(category, directory string) apps.DownloadClientSpec {
		return apps.DownloadClientSpec{
			Implementation: "RTorrent",
			Protocol:       protocolTorrent,
			Name:           rtClientName,
			Category:       category,
			Directory:      directory,
			Host:           host,
			Port:           port,
			URLBase:        "RPC2",
			Priority:       rtClientPriority,
		}
	}
	st.clients = append(st.clients, downloadClient{
		step: prowlarrClientRtorrent, key: prowlarrClientRtorrent,
		arrID: (*OwnedRecord).ArrRtorrentClientID, setArrID: (*OwnedRecord).SetArrRtorrentClientID,
		forArr:      func(inst Instance) apps.DownloadClientSpec { return spec(inst.DownloadCategory, inst.SavePath) },
		forProwlarr: func() apps.DownloadClientSpec { return spec(prowlarrCategory, r.prowlarrDownloads()) },
	})
	return nil
}
