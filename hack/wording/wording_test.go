package wording

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var rules = []struct {
	name    string
	pattern *regexp.Regexp
	fix     string
}{
	{"semicolon", regexp.MustCompile(`[^\s;];[ \t]+\S|[^\s;]; $`), "write two sentences"},
	{"filler word", regexp.MustCompile(`(?i)\b(additionally|crucial(ly)?|delv(e|es|ing)|enhanc(e|es|ed|ing)|ensur(e|es|ed|ing)|robust(ly)?|seamless(ly)?|showcas(e|es|ed|ing)|leverag(e|es|ed|ing)|utili[sz](e|es|ed|ing)|in order to|simply|it is important to note)\b`), "say it plainly, or cut the word"},
}

var notProse = regexp.MustCompile(`(?m)^\s*(#|-- )|^\s*(SELECT|INSERT|UPDATE|DELETE|CREATE|DROP|BEGIN|PRAGMA|ATTACH)\b`)

const baselineFile = "testdata/baseline.txt"

func TestWhatBoxPrints(t *testing.T) {
	baseline := readBaseline(t, baselineFile)
	root := repoRoot(t)
	seen := map[string]bool{}
	for _, path := range boxFiles(t, root) {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range literals(t, rel, src) {
			for _, r := range rules {
				if notProse.MatchString(s.text) || !r.pattern.MatchString(s.text) {
					continue
				}
				key := strconv.Quote(s.text)
				seen[key] = true
				if !baseline[key] {
					t.Errorf("%s:%d: %s in text box prints: %s\n\t%s", rel, s.line, r.name, r.fix, key)
				}
			}
		}
	}
	if len(seen) == 0 {
		t.Fatal("no string matched a rule, not even one in the baseline: the scan is broken")
	}
	checkBaselineUsed(t, baselineFile, baseline, seen)
}

func readBaseline(t *testing.T, file string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	baseline := map[string]bool{}
	for line := range strings.Lines(string(raw)) {
		baseline[strings.TrimSuffix(line, "\n")] = true
	}
	return baseline
}

func checkBaselineUsed(t *testing.T, file string, baseline, seen map[string]bool) {
	t.Helper()
	for key := range baseline {
		if !seen[key] {
			t.Errorf("%s: this string is fixed or gone, so remove its line:\n\t%s", file, key)
		}
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func boxFiles(t *testing.T, root string) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-deps", "-f",
		`{{if and .Module .Module.Main}}{{$dir := .Dir}}{{range .GoFiles}}{{$dir}}/{{.}}{{"\n"}}{{end}}{{end}}`, "./cmd/box")
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	return slices.DeleteFunc(strings.Split(string(out), "\n"), func(s string) bool { return s == "" })
}

type literal struct {
	line int
	text string
}

func literals(t *testing.T, path string, src []byte) []literal {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var out []literal
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				text, err := strconv.Unquote(n.Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, literal{fset.Position(n.Pos()).Line, text})
			}
		}
		return true
	})
	return out
}

func TestRules(t *testing.T) {
	match := func(s string) string {
		for _, r := range rules {
			if !notProse.MatchString(s) && r.pattern.MatchString(s) {
				return r.name
			}
		}
		return ""
	}
	for text, want := range map[string]string{
		"no box here; run it":               "semicolon",
		"%s is pinned; ":                    "semicolon",
		"box ensures it runs":               "filler word",
		"no box here. Run it":               "",
		"the cluster box just installed":    "",
		"# box wrote this; edit box.yaml\n": "",
		"UPDATE users SET a = 1; SELECT 1":  "",
		"a\x1b[1;32mb":                      "",
		"text/html; charset=utf-8":          "semicolon",
	} {
		if got := match(text); got != want {
			t.Errorf("%q matched %q, want %q", text, got, want)
		}
	}
}
