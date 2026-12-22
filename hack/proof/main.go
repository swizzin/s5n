package main

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	mapFile      = "hack/proof/proof.yaml"
	helpDir      = "cmd/box/testdata/help"
	scenarioDir  = "hack/e2e/scenarios"
	driver       = "hack/e2e-box.sh"
	testWorkflow = ".github/workflows/test.yaml"
	anyCommand   = "any"

	nothing = "nothing"
	unit    = "unit test"
)

var levels = []string{nothing, unit, "made-up fixture", "real-source fixture", "cluster in CI", "real host"}

type scenario struct {
	Script string `yaml:"script"`
	CI     string `yaml:"ci"`
	Real   string `yaml:"real"`
}

type row struct {
	Do   string            `yaml:"do"`
	Run  []string          `yaml:"run"`
	Page string            `yaml:"page"`
	E2E  map[string]string `yaml:"e2e"`
	Unit []string          `yaml:"unit"`
	Gap  string            `yaml:"gap"`
}

type proofMap struct {
	Scenarios map[string]scenario `yaml:"scenarios"`
	Rows      []row               `yaml:"rows"`
}

func main() {
	m, err := load(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "proof:", err)
		os.Exit(1)
	}
	show(os.Stdout, m)
}

func load(root string) (proofMap, error) {
	var m proofMap
	raw, err := os.ReadFile(filepath.Join(root, mapFile))
	if err != nil {
		return m, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("%s: %w", mapFile, err)
	}
	return m, nil
}

func (m proofMap) level(r row) string {
	best := 0
	if len(r.Unit) > 0 {
		best = slices.Index(levels, unit)
	}
	for name := range r.E2E {
		best = max(best, slices.Index(levels, m.Scenarios[name].Real))
	}
	return levels[best]
}

func show(w io.Writer, m proofMap) {
	rows := slices.Clone(m.Rows)
	slices.SortStableFunc(rows, func(a, b row) int {
		return cmp.Compare(slices.Index(levels, m.level(a)), slices.Index(levels, m.level(b)))
	})
	last := ""
	for _, r := range rows {
		if l := m.level(r); l != last {
			fmt.Fprintf(w, "\n%s\n", l)
			last = l
		}
		fmt.Fprintf(w, "  %s\n", r.Do)
		for _, run := range r.Run {
			fmt.Fprintf(w, "      $ box %s\n", strings.Replace(run, anyCommand+" ", "<command> ", 1))
		}
		if r.Page != "" {
			fmt.Fprintf(w, "      %s\n", r.Page)
		}
		if r.Gap != "" {
			fmt.Fprintf(w, "      not proven: %s\n", r.Gap)
		}
	}
}

type findings []string

func (f *findings) add(format string, args ...any) { *f = append(*f, fmt.Sprintf(format, args...)) }

func (m proofMap) check(t tree) (findings, error) {
	var bad findings
	for _, r := range m.Rows {
		m.checkRow(&bad, r)
		if err := m.checkSteps(&bad, t, r); err != nil {
			return nil, err
		}
		if err := checkGoTests(&bad, t, r); err != nil {
			return nil, err
		}
	}
	if err := m.checkHelp(&bad, t.root); err != nil {
		return nil, err
	}
	if err := m.checkScenarios(&bad, t.root); err != nil {
		return nil, err
	}
	slices.Sort(bad)
	return bad, nil
}

func (m proofMap) checkRow(bad *findings, r row) {
	if r.Do == "" {
		bad.add("a row has no `do`")
	}
	if (len(r.Run) == 0) == (r.Page == "") {
		bad.add("%q: name either the commands in `run` or a `page`", r.Do)
	}
	if len(r.E2E)+len(r.Unit) == 0 && r.Gap == "" {
		bad.add("%q: name its proof in `e2e` or `unit`, or say what is missing in `gap`", r.Do)
	}
}

func (m proofMap) checkSteps(bad *findings, t tree, r row) error {
	for name, step := range r.E2E {
		s, ok := m.Scenarios[name]
		if !ok {
			bad.add("%q: %s is no scenario in `scenarios`", r.Do, name)
			continue
		}
		sh, err := t.read(s.Script)
		if err != nil {
			return err
		}
		if !sh.logs(step) {
			bad.add("%q: %s logs no step with %q", r.Do, s.Script, step)
		}
		for _, run := range r.Run {
			for _, missing := range sh.missing(run) {
				bad.add("%q: %s never runs `box %s` with %s. Move it to a row of its own", r.Do, name, run, missing)
			}
		}
	}
	return nil
}

func checkGoTests(bad *findings, t tree, r row) error {
	for _, ref := range r.Unit {
		ok, err := t.hasGoTest(ref)
		if err != nil {
			return err
		}
		if !ok {
			bad.add("%q: no Go test %q", r.Do, ref)
		}
	}
	return nil
}

func runs(lines []string) map[string]bool {
	out := map[string]bool{}
	for _, line := range lines {
		command, flags := splitRun(line)
		out[command] = true
		for _, f := range flags {
			out[command+" "+f] = true
		}
	}
	return out
}

func (m proofMap) checkHelp(bad *findings, root string) error {
	screens, err := helpScreens(root)
	if err != nil {
		return err
	}
	var lines []string
	for _, r := range m.Rows {
		lines = append(lines, r.Run...)
	}
	mapped, onScreen := runs(lines), runs(screens)
	for run := range onScreen {
		_, flag, _ := strings.Cut(run, " --")
		if !mapped[run] && (flag == "" || !mapped[anyCommand+" --"+flag]) {
			bad.add("no row runs `box %s`", run)
		}
	}
	for _, screen := range screens {
		_, flags := splitRun(screen)
		for _, f := range flags {
			onScreen[anyCommand+" "+f] = true
		}
	}
	for run := range mapped {
		if !onScreen[run] && run != anyCommand {
			bad.add("`box %s` is on no help screen", run)
		}
	}
	return nil
}

func (m proofMap) checkScenarios(bad *findings, root string) error {
	workflow, err := os.ReadFile(filepath.Join(root, testWorkflow))
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, r := range m.Rows {
		for name := range r.E2E {
			used[name] = true
		}
	}
	mapped := map[string]bool{driver: true}
	for name, s := range m.Scenarios {
		mapped[s.Script] = true
		if !used[name] {
			bad.add("no row names the scenario %s", name)
		}
		if !slices.Contains(levels[2:], s.Real) {
			bad.add("scenario %s: `real` is %q, want one of %q", name, s.Real, levels[2:])
		}
		ci := cmp.Or(s.CI, `("`+name+`", `)
		if !workflowRuns(string(workflow), ci) {
			bad.add("scenario %s: %s does not run %q", name, testWorkflow, ci)
		}
	}
	for _, pattern := range []string{scenarioDir + "/*.sh", "hack/e2e-*.sh"} {
		paths, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil {
			return err
		}
		for _, path := range paths {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if !mapped[rel] {
				bad.add("%s is under no name in `scenarios`", rel)
			}
		}
	}
	return nil
}

func splitRun(run string) (command string, flags []string) {
	var words []string
	for _, w := range strings.Fields(run) {
		if strings.HasPrefix(w, "--") {
			flags = append(flags, w)
		} else {
			words = append(words, w)
		}
	}
	return strings.Join(words, " "), flags
}

var helpFlag = regexp.MustCompile(`(?m)^  (--[a-z0-9-]+)`)

func helpScreens(root string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(root, helpDir, "*.txt"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".txt")
		if name == "box" || name == "migrate" {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		screen := strings.Replace(name, "migrate-", "migrate ", 1)
		for _, f := range helpFlag.FindAllStringSubmatch(string(raw), -1) {
			screen += " " + f[1]
		}
		out = append(out, screen)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no help screen", helpDir)
	}
	return out, nil
}

type script struct {
	steps []string
	runs  map[string]bool
	words map[string]bool
}

type tree struct {
	root    string
	scripts map[string]script
}

func newTree(root string) tree { return tree{root: root, scripts: map[string]script{}} }

var notBox = regexp.MustCompile(`^(echo|grep|printf '%s|curl) |\$K |kubectl|grep -|\{ echo`)

func (t tree) read(path string) (script, error) {
	if s, ok := t.scripts[path]; ok {
		return s, nil
	}
	s := script{runs: map[string]bool{}, words: map[string]bool{}}
	raw, err := os.ReadFile(filepath.Join(t.root, path))
	if err != nil {
		return s, err
	}
	if strings.HasPrefix(path, scenarioDir) {
		shared, err := os.ReadFile(filepath.Join(t.root, driver))
		if err != nil {
			return s, err
		}
		raw = append(append(raw, '\n'), shared...)
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\\\n", " "), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, `log "`):
			s.steps = append(s.steps, line)
		case !notBox.MatchString(line):
			s.index(line)
		}
	}
	t.scripts[path] = s
	return s, nil
}

func (s script) logs(step string) bool {
	return step != "" && slices.ContainsFunc(s.steps, func(l string) bool { return strings.Contains(l, step) })
}

func (s script) index(line string) {
	words := strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t\"'();=", r) })
	box := false
	for i, w := range words {
		s.words[w] = true
		if box {
			s.runs[w] = true
			if i+1 < len(words) {
				s.runs[w+" "+words[i+1]] = true
			}
		}
		box = box || strings.Contains(strings.ToLower(w), "box")
	}
}

func (s script) missing(run string) []string {
	command, flags := splitRun(run)
	var out []string
	if command != anyCommand && !s.runs[command] {
		out = append(out, "that command")
	}
	for _, f := range flags {
		if !s.words[f] {
			out = append(out, f)
		}
	}
	return out
}

func workflowRuns(workflow, ci string) bool {
	for _, line := range strings.Split(workflow, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, ci) || strings.HasSuffix(line, " "+ci) {
			return true
		}
	}
	return false
}

func (t tree) hasGoTest(ref string) (bool, error) {
	dir, name, ok := strings.Cut(ref, " ")
	if !ok || !strings.HasPrefix(name, "Test") {
		return false, nil
	}
	files, err := filepath.Glob(filepath.Join(t.root, dir, "*_test.go"))
	if err != nil {
		return false, err
	}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			return false, err
		}
		if bytes.Contains(raw, []byte("\nfunc "+name+"(t *testing.T)")) {
			return true, nil
		}
	}
	return false, nil
}
