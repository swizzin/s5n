// Package stconf writes the settings only Syncthing's config file can carry, before
// the app reads it.
//
// Syncthing has no flag or environment variable for its listen addresses, its announce
// and NAT switches or its GUI address: those are config.xml elements.
//
// The file is also the app's: it holds this box's device identity, the API key and every
// folder and device a person adds. So a rewrite keeps every other token as it was rather
// than unmarshalling into a struct, which would drop what a later tag added.
package stconf

import (
	"bytes"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Settings is everything the chart owns in config.xml.
type Settings struct {
	// GUIPort is the port the web GUI listens on. The address is every interface: the
	// Gateway is the only thing that reaches the pod.
	GUIPort int
	// SyncPort is where peers reach this box, on TCP and QUIC together, so the port
	// Syncthing announces is the one a peer dials.
	SyncPort int
	// Folder is the path a folder the person adds starts in: the data claim, so a new
	// folder needs no decision about where this box keeps things.
	Folder string
}

// configVersion is the config version this chart's image writes
// (lib/config/config.go:36, CurrentVersion, at v2.1.7). A config written fresh at it
// runs no migration; an older image refuses a newer one, and the image is a blessed
// variant this chart pins.
const configVersion = "52"

// Ensure returns the config with the chart's settings in it and whether anything
// changed. An absent file becomes the minimal config Syncthing needs to start with
// these settings rather than its own defaults.
func Ensure(existing []byte, s Settings) (out []byte, changed bool, err error) {
	if err := s.validate(); err != nil {
		return existing, false, err
	}
	if len(bytes.TrimSpace(existing)) == 0 {
		return minimal(s), true, nil
	}
	doc, err := parse(existing)
	if err != nil {
		return existing, false, err
	}
	if name := doc.root.start.Name.Local; name != "configuration" {
		return existing, false, fmt.Errorf("its root element is <%s>, not <configuration>: this is not the file Syncthing writes", name)
	}
	doc.set(s)
	out, err = doc.encode()
	if err != nil {
		return existing, false, err
	}
	return out, !bytes.Equal(out, existing), nil
}

func (s Settings) validate() error {
	if s.GUIPort < 1 || s.GUIPort > 65535 {
		return fmt.Errorf("GUI port %d is not a port", s.GUIPort)
	}
	if s.SyncPort < 1 || s.SyncPort > 65535 {
		return fmt.Errorf("sync port %d is not a port", s.SyncPort)
	}
	if s.Folder == "" {
		return errors.New("no folder for a new one to start in")
	}
	return nil
}

// set applies every setting, creating a section or element a hand-written file lacks.
func (d *document) set(s Settings) {
	root := d.root

	gui := root.child("gui")
	if gui == nil {
		gui = root.insert("gui", "    ")
	}
	gui.setAttr("enabled", "true")
	setChildText(gui, "address", guiAddress(s.GUIPort))
	// Syncthing makes a missing key up in memory, a new one at every start, and writes it
	// only with the next setting a person saves (lib/config/guiconfiguration.go:178 at v2.2.0).
	if key := gui.child("apikey"); key == nil || strings.TrimSpace((&Element{el: key}).Text()) == "" {
		setChildText(gui, "apikey", rand.Text())
	}

	opts := root.child("options")
	if opts == nil {
		opts = root.insert("options", "    ")
	}
	// One port, two protocols: a peer reads the port Syncthing announces, and a NodePort
	// Service forwards the same number for TCP and QUIC.
	listen := opts.children("listenAddress")
	if len(listen) == 0 {
		listen = []*element{opts.insert("listenAddress", "        ")}
	}
	if len(listen) > 2 {
		// A file that lists more is not this box's: another address is another way in.
		opts.removeChildrenAfter("listenAddress", 2)
		listen = opts.children("listenAddress")
	}
	if len(listen) == 1 {
		listen = append(listen, opts.insertAfter(listen[0], "listenAddress", "        "))
	}
	listen[0].setText(fmt.Sprintf("tcp://:%d", s.SyncPort))
	listen[1].setText(fmt.Sprintf("quic://:%d", s.SyncPort))

	// Discovery and NAT are not this box's to offer: it is one pod behind one Service,
	// and a port forward the app asked for is a second way in. Nor is a browser to open:
	// the pod it runs in has no display.
	for _, key := range []string{"localAnnounceEnabled", "natEnabled", "startBrowser"} {
		setChildText(opts, key, "false")
	}

	def := root.child("defaults")
	if def == nil {
		def = root.insert("defaults", "    ")
	}
	folder := def.child("folder")
	if folder == nil {
		folder = def.insert("folder", "        ")
	}
	folder.setAttr("path", s.Folder)
}

func guiAddress(port int) string { return fmt.Sprintf("0.0.0.0:%d", port) }

// setChildText makes one child hold exactly text, creating the child when the section
// has none.
func setChildText(parent *element, name, text string) {
	child := parent.child(name)
	if child == nil {
		child = parent.insert(name, "        ")
	}
	child.setText(text)
}

// minimal is the config a fresh box starts from: version, the GUI, the options this
// package owns, and the defaults a folder starts from. Syncthing fills in everything
// else on its first start and saves it the first time a setting changes.
func minimal(s Settings) []byte {
	var b strings.Builder
	b.WriteString(`<configuration version="` + configVersion + `">` + "\n")
	b.WriteString("    <gui enabled=\"true\" tls=\"false\">\n")
	b.WriteString("        <address>" + guiAddress(s.GUIPort) + "</address>\n")
	b.WriteString("        <apikey>" + rand.Text() + "</apikey>\n")
	b.WriteString("    </gui>\n")
	b.WriteString("    <options>\n")
	fmt.Fprintf(&b, "        <listenAddress>tcp://:%d</listenAddress>\n", s.SyncPort)
	fmt.Fprintf(&b, "        <listenAddress>quic://:%d</listenAddress>\n", s.SyncPort)
	b.WriteString("        <localAnnounceEnabled>false</localAnnounceEnabled>\n")
	b.WriteString("        <natEnabled>false</natEnabled>\n")
	b.WriteString("        <startBrowser>false</startBrowser>\n")
	b.WriteString("    </options>\n")
	b.WriteString("    <defaults>\n")
	b.WriteString(`        <folder id="" label="" path="` + escape(s.Folder) + `" type="sendreceive"></folder>` + "\n")
	b.WriteString("    </defaults>\n")
	b.WriteString("</configuration>\n")
	return []byte(b.String())
}

// escape is what an attribute value needs: the decoder hands back the unescaped text,
// and the encoder escapes on the way out, so this is only for the literal above.
func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return strings.ReplaceAll(b.String(), "&#34;", "&quot;")
}

// Edit parses a Syncthing config and hands its root element to edit, then returns
// the file with every token edit did not touch as the file had it. changed is false
// when the bytes are the same, so a caller's second pass is a no-op.
func Edit(raw []byte, edit func(root *Element)) (out []byte, changed bool, err error) {
	doc, err := parse(raw)
	if err != nil {
		return raw, false, err
	}
	if name := doc.root.start.Name.Local; name != "configuration" {
		return raw, false, fmt.Errorf("its root element is <%s>, not <configuration>: this is not the file Syncthing writes", name)
	}
	edit(&Element{el: doc.root})
	out, err = doc.encode()
	if err != nil {
		return raw, false, err
	}
	return out, !bytes.Equal(out, raw), nil
}

// Element is one element of a config.xml an Edit walks: the handles a caller needs to
// read a value, set an attribute or drop a child, and nothing that reorders the file.
type Element struct {
	el *element
}

// Attr is an attribute's value as the file stores it.
func (e *Element) Attr(name string) (string, bool) {
	for _, a := range e.el.start.Attr {
		if a.Name.Local == name {
			return a.Value, true
		}
	}
	return "", false
}

// SetAttr sets an attribute, adding it when the element has none by that name.
func (e *Element) SetAttr(name, value string) { e.el.setAttr(name, value) }

// Text is the element's own character data: on a leaf element, its value.
func (e *Element) Text() string {
	var b strings.Builder
	for _, t := range e.el.body {
		if t.el != nil {
			continue
		}
		if text, ok := t.tok.(xml.CharData); ok {
			b.Write(text)
		}
	}
	return strings.TrimSpace(b.String())
}

// Child is the first child element named name, or nil.
func (e *Element) Child(name string) *Element {
	if c := e.el.child(name); c != nil {
		return &Element{el: c}
	}
	return nil
}

// Children is every child element named name, in document order.
func (e *Element) Children(name string) []*Element {
	els := e.el.children(name)
	out := make([]*Element, len(els))
	for i, c := range els {
		out[i] = &Element{el: c}
	}
	return out
}

// Remove drops the element and the whitespace that indented it; the root has no
// parent and stays.
func (e *Element) Remove() {
	p := e.el.parent
	if p == nil {
		return
	}
	kept := make([]token, 0, len(p.body))
	for _, t := range p.body {
		if t.el != e.el {
			kept = append(kept, t)
			continue
		}
		if n := len(kept); n > 0 && kept[n-1].el == nil {
			if text, ok := kept[n-1].tok.(xml.CharData); ok && len(bytes.TrimSpace(text)) == 0 {
				kept = kept[:n-1]
			}
		}
	}
	p.body = kept
	e.el.parent = nil
}

// document is a config.xml kept as tokens: a prolog of whatever came before the root
// element, and the element tree itself. A decode and encode of an unchanged document is
// byte-identical for the files Syncthing writes, which is what makes "nothing changed"
// a byte comparison.
type document struct {
	head []token
	root *element
	tail []token
}

// token is one node of the tree: an element, or any other token as the decoder gave it.
type token struct {
	tok xml.Token
	el  *element
}

type element struct {
	parent *element
	start  xml.StartElement
	body   []token
	end    xml.EndElement
}

// copyBytes keeps a token's own bytes: the decoder hands CharData, Comment and
// Directive back as slices of a buffer it reuses, so a tree that held them would read
// whatever was decoded last.
func copyBytes(t xml.Token) xml.Token {
	switch v := t.(type) {
	case xml.CharData:
		return append(xml.CharData(nil), v...)
	case xml.Comment:
		return append(xml.Comment(nil), v...)
	case xml.Directive:
		return append(xml.Directive(nil), v...)
	}
	return t
}

func parse(in []byte) (*document, error) {
	dec := xml.NewDecoder(bytes.NewReader(in))
	var doc document
	var stack []*element
	for {
		t, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch v := t.(type) {
		case xml.StartElement:
			el := &element{start: v, end: xml.EndElement{Name: v.Name}}
			if len(stack) == 0 {
				if doc.root != nil {
					return nil, errors.New("it has a second root element")
				}
				doc.root = el
			} else {
				parent := stack[len(stack)-1]
				el.parent = parent
				parent.body = append(parent.body, token{el: el})
			}
			stack = append(stack, el)
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, fmt.Errorf("unexpected </%s>", v.Name.Local)
			}
			stack = stack[:len(stack)-1]
		default:
			t = copyBytes(t)
			if len(stack) == 0 {
				if doc.root == nil {
					doc.head = append(doc.head, token{tok: t})
				} else {
					doc.tail = append(doc.tail, token{tok: t})
				}
			} else {
				parent := stack[len(stack)-1]
				parent.body = append(parent.body, token{tok: t})
			}
		}
	}
	if len(stack) != 0 {
		return nil, fmt.Errorf("unclosed <%s>", stack[len(stack)-1].start.Name.Local)
	}
	if doc.root == nil {
		return nil, errors.New("it has no root element")
	}
	return &doc, nil
}

func (d *document) encode() ([]byte, error) {
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	for _, t := range d.head {
		if err := enc.EncodeToken(t.tok); err != nil {
			return nil, err
		}
	}
	if err := d.root.encode(enc); err != nil {
		return nil, err
	}
	for _, t := range d.tail {
		if err := enc.EncodeToken(t.tok); err != nil {
			return nil, err
		}
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (e *element) encode(enc *xml.Encoder) error {
	if err := enc.EncodeToken(e.start); err != nil {
		return err
	}
	for _, t := range e.body {
		if t.el != nil {
			if err := t.el.encode(enc); err != nil {
				return err
			}
			continue
		}
		if err := enc.EncodeToken(t.tok); err != nil {
			return err
		}
	}
	return enc.EncodeToken(e.end)
}

// child is the first element named name, or nil.
func (e *element) child(name string) *element {
	for _, t := range e.body {
		if t.el != nil && t.el.start.Name.Local == name {
			return t.el
		}
	}
	return nil
}

// children is every element named name, in document order.
func (e *element) children(name string) []*element {
	var out []*element
	for _, t := range e.body {
		if t.el != nil && t.el.start.Name.Local == name {
			out = append(out, t.el)
		}
	}
	return out
}

// setAttr sets an attribute in place, appending it when the element has none by that
// name. Every other attribute keeps its position, so an untouched file round-trips.
func (e *element) setAttr(name, value string) {
	e.start.Attr = setAttr(e.start.Attr, name, value)
}

func setAttr(attrs []xml.Attr, name, value string) []xml.Attr {
	for i := range attrs {
		if attrs[i].Name.Local == name {
			attrs[i].Value = value
			return attrs
		}
	}
	return append(attrs, xml.Attr{Name: xml.Name{Local: name}, Value: value})
}

// setText makes the element's text exactly s. Only leaf elements this package owns are
// given text: a container's whitespace is left as the file had it.
func (e *element) setText(s string) {
	var kept []token
	placed := false
	for _, t := range e.body {
		if t.el == nil {
			if _, ok := t.tok.(xml.CharData); ok {
				if placed {
					continue
				}
				placed = true
				kept = append(kept, token{tok: xml.CharData(s)})
				continue
			}
		}
		kept = append(kept, t)
	}
	if !placed {
		kept = append(kept, token{tok: xml.CharData(s)})
	}
	e.body = kept
}

// insert appends a new empty child named name, on its own line at indent, before the
// whitespace that closes the parent. indent is the child's own indentation, four spaces
// per level as Syncthing writes it.
func (e *element) insert(name, indent string) *element {
	at := len(e.body)
	for at > 0 {
		t := e.body[at-1]
		if t.el != nil {
			break
		}
		text, ok := t.tok.(xml.CharData)
		if !ok || len(bytes.TrimSpace(text)) != 0 {
			break
		}
		at--
	}
	return e.insertAt(at, name, indent)
}

// insertAfter puts a new empty child directly below after, which keeps a pair of
// elements together the way a file this chart wrote holds them.
func (e *element) insertAfter(after *element, name, indent string) *element {
	for i, t := range e.body {
		if t.el == after {
			return e.insertAt(i+1, name, indent)
		}
	}
	return e.insert(name, indent)
}

func (e *element) insertAt(at int, name, indent string) *element {
	el := &element{parent: e, start: xml.StartElement{Name: xml.Name{Local: name}}, end: xml.EndElement{Name: xml.Name{Local: name}}}
	line := []token{{tok: xml.CharData("\n" + indent)}, {el: el}}
	// A fresh slice: appending into e.body's own array would overwrite the tail this
	// insert is meant to shift along.
	body := make([]token, 0, len(e.body)+len(line))
	body = append(body, e.body[:at]...)
	body = append(body, line...)
	body = append(body, e.body[at:]...)
	e.body = body
	return el
}

// removeChildrenAfter leaves the first keep elements named name in place and drops the
// rest, with the whitespace that indented each one.
func (e *element) removeChildrenAfter(name string, keep int) {
	var kept []token
	seen := 0
	for _, t := range e.body {
		if t.el != nil && t.el.start.Name.Local == name {
			if seen >= keep {
				if n := len(kept); n > 0 && kept[n-1].el == nil {
					if text, ok := kept[n-1].tok.(xml.CharData); ok && len(bytes.TrimSpace(text)) == 0 {
						kept = kept[:n-1]
					}
				}
				continue
			}
			seen++
		}
		kept = append(kept, t)
	}
	e.body = kept
}
