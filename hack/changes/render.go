package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/hack/internal/appset"
	"github.com/swizzin/s5n/internal/catalog"
)

const (
	chartDir      = "charts/s5n"
	workloadsName = "templates/workloads.yaml"
	workloadsFile = chartDir + "/" + workloadsName
	groupsFile    = "hack/e2e/groups.yaml"
	appLabel      = "app.kubernetes.io/name"
	renderTimeout = 150 * time.Second
	maxLogic      = 8
)

//go:embed cell-values.yaml
var cellValues []byte

type installSet struct {
	app    string
	apps   []string
	values []string
}

type objects map[string]any

type renderer struct {
	ctx   context.Context
	dir   string
	names map[string]bool
	sets  []installSet
	done  map[string][]objects
	order []int
}

func (s selector) templateApps(c change, base, head string, names map[string]bool) (apps []string, lines []string, all bool) {
	if c.status != 'M' || s.chart == nil {
		return nil, []string{workloadsFile + " -> not on the allowlist: every app"}, true
	}
	apps, err := s.renderedApps(base, head, names)
	if err != nil {
		return nil, []string{workloadsFile + " -> " + err.Error() + ": every app"}, true
	}
	return apps, []string{workloadsFile + " -> " + strings.Join(apps, " ") + " (the installs whose render differs)"}, false
}

func (s selector) renderedApps(base, head string, names map[string]bool) ([]string, error) {
	before, err := s.read(base, workloadsFile)
	if err != nil || before == nil {
		return nil, errors.New("not in the base")
	}
	after, err := s.read(head, workloadsFile)
	if err != nil || after == nil {
		return nil, errors.New("not in the head")
	}
	groups, err := s.read(head, groupsFile)
	if err != nil || groups == nil {
		return nil, errors.New("no e2e groups in the head")
	}
	dir, err := os.MkdirTemp("", "s5n-changes-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := s.chart(head, dir); err != nil {
		return nil, fmt.Errorf("cannot read the head's chart: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), renderTimeout)
	defer cancel()
	r := &renderer{ctx: ctx, dir: dir, names: names, done: map[string][]objects{}}
	if err := r.installs(groups); err != nil {
		return nil, err
	}
	return r.apps(string(before), string(after))
}

func (r *renderer) installs(groups []byte) error {
	cat, err := catalog.Load(filepath.Join(r.dir, chartDir))
	if err != nil {
		return err
	}
	var doc struct {
		Groups []struct {
			Apps []string `yaml:"apps"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal(groups, &doc); err != nil {
		return fmt.Errorf("cannot parse %s: %w", groupsFile, err)
	}
	if len(doc.Groups) == 0 {
		return fmt.Errorf("%s names no group", groupsFile)
	}
	var sets []installSet
	for _, group := range doc.Groups {
		sets = append(sets, installSet{apps: group.Apps})
	}
	for _, app := range cat.Apps() {
		sets = append(sets, installSet{app: app.Name, apps: appset.Installed(cat, app.Name)})
	}
	values := filepath.Join(r.dir, "values.yaml")
	if err := os.WriteFile(values, cellValues, 0o600); err != nil {
		return err
	}
	for _, set := range sets {
		on := map[string]bool{}
		for _, app := range set.apps {
			on[app] = true
		}
		enabled := map[string]any{}
		for _, app := range cat.Apps() {
			enabled[app.Name] = map[string]any{"enabled": on[app.Name]}
		}
		raw, err := yaml.Marshal(map[string]any{"apps": enabled})
		if err != nil {
			return err
		}
		file := filepath.Join(r.dir, fmt.Sprintf("set-%d.yaml", len(r.sets)))
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			return err
		}
		plain := []string{"-f", values, "-f", file}
		signedIn := []string{"-f", values, "-f", file, "--set", "auth.oidc.gatewayIP=10.96.31.116"}
		r.sets = append(r.sets,
			installSet{app: set.app, apps: set.apps, values: signedIn},
			installSet{app: set.app, apps: set.apps, values: plain})
	}
	return nil
}

func (r *renderer) apps(before, after string) ([]string, error) {
	was, err := r.renderAll(before)
	if err != nil {
		return nil, fmt.Errorf("the base's template doesn't render: %w", err)
	}
	is, err := r.renderAll(after)
	if err != nil {
		return nil, fmt.Errorf("the head's template doesn't render: %w", err)
	}
	selected, owners := map[string]bool{}, map[string]bool{}
	for i, set := range r.sets {
		differ := false
		for key := range union(was[i], is[i]) {
			if reflect.DeepEqual(was[i][key], is[i][key]) {
				continue
			}
			differ = true
			for _, object := range []any{was[i][key], is[i][key]} {
				if object == nil {
					continue
				}
				app, ok := r.owner(object)
				if !ok {
					return nil, fmt.Errorf("%s names no app", key)
				}
				selected[app], owners[app] = true, true
			}
		}
		if differ && set.app != "" {
			selected[set.app] = true
		}
	}
	switch len(owners) {
	case 0:
		return nil, errors.New("no install's render differs")
	case 1:
	default:
		return nil, fmt.Errorf("it changes %d apps", len(owners))
	}
	r.order = r.changedFirst(was, is)
	if err := r.everyLineShows(before, after, is); err != nil {
		return nil, err
	}
	return sortedKeys(selected), nil
}

func (r *renderer) everyLineShows(before, after string, is []objects) error {
	now := withoutNotes(after)
	edits, err := r.edits(withoutNotes(before), now)
	if err != nil {
		return err
	}
	var logic []int
	for i, e := range edits {
		if e.logic() {
			logic = append(logic, i)
		}
	}
	if len(logic) > maxLogic {
		return fmt.Errorf("it changes %d template statements", len(logic))
	}
	for i, e := range edits {
		if e.text() == "" {
			continue
		}
		shows, err := r.shows(revert(now, edits[i:i+1]), is)
		switch {
		case err == nil:
		case e.logic():
			shows, err = r.logicShows(now, edits, logic, i, is)
		default:
			shows, err = r.shows(revert(now, textAround(edits, i)), is)
		}
		if r.ctx.Err() != nil {
			return fmt.Errorf("rendering took over %s", renderTimeout)
		}
		if err != nil {
			return fmt.Errorf("the change %q can't be checked on its own: %w", e.text(), err)
		}
		if !shows {
			return fmt.Errorf("no install renders the change %q", e.text())
		}
	}
	return nil
}

func (r *renderer) logicShows(now string, edits []edit, logic []int, i int, is []objects) (bool, error) {
	rendered := false
	try := func(set ...int) (bool, error) {
		sort.Ints(set)
		picked := make([]edit, 0, len(set))
		for _, k := range set {
			picked = append(picked, edits[k])
		}
		shows, err := r.shows(revert(now, picked), is)
		if err == nil && !shows {
			if block := edits[set[0] : set[len(set)-1]+1]; deleted(block) {
				shows, err = r.shows(revert(now, block), is)
			}
		}
		if err != nil {
			return true, r.ctx.Err()
		}
		rendered = true
		return shows, nil
	}
	for _, j := range logic {
		if j == i {
			continue
		}
		if shows, err := try(i, j); err != nil || !shows {
			return false, err
		}
	}
	if rendered {
		return true, nil
	}
	for a, j := range logic {
		for _, k := range logic[a+1:] {
			if j == i || k == i {
				continue
			}
			if shows, err := try(i, j, k); err != nil || !shows {
				return false, err
			}
		}
	}
	if !rendered {
		return false, errors.New("its block has no balanced revert")
	}
	return true, nil
}

func deleted(block []edit) bool {
	for i, e := range block {
		if e.now != "" || i > 0 && !block[i-1].touches(e) {
			return false
		}
	}
	return true
}

func textAround(edits []edit, i int) []edit {
	from, to := i, i+1
	for from > 0 && !edits[from-1].logic() && edits[from-1].touches(edits[from]) {
		from--
	}
	for to < len(edits) && !edits[to].logic() && edits[to-1].touches(edits[to]) {
		to++
	}
	return edits[from:to]
}

func (r *renderer) renderAll(template string) ([]objects, error) {
	if got, ok := r.done[template]; ok {
		return got, nil
	}
	chart, err := r.chartWith(template)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(chart) }()
	got, err := r.renderSets(chart, r.sets)
	if err == nil {
		r.done[template] = got
	}
	return got, err
}

func (r *renderer) shows(template string, is []objects) (bool, error) {
	chart, err := r.chartWith(template)
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(chart) }()
	for batch := range slices.Chunk(r.order, min(4, runtime.NumCPU())) {
		sets := make([]installSet, len(batch))
		for i, at := range batch {
			sets[i] = r.sets[at]
		}
		got, err := r.renderSets(chart, sets)
		if err != nil {
			return false, err
		}
		for i, at := range batch {
			if !reflect.DeepEqual(got[i], is[at]) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (r *renderer) changedFirst(was, is []objects) []int {
	order := make([]int, len(r.sets))
	for i := range order {
		order[i] = i
	}
	weight := func(i int) int {
		if reflect.DeepEqual(was[i], is[i]) {
			return len(r.names) + len(r.sets[i].apps)
		}
		return len(r.sets[i].apps)
	}
	slices.SortStableFunc(order, func(a, b int) int { return weight(a) - weight(b) })
	return order
}

func (r *renderer) chartWith(template string) (string, error) {
	chart, err := os.MkdirTemp(r.dir, "chart-")
	if err != nil {
		return "", err
	}
	if err := os.CopyFS(chart, os.DirFS(filepath.Join(r.dir, chartDir))); err != nil {
		return "", err
	}
	return chart, os.WriteFile(filepath.Join(chart, workloadsName), []byte(template), 0o600)
}

func (r *renderer) renderSets(chart string, sets []installSet) ([]objects, error) {
	out := make([]objects, len(sets))
	errs := make([]error, len(sets))
	slots := make(chan struct{}, runtime.NumCPU())
	var wg sync.WaitGroup
	for i, set := range sets {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			out[i], errs[i] = r.render(chart, set)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r *renderer) render(chart string, set installSet) (objects, error) {
	args := append([]string{"template", "s5n", chart, "--namespace", "s5n", "--show-only", workloadsName}, set.values...)
	cmd := exec.CommandContext(r.ctx, "helm", args...)
	cmd.Env = append(os.Environ(), "GOMAXPROCS=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if r.ctx.Err() != nil {
			return nil, r.ctx.Err()
		}
		return nil, fmt.Errorf("helm template (%s): %w: %s", strings.Join(set.apps, " "), err, strings.Join(strings.Fields(stderr.String()), " "))
	}
	return parseObjects(&stdout)
}

func parseObjects(manifest io.Reader) (objects, error) {
	out := objects{}
	dec := yaml.NewDecoder(manifest)
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if len(doc) == 0 {
			continue
		}
		key := fmt.Sprintf("%v %v", doc["kind"], at(doc, "metadata", "name"))
		if _, twice := out[key]; twice {
			return nil, fmt.Errorf("two objects are %s", key)
		}
		out[key] = doc
	}
}

func (r *renderer) owner(object any) (string, bool) {
	name, _ := at(object, "metadata", "labels", appLabel).(string)
	for app := name; app != ""; {
		if r.names[app] {
			return app, true
		}
		cut := strings.LastIndex(app, "-")
		if cut < 0 {
			break
		}
		app = app[:cut]
	}
	return "", false
}

func union(a, b objects) map[string]bool {
	keys := make(map[string]bool, len(a))
	for key := range a {
		keys[key] = true
	}
	for key := range b {
		keys[key] = true
	}
	return keys
}

var noteAction = regexp.MustCompile(`\s*\{\{- /\*(?s:.*?)\*/( -\}\}\s*|\}\})`)

func withoutNotes(template string) string {
	return noteAction.ReplaceAllStringFunc(template, func(note string) string {
		if strings.Count(note, "{{") > 1 {
			return note
		}
		return ""
	})
}

type edit struct {
	oldAt, newAt int
	old, now     string
}

var logicAction = regexp.MustCompile(`\{\{-?\s*(if|else|end|range|with|define|block|template|break|continue|\$[A-Za-z_][\w]*\s*(,|:?=))`)

func (e edit) logic() bool {
	return logicAction.MatchString(e.old) || logicAction.MatchString(e.now) ||
		strings.Count(e.old, "{{") != strings.Count(e.old, "}}") || strings.Count(e.now, "{{") != strings.Count(e.now, "}}")
}

func (e edit) touches(next edit) bool {
	return next.oldAt-e.oldAt <= 1 && next.newAt-e.newAt <= 1
}

func (e edit) text() string {
	if text := strings.TrimSpace(e.now); text != "" {
		return text
	}
	return strings.TrimSpace(e.old)
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func (r *renderer) edits(was, now string) ([]edit, error) {
	before, after := filepath.Join(r.dir, "before"), filepath.Join(r.dir, "after")
	if err := errors.Join(os.WriteFile(before, []byte(was), 0o600), os.WriteFile(after, []byte(now), 0o600)); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(r.ctx, "git", "diff", "--no-index", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", before, after)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return nil, fmt.Errorf("git diff --no-index: %w", err)
	}
	olds, news := strings.SplitAfter(was, "\n"), strings.SplitAfter(now, "\n")
	var edits []edit
	for line := range strings.Lines(string(out)) {
		m := hunkHeader.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		oldCount, newCount := count(m[2]), count(m[4])
		oldFrom, newFrom := start(number(m[1]), oldCount), start(number(m[3]), newCount)
		for i := range max(oldCount, newCount) {
			e := edit{oldAt: oldFrom + min(i, oldCount), newAt: newFrom + min(i, newCount)}
			if i < oldCount {
				e.old = olds[oldFrom+i]
			}
			if i < newCount {
				e.now = news[e.newAt]
			}
			edits = append(edits, e)
		}
	}
	if len(edits) == 0 {
		return nil, errors.New("only notes changed")
	}
	return edits, nil
}

func number(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func count(s string) int {
	if s == "" {
		return 1
	}
	return number(s)
}

func revert(now string, edits []edit) string {
	after := strings.SplitAfter(now, "\n")
	var out strings.Builder
	at := 0
	for _, e := range edits {
		out.WriteString(strings.Join(after[at:e.newAt], ""))
		out.WriteString(e.old)
		at = e.newAt
		if e.now != "" {
			at++
		}
	}
	out.WriteString(strings.Join(after[at:], ""))
	return out.String()
}

func start(line, count int) int {
	if count == 0 {
		return line
	}
	return line - 1
}
