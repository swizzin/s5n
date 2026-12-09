package setup

import "github.com/swizzin/s5n/internal/say"

// askFloodClient answers apps.flood.client: Flood drives one client, and with
// more than one of its clients picked, which one is a question.
func (d *Decision) askFloodClient(opts Options, apps []string, base map[string]any) ([]answer, error) {
	app, ok := d.Catalog.App("flood")
	if !ok || !contains(apps, app.Name) {
		return nil, nil
	}
	// The catalog's requirement is the set Flood can drive: one of them has to be
	// on, so the picked ones are its candidates.
	var candidates []string
	for _, group := range app.Requires {
		for _, name := range group {
			if contains(apps, name) && !contains(candidates, name) {
				candidates = append(candidates, name)
			}
		}
	}
	if len(candidates) == 0 {
		// The picker refuses this before it can finish; a migration adopting a
		// Flood already on with its client off hears what is missing.
		d.report().Warn("Flood needs a torrent client to drive: switch one on, or switch Flood off")
		return nil, nil
	}
	client := floodClient(candidates, base)
	if len(candidates) > 1 && !opts.Unattended {
		d.step(3, "which client should Flood drive?")
		options := make([]Option, 0, len(candidates))
		for _, name := range candidates {
			options = append(options, Option{Value: name, Label: name})
		}
		chosen, err := d.Prompt.Select(Select{
			Key: "apps.flood.client", Prompt: "torrent client",
			Options: options, Default: client,
		})
		if err != nil {
			return nil, err
		}
		client = chosen
	} else {
		// No question was asked, so the row says which client Flood drives: the
		// answer goes into the values file either way.
		d.report().Rows([]say.Row{{Mark: say.MarkNote, Name: "flood", Facts: []string{"drives " + client}}})
	}
	return []answer{{key: "apps.flood.client", value: client}}, nil
}

// floodClient is what Flood drives when nothing is asked: the client the files
// name when it is one of the picked ones, else rTorrent, else the first.
func floodClient(candidates []string, base map[string]any) string {
	if current, ok := lookupPath(base, "apps.flood.client"); ok {
		if name := text(current); contains(candidates, name) {
			return name
		}
	}
	if contains(candidates, "rtorrent") {
		return "rtorrent"
	}
	return candidates[0]
}
