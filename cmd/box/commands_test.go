package main

// An output that names a command a person should run is a promise: box must have
// it. The dispatch table is the list of promises box keeps, so the table and every
// `box <word>` an output prints are checked against it.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// commandNames is every word `box <word>` runs, plus the two answered before the
// dispatch table: help is a request, version prints the build.
func commandNames(t *testing.T) map[string]bool {
	t.Helper()
	names := map[string]bool{"help": true, "version": true}
	for _, name := range dispatchCommands(t) {
		names[name] = true
	}
	if len(names) < 10 {
		t.Fatalf("the dispatch table parsed as %v: it found no commands", names)
	}
	return names
}

// aWord is a command's name as it is written after box.
var aWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// anArgument is a token that is not an English word, so a line holding it after a
// non-command is a command with a bad name rather than a sentence about box.
var anArgument = regexp.MustCompile(`^[a-zA-Z0-9_.%]+$`)

var (
	// backticked is a command quoted in a sentence, the house style for naming one.
	backticked = regexp.MustCompile("`\\s*(?:sudo )?box ([^`]*)`")
	// afterRun is a command an error message tells a person to run.
	afterRun = regexp.MustCompile(`\brun (?:sudo )?box ([a-z][a-z0-9-]*)`)
	// inParentheses names the command that does something, as in "guard not set
	// (box bootstrap sets it)": a parenthesis holds a fact, never a sentence.
	inParentheses = regexp.MustCompile(`\(\s*(?:sudo )?box ([a-z][a-z0-9-]*)`)
)

// TestEveryCommandAnOutputNamesExists reads every string box prints and refuses a
// `box <word>` the dispatch table has no word for. A line that begins a command,
// or one told to be run, is checked even when the word after box is an English
// word: only a plain word after a non-command makes the line a sentence about box
// ("box installs k0s", "box cannot read it").
func TestEveryCommandAnOutputNamesExists(t *testing.T) {
	names := commandNames(t)
	files, literals := 0, 0
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			files++
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil || !strings.Contains(s, "box ") {
					return true
				}
				literals++
				namedCommands(t, path, s, names)
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("read %s: %v", root, err)
		}
	}
	if files < 100 || literals < 50 {
		t.Fatalf("read %d files and %d box strings: the walk missed the tree", files, literals)
	}
}

// namedCommands checks one string's `box <word>` occurrences.
func namedCommands(t *testing.T, path, s string, names map[string]bool) {
	t.Helper()
	for _, m := range backticked.FindAllStringSubmatch(s, -1) {
		word := strings.Fields(m[1])[0]
		if !aWord.MatchString(word) {
			continue
		}
		if !names[word] {
			t.Errorf("%s: a command quoted as `box %s` is not one box has", path, m[1])
		}
	}
	for _, m := range afterRun.FindAllStringSubmatch(s, -1) {
		if !names[m[1]] {
			t.Errorf("%s: an output tells a person to run box %s, which box does not have", path, m[1])
		}
	}
	for _, m := range inParentheses.FindAllStringSubmatch(s, -1) {
		if !names[m[1]] {
			t.Errorf("%s: a parenthesis names box %s, which box does not have", path, m[1])
		}
	}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"$ ", "sudo "} {
			line = strings.TrimPrefix(line, prefix)
		}
		if !strings.HasPrefix(line, "box ") {
			continue
		}
		fields := strings.Fields(line[len("box "):])
		if len(fields) == 0 || !aWord.MatchString(fields[0]) || names[fields[0]] {
			continue
		}
		// A plain word after a word that is not a command reads as a sentence;
		// anything else is a command line whose name box does not have.
		if len(fields) > 1 && anArgument.MatchString(fields[1]) {
			continue
		}
		t.Errorf("%s: %q names box %s, which box does not have", path, line, fields[0])
	}
}

// aTableRow is one row of docs/box.md's command table: its command, and whether
// box has it.
var aTableRow = regexp.MustCompile("^\\| `box ([^`]*)` \\|.*\\| [DP] \\| (built|planned) \\|$")

// TestTheCommandTableIsHonest is #113's other half: a row marked built names a
// command the dispatch table has, and every command with a help page has a row,
// so a command cannot reach a release unlisted and a row cannot promise one box
// would refuse.
func TestTheCommandTableIsHonest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "box.md"))
	if err != nil {
		t.Fatal(err)
	}
	names := commandNames(t)
	documented := map[string]bool{}
	for i, line := range strings.Split(string(raw), "\n") {
		m := aTableRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		word := strings.Fields(m[1])[0]
		documented[word] = true
		if m[2] == "built" && !names[word] {
			t.Errorf("docs/box.md:%d marks box %s built, and box has no such command", i+1, word)
		}
	}
	if len(documented) < 10 {
		t.Fatalf("found %d rows: the command table was not read", len(documented))
	}
	for page := range helpPages {
		word := strings.Fields(page)[0]
		if !documented[word] {
			t.Errorf("box %s has a help page and no row in docs/box.md's command table", word)
		}
	}
}
