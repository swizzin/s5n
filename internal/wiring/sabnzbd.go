package wiring

import (
	"context"
	"fmt"
	"strings"

	"github.com/swizzin/s5n/internal/apps"
)

// wireSabnzbd waits for SABnzbd, proves its data contract and writes every category
// with its directory under complete_dir. It runs before the Arrs, because an Arr's
// client test dials SAB and its category has to exist by then.
func (r *Runner) wireSabnzbd(ctx context.Context, res *Result, st *wiringState) error {
	c, timeout := r.Config, st.timeout
	sabKey, err := ReadSecret(c.Sabnzbd.APIKeyFile)
	if err != nil {
		return r.ensure(res, "sabnzbd/credentials", apps.Unchanged, err)
	}
	sab := apps.NewSabnzbd(c.Sabnzbd.URL, c.Sabnzbd.URLBase, sabKey)
	sabHost, sabPort, err := hostPort(c.Sabnzbd.URL)
	if err != nil {
		return r.ensure(res, "sabnzbd/url", apps.Unchanged, err)
	}
	r.logf("waiting for SABnzbd at %s%s", c.Sabnzbd.URL, c.Sabnzbd.URLBase)
	if err := sab.WaitReady(ctx, timeout); err != nil {
		return r.ensure(res, "sabnzbd/ready", apps.Unchanged, err)
	}
	version, _ := sab.Version(ctx)
	r.okStep(res, "sabnzbd/ready", version)

	// A SABnzbd with no news server opens its first-run wizard instead of the UI,
	// and nothing in its API can add one for the person: the row says where.
	servers, err := sab.Servers(ctx)
	if err != nil {
		return r.ensure(res, "sabnzbd/servers", apps.Unchanged, err)
	}
	if len(servers) == 0 {
		// An unpublished SABnzbd has no public address: the row names the page's
		// path, never a URL that answers 404.
		domain := c.Domain
		if !c.published(appSabnzbd) {
			domain = ""
		}
		res.Steps = append(res.Steps, Step{Name: "sabnzbd/servers", Result: stepPending,
			Detail: fmt.Sprintf("add your news server at %s", sabServerPage(domain))})
		r.stepLog("sabnzbd/servers", stepPending+" (no news server)")
	}

	// The image's defaults are on /config, where no import can be a hardlink; the
	// chart seals them and this proves the running app agrees.
	change, err := sab.EnsureDataContract(ctx, apps.Config{
		CompleteDir: c.Sabnzbd.SavePath,
		DownloadDir: c.Sabnzbd.DownloadDir,
	})
	if err := r.ensure(res, "sabnzbd/data-contract", change, err); err != nil {
		return err
	}

	// One category per download directory, with its directory under
	// complete_dir. An unknown name falls back to "*" with no directory, so the
	// category is created before any Arr can grab into it.
	seen := map[string]bool{}
	for _, inst := range c.Instances {
		category := inst.DownloadCategory
		if seen[category] {
			continue
		}
		seen[category] = true
		change, err := sab.EnsureCategory(ctx, category, category)
		if err := r.ensure(res, "sabnzbd/category/"+category, change, err); err != nil {
			return err
		}
	}
	// Prowlarr's own grabs, folded the way SAB fills a category in. The name is
	// already lowercase, so the client it is given and this row agree.
	if c.Prowlarr != nil {
		change, err := sab.EnsureCategory(ctx, prowlarrCategory, prowlarrCategory)
		if err := r.ensure(res, "sabnzbd/category/"+prowlarrCategory, change, err); err != nil {
			return err
		}
	}

	// The same rule as qBittorrent's client: the live object is the operator's, and
	// only the data-contract fields are overlaid. SABnzbd folds every category name
	// and the Arr refuses one the app does not list, so the client carries the folded
	// name; the directory keeps the Arrs' spelling (4K/Movies under 4k/movies).
	spec := func(category string) apps.DownloadClientSpec {
		return apps.DownloadClientSpec{
			Implementation: "Sabnzbd",
			Protocol:       protocolUsenet,
			Name:           sabClientName,
			Category:       strings.ToLower(category),
			Host:           sabHost,
			Port:           sabPort,
			URLBase:        c.Sabnzbd.URLBase,
			APIKey:         sabKey,
		}
	}
	st.clients = append(st.clients, downloadClient{
		step: prowlarrClientSabnzbd, key: prowlarrClientSabnzbd,
		arrID: (*OwnedRecord).ArrSabnzbdClientID, setArrID: (*OwnedRecord).SetArrSabnzbdClientID,
		forArr:      func(inst Instance) apps.DownloadClientSpec { return spec(inst.DownloadCategory) },
		forProwlarr: func() apps.DownloadClientSpec { return spec(prowlarrCategory) },
	})
	return nil
}
