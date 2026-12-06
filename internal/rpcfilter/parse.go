package rpcfilter

import (
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// What one request may contain. The largest body a client sends is an Arr's
// d.multicall2 field list or a torrent file, so these are far above the shape a
// client produces and low enough that a crafted body cannot cost the pod much.
const (
	maxElements   = 4096
	maxValueDepth = 16
	maxMethodLen  = 128
)

// elemValue is the element name of a parameter or a value in it.
const elemValue = "value"

// parser wraps the decoder with the counting and refusals every element shares:
// a document that declares a DTD or carries an instruction is not XML-RPC, and
// encoding/xml's strict mode refuses an entity that no DTD declares, which is
// the whole of the expansion trick once the DTD itself is refused.
type parser struct {
	d     *xml.Decoder
	nodes int
	// seenName and seenParams are which parts of the <methodCall> were read.
	seenName, seenParams bool
}

func (p *parser) next() (xml.Token, error) {
	for {
		tok, err := p.d.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			p.nodes++
			if p.nodes > maxElements {
				return nil, errors.New("request has too many elements")
			}
			// encoding/xml drops a prefix into Name.Space and matches the rest;
			// rTorrent's tinyxml2 matches the whole name, so <a:methodName> is
			// a methodName here and not there. No client sends a namespace.
			if t.Name.Space != "" {
				return nil, fmt.Errorf("request puts <%s> in a namespace", t.Name.Local)
			}
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || a.Name.Local == "xmlns" {
					return nil, errors.New("request declares a namespace")
				}
			}
		case xml.Directive:
			return nil, errors.New("request declares a DOCTYPE, which this filter does not accept")
		case xml.ProcInst:
			if t.Target != "xml" {
				return nil, fmt.Errorf("request carries a %q processing instruction", t.Target)
			}
			continue
		case xml.Comment:
			// rTorrent reads a leaf's first text node only, so a comment
			// splits what it runs from what this filter would check.
			return nil, errors.New("request carries a comment")
		}
		return tok, nil
	}
}

// nextElement is next without the whitespace between elements: the Arrs indent
// every element (XDocument.ToString) and Python's xmlrpc.client puts each on its
// own line, and tinyxml2 keeps no whitespace-only text node there, so rTorrent
// reads both layouts as the compact one.
func (p *parser) nextElement() (xml.Token, error) {
	for {
		tok, err := p.next()
		if err != nil {
			return nil, err
		}
		if t, ok := tok.(xml.CharData); ok && isSpace(t) {
			continue
		}
		return tok, nil
	}
}

// parseRequest reads one XML-RPC methodCall. It keeps only what the policy has
// to see: the method name and the parameters as typed values.
func parseRequest(r io.Reader) (*call, error) {
	p := &parser{d: xml.NewDecoder(r)}
	p.d.Strict = true

	tok, err := p.nextElement()
	if err != nil {
		return nil, err
	}
	start, ok := tok.(xml.StartElement)
	if !ok || start.Name.Local != "methodCall" {
		return nil, errors.New("request has no <methodCall>")
	}

	c := &call{}
	for {
		tok, err := p.next()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if err := p.methodCallPart(t, c); err != nil {
				return nil, err
			}
		case xml.EndElement:
			if t.Name.Local != "methodCall" {
				return nil, fmt.Errorf("unexpected </%s>", t.Name.Local)
			}
			if _, err := p.nextElement(); !errors.Is(err, io.EOF) {
				return nil, errors.New("junk after </methodCall>")
			}
			if err := checkMethodName(c.method); err != nil {
				return nil, err
			}
			return c, nil
		case xml.CharData:
			if !isSpace(t) {
				return nil, errors.New("unexpected text in <methodCall>")
			}
		}
	}
}

// methodCallPart reads one element of a <methodCall>.
func (p *parser) methodCallPart(start xml.StartElement, c *call) error {
	var err error
	// rTorrent takes the first <methodName> and the first <params>
	// (rpc/xmlrpc_tinyxml2.cc:322-324,372 at v0.16.29) where encoding/xml would
	// hand this reader the last: one of each, the name first, so both read the
	// same call.
	switch start.Name.Local {
	case "methodName":
		if p.seenName {
			return errors.New("a <methodCall> holds one <methodName>")
		}
		p.seenName = true
		c.method, err = p.text(start)
		return err
	case "params":
		if !p.seenName {
			return errors.New("a <methodCall> names its methodName before its <params>")
		}
		if p.seenParams {
			return errors.New("a <methodCall> holds one <params>")
		}
		p.seenParams = true
		c.params, err = p.params()
		return err
	}
	return fmt.Errorf("unexpected <%s> in <methodCall>", start.Name.Local)
}

// checkMethodName keeps the name one rTorrent answers to: a letter, then
// letters, digits, '.', '_' and ':' as its command tables spell them, and
// printable ASCII only so the name a denial logs cannot carry a second line.
func checkMethodName(name string) error {
	if name == "" {
		return errors.New("methodName is empty")
	}
	if len(name) > maxMethodLen {
		return fmt.Errorf("methodName is longer than %d bytes", maxMethodLen)
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == ':':
		default:
			return fmt.Errorf("methodName %q holds a character no rTorrent command name has", name)
		}
	}
	return nil
}

func (p *parser) params() ([]value, error) {
	var out []value
	for {
		tok, err := p.next()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "param" {
				return nil, fmt.Errorf("unexpected <%s> in <params>", t.Name.Local)
			}
			v, err := p.param()
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		case xml.EndElement:
			if t.Name.Local != "params" {
				return nil, fmt.Errorf("unexpected </%s> in <params>", t.Name.Local)
			}
			return out, nil
		case xml.CharData:
			if !isSpace(t) {
				return nil, errors.New("unexpected text in <params>")
			}
		}
	}
}

func (p *parser) param() (value, error) {
	var out value
	seen := false
	for {
		tok, err := p.next()
		if err != nil {
			return value{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != elemValue || seen {
				return value{}, errors.New("a <param> holds exactly one <value>")
			}
			out, err = p.value(0)
			if err != nil {
				return value{}, err
			}
			seen = true
		case xml.EndElement:
			if t.Name.Local != "param" {
				return value{}, fmt.Errorf("unexpected </%s> in <param>", t.Name.Local)
			}
			if !seen {
				return value{}, errors.New("a <param> holds exactly one <value>")
			}
			return out, nil
		case xml.CharData:
			if !isSpace(t) {
				return value{}, errors.New("unexpected text in <param>")
			}
		}
	}
}

// value reads one <value>: exactly one typed element, then its end.
func (p *parser) value(depth int) (value, error) {
	if depth > maxValueDepth {
		return value{}, errors.New("values are nested too deeply")
	}
	tok, err := p.nextElement()
	if err != nil {
		return value{}, err
	}
	typed, ok := tok.(xml.StartElement)
	if !ok {
		return value{}, errUnexpected("value", tok)
	}
	out, err := p.typed(typed, depth)
	if err != nil {
		return value{}, err
	}
	tok, err = p.nextElement()
	if err != nil {
		return value{}, err
	}
	if end, ok := tok.(xml.EndElement); !ok || end.Name.Local != elemValue {
		return value{}, errors.New("a <value> holds exactly one typed value")
	}
	return out, nil
}

func (p *parser) typed(start xml.StartElement, depth int) (value, error) {
	switch start.Name.Local {
	case "string":
		s, err := p.text(start)
		return value{kind: kindString, text: s}, err
	case "int", "i4", "i8":
		s, err := p.text(start)
		if err != nil {
			return value{}, err
		}
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return value{}, fmt.Errorf("<%s> does not hold an integer: %q", start.Name.Local, s)
		}
		return value{kind: kindInt, number: n}, nil
	case "boolean":
		s, err := p.text(start)
		if err != nil {
			return value{}, err
		}
		switch strings.TrimSpace(s) {
		case "1":
			return value{kind: kindBool, truth: true}, nil
		case "0":
			return value{kind: kindBool}, nil
		}
		return value{}, fmt.Errorf("<boolean> holds neither 0 nor 1: %q", s)
	case "double":
		s, err := p.text(start)
		return value{kind: kindDouble, text: s}, err
	case "dateTime.iso8601":
		s, err := p.text(start)
		return value{kind: kindDate, text: s}, err
	case "base64":
		s, err := p.text(start)
		if err != nil {
			return value{}, err
		}
		decoded, err := base64.StdEncoding.DecodeString(stripSpace(s))
		if err != nil {
			return value{}, fmt.Errorf("<base64> does not hold base64: %w", err)
		}
		return value{kind: kindBase64, text: string(decoded)}, nil
	case "nil":
		if _, err := p.text(start); err != nil {
			return value{}, err
		}
		return value{kind: kindNil}, nil
	case "array":
		items, err := p.array(depth)
		return value{kind: kindArray, items: items}, err
	case "struct":
		members, err := p.structure(depth)
		return value{kind: kindStruct, members: members}, err
	}
	return value{}, fmt.Errorf("unexpected <%s> in a <value>", start.Name.Local)
}

func (p *parser) array(depth int) ([]value, error) {
	tok, err := p.next()
	if err != nil {
		return nil, err
	}
	data, ok := tok.(xml.StartElement)
	if !ok || data.Name.Local != "data" {
		return nil, errors.New("an <array> holds a <data>")
	}
	var out []value
	for {
		tok, err := p.next()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != elemValue {
				return nil, fmt.Errorf("unexpected <%s> in <data>", t.Name.Local)
			}
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		case xml.EndElement:
			switch t.Name.Local {
			case "data":
				if tok, err = p.next(); err != nil {
					return nil, err
				}
				if end, ok := tok.(xml.EndElement); !ok || end.Name.Local != "array" {
					return nil, errors.New("an <array> holds one <data>")
				}
				return out, nil
			}
			return nil, fmt.Errorf("unexpected </%s> in <data>", t.Name.Local)
		case xml.CharData:
			if !isSpace(t) {
				return nil, errors.New("unexpected text in <data>")
			}
		}
	}
}

func (p *parser) structure(depth int) ([]member, error) {
	var out []member
	for {
		tok, err := p.next()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "member" {
				return nil, fmt.Errorf("unexpected <%s> in <struct>", t.Name.Local)
			}
			m, err := p.memberOf(depth)
			if err != nil {
				return nil, err
			}
			out = append(out, m)
		case xml.EndElement:
			if t.Name.Local != "struct" {
				return nil, fmt.Errorf("unexpected </%s> in <struct>", t.Name.Local)
			}
			return out, nil
		case xml.CharData:
			if !isSpace(t) {
				return nil, errors.New("unexpected text in <struct>")
			}
		}
	}
}

func (p *parser) memberOf(depth int) (member, error) {
	var out member
	var st memberState
	for {
		tok, err := p.next()
		if err != nil {
			return member{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if err := p.memberPart(t, &out, &st, depth); err != nil {
				return member{}, err
			}
		case xml.EndElement:
			if t.Name.Local != "member" {
				return member{}, fmt.Errorf("unexpected </%s> in <member>", t.Name.Local)
			}
			if !st.name || !st.value {
				return member{}, errors.New("a <member> holds a <name> and a <value>")
			}
			return out, nil
		case xml.CharData:
			if !isSpace(t) {
				return member{}, errors.New("unexpected text in <member>")
			}
		}
	}
}

// memberState is which parts of a <member> have been read.
type memberState struct{ name, value bool }

func (p *parser) memberPart(start xml.StartElement, out *member, st *memberState, depth int) error {
	var err error
	switch start.Name.Local {
	case "name":
		if st.name {
			return errors.New("a <member> holds one <name>")
		}
		st.name = true
		out.name, err = p.text(start)
		return err
	case elemValue:
		if st.value {
			return errors.New("a <member> holds one <value>")
		}
		st.value = true
		out.value, err = p.value(depth + 1)
		return err
	}
	return fmt.Errorf("unexpected <%s> in <member>", start.Name.Local)
}

// text reads the character data of a leaf element. A DTD-declared entity is
// refused before it can be expanded; an undeclared one is refused by
// encoding/xml's strict mode.
func (p *parser) text(start xml.StartElement) (string, error) {
	var b strings.Builder
	pieces := 0
	for {
		tok, err := p.next()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			// A CDATA section beside plain text is a second text node, and
			// rTorrent reads the first alone (tinyxml2 GetText).
			if pieces++; pieces > 1 {
				return "", fmt.Errorf("<%s> holds its text in more than one piece", start.Name.Local)
			}
			b.Write(t)
		case xml.EndElement:
			if t.Name.Local != start.Name.Local {
				return "", fmt.Errorf("unexpected </%s> in <%s>", t.Name.Local, start.Name.Local)
			}
			return b.String(), nil
		default:
			return "", errUnexpected(start.Name.Local, tok)
		}
	}
}

func errUnexpected(in string, tok xml.Token) error {
	switch t := tok.(type) {
	case xml.StartElement:
		return fmt.Errorf("unexpected <%s> in <%s>", t.Name.Local, in)
	case xml.EndElement:
		return fmt.Errorf("unexpected </%s> in <%s>", t.Name.Local, in)
	}
	return fmt.Errorf("unexpected token in <%s>", in)
}

func isSpace(b []byte) bool {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\r', '\n':
		default:
			return false
		}
	}
	return true
}

func stripSpace(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		}
		return r
	}, s)
}
