package rpcfilter

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
)

// rTorrent 0.16.30 (f1db6e6) refuses d.directory.set to protected paths, including
// directory.default. Arrs, autobrr and Flood still append it for a default-directory
// add, so drop that one argument from a load.
const (
	defaultDirectoryQuery  = `<?xml version="1.0"?><methodCall><methodName>directory.default</methodName><params><param><value><string></string></value></param></params></methodCall>`
	defaultDirReplyLimit   = 64 << 10
	defaultDirQueryTimeout = 5 * time.Second
	methodDirectorySet     = "d.directory.set"
	methodDirectoryBaseSet = "d.directory_base.set"
	maxDefaultDirTreeNodes = maxElements

	elemMethodCall     = "methodCall"
	elemMethodResponse = "methodResponse"
	elemParam          = "param"
	elemString         = "string"
	elemName           = "name"
	elemMember         = "member"
	elemArray          = "array"
	elemData           = "data"
	elemStruct         = "struct"
	attrXMLNS          = "xmlns"
)

// xmlNode is one element of a request or reply and the byte span it occupies in
// the original document, so a rewrite can remove one argument and keep every
// other byte the caller sent.
type xmlNode struct {
	name     string
	start    int
	end      int
	text     strings.Builder
	pieces   int
	children []*xmlNode
}

// buildXMLTree reads a well-formed document into its elements with their byte
// spans. It refuses the same constructs the request parser does.
//
//nolint:gocognit // one token walk: every XML construct the parser accepts or refuses.
func buildXMLTree(body []byte) (*xmlNode, error) {
	d := xml.NewDecoder(bytes.NewReader(body))
	d.Strict = true
	var root *xmlNode
	var stack []*xmlNode
	nodes := 0
	for {
		off := d.InputOffset()
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			if len(stack) != 0 {
				return nil, errors.New("XML ended inside an element")
			}
			if root == nil {
				return nil, errors.New("XML holds no element")
			}
			return root, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Space != "" {
				return nil, fmt.Errorf("request puts <%s> in a namespace", t.Name.Local)
			}
			for _, a := range t.Attr {
				if a.Name.Space == attrXMLNS || a.Name.Local == attrXMLNS {
					return nil, errors.New("XML declares a namespace")
				}
			}
			nodes++
			if nodes > maxDefaultDirTreeNodes {
				return nil, errors.New("XML has too many elements")
			}
			n := &xmlNode{name: t.Name.Local, start: int(off)}
			if len(stack) == 0 {
				if root != nil {
					return nil, errors.New("XML holds more than one root element")
				}
				root = n
			} else {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, n)
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].name != t.Name.Local {
				return nil, fmt.Errorf("unexpected </%s>", t.Name.Local)
			}
			n := stack[len(stack)-1]
			n.end = int(d.InputOffset())
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) == 0 {
				if !isSpace(t) {
					return nil, errors.New("unexpected text outside the root element")
				}
				continue
			}
			top := stack[len(stack)-1]
			if top.name == elemString || top.name == elemName {
				top.text.Write(t)
				top.pieces++
			}
		case xml.Directive:
			return nil, errors.New("XML declares a DOCTYPE, which this filter does not accept")
		case xml.Comment:
			return nil, errors.New("XML carries a comment")
		case xml.ProcInst:
			if t.Target != "xml" {
				return nil, fmt.Errorf("XML carries a %q processing instruction", t.Target)
			}
		}
	}
}

// methodCallParams returns the single <params> element of a <methodCall>.
func methodCallParams(root *xmlNode) (*xmlNode, bool) {
	if root == nil || root.name != elemMethodCall || len(root.children) != 2 ||
		root.children[0].name != memberMethodName || root.children[1].name != memberParams {
		return nil, false
	}
	return root.children[1], true
}

// valueString decodes one <value> holding a single <string>.
func valueString(v *xmlNode) (string, bool) {
	if v == nil || v.name != elemValue || len(v.children) != 1 {
		return "", false
	}
	typed := v.children[0]
	if typed.name != elemString || len(typed.children) != 0 || typed.pieces > 1 {
		return "", false
	}
	return typed.text.String(), true
}

// paramValue returns a <param>'s one <value>.
func paramValue(p *xmlNode) (*xmlNode, bool) {
	if p == nil || p.name != elemParam || len(p.children) != 1 || p.children[0].name != elemValue {
		return nil, false
	}
	return p.children[0], true
}

// typedOfValue returns a <value>'s one typed child.
func typedOfValue(v *xmlNode) (*xmlNode, bool) {
	if v == nil || v.name != elemValue || len(v.children) != 1 {
		return nil, false
	}
	return v.children[0], true
}

func memberParts(m *xmlNode) (string, *xmlNode, bool) {
	if m == nil || m.name != elemMember || len(m.children) != 2 {
		return "", nil, false
	}
	var name string
	var seenName bool
	var v *xmlNode
	for _, child := range m.children {
		switch child.name {
		case elemName:
			if seenName || len(child.children) != 0 || child.pieces > 1 {
				return "", nil, false
			}
			name = child.text.String()
			seenName = true
		case elemValue:
			if v != nil {
				return "", nil, false
			}
			v = child
		default:
			return "", nil, false
		}
	}
	if !seenName || v == nil {
		return "", nil, false
	}
	return name, v, true
}

// normalizeDirPath collapses the path spellings rTorrent treats as one
// directory while keeping an absolute path distinct from a relative one.
func normalizeDirPath(p string) string { return path.Clean(p) }

// directoryLoadArg reports the directory-setting command a load argument names.
// Only d.directory.set can match the default; d.directory_base.set is collected
// so a load carrying one is left untouched.
func directoryLoadArg(text string) (value string, setter, ok bool) {
	cmd, err := readCommand(text)
	if err != nil || len(cmd.args) != 1 {
		return "", false, false
	}
	switch cmd.name {
	case methodDirectorySet:
		return cmd.args[0], true, true
	case methodDirectoryBaseSet:
		return cmd.args[0], false, true
	}
	return "", false, false
}

// loadRewritesDir says the profile rewrites a load's directory argument and
// the method is a load whose extra parameters are commands.
func (p *profile) loadRewritesDir(method string) bool {
	if p == nil || !p.rewriteDefaultDir || !strings.HasPrefix(method, "load.") {
		return false
	}
	r, ok := p.methods[method]
	return ok && len(r.lead) == 1 && r.rest == roleLoad
}

// loadDirArg is one directory-setting argument of a load and the byte span an
// XML rewrite removes when that argument is dropped.
type loadDirArg struct {
	start, end int
	value      string
	setter     bool // d.directory.set rather than d.directory_base.set
}

// loadDirGroup is the directory-setting arguments of one load call, in order.
type loadDirGroup []loadDirArg

type defaultDirTarget struct {
	start int
	end   int
	value string
}

// collectParamGroup collects the directory-setting arguments of a top-level
// load call, with each argument's <param> span.
func collectParamGroup(params []value, paramsNode *xmlNode) (loadDirGroup, bool) {
	if paramsNode == nil || len(paramsNode.children) != len(params) {
		return nil, false
	}
	var group loadDirGroup
	for i, node := range paramsNode.children {
		if node.name != elemParam || len(node.children) != 1 || node.children[0].name != elemValue {
			return nil, false
		}
		if i < 2 {
			continue
		}
		if params[i].kind != kindString {
			return nil, false
		}
		text, ok := valueString(node.children[0])
		if !ok || text != params[i].text {
			return nil, false
		}
		if value, setter, ok := directoryLoadArg(text); ok {
			group = append(group, loadDirArg{start: node.start, end: node.end, value: value, setter: setter})
		}
	}
	return group, true
}

// collectMulticallGroups returns one ordered directory-argument group per load
// call in the request. A multicall that sets directory.default itself is not
// rewritten: the default read before forwarding would not be the default the
// later load sees.
//
//nolint:gocognit // one multicall shape: the entry, its member order and its parameter array.
func collectMulticallGroups(p *profile, c *call, root *xmlNode) ([]loadDirGroup, bool) {
	if len(c.params) != 1 || c.params[0].kind != kindArray {
		return nil, false
	}
	paramsNode, ok := methodCallParams(root)
	if !ok || len(paramsNode.children) != 1 {
		return nil, false
	}
	valueNode, ok := paramValue(paramsNode.children[0])
	if !ok {
		return nil, false
	}
	typed, ok := typedOfValue(valueNode)
	if !ok || typed.name != elemArray || len(typed.children) != 1 || typed.children[0].name != elemData {
		return nil, false
	}
	items := typed.children[0].children
	entries := c.params[0].items
	if len(items) != len(entries) {
		return nil, false
	}
	var out []loadDirGroup
	for i, item := range items {
		entry := entries[i]
		if entry.kind != kindStruct || item.name != elemValue || len(item.children) != 1 || item.children[0].name != elemStruct {
			return nil, false
		}
		ms := item.children[0].children
		if len(ms) != len(entry.members) || len(entry.members) == 0 || len(entry.members) > 2 {
			return nil, false
		}
		name, nameValue, ok := memberParts(ms[0])
		if !ok || name != memberMethodName {
			return nil, false
		}
		innerName, ok := valueString(nameValue)
		if !ok || innerName != entry.members[0].value.text {
			return nil, false
		}
		if innerName == "directory.default.set" {
			return nil, false
		}
		if len(entry.members) == 1 || !p.loadRewritesDir(innerName) {
			continue
		}
		if entry.members[1].name != memberParams || entry.members[1].value.kind != kindArray {
			return nil, false
		}
		paramName, paramValueNode, ok := memberParts(ms[1])
		if !ok || paramName != memberParams {
			return nil, false
		}
		typed, ok := typedOfValue(paramValueNode)
		if !ok || typed.name != elemArray || len(typed.children) != 1 || typed.children[0].name != elemData {
			return nil, false
		}
		values := typed.children[0].children
		inner := entry.members[1].value.items
		if len(values) != len(inner) {
			return nil, false
		}
		var group loadDirGroup
		for j, v := range values {
			if v.name != elemValue || len(v.children) != 1 {
				return nil, false
			}
			if j < 2 {
				continue
			}
			if inner[j].kind != kindString {
				return nil, false
			}
			text, ok := valueString(v)
			if !ok || text != inner[j].text {
				return nil, false
			}
			if value, setter, ok := directoryLoadArg(text); ok {
				group = append(group, loadDirArg{start: v.start, end: v.end, value: value, setter: setter})
			}
		}
		if len(group) > 0 {
			out = append(out, group)
		}
	}
	return out, true
}

func collectDefaultDirGroups(p *profile, c *call, root *xmlNode) ([]loadDirGroup, bool) {
	if c == nil || root == nil || root.name != elemMethodCall {
		return nil, false
	}
	if c.method == methodMulticall {
		return collectMulticallGroups(p, c, root)
	}
	if !p.loadRewritesDir(c.method) {
		return nil, true
	}
	paramsNode, ok := methodCallParams(root)
	if !ok {
		return nil, false
	}
	group, ok := collectParamGroup(c.params, paramsNode)
	if !ok || len(group) == 0 {
		return nil, ok
	}
	return []loadDirGroup{group}, true
}

func removeSpans(body []byte, spans []defaultDirTarget) ([]byte, bool) {
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out bytes.Buffer
	last := 0
	for _, s := range spans {
		if s.start < last || s.end < s.start || s.end > len(body) {
			return nil, false
		}
		out.Write(body[last:s.start])
		last = s.end
	}
	out.Write(body[last:])
	return out.Bytes(), true
}

// parseDefaultDirectoryReply reads a directory.default methodResponse and
// returns its one non-empty string result.
func parseDefaultDirectoryReply(body []byte) (string, error) {
	if len(body) > defaultDirReplyLimit {
		return "", errors.New("the directory.default reply is larger than this filter reads")
	}
	root, err := buildXMLTree(body)
	if err != nil {
		return "", err
	}
	if root.name != elemMethodResponse || len(root.children) != 1 {
		return "", errors.New("the directory.default reply is not one methodResponse")
	}
	resp := root.children[0]
	if resp.name == "fault" {
		return "", errors.New("directory.default answered a fault")
	}
	if resp.name != memberParams || len(resp.children) != 1 || resp.children[0].name != elemParam {
		return "", errors.New("the directory.default reply carries no single parameter")
	}
	v, ok := paramValue(resp.children[0])
	if !ok {
		return "", errors.New("the directory.default reply carries no value")
	}
	dir, ok := valueString(v)
	if !ok {
		return "", errors.New("the directory.default reply is not a string")
	}
	if dir == "" || strings.ContainsRune(dir, 0) {
		return "", errors.New("directory.default answered no directory")
	}
	return dir, nil
}

func (f *Filter) daemonDefaultDirectory(ctx context.Context) (string, error) {
	timeout := f.opts.Timeout
	if timeout <= 0 || timeout > defaultDirQueryTimeout {
		timeout = defaultDirQueryTimeout
	}
	queryCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rep, err := f.roundTrip(queryCtx, []byte(defaultDirectoryQuery))
	if err != nil {
		return "", err
	}
	if rep.status != http.StatusOK {
		return "", fmt.Errorf("directory.default answered status %d", rep.status)
	}
	return parseDefaultDirectoryReply(rep.body)
}

// rewriteDefaultDirectory drops a load's d.directory.set argument when it names
// the daemon's own directory.default, then re-checks the rewritten call against
// the same profile. Any failure to read the default or rewrite the bytes leaves
// the caller's request unchanged.
func (f *Filter) rewriteDefaultDirectory(ctx context.Context, p *profile, c *call, body []byte) ([]byte, error) {
	return f.rewriteDefaultDirectoryWith(ctx, p, c, body, p.permit)
}

func groupsHaveSetter(groups []loadDirGroup) bool {
	for _, group := range groups {
		for _, arg := range group {
			if arg.setter {
				return true
			}
		}
	}
	return false
}

// defaultDirectoryDrops picks the matching d.directory.set arguments to remove.
// A trailing matching setter after a non-matching directory command is kept:
// dropping it would leave the earlier command in charge and move the load on
// 0.16.29, so that load is forwarded byte-exact.
func defaultDirectoryDrops(groups []loadDirGroup, want string) []defaultDirTarget {
	var drops []defaultDirTarget
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		var matches []defaultDirTarget
		allMatch := true
		lastMatch := false
		for i, a := range group {
			match := a.setter && normalizeDirPath(a.value) == want
			if match {
				matches = append(matches, defaultDirTarget{start: a.start, end: a.end, value: a.value})
			} else {
				allMatch = false
			}
			if i == len(group)-1 {
				lastMatch = match
			}
		}
		if len(matches) == 0 {
			continue
		}
		if !allMatch && lastMatch {
			continue
		}
		drops = append(drops, matches...)
	}
	return drops
}

func (f *Filter) rewriteDefaultDirectoryWith(ctx context.Context, p *profile, c *call, body []byte, permit func(*call) error) ([]byte, error) {
	if p == nil || !p.rewriteDefaultDir || c == nil || len(body) == 0 {
		return body, nil
	}
	if c.method != methodMulticall && !p.loadRewritesDir(c.method) {
		return body, nil
	}
	root, err := buildXMLTree(body)
	if err != nil {
		return body, nil
	}
	groups, ok := collectDefaultDirGroups(p, c, root)
	if !ok || len(groups) == 0 {
		return body, nil
	}
	if !groupsHaveSetter(groups) {
		return body, nil
	}
	def, err := f.daemonDefaultDirectory(ctx)
	if err != nil {
		return body, nil
	}
	drops := defaultDirectoryDrops(groups, normalizeDirPath(def))
	if len(drops) == 0 {
		return body, nil
	}
	newBody, ok := removeSpans(body, drops)
	if !ok {
		return body, nil
	}
	c2, err := parseRequest(bytes.NewReader(newBody))
	if err != nil {
		return body, nil
	}
	if err := permit(c2); err != nil {
		return nil, err
	}
	return newBody, nil
}
