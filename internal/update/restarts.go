package update

import (
	"fmt"
	"maps"
	"slices"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

func planRestarts(steps []StepPlan, from release.Chart, current map[string]any, charts map[string]release.Chart, targets *playbackTargets, holds []snapshot.Hold) error {
	before, err := renderSets(from, current)
	if err != nil {
		return fmt.Errorf("release %s: %w", from.Version, err)
	}
	for i := range steps {
		step := &steps[i]
		chart := charts[step.To]
		values, err := targets.get(chart)
		if err != nil {
			return err
		}
		if values, err = valuesWithHolds(chart, values, holds); err != nil {
			return fmt.Errorf("release %s: %w", step.To, err)
		}
		overlayValues(values, step.PlaybackOverlay)
		after, err := renderSets(chart, values)
		if err != nil {
			return fmt.Errorf("release %s: %w", step.To, err)
		}
		for _, app := range slices.Sorted(maps.Keys(after)) {
			if replacesPod(before[app], after[app]) && !slices.Contains(step.Moving, app) {
				step.Restarting = append(step.Restarting, app)
			}
		}
		before = after
	}
	return nil
}

func replacesPod(before, after map[string]string) bool {
	for name, was := range before {
		if now, kept := after[name]; kept && now != was {
			return true
		}
	}
	return false
}

func restartingApps(steps []StepPlan) []string {
	moving, restarting := map[string]bool{}, map[string]bool{}
	for _, step := range steps {
		for _, app := range step.Moving {
			moving[app] = true
		}
		for _, app := range step.Restarting {
			restarting[app] = true
		}
	}
	maps.DeleteFunc(restarting, func(app string, _ bool) bool { return moving[app] })
	return slices.Sorted(maps.Keys(restarting))
}

func willChange(updating string, restarting int) []string {
	var facts []string
	if updating != "" {
		facts = append(facts, updating+" will update")
	}
	switch {
	case restarting > 0 && updating != "":
		facts = append(facts, plural(restarting, "more app", "more apps")+" will restart")
	case restarting > 0:
		facts = append(facts, plural(restarting, "app", "apps")+" will restart")
	case updating == "":
		facts = append(facts, "no app will update")
	}
	return facts
}
