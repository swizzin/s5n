package wiring

import (
	"context"
	"fmt"

	"github.com/swizzin/s5n/internal/apps"
)

// wireDeluge waits for Deluge, proves its web password by reading the daemon's
// libtorrent version, and creates every Arr category label. Its web UI's password is
// the Secret's, and the version read is the proof that the credential the Arrs are
// about to get works.
func (r *Runner) wireDeluge(ctx context.Context, res *Result, st *wiringState) error {
	c, timeout := r.Config, st.timeout
	dlPassword, err := ReadSecret(c.Deluge.PasswordFile)
	if err != nil {
		return r.ensure(res, "deluge/credentials", apps.Unchanged, err)
	}
	dl := apps.NewDeluge(c.Deluge.URL, c.Deluge.URLBase, dlPassword)
	dlHost, dlPort, err := hostPort(c.Deluge.URL)
	if err != nil {
		return r.ensure(res, "deluge/url", apps.Unchanged, err)
	}
	r.logf("waiting for Deluge at %s", c.Deluge.URL)
	if err := dl.WaitReady(ctx, timeout); err != nil {
		return r.ensure(res, "deluge/ready", apps.Unchanged, err)
	}
	version, err := dl.LibtorrentVersion(ctx)
	if err != nil {
		return r.ensure(res, "deluge/ready", apps.Unchanged, err)
	}
	r.okStep(res, "deluge/ready", "libtorrent "+version)

	// Every Arr's Deluge category is a label the plugin must hold before a grab
	// sets it (deluge_label/core.py:315-318 at 2.2.0); the Arr's own client test
	// creates one only while it tests, so each is made here once.
	seen := map[string]bool{}
	for _, inst := range c.Instances {
		label := labelValue(inst.DownloadCategory)
		if seen[label] {
			continue
		}
		seen[label] = true
		change, err := dl.EnsureLabel(ctx, label)
		if err := r.ensure(res, "deluge/label/"+label, change, err); err != nil {
			return err
		}
	}

	// Deluge's category is a label its settings restrict to letters, digits and
	// hyphens (DelugeSettings.cs:14 at the pinned tags). An Arr's client carries the
	// fold and the instance's own directory, so a download lands in
	// /data/downloads/<category>; Prowlarr's settings have a category but no
	// directory (DelugeSettings.cs:48-49 at v3.2.0.5840), so its client carries
	// Prowlarr's own category and Deluge saves under its configured path.
	spec := func(category, directory string) apps.DownloadClientSpec {
		return apps.DownloadClientSpec{
			Implementation: "Deluge",
			Protocol:       protocolTorrent,
			Name:           dlClientName,
			Category:       category,
			Directory:      directory,
			Host:           dlHost,
			Port:           dlPort,
			URLBase:        c.Deluge.URLBase,
			Password:       dlPassword,
			Priority:       delClientPriority,
		}
	}
	st.clients = append(st.clients, downloadClient{
		step: prowlarrClientDeluge, key: prowlarrClientDeluge,
		arrID: (*OwnedRecord).ArrDelugeClientID, setArrID: (*OwnedRecord).SetArrDelugeClientID,
		forArr: func(inst Instance) apps.DownloadClientSpec {
			return spec(labelValue(inst.DownloadCategory), inst.SavePath)
		},
		forProwlarr: func() apps.DownloadClientSpec { return spec(prowlarrCategory, "") },
		// Existing torrents from before the label was set would drop out of the
		// Arr's queue, which asks the plugin for the label alone.
		prepareArr: func(ctx context.Context, res *Result, inst Instance) error {
			count, err := dl.LabelTorrents(ctx, inst.SavePath, labelValue(inst.DownloadCategory))
			if err != nil {
				return r.ensure(res, inst.Name+"/deluge/labels", apps.Unchanged, err)
			}
			detail := "0 unlabeled"
			if count > 0 {
				detail = fmt.Sprintf("%d labeled", count)
			}
			r.okStep(res, inst.Name+"/deluge/labels", detail)
			return nil
		},
		// The label must exist before a grab sets it; see EnsureLabel.
		prepareProwlarr: func(ctx context.Context, res *Result) error {
			change, err := dl.EnsureLabel(ctx, prowlarrCategory)
			return r.ensure(res, "deluge/label/"+prowlarrCategory, change, err)
		},
	})
	return nil
}
