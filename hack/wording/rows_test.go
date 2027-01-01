package wording

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const rowWords = 6

var (
	explains  = regexp.MustCompile(`(?i)\b(so|because|even if)\b`)
	quotedCmd = regexp.MustCompile("`[^`]*`")
	hasWord   = regexp.MustCompile(`[\pL\pN]`)
)

func rowFault(fact string) (name, fix string) {
	if explains.MatchString(fact) {
		return "explaining word", "say what happened, and cut the reason"
	}
	for part := range strings.SplitSeq(fact, " · ") {
		if words(part) > rowWords {
			return "long row", "say it in " + strconv.Itoa(rowWords) + " words or fewer"
		}
	}
	return "", ""
}

func words(text string) int {
	n := 0
	for w := range strings.FieldsSeq(quotedCmd.ReplaceAllString(text, "x")) {
		if hasWord.MatchString(w) {
			n++
		}
	}
	return n
}

func TestWhatRowsSay(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	rows := 0
	for _, files := range boxPackages(t, root, fset) {
		for _, fact := range rowFacts(files) {
			rows++
			name, fix := rowFault(fact.text)
			if name == "" {
				continue
			}
			t.Errorf("%s: %s in a row box prints: %s\n\t%q", place(t, root, fset, fact.pos), name, fix, fact.text)
		}
	}
	if rows < 100 {
		t.Fatalf("found %d row facts in box: the scan is broken", rows)
	}
}

func boxPackages(t *testing.T, root string, fset *token.FileSet) map[string][]*ast.File {
	t.Helper()
	packages := map[string][]*ast.File{}
	for _, path := range boxFiles(t, root) {
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		packages[filepath.Dir(path)] = append(packages[filepath.Dir(path)], f)
	}
	return packages
}

func place(t *testing.T, root string, fset *token.FileSet, at token.Pos) string {
	t.Helper()
	pos := fset.Position(at)
	rel, err := filepath.Rel(root, pos.Filename)
	if err != nil {
		t.Fatal(err)
	}
	return rel + ":" + strconv.Itoa(pos.Line)
}

type rowFact struct {
	pos  token.Pos
	text string
}

type rowScan struct {
	consts map[string]ast.Expr
	funcs  map[string]*ast.FuncDecl
	facts  []rowFact
	lists  []string
}

func rowFacts(files []*ast.File) []rowFact {
	return facts(files, (*rowScan).scan)
}

func facts(files []*ast.File, scan func(*rowScan, *ast.FuncDecl)) []rowFact {
	s := &rowScan{consts: map[string]ast.Expr{}, funcs: map[string]*ast.FuncDecl{}}
	var bodies []*ast.FuncDecl
	for _, f := range files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					s.funcs[d.Name.Name] = d
				}
				if d.Body != nil {
					bodies = append(bodies, d)
				}
			case *ast.GenDecl:
				switch d.Tok {
				case token.CONST:
					s.addConsts(d)
				case token.VAR:
					bodies = append(bodies, &ast.FuncDecl{Body: &ast.BlockStmt{List: []ast.Stmt{&ast.DeclStmt{Decl: d}}}})
				}
			}
		}
	}
	for _, fn := range bodies {
		scan(s, fn)
	}
	return s.facts
}

func (s *rowScan) addConsts(d *ast.GenDecl) {
	for _, spec := range d.Specs {
		v, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range v.Names {
			if i < len(v.Values) {
				s.consts[name.Name] = v.Values[i]
			}
		}
	}
}

func (s *rowScan) scan(fn *ast.FuncDecl) {
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if isSubject(n.Type) {
				return false
			}
			for _, e := range n.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok && isName(kv.Key, "Facts") {
					s.list(kv.Value, fn)
				}
			}
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				return true
			}
			for i, l := range n.Lhs {
				if sel, ok := l.(*ast.SelectorExpr); ok && sel.Sel.Name == "Facts" {
					s.list(n.Rhs[i], fn)
				}
			}
		}
		return true
	})
}

func (s *rowScan) list(e ast.Expr, fn *ast.FuncDecl) {
	switch e := e.(type) {
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			s.add(elt, fn)
		}
	case *ast.CallExpr:
		if isName(e.Fun, "append") {
			s.list(e.Args[0], fn)
			for i, arg := range e.Args[1:] {
				if e.Ellipsis.IsValid() && i == len(e.Args)-2 {
					s.list(arg, fn)
				} else {
					s.add(arg, fn)
				}
			}
		} else if id, ok := e.Fun.(*ast.Ident); ok {
			s.returnedList(id.Name)
		}
	case *ast.Ident:
		key := strconv.Itoa(int(fn.Body.Pos())) + e.Name
		if slices.Contains(s.lists, key) {
			return
		}
		s.lists = append(s.lists, key)
		for _, v := range assigned(fn, e.Name) {
			s.list(v, fn)
		}
	}
}

func (s *rowScan) returnedList(name string) {
	fn := s.funcs[name]
	if fn == nil || fn.Body == nil || slices.Contains(s.lists, name) {
		return
	}
	s.lists = append(s.lists, name)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) > 0 {
			s.list(r.Results[0], fn)
		}
		return true
	})
}

func (s *rowScan) add(e ast.Expr, fn *ast.FuncDecl) {
	for _, text := range s.texts(e, fn, nil) {
		f := rowFact{e.Pos(), text}
		if !slices.Contains(s.facts, f) {
			s.facts = append(s.facts, f)
		}
	}
}

func (s *rowScan) texts(e ast.Expr, fn *ast.FuncDecl, inside []string) []string {
	var out []string
	switch e := e.(type) {
	case *ast.BasicLit:
		if text, err := strconv.Unquote(e.Value); err == nil {
			out = []string{text}
		}
	case *ast.ParenExpr:
		out = s.texts(e.X, fn, inside)
	case *ast.BinaryExpr:
		for _, l := range s.texts(e.X, fn, inside) {
			for _, r := range s.texts(e.Y, fn, inside) {
				out = append(out, l+r)
			}
		}
	case *ast.Ident:
		out = s.named(e.Name, fn, inside)
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(e.Args) > 0 {
			out = s.texts(e.Args[0], fn, inside)
		} else if id, ok := e.Fun.(*ast.Ident); ok {
			out = s.returned(id.Name, inside)
		}
	}
	if len(out) == 0 {
		return []string{"%s"}
	}
	return out
}

func (s *rowScan) named(name string, fn *ast.FuncDecl, inside []string) []string {
	if slices.Contains(inside, name) {
		return nil
	}
	inside = append(slices.Clone(inside), name)
	if c, ok := s.consts[name]; ok {
		return s.texts(c, fn, inside)
	}
	var out []string
	for _, v := range assigned(fn, name) {
		out = append(out, s.texts(v, fn, inside)...)
	}
	return out
}

func (s *rowScan) returned(name string, inside []string) []string {
	fn, call := s.funcs[name], name+"()"
	if fn == nil || fn.Body == nil || slices.Contains(inside, call) {
		return nil
	}
	calls := slices.DeleteFunc(slices.Clone(inside), func(n string) bool { return !strings.HasSuffix(n, "()") })
	calls = append(calls, call)
	var out []string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
			out = append(out, s.texts(r.Results[0], fn, calls)...)
		}
		return true
	})
	return out
}

func assigned(fn *ast.FuncDecl, name string) []ast.Expr {
	var out []ast.Expr
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) == len(n.Rhs) && n.Tok != token.ADD_ASSIGN {
				for i, l := range n.Lhs {
					if isName(l, name) {
						out = append(out, n.Rhs[i])
					}
				}
			}
		case *ast.ValueSpec:
			for i, l := range n.Names {
				if l.Name == name && i < len(n.Values) {
					out = append(out, n.Values[i])
				}
			}
		}
		return true
	})
	return out
}

func isName(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func isSubject(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Subject"
}

func TestRowFault(t *testing.T) {
	for fact, want := range map[string]string{
		"off, so it still has the old password":     "explaining word",
		"stopped because the disk is full":          "explaining word",
		"kept even if it fails":                     "explaining word",
		"s5n is still using ports 80 and 443":       "long row",
		"password unchanged":                        "",
		"also sign out all browsers":                "",
		"%s → %s":                                   "",
		"run `sudo box migrate cutover` to finish":  "",
		"one two three four · five six seven eight": "",
	} {
		if got, _ := rowFault(fact); got != want {
			t.Errorf("%q: got %q, want %q", fact, got, want)
		}
	}
}

func TestRowFacts(t *testing.T) {
	const src = `package p

const stopped = "from a const"

func helper(n int) string {
	if n > 0 {
		return "from a helper"
	}
	return helper(n + 1)
}

func f(err error) {
	_ = []say.Row{{Name: "not a fact", Facts: []string{"from a literal", stopped, helper(1)}}}
	_ = say.Subject{Facts: []string{"an error is a sentence"}}
	var row say.Row
	row.Facts = []string{fmt.Sprintf("from %d verbs", 2)}
	row.Facts = append(row.Facts, "joined: "+err.Error())
	fact := "from a variable"
	fact = "then " + fact
	facts := []string{fact}
	facts = append(facts, "from an append")
	_ = say.Row{Facts: facts}
	_ = say.Row{Facts: listed(2)}
}

func listed(n int) []string {
	facts := []string{"from a list helper"}
	return append(facts, "from its append")
}
`
	file, err := parser.ParseFile(token.NewFileSet(), "p.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range rowFacts([]*ast.File{file}) {
		got = append(got, f.text)
	}
	slices.Sort(got)
	want := []string{
		"%s", "from %d verbs", "from a const", "from a helper", "from a list helper", "from a literal", "from a variable",
		"from an append", "from its append", "joined: %s", "then %s",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
