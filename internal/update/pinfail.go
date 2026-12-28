package update

import (
	"context"
	"maps"
	"slices"

	"github.com/swizzin/s5n/internal/pin"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

type PinFailure struct {
	Held map[string]string `json:"held"`
	With []string          `json:"with,omitempty"`
}

func HeldPins(failures []PinFailure) []string {
	held := map[string]bool{}
	for _, f := range failures {
		for app := range f.Held {
			held[app] = true
		}
	}
	return slices.Sorted(maps.Keys(held))
}

func pinMoves(a pin.Answer) bool {
	return a.Digest != "" && (a.Recorded == "" || a.Moved())
}

func (u *Updater) holdFailedPins(ctx context.Context, namespace string, answers []pin.Answer, failures []PinFailure, chart release.Chart, deployed, values map[string]any) (rendered, waiting []pin.Answer, overlay map[string]any, err error) {
	failed := func(a pin.Answer) bool {
		return slices.ContainsFunc(failures, func(f PinFailure) bool {
			digest, held := f.Held[a.App]
			return held && (!a.Resolved || pinMoves(a) && a.Digest == digest)
		})
	}
	if !slices.ContainsFunc(answers, failed) {
		return answers, nil, nil, nil
	}
	cluster, err := u.OpenCluster(namespace)
	if err != nil {
		return nil, nil, nil, err
	}
	running, err := cluster.Running(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	overlay = map[string]any{}
	for _, a := range answers {
		at, ok := runsOnly(running[a.App])
		if !failed(a) || !ok || a.Resolved && at.Digest == a.Digest {
			rendered = append(rendered, a)
			continue
		}
		variant := variantOf(values, a.App)
		if at.Repository != a.Repository {
			was, known := renderedImage(chart, deployed, nil, a.App)
			if !known || was.Repository != at.Repository {
				rendered = append(rendered, a)
				continue
			}
			variant = variantOf(deployed, a.App)
		}
		waiting = append(waiting, a)
		image := map[string]any{"variant": variant, "tag": at.Tag, "digest": at.Digest}
		overlayValues(overlay, map[string]any{"apps": map[string]any{a.App: map[string]any{"image": image}}})
	}
	return rendered, waiting, overlay, nil
}

func runsOnly(run Running) (at snapshot.ImageRef, ok bool) {
	for _, image := range run.Images {
		if image.Digest == "" || ok && !sameImage(at, image) {
			return snapshot.ImageRef{}, false
		}
		at, ok = image, true
	}
	return at, ok
}

func withoutWaiting(steps []StepPlan, waiting []pin.Answer) {
	names := pinNames(waiting)
	for i := range steps {
		steps[i].Moving = withoutNames(steps[i].Moving, names)
		steps[i].Held = withoutNames(steps[i].Held, names)
		steps[i].Images = maps.Clone(steps[i].Images)
		for _, app := range names {
			delete(steps[i].Images, app)
		}
	}
}

func stillFailed(failures []PinFailure, answers []pin.Answer) []PinFailure {
	byApp := answersByApp(answers)
	var out []PinFailure
	for _, f := range failures {
		held, with, over := map[string]string{}, slices.Clone(f.With), false
		for _, app := range f.With {
			if _, pinned := byApp[app]; !pinned {
				over = true
			}
		}
		for app, digest := range f.Held {
			a, pinned := byApp[app]
			switch {
			case !pinned, a.Resolved && a.Recorded == digest:
				over = true
			case !a.Resolved || a.Digest == digest:
				held[app] = digest
			default:
				with = append(with, app)
			}
		}
		if !over && len(held) > 0 {
			slices.Sort(with)
			out = append(out, PinFailure{Held: held, With: with})
		}
	}
	return out
}

func withoutMoved(failures []PinFailure, moved []string) []PinFailure {
	return slices.DeleteFunc(slices.Clone(failures), func(f PinFailure) bool {
		return slices.ContainsFunc(moved, func(app string) bool {
			_, held := f.Held[app]
			return held || slices.Contains(f.With, app)
		})
	})
}

func pinNames(answers []pin.Answer) []string {
	out := make([]string, 0, len(answers))
	for _, a := range answers {
		out = append(out, a.App)
	}
	return out
}

func withoutNames(apps, drop []string) []string {
	return slices.DeleteFunc(slices.Clone(apps), func(app string) bool { return slices.Contains(drop, app) })
}

func (u *Updater) liftHolds(res *Result, step StepPlan) error {
	if len(res.state.PinsFailed) == 0 {
		return nil
	}
	var kept []PinFailure
	lifted := false
	for _, f := range res.state.PinsFailed {
		held, with := maps.Clone(f.Held), slices.Clone(f.With)
		for app := range f.Held {
			if slices.Contains(step.Moving, app) {
				delete(held, app)
				with = append(with, app)
				lifted = true
			}
		}
		if len(held) > 0 {
			slices.Sort(with)
			kept = append(kept, PinFailure{Held: held, With: with})
		}
	}
	if !lifted {
		return nil
	}
	res.state.PinsFailed = kept
	return u.State.Save(res.state)
}

func holdPins(ctx context.Context, cluster Cluster, res *Result, step StepPlan) bool {
	running, err := cluster.Running(ctx)
	if err != nil {
		return false
	}
	failure := PinFailure{Held: map[string]string{}}
	for _, a := range res.pinAnswers {
		if !pinMoves(a) || !slices.Contains(step.Moving, a.App) {
			continue
		}
		if runsAny(running[a.App], step.Images[a.App].MovedTo) {
			failure.With = append(failure.With, a.App)
			continue
		}
		failure.Held[a.App] = a.Digest
	}
	if len(failure.Held) == 0 {
		return false
	}
	var kept []PinFailure
	for _, f := range res.state.PinsFailed {
		held := maps.Clone(f.Held)
		maps.DeleteFunc(held, func(app, _ string) bool { _, again := failure.Held[app]; return again })
		if len(held) > 0 {
			kept = append(kept, PinFailure{Held: held, With: f.With})
		}
	}
	res.state.PinsFailed = append(kept, failure)
	return true
}
