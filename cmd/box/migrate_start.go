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
	"github.com/swizzin/s5n/internal/snapshot"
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
	// log is an app's last lines, read before the next install removes its pod (#576).
	log func(context.Context, string) []string
	// keep records why an app is off, for status and logs (#576).
	keep func(...snapshot.Off) error
	late *lateFailure
}

type lateFailure struct {
	say.Reporter
	failed func()
}

func (l *lateFailure) Start(op say.Op) say.Handle {
	h := l.Reporter.Start(op)
	if !strings.HasPrefix(op.Name, release.ReleaseName+" ") {
		return h
	}
	return lateHandle{Handle: h, late: l}
}

type lateHandle struct {
	say.Handle
	late *lateFailure
}

func (h lateHandle) Failed(err error) { h.late.failed = func() { h.Handle.Failed(err) } }

func (l *lateFailure) drop() { l.failed = nil }

func (l *lateFailure) show() {
	if l.failed != nil {
		l.failed()
	}
	l.drop()
}

type offApp struct {
	App, Name string
	Broken    update.Broken
	// Needs is set for an app that can start and needs these, which can't (#546).
	Needs []string
	Log   []string
}

func (s startWithout) run(ctx context.Context) (release.Result, error) {
	var off []offApp
	defer func() { s.report(off) }()
	defer s.late.show()
	again := true
	var made []release.AppPassword
	for {
		res, err := s.install(ctx)
		made = mergePasswords(made, res.Passwords)
		res.Passwords = slices.DeleteFunc(slices.Clone(made), func(p release.AppPassword) bool {
			return slices.ContainsFunc(off, func(o offApp) bool { return o.Name == p.App })
		})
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
			s.late.drop()
			continue
		}
		logs := map[string][]string{}
		for _, b := range broken {
			logs[b.App] = s.log(ctx, b.App)
		}
		more, terr := s.turnOff(broken)
		if terr != nil {
			return res, errors.Join(err, fmt.Errorf("box couldn't turn off what can't start: %w", terr))
		}
		if len(more) == 0 {
			return res, err
		}
		records := make([]snapshot.Off, 0, len(more))
		for i := range more {
			more[i].Log = logs[more[i].Name]
			row := s.row(more[i])
			records = append(records, snapshot.Off{Name: more[i].Name, Fact: row.Facts[0], Command: row.Command, Log: more[i].Log})
		}
		if kerr := s.keep(records...); kerr != nil {
			s.out.Warn(fmt.Sprintf("box status won't list the apps that are off: %v", kerr))
		}
		off = append(off, more...)
		s.late.drop()
		s.report(more)
	}
}

// mergePasswords keeps the last password each app got: a run that turns an app off installs
// more than once, and only the first install makes the others' (#575).
func mergePasswords(made, next []release.AppPassword) []release.AppPassword {
	for _, p := range next {
		if i := slices.IndexFunc(made, func(m release.AppPassword) bool { return m.App == p.App }); i >= 0 {
			made[i] = p
			continue
		}
		made = append(made, p)
	}
	return made
}

func (s startWithout) report(off []offApp) {
	for _, o := range off {
		s.out.Rows([]say.Row{s.row(o)})
		for _, line := range o.Log {
			s.out.Line("      " + line)
		}
	}
}

func (s startWithout) row(o offApp) say.Row {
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
		return row
	}
	if len(o.Log) > 0 {
		row.Why = "its settings are kept · its last log lines are below · fix it, then turn it on"
	}
	for _, v := range s.versions {
		if v.App == o.Name && v.Downgrade() {
			row.Facts = []string{fmt.Sprintf("couldn't start: s5n has %s, and its settings are from %s", v.Box, v.Source)}
			row.Why = fmt.Sprintf("its settings are kept · turn it on once s5n has %s or newer", v.Source)
		}
	}
	return row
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
	late := &lateFailure{Reporter: out}
	return startWithout{
		out:      out,
		late:     late,
		versions: versions,
		log:      func(ctx context.Context, name string) []string { return lastLines(ctx, w, name) },
		keep: func(off ...snapshot.Off) error {
			sb, err := migrateSeedbox(*o.grantPath, *o.valuesPath, cat)
			if err != nil {
				return err
			}
			root, err := update.ConfigRoot(sb)
			if err != nil {
				return err
			}
			return snapshot.AddOff(root, off...)
		},
		install: func(ctx context.Context) (release.Result, error) {
			return migrateRelease(ctx, o, chart, kc, late)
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
