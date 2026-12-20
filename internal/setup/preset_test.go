package setup

import (
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/seedbox"
)

// presetPlanFor plans over the real chart's schema and a values file holding src.
func presetPlanFor(t *testing.T, src string, opts Options, apps []string, reRun bool) (presetPlan, *seedbox.Seedbox, *Decision, error) {
	t.Helper()
	h := newHarness(t)
	if src != "" {
		write(t, h.valuesPath, src)
	}
	sb, err := loadSeedbox(h.grantPath, h.valuesPath)
	if err != nil {
		t.Fatal(err)
	}
	opts.Chart = chartAt(t, "../../charts/s5n")
	plan, err := h.decision.planPreset(opts, sb, apps, reRun)
	return plan, sb, h.decision, err
}

func optionValues(options []Option) string {
	values := make([]string, 0, len(options))
	for _, o := range options {
		values = append(values, o.Value)
	}
	return strings.Join(values, " ")
}

func TestPresetPlan(t *testing.T) {
	qbt := []string{presetApp}
	stored := "apps:\n  qbittorrent:\n    preset: light\n"
	cases := []struct {
		name    string
		values  string
		opts    Options
		apps    []string
		reRun   bool
		options string // the question's choices, "" for no question
		def     string
		write   bool
		value   string
		settled bool
		refusal string
	}{
		{name: "a new box is asked", apps: qbt, options: "light 1g 10g+", def: "1g"},
		{name: "an existing box may keep what it has", apps: qbt, reRun: true, options: "light 1g 10g+ none", def: "none"},
		{name: "a flag is the starting answer", apps: qbt, opts: Options{QbittorrentPreset: "10g+"}, options: "light 1g 10g+", def: "10g+"},
		{name: "none by flag is a choice on a new box", apps: qbt, opts: Options{QbittorrentPreset: "none"}, options: "light 1g 10g+ none", def: "none"},
		{name: "a box without qBittorrent is not asked", apps: []string{"sonarr"}},
		{name: "a chosen preset is not asked again", values: stored, apps: qbt, reRun: true, settled: true},
		{name: "none is a choice too", values: "apps:\n  qbittorrent:\n    preset: \"\"\n", apps: qbt, reRun: true, settled: true},
		{name: "unattended new box", apps: qbt, opts: Options{Unattended: true}, write: true, value: "1g"},
		{name: "unattended new box, another preset", apps: qbt, opts: Options{Unattended: true, QbittorrentPreset: "light"}, write: true, value: "light"},
		{name: "unattended new box, none", apps: qbt, opts: Options{Unattended: true, QbittorrentPreset: "none"}, write: true},
		{name: "unattended existing box changes nothing", apps: qbt, reRun: true, opts: Options{Unattended: true}},
		{name: "unattended existing box, by flag", apps: qbt, reRun: true, opts: Options{Unattended: true, QbittorrentPreset: "10g+"}, write: true, value: "10g+"},
		{name: "the flag repeated is fine", values: stored, apps: qbt, reRun: true, opts: Options{Unattended: true, QbittorrentPreset: "light"}, settled: true},
		{name: "a migration records no preset", opts: Options{Unattended: true, Adopting: true, SwitchesOn: qbt}, write: true},
		{name: "a migration without qBittorrent records nothing", opts: Options{Adopting: true, SwitchesOn: []string{"sonarr"}}},
		{name: "a second preset is refused", values: stored, apps: qbt, reRun: true, opts: Options{QbittorrentPreset: "10g+"}, refusal: "box preset qbittorrent"},
		{name: "none over a preset is refused", values: stored, apps: qbt, reRun: true, opts: Options{QbittorrentPreset: "none"}, refusal: "the preset is light already"},
		{name: "a flag without the app is refused", apps: []string{"sonarr"}, opts: Options{QbittorrentPreset: "1g"}, refusal: "not one of this box's apps"},
		{name: "an unknown name is refused", apps: qbt, opts: Options{QbittorrentPreset: "2g"}, refusal: "unknown preset"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plan, _, _, err := presetPlanFor(t, c.values, c.opts, c.apps, c.reRun)
			if c.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), c.refusal) {
					t.Fatalf("err = %v, want %q", err, c.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan.ask != (c.options != "") || optionValues(plan.options) != c.options || plan.def != c.def {
				t.Fatalf("question = %v %q default %q, want %q default %q", plan.ask, optionValues(plan.options), plan.def, c.options, c.def)
			}
			if plan.write != c.write || plan.value != c.value || plan.settled != c.settled {
				t.Fatalf("plan = %+v", plan)
			}
		})
	}
}

// The preset plan is decided from the chart release being configured; an older
// chart schema without the key is no longer a reason to skip the question.
func TestPresetIsPlannedWhateverTheChartsSchema(t *testing.T) {
	h := newHarness(t)
	sb, err := loadSeedbox(h.grantPath, h.valuesPath)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Chart: chartAt(t, h.chartDir)}
	plan, err := h.decision.planPreset(opts, sb, []string{presetApp}, false)
	if err != nil {
		t.Fatalf("planPreset: %v", err)
	}
	if !plan.ask || plan.def != presetDefault {
		t.Fatalf("plan = %+v, want the preset question over a chart without the key", plan)
	}
}

// none is written as an empty key, and the next run reads that as the choice made.
func TestPresetNoneIsRecordedOnce(t *testing.T) {
	plan, sb, d, err := presetPlanFor(t, "", Options{}, []string{presetApp}, true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.askPreset(plan)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.value != "" || !got.record {
		t.Fatalf("answer = %+v, want a recorded empty preset", got)
	}
	if _, _, err := d.writeFiles(Options{GrantPath: sb.Grant.Path, ValuesPath: sb.Values.Path}, sb, nil, map[string]any{}, nil, []answer{*got}); err != nil {
		t.Fatal(err)
	}
	again, err := loadSeedbox(sb.Grant.Path, sb.Values.Path)
	if err != nil {
		t.Fatal(err)
	}
	next, err := d.planPreset(Options{Chart: chartAt(t, "../../charts/s5n")}, again, []string{presetApp}, true)
	if err != nil || next.ask || !next.settled {
		t.Fatalf("the next run's plan = %+v, %v", next, err)
	}
}
