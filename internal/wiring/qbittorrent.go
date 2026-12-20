package wiring

import (
	"context"
	"path/filepath"

	"github.com/swizzin/s5n/internal/apps"
)

// wireQbittorrent waits for qBittorrent, asserts its data contract and writes every
// category an Arr instance and Prowlarr's search page grab into.
//
// Every app calls qBittorrent with an empty username and password: the WebUI skips
// its login for the release's addresses (docs/box.md, "Logins"), so no app's
// database holds a credential.
func (r *Runner) wireQbittorrent(ctx context.Context, res *Result, st *wiringState) error {
	c, timeout := r.Config, st.timeout
	qbit := apps.NewQbit(c.Qbittorrent.URL)
	host, port, err := hostPort(c.Qbittorrent.URL)
	if err != nil {
		return r.ensure(res, "qbittorrent/url", apps.Unchanged, err)
	}
	r.logf("waiting for qBittorrent at %s", c.Qbittorrent.URL)
	if err := qbit.WaitReady(ctx, timeout); err != nil {
		return r.ensure(res, "qbittorrent/ready", apps.Unchanged, err)
	}
	version, _ := qbit.Version(ctx)
	r.okStep(res, "qbittorrent/ready", version)

	// qBittorrent's image re-applies its own save path, so the config seed cannot
	// be trusted alone: set it through the API, then assert.
	change := apps.Unchanged
	err = apps.Retry(ctx, r.contractRetry(), func(ctx context.Context) error {
		var e error
		change, e = qbit.EnsureDataContract(ctx)
		return e
	})
	if err := r.ensure(res, "qbittorrent/data-contract", change, err); err != nil {
		return err
	}

	// One category per download directory, named the way the instance's torrents
	// are; a migrated box keeps the source's name.
	seen := map[string]bool{}
	for _, inst := range c.Instances {
		category := inst.DownloadCategory
		if seen[category] {
			continue
		}
		seen[category] = true
		change, err := qbit.EnsureCategory(ctx, category, inst.SavePath, c.Qbittorrent.SavePath)
		if err := r.ensure(res, "qbittorrent/category/"+category, change, err); err != nil {
			return err
		}
	}
	// Prowlarr's search page grabs into a category of its own.
	if c.Prowlarr != nil {
		change, err := qbit.EnsureCategory(ctx, prowlarrCategory,
			filepath.Join(c.Prowlarr.SavePath, prowlarrCategory), c.Qbittorrent.SavePath)
		if err := r.ensure(res, "qbittorrent/category/"+prowlarrCategory, change, err); err != nil {
			return err
		}
	}

	st.clients = append(st.clients, downloadClient{
		step: "downloadclient", key: prowlarrClientQBittorrent,
		arrID: (*OwnedRecord).ArrDownloadClientID, setArrID: (*OwnedRecord).SetArrDownloadClientID,
		forArr: func(inst Instance) apps.DownloadClientSpec {
			return apps.DownloadClientSpec{
				Name: qbitClientName,
				// The directory the instance's torrents are in, which a migrated box
				// keeps.
				Category: inst.DownloadCategory,
				Host:     host,
				Port:     port,
				// Owned as empty: qBittorrent skips its login for the release's
				// addresses, so one an older install stored is overwritten here.
				Username: "",
				Password: "",
			}
		},
		forProwlarr: func() apps.DownloadClientSpec {
			return apps.DownloadClientSpec{
				Name: qbitClientName, Category: prowlarrCategory, Host: host, Port: port,
				Username: "", Password: "",
			}
		},
	})
	return nil
}
