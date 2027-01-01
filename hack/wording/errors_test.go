package wording

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"testing"
)

const (
	sentenceWords     = 15
	errorWords        = 30
	errorBaselineFile = "testdata/errors.txt"
)

var (
	sentenceEnd = regexp.MustCompile(`[.:;]\s+`)
	aside       = regexp.MustCompile(`\([^)]*\)`)
	dash        = regexp.MustCompile(`\s(--|—)\s`)
	plainWord   = regexp.MustCompile(`\b[a-z]{2,}\b`)
)

func errorFault(text string) (name, fix string) {
	for _, in := range aside.FindAllString(text, -1) {
		if len(plainWord.FindAllString(in, -1)) > 3 {
			return "aside", "cut what is in the brackets, or make it a sentence"
		}
	}
	if dash.MatchString(text) {
		return "dash", "write two sentences"
	}
	for _, sentence := range sentenceEnd.Split(text, -1) {
		if words(sentence) > sentenceWords {
			return "long sentence", "say it in " + strconv.Itoa(sentenceWords) + " words, or write two sentences"
		}
	}
	if words(text) > errorWords {
		return "long error", "say what failed and what to do, in " + strconv.Itoa(errorWords) + " words"
	}
	return "", ""
}

func TestWhatErrorsSay(t *testing.T) {
	baseline := readBaseline(t, errorBaselineFile)
	root := repoRoot(t)
	fset := token.NewFileSet()
	seen := map[string]bool{}
	found := 0
	for _, files := range boxPackages(t, root, fset) {
		for _, e := range facts(files, (*rowScan).scanErrors) {
			found++
			name, fix := errorFault(e.text)
			if name == "" {
				continue
			}
			key := strconv.Quote(e.text)
			seen[key] = true
			if !baseline[key] {
				t.Errorf("%s: %s in an error box prints: %s\n\t%s", place(t, root, fset, e.pos), name, fix, key)
			}
		}
	}
	if found < 1000 {
		t.Fatalf("found %d errors in box: the scan is broken", found)
	}
	checkBaselineUsed(t, errorBaselineFile, baseline, seen)
}

func (s *rowScan) scanErrors(fn *ast.FuncDecl) {
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if len(n.Args) > 0 && (isCall(n, "errors", "New") || isCall(n, "fmt", "Errorf")) {
				s.add(n.Args[0], fn)
			}
		case *ast.CompositeLit:
			if !isSubject(n.Type) {
				return true
			}
			for _, e := range n.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok && isName(kv.Key, "Facts") {
					s.list(kv.Value, fn)
				}
			}
		}
		return true
	})
}

func isCall(c *ast.CallExpr, pkg, name string) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	return ok && isName(sel.X, pkg) && sel.Sel.Name == name
}

func TestErrorFault(t *testing.T) {
	for text, want := range map[string]string{
		"%s and %s can't both use port %d. Change one, then run `sudo box apply`": "",
		"box didn't install this cluster, so it can't enable IPv6":                "",
		"read %s (%w)": "",
		"couldn't read the plan (the file is made by box migrate plan)":                                 "aside",
		"k0s failed to start -- read its log":                                                           "dash",
		"k0s failed to start — read its log":                                                            "dash",
		"the run stopped and nothing was moved and the old server is still there for you to go back to": "long sentence",
		"one two three four five six. one two three four five six. one two three four five six. one two three four five six. one two three four five six. one": "long error",
	} {
		if got, _ := errorFault(text); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestErrorsFound(t *testing.T) {
	const src = `package p

const why = "from a const"

var errTop = errors.New("outside a function")

func f(err error) error {
	_ = say.Row{Facts: []string{"a row is not an error"}}
	_ = say.Subject{Facts: []string{"from a subject"}, Err: errors.New(why)}
	return fmt.Errorf("from "+"a format: %w", err)
}
`
	file, err := parser.ParseFile(token.NewFileSet(), "p.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range facts([]*ast.File{file}, (*rowScan).scanErrors) {
		got = append(got, e.text)
	}
	slices.Sort(got)
	want := []string{"from a const", "from a format: %w", "from a subject", "outside a function"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
