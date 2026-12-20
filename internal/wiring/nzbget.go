package wiring

import (
	"context"

	"github.com/swizzin/s5n/internal/apps"
)

// wireNzbget waits for NZBGet. Like SABnzbd it runs before the Arrs, because an
// Arr's client test dials it.
func (r *Runner) wireNzbget(ctx context.Context, res *Result, st *wiringState) error {
	host, port, err := r.waitClient(ctx, res, st, "nzbget", "NZBGet", r.Config.Nzbget.URL, apps.NewNzbget(r.Config.Nzbget.URL))
	if err != nil {
		return err
	}
	// No urlBase: the route strips /nzbget and the app answers at the pod's root.
	// The username and password are empty because the chart seals the control login
	// empty, so the API needs none. NZBGet matches a category without case, but the
	// Arr's own test compares the name exactly (Nzbget.cs:303-317 at v5.0.0.3041), so
	// the client carries the spelling the chart's init creates.
	spec := func(category string) apps.DownloadClientSpec {
		return apps.DownloadClientSpec{
			Implementation: "Nzbget",
			Protocol:       protocolUsenet,
			Name:           nzbClientName,
			Category:       category,
			Host:           host,
			Port:           port,
		}
	}
	st.clients = append(st.clients, downloadClient{
		step: prowlarrClientNzbget, key: prowlarrClientNzbget,
		arrID: (*OwnedRecord).ArrNzbgetClientID, setArrID: (*OwnedRecord).SetArrNzbgetClientID,
		forArr:      func(inst Instance) apps.DownloadClientSpec { return spec(inst.DownloadCategory) },
		forProwlarr: func() apps.DownloadClientSpec { return spec(prowlarrCategory) },
	})
	return nil
}
