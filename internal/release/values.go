package release

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// DeployedValues reads the installed release's values when a chart exposes a
// node port the files do not record. It may be called lazily and at most once
// by EffectiveValues.
type DeployedValues func() (values map[string]any, exists bool, err error)

// EffectiveValues returns the values document Apply renders chart with: the
// grant and values files, the catalog's requires check, cluster-derived
// BoxValues, resolved pin digests, rollback holds and kept node ports. Apply
// and update's pod-template comparison both call this, so a comparison renders
// exactly what apply will install.
func EffectiveValues(ctx context.Context, sb *seedbox.Seedbox, chart Chart, opts Options, cat *catalog.Catalog, deployed DeployedValues, r say.Reporter) (map[string]any, error) {
	r = say.Or(r, io.Discard)
	if cat != nil {
		sb.Groups = cat.AppGroups()
	}
	values, err := sb.Effective(seedbox.Chart{Values: chart.Values, Schema: chart.Schema})
	if err != nil {
		return nil, err
	}
	if err := checkRequires(cat, values); err != nil {
		return nil, err
	}
	if err := applyBoxValues(ctx, chart, opts, values, r); err != nil {
		return nil, err
	}
	if err := applyPins(ctx, sb, chart, opts, values); err != nil {
		return nil, err
	}
	if err := applyHolds(ctx, sb, chart, opts, values); err != nil {
		return nil, err
	}
	if err := keepPeerPort(values, cat, chart.Schema, r, deployed); err != nil {
		return nil, err
	}
	return values, nil
}

// checkRequires refuses a selection the wiring Job would refuse, before any
// cluster client exists.
func checkRequires(cat *catalog.Catalog, values map[string]any) error {
	if cat == nil {
		return nil
	}
	if unmet := cat.Unmet(EnabledApps(values)); len(unmet) > 0 {
		return errors.New(strings.Join(unmet, "\n"))
	}
	return nil
}

// applyBoxValues overlays cluster-derived values last, like claim names: no
// file may set or shadow them, and recomputing them keeps a re-run empty.
func applyBoxValues(ctx context.Context, chart Chart, opts Options, values map[string]any, r say.Reporter) error {
	if opts.BoxValues == nil {
		return nil
	}
	box, err := opts.BoxValues(ctx, chart, r.Warn)
	if err != nil {
		return err
	}
	overlayTree(values, box)
	return seedbox.Validate(chart.Schema, values)
}

// applyPins overlays the digest each tag pin resolves to: a tag alone is never
// installed, and a step carries the digests its plan already resolved.
func applyPins(ctx context.Context, sb *seedbox.Seedbox, chart Chart, opts Options, values map[string]any) error {
	if opts.PinDigests == nil {
		if opts.Pins == nil {
			return nil
		}
		pinned, err := opts.Pins(ctx, sb, chart, values)
		if err != nil {
			return err
		}
		if len(pinned) == 0 {
			return nil
		}
		overlayTree(values, pinned)
		return seedbox.Validate(chart.Schema, values)
	}
	if len(opts.PinDigests) == 0 {
		return nil
	}
	overlayTree(values, pinDigests(opts.PinDigests))
	return seedbox.Validate(chart.Schema, values)
}

// applyHolds overlays rollback holds: a hold the schema would not render is
// refused here, not in a failed upgrade later.
func applyHolds(ctx context.Context, sb *seedbox.Seedbox, chart Chart, opts Options, values map[string]any) error {
	if opts.Holds == nil {
		return nil
	}
	held, err := opts.Holds(ctx, sb, chart, values)
	if err != nil {
		return err
	}
	if len(held) == 0 {
		return nil
	}
	overlayTree(values, held)
	return seedbox.Validate(chart.Schema, values)
}
