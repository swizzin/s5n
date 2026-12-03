package setup

import (
	"errors"
	"fmt"
	"strings"

	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/seedbox"
)

// The qBittorrent preset: a choice written to the values file once, because the chart seeds
// a preset once and a later one would change nothing. After that `box preset` is the command.
const (
	presetApp     = "qbittorrent"
	presetKey     = "apps.qbittorrent.preset"
	presetFlag    = "--qbittorrent-preset"
	presetNone    = "none"
	presetDefault = "1g"
	presetChange  = "box preset qbittorrent <preset>"
)

// presetHelp is what each preset is for, in the question.
var presetHelp = map[string]string{
	"light": "a small server or a shared connection",
	"1g":    "a 1 Gbit connection",
	"10g+":  "10 Gbit or faster, with plenty of memory",
}

// presetPlan is what one run does about the preset: ask it, say what it is, or write an
// answer it already has.
type presetPlan struct {
	ask     bool
	options []Option
	def     string
	// chosen is the preset an earlier run wrote, said when the run asks nothing.
	settled bool
	chosen  string
	// value is the answer of a run that asks nothing, when write says there is one.
	write bool
	value string
}

// planPreset decides it, refusing a flag that cannot do what it says. A box from before the
// question starts on "none", and a migrated box gets no preset: both have settings of their
// own. The values key, empty or not, is the record that the choice was made.
func (d *Decision) planPreset(opts Options, sb *seedbox.Seedbox, apps []string, reRun bool) (presetPlan, error) {
	given := strings.TrimSpace(opts.QbittorrentPreset)
	if given != "" {
		if err := CheckPreset(given); err != nil {
			return presetPlan{}, fmt.Errorf("%s: %w", presetFlag, err)
		}
	}
	declared, err := seedbox.Declares(opts.Chart.Schema, "apps", presetApp, "preset")
	if err != nil {
		return presetPlan{}, err
	}
	if !declared {
		if given != "" {
			return presetPlan{}, fmt.Errorf("%s: this chart has no qBittorrent presets", presetFlag)
		}
		return presetPlan{}, nil
	}
	value, settled := lookupPath(sb.Values.Map(), presetKey)
	chosen := strings.TrimSpace(text(value))
	if opts.Adopting {
		if !settled && contains(opts.SwitchesOn, presetApp) {
			return presetPlan{write: true}, nil
		}
		return presetPlan{}, nil
	}
	if !contains(apps, presetApp) {
		if given != "" {
			return presetPlan{}, errors.New(presetFlag + ": qBittorrent is not one of this box's apps")
		}
		return presetPlan{}, nil
	}
	if settled {
		if given != "" && given != presetName(chosen) {
			return presetPlan{}, fmt.Errorf("%s %s: the preset is %s already, and box configure sets it once: change it with %s", presetFlag, given, presetName(chosen), presetChange)
		}
		return presetPlan{settled: true, chosen: chosen}, nil
	}
	if opts.Unattended {
		switch {
		case given != "":
			return presetPlan{write: true, value: presetValue(given)}, nil
		case reRun:
			return presetPlan{}, nil
		}
		return presetPlan{write: true, value: presetDefault}, nil
	}
	plan := presetPlan{ask: true, def: presetDefault}
	for _, name := range qbtconf.Presets() {
		plan.options = append(plan.options, Option{Value: name, Label: name, Help: presetHelp[name]})
	}
	if reRun {
		plan.def = presetNone
		plan.options = append(plan.options, Option{Value: presetNone, Label: presetNone, Help: "leave qBittorrent as it is"})
	}
	if given != "" {
		// A flag in guided mode is the starting answer, as every other one is.
		plan.def = given
		if given == presetNone && !reRun {
			plan.options = append(plan.options, Option{Value: presetNone, Label: presetNone, Help: "leave qBittorrent as it is"})
		}
	}
	return plan, nil
}

// askPreset carries the plan out and answers what the values file gets, nil for nothing.
func (d *Decision) askPreset(plan presetPlan) (*answer, error) {
	switch {
	case plan.settled:
		d.report().Fact("qBittorrent preset", presetName(plan.chosen)+"; change it with "+presetChange)
		return nil, nil
	case plan.write:
		return &answer{key: presetKey, value: plan.value, record: true}, nil
	case !plan.ask:
		return nil, nil
	}
	choice, err := d.Prompt.Select(Select{
		Key: presetKey, Prompt: "qBittorrent preset",
		Help:    "enter: " + plan.def + ". Written once; settings qBittorrent already has stay.",
		Options: plan.options, Default: plan.def,
	})
	if err != nil {
		return nil, err
	}
	return &answer{key: presetKey, value: presetValue(choice), record: true}, nil
}

// CheckPreset refuses a name --qbittorrent-preset cannot take.
func CheckPreset(name string) error {
	if name == presetNone {
		return nil
	}
	return qbtconf.ValidatePreset(name)
}

// presetValue is a choice as the values file holds it: none is the empty string.
func presetValue(name string) string {
	if name == presetNone {
		return ""
	}
	return name
}

// presetName is a stored preset as a person names it.
func presetName(value string) string {
	if value == "" {
		return presetNone
	}
	return value
}
