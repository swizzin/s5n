package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var (
	link      = regexp.MustCompile(`https?://\S+`)
	issue     = regexp.MustCompile(`(^|[\s(,])([\w.-]+/[\w.-]+)?#[1-9]\d*\b`)
	rfc       = regexp.MustCompile(`\bRFC ?\d+\b`)
	fileLine  = regexp.MustCompile(`\b[\w./-]+\.[A-Za-z]\w*:\d+`)
	version   = regexp.MustCompile(`(\b|_|\bgo|\bv)\d+(\.\d+)+|(\bat |@)[0-9a-f]{7,40}\b`)
	directive = regexp.MustCompile(`^//([a-z]+:[a-z]|line |extern |export |nolint\b| \+build )`)
	marker    = regexp.MustCompile(`^// (Code generated .* DO NOT EDIT\.$|Deprecated: |(Unordered )?[Oo]utput:)`)
)

type comment struct {
	group int
	line  int
	first string
	start int
	end   int
	last  int
}

func isDirective(c *ast.Comment) bool {
	return directive.MatchString(c.Text) || marker.MatchString(c.Text)
}

func cites(text string) bool {
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "\n//", "\n")), " ")
	return link.MatchString(text) || issue.MatchString(text) || rfc.MatchString(text) ||
		fileLine.MatchString(text) && version.MatchString(text)
}

func uncited(path string, src []byte) ([]comment, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	if ast.IsGenerated(f) {
		return nil, nil
	}
	kept := map[*ast.CommentGroup]bool{f.Doc: true}
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			for _, s := range g.Specs {
				if i := s.(*ast.ImportSpec); i.Path.Value == `"C"` {
					kept[g.Doc], kept[i.Doc] = true, true
				}
			}
		}
	}
	var out []comment
	for i, group := range f.Comments {
		if kept[group] {
			continue
		}
		var prose []*ast.Comment
		text := ""
		for _, c := range group.List {
			if marker.MatchString(c.Text) {
				prose = nil
				break
			}
			if !isDirective(c) {
				prose = append(prose, c)
				text += c.Text + "\n"
			}
		}
		if cites(text) {
			continue
		}
		for _, c := range prose {
			first, _, _ := strings.Cut(c.Text, "\n")
			out = append(out, comment{
				group: i, line: fset.PositionFor(c.Pos(), false).Line, last: fset.PositionFor(c.End(), false).Line, first: first,
				start: fset.PositionFor(c.Pos(), false).Offset, end: fset.PositionFor(c.End(), false).Offset,
			})
		}
	}
	return out, nil
}

type addedLine struct {
	text string
	hunk int
}

type lines map[string]map[int]addedLine

func (l lines) paths() []string {
	var out []string
	for p := range l {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

type change struct {
	added   lines
	removed map[string]bool
	old     []string
	edits   map[int]int
}

var (
	hunkHead    = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)
	commentLine = regexp.MustCompile(`^\s*(//|/\*)`)
	trailing    = regexp.MustCompile(`\S\s+(//|/\*)`)
)

func parseDiff(diff string) change {
	c := change{added: lines{}, removed: map[string]bool{}, edits: map[int]int{}}
	path, next, hunk, inHunk, inComment := "", 0, 0, false, false
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inHunk = false
		case !inHunk && strings.HasPrefix(line, "+++ "):
			path = strings.TrimPrefix(strings.TrimPrefix(line, "+++ "), "b/")
		case strings.HasPrefix(line, "@@ "):
			if m := hunkHead.FindStringSubmatch(line); m != nil {
				next, _ = strconv.Atoi(m[1])
				hunk++
				inHunk, inComment = true, false
			}
		case inHunk && strings.HasPrefix(line, "+"):
			if c.added[path] == nil {
				c.added[path] = map[int]addedLine{}
			}
			c.added[path][next] = addedLine{line[1:], hunk}
			next++
		case inHunk && strings.HasPrefix(line, "-"):
			text := line[1:]
			c.removed[strings.TrimSpace(text)] = true
			whole := commentLine.MatchString(text)
			switch at := trailing.FindStringSubmatchIndex(text); {
			case whole && inComment:
				c.old[len(c.old)-1] += "\n" + text
			case whole:
				c.old = append(c.old, text)
				c.edits[hunk]++
			case at != nil:
				c.old = append(c.old, text[at[2]:])
				c.edits[hunk]++
			}
			inComment = whole
		}
	}
	return c
}

func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func (c change) reworded(text string) bool {
	now := words(text)
	for _, old := range c.old {
		was := words(old)
		total, left, shared := len(now)+len(was), map[string]int{}, 0
		for _, w := range was {
			left[w]++
		}
		for _, w := range now {
			if left[w] > 0 {
				left[w]--
				shared++
			}
		}
		if shared > 0 && 4*shared >= total {
			return true
		}
	}
	return false
}

func (c change) uncited(path string, src []byte) ([]comment, error) {
	all, err := uncited(path, src)
	if err != nil {
		return nil, err
	}
	added := c.added[path]
	old := map[int]bool{}
	text := map[int]string{}
	for _, cm := range all {
		text[cm.group] += string(src[cm.start:cm.end]) + "\n"
		for n := cm.line; n <= cm.last; n++ {
			if l, ok := added[n]; !ok || c.removed[strings.TrimSpace(l.text)] {
				old[cm.group] = true
			}
		}
	}
	var out []comment
	last := -1
	for _, cm := range all {
		if old[cm.group] || cm.group == last {
			continue
		}
		last = cm.group
		if h := added[cm.line].hunk; c.edits[h] > 0 {
			c.edits[h]--
			continue
		}
		if c.reworded(text[cm.group]) {
			continue
		}
		out = append(out, cm)
	}
	return out, nil
}

func strip(path string, src []byte) ([]byte, int, error) {
	gone, err := uncited(path, src)
	if err != nil || len(gone) == 0 {
		return src, 0, err
	}
	out := src
	for _, c := range slices.Backward(gone) {
		start, end := c.start, c.end
		lineStart := bytes.LastIndexByte(out[:start], '\n') + 1
		lineEnd := len(out)
		if i := bytes.IndexByte(out[end:], '\n'); i >= 0 {
			lineEnd = end + i
		}
		before := bytes.TrimSpace(out[lineStart:start])
		after := bytes.TrimSpace(out[end:lineEnd])
		fill := ""
		switch {
		case len(before) == 0 && len(after) == 0:
			start, end = lineStart, min(lineEnd+1, len(out))
		case len(after) == 0:
			start, end = lineStart+len(bytes.TrimRight(out[lineStart:start], " \t")), lineEnd
		default:
			fill = " "
			if bytes.IndexByte(out[start:end], '\n') >= 0 {
				fill = "\n"
			}
		}
		out = slices.Concat(out[:start], []byte(fill), out[end:])
	}
	formatted, err := format.Source(out)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", path, err)
	}
	if err := sameCode(path, src, formatted); err != nil {
		return nil, 0, err
	}
	return formatted, len(gone), nil
}

func sameCode(path string, a, b []byte) error {
	before, err := tokens(path, a)
	if err != nil {
		return err
	}
	after, err := tokens(path, b)
	if err != nil {
		return err
	}
	if !slices.Equal(before, after) {
		return fmt.Errorf("%s: removing its comments would change its code", path)
	}
	return nil
}

func tokens(path string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	var s scanner.Scanner
	var errs scanner.ErrorList
	s.Init(fset.AddFile(path, -1, len(src)), src, errs.Add, scanner.ScanComments)
	var out []string
	for {
		_, tok, lit := s.Scan()
		switch tok {
		case token.EOF:
			return out, errs.Err()
		case token.COMMENT:
			if isDirective(&ast.Comment{Text: lit}) {
				out = append(out, lit)
			}
		case token.SEMICOLON:
			out = append(out, ";")
		default:
			out = append(out, tok.String()+" "+lit)
		}
	}
}
