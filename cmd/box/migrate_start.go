package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"strings"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/migrate/apply"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/update"
)

const stateOff = "off"

// startWithout installs the apps a migration moved. An app that can't start is turned off and
// the rest go on without it (#546).
type startWithout struct {
	out      say.Reporter
	versions []apply.AppVersion
	install  func(context.Context) (release.Result, error)
	started  func(context.Context) (broken []update.Broken, slow bool, err error)
	turnOff  func([]update.Broken) ([]offApp, error)
}

type offApp struct {
	App, Name string
	Broken    update.Broken
	// Needs is set for an app that can start and needs these, which can't (#546).
	Needs []string
}

func (s startWithout) run(ctx context.Context) (release.Result, error) {
	var off []offApp
	defer func() { s.report(off) }()
	again := true
	for {
		res, err := s.install(ctx)
		if err == nil || ctx.Err() != nil {
			return res, err
		}
		broken, slow, serr := s.started(ctx)
		if serr != nil {
			s.out.Detail(fmt.Sprintf("read which apps can start: %v", serr))
			return res, err
		}
		if len(broken) == 0 {
			if !slow || !again {
				return res, err
			}
			again = false
			continue
		}
		more, terr := s.turnOff(broken)
		if terr != nil {
			return res, errors.Join(err, fmt.Errorf("box couldn't turn off what can't start: %w", terr))
		}
		if len(more) == 0 {
			return res, err
		}
		off = append(off, more...)
		s.report(more)
	}
}

func (s startWithout) report(off []offApp) {
	rows := make([]say.Row, 0, len(off))
	for _, o := range off {
		row := say.Row{Mark: say.MarkNeeds, Name: o.Name, State: stateOff, Facts: []string{o.Broken.StartSentence()},
			Why:     "its settings are kept · find out why it didn't start, then turn it on",
			Command: "sudo box " + installCmd + " " + o.App}
		if suffix, ok := strings.CutPrefix(o.Name, o.App+"-"); ok {
			row.Command += " --instance " + suffix
		}
		if len(o.Needs) > 0 {
			needs := strings.Join(o.Needs, " and ")
			row.Facts = []string{"it needs " + needs + ", which couldn't start"}
			row.Why = "its settings are kept · turn it on after " + needs
			rows = append(rows, row)
			continue
		}
		for _, v := range s.versions {
			if v.App == o.Name && v.Downgrade() {
				row.Facts = []string{fmt.Sprintf("couldn't start: s5n has %s, and its settings are from %s", v.Box, v.Source)}
				row.Why = fmt.Sprintf("its settings are kept · turn it on once s5n has %s or newer", v.Source)
			}
		}
		rows = append(rows, row)
	}
	if len(rows) > 0 {
		s.out.Rows(rows)
	}
}

// planOff is the instances to turn off: the broken ones, and every app that needs one of them.
// accepts is release.Chart.Accepts. It is empty when nothing would be left running, because then
// the server is at fault, or when no choice leaves values the chart takes (#546).
func planOff(cat *catalog.Catalog, values map[string]any, broken []update.Broken, accepts func(map[string]any) error) []offApp {
	running := seedbox.Instances(values)
	var off []offApp
	for _, inst := range running {
		if i := slices.IndexFunc(broken, func(b update.Broken) bool { return b.App == inst.Name }); i >= 0 {
			off = append(off, offApp{App: inst.App, Name: inst.Name, Broken: broken[i]})
		}
	}
	if len(off) == 0 {
		return nil
	}
	for {
		var on []string
		for _, inst := range stillOn(running, off) {
			on = append(on, inst.App)
		}
		needs := cat.Needs(on)
		if len(needs) == 0 {
			break
		}
		for _, need := range needs {
			for _, inst := range stillOn(running, off) {
				if inst.App == need.App {
					off = append(off, needing(cat, inst, off))
				}
			}
		}
	}
	if accepts(values) == nil && accepts(valuesWithout(values, off)) != nil {
		off = offForChart(cat, values, running, off, accepts)
	}
	if len(stillOn(running, off)) == 0 {
		return nil
	}
	return off
}

// offForChart adds the fewest apps that need another one until the chart takes the rest (#546).
func offForChart(cat *catalog.Catalog, values map[string]any, running []seedbox.Instance, off []offApp, accepts func(map[string]any) error) []offApp {
	var can []seedbox.Instance
	for _, inst := range stillOn(running, off) {
		if app, ok := cat.App(inst.App); ok && len(app.Requires) > 0 {
			can = append(can, inst)
		}
	}
	for size := 1; size <= len(can); size++ {
		for pick := range 1 << len(can) {
			if bits.OnesCount(uint(pick)) != size {
				continue
			}
			try := slices.Clone(off)
			for i, inst := range can {
				if pick&(1<<i) != 0 {
					try = append(try, needing(cat, inst, off))
				}
			}
			if accepts(valuesWithout(values, try)) == nil {
				return try
			}
		}
	}
	return nil
}

func needing(cat *catalog.Catalog, inst seedbox.Instance, off []offApp) offApp {
	out := offApp{App: inst.App, Name: inst.Name}
	app, _ := cat.App(inst.App)
	for _, o := range off {
		if slices.ContainsFunc(app.Requires, func(group []string) bool { return slices.Contains(group, o.App) }) {
			out.Needs = append(out.Needs, o.Name)
		}
	}
	return out
}

func stillOn(running []seedbox.Instance, off []offApp) []seedbox.Instance {
	return slices.DeleteFunc(slices.Clone(running), func(inst seedbox.Instance) bool {
		return slices.ContainsFunc(off, func(o offApp) bool { return o.Name == inst.Name })
	})
}

// valuesWithout is the values offEdits will write, as the chart reads them (#546).
func valuesWithout(values map[string]any, off []offApp) map[string]any {
	running := seedbox.Instances(values)
	out := maps.Clone(values)
	apps, _ := values["apps"].(map[string]any)
	apps = maps.Clone(apps)
	out["apps"] = apps
	for _, o := range off {
		cfg, _ := apps[o.App].(map[string]any)
		cfg = maps.Clone(cfg)
		apps[o.App] = cfg
		if !slices.ContainsFunc(stillOn(running, off), func(inst seedbox.Instance) bool { return inst.App == o.App }) {
			cfg["enabled"] = false
			continue
		}
		list, _ := cfg["instances"].([]any)
		list = slices.Clone(list)
		for i := range list {
			inst, _ := list[i].(map[string]any)
			suffix, _ := inst["suffix"].(string)
			if (appTarget{App: o.App, Suffix: suffix}).Name() == o.Name {
				inst = maps.Clone(inst)
				inst["enabled"] = false
				list[i] = inst
			}
		}
		cfg["instances"] = list
	}
	return out
}

func offEdits(running []seedbox.Instance, off []offApp) []seedbox.Edit {
	var edits []seedbox.Edit
	done := map[string]bool{}
	for _, o := range off {
		if done[o.App] {
			continue
		}
		done[o.App] = true
		left := []string{}
		for _, inst := range stillOn(running, off) {
			if inst.App == o.App {
				left = append(left, inst.Name)
			}
		}
		if len(left) == 0 {
			edits = append(edits, seedbox.Edit{Path: "apps." + o.App + ".enabled", Value: false})
			continue
		}
		edits = append(edits, seedbox.Edit{Path: "apps." + o.App + "." + seedbox.ValuesRunKey, Value: left})
	}
	return edits
}

func migrateStart(o *migrateApplyFlags, chart release.Chart, cat *catalog.Catalog, kc, namespace string, versions []apply.AppVersion, out say.Reporter) (startWithout, error) {
	w, err := update.NewWorkloads(kc, namespace, release.ReleaseName)
	if err != nil {
		return startWithout{}, err
	}
	accepts, err := chart.Accepts(namespace)
	if err != nil {
		return startWithout{}, err
	}
	return startWithout{
		out:      out,
		versions: versions,
		install: func(ctx context.Context) (release.Result, error) {
			return migrateRelease(ctx, o, chart, kc, out)
		},
		started: func(ctx context.Context) ([]update.Broken, bool, error) {
			return update.Started(ctx, w.Instances, update.StartWait{Report: out})
		},
		turnOff: func(broken []update.Broken) ([]offApp, error) {
			sb, err := migrateSeedbox(*o.grantPath, *o.valuesPath, cat)
			if err != nil {
				return nil, err
			}
			values, err := sb.Effective(seedbox.Chart{Values: chart.Values, Schema: chart.Schema})
			if err != nil {
				return nil, err
			}
			off := planOff(cat, values, broken, accepts)
			if len(off) == 0 {
				return nil, nil
			}
			return off, sb.SetValues(offEdits(seedbox.Instances(values), off))
		},
	}, nil
}
