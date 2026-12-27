package update

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/snapshot"
)

// restoringMark is on a StatefulSet whose settings box is putting back from a copy: the
// generation it is stopped at, the copy's step, and who asked. Its pod must not start until
// the copy is back, so only an apply after Finish may start it (#534). A generation that
// moved on makes it void, as it does stoppedMark.
const restoringMark = "box.s5n/restoring"

const byPin = "pin"

type Unfinished struct {
	App       string
	Step      string
	By        string
	Instances []string
}

func restoring(set *appsv1.StatefulSet) (step, by string, ok bool) {
	fields := strings.Fields(set.Annotations[restoringMark])
	if len(fields) != 3 || replicasOf(set) != 0 || fields[0] != strconv.FormatInt(set.Generation, 10) {
		return "", "", false
	}
	return fields[1], fields[2], true
}

func awaitsRestore(set *appsv1.StatefulSet) bool {
	_, _, ok := restoring(set)
	return ok || replicasOf(set) == 0 && set.Annotations[restoringMark] == ""
}

func restoringApps(sets []appsv1.StatefulSet) map[string]bool {
	apps := make(map[string]bool)
	for i := range sets {
		if _, _, ok := restoring(&sets[i]); ok {
			apps[appOf(&sets[i])] = true
		}
	}
	return apps
}

func (w *Workloads) MarkRestoring(ctx context.Context, app, step, by string) error {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return err
	}
	for i := range sets {
		set := &sets[i]
		if appOf(set) != app || !awaitsRestore(set) {
			continue
		}
		if err := w.mark(ctx, set, "", fmt.Sprintf("%d %s %s", set.Generation, step, by)); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workloads) Unfinished(ctx context.Context) ([]Unfinished, error) {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return nil, err
	}
	var out []Unfinished
	for i := range sets {
		step, by, ok := restoring(&sets[i])
		app := appOf(&sets[i])
		if !ok || slices.ContainsFunc(out, func(u Unfinished) bool { return u.App == app }) {
			continue
		}
		u := Unfinished{App: app, Step: step, By: by}
		for j := range sets {
			if appOf(&sets[j]) == app && awaitsRestore(&sets[j]) {
				u.Instances = append(u.Instances, sets[j].Name)
			}
		}
		slices.Sort(u.Instances)
		out = append(out, u)
	}
	slices.SortFunc(out, func(a, b Unfinished) int { return strings.Compare(a.App, b.App) })
	return out, nil
}

func (r *Rollback) Finish(ctx context.Context, cluster Cluster, opts release.Options, u Unfinished) error {
	sb, err := seedbox.Load(opts.GrantPath, opts.ValuesPath)
	if err != nil {
		return err
	}
	root, err := ConfigRoot(sb)
	if err != nil {
		return err
	}
	snap := AppSnapshot{App: u.App}
	for _, name := range u.Instances {
		dir, man, err := snapshot.At(root, u.Step, name)
		if err != nil {
			return err
		}
		snap.Instances = append(snap.Instances, InstanceSnapshot{Name: name, Dir: dir, Step: u.Step, Manifest: man})
	}
	if err := cluster.MarkRestoring(ctx, u.App, u.Step, u.By); err != nil {
		return err
	}
	if err := (&NewestSnapshots{ConfigRoot: root}).Restore(ctx, snap); err != nil {
		return err
	}
	man := snap.Instances[0].Manifest
	if u.By == byPin {
		if err := r.pin(opts.GrantPath, opts.ValuesPath, u.App, man.Image); err != nil {
			return err
		}
		return r.dropHold(root, u.App)
	}
	return r.hold(root, RollbackResult{App: u.App, Image: man.Image, Avoided: man.MovedTo, Step: u.Step}, u.By)
}
