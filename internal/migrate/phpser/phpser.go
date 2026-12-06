// Package phpser reads and rewrites PHP's serialize() format. A migration uses it on
// ruTorrent's per-user settings: PHP writes each setting as a serialized value, and a
// string that moved to the box's data tree has to be changed in place with its length
// re-encoded.
//
// Only the scalar, array and object forms PHP writes for ruTorrent are handled;
// references (r:/R:), custom serialization (C:) and enum (E:) are refused rather than
// guessed at, because a wrong length is a setting PHP cannot read at all.
package phpser

import (
	"fmt"
	"strconv"
)

// Rewrite replaces one string value. It returns the value to write and whether it
// changed; a value it does not recognise as its own is returned unchanged.
type Rewrite func(string) (string, bool)

// maxDepth bounds nesting: a settings cache is a few levels deep.
const maxDepth = 64

// Walk rewrites every string value in one serialized document and re-encodes the
// document. A document it cannot parse is an error and no output, so a caller never
// writes a half-read settings file.
func Walk(data []byte, fn Rewrite) (out []byte, changed bool, err error) {
	p := &parser{data: data}
	v, err := p.value(0)
	if err != nil {
		return nil, false, err
	}
	if p.pos != len(p.data) {
		return nil, false, fmt.Errorf("phpser: %d trailing bytes after the value", len(p.data)-p.pos)
	}
	var b encoder
	b.value(v, fn)
	if !b.changed {
		return data, false, nil
	}
	return b.buf, true, nil
}

type kind int

const (
	kString kind = iota
	kInt
	kFloat
	kBool
	kNull
	kArray
	kObject
)

type value struct {
	kind  kind
	str   string
	raw   string  // int/float/bool/null, exactly as PHP wrote it
	items []value // array values, and object properties
	keys  []value // array keys
	class string  // object class name
}

type parser struct {
	data []byte
	pos  int
}

func (p *parser) value(depth int) (value, error) {
	if depth > maxDepth {
		return value{}, fmt.Errorf("phpser: nested deeper than %d", maxDepth)
	}
	if p.pos+1 >= len(p.data) {
		return value{}, fmt.Errorf("phpser: truncated at byte %d", p.pos)
	}
	switch p.data[p.pos] {
	case 'N':
		if err := p.want("N;"); err != nil {
			return value{}, err
		}
		return value{kind: kNull, raw: "N;"}, nil
	case 'b', 'i', 'd':
		return p.scalar()
	case 's':
		s, err := p.string()
		if err != nil {
			return value{}, err
		}
		return value{kind: kString, str: s}, nil
	case 'a':
		return p.array(depth)
	case 'O':
		return p.object(depth)
	case 'r', 'R', 'C', 'E', 'S':
		return value{}, fmt.Errorf("phpser: at byte %d: references (%c:) are refused", p.pos, p.data[p.pos])
	}
	return value{}, fmt.Errorf("phpser: at byte %d: %q is not a serialized value", p.pos, p.data[p.pos])
}

func (p *parser) want(s string) error {
	if len(p.data)-p.pos < len(s) || string(p.data[p.pos:p.pos+len(s)]) != s {
		return fmt.Errorf("phpser: at byte %d: want %q", p.pos, s)
	}
	p.pos += len(s)
	return nil
}

func (p *parser) scalar() (value, error) {
	k := p.data[p.pos]
	end := -1
	for i := p.pos; i < len(p.data); i++ {
		if p.data[i] == ';' {
			end = i
			break
		}
	}
	if end < 0 {
		return value{}, fmt.Errorf("phpser: at byte %d: no terminator", p.pos)
	}
	body := string(p.data[p.pos+2 : end])
	p.pos = end + 1
	v := value{raw: string(k) + ":" + body + ";"}
	switch k {
	case 'b':
		if body != "0" && body != "1" {
			return value{}, fmt.Errorf("phpser: at byte %d: %q is not a bool", end, body)
		}
		v.kind = kBool
	case 'i':
		if _, err := strconv.ParseInt(body, 10, 64); err != nil {
			return value{}, fmt.Errorf("phpser: at byte %d: %q is not an integer", end, body)
		}
		v.kind = kInt
	case 'd':
		if _, err := strconv.ParseFloat(body, 64); err != nil {
			return value{}, fmt.Errorf("phpser: at byte %d: %q is not a float", end, body)
		}
		v.kind = kFloat
	}
	return v, nil
}

// string reads `s:<len>:"<bytes>";` and returns the bytes. The length is bytes, not
// characters, which is why a rewrite must recompute it.
func (p *parser) string() (string, error) {
	if err := p.want("s:"); err != nil {
		return "", err
	}
	colon := -1
	for i := p.pos; i < len(p.data); i++ {
		if p.data[i] == ':' {
			colon = i
			break
		}
		if p.data[i] < '0' || p.data[i] > '9' {
			break
		}
	}
	if colon < 0 {
		return "", fmt.Errorf("phpser: at byte %d: no length", p.pos)
	}
	n, err := strconv.Atoi(string(p.data[p.pos:colon]))
	if err != nil || n < 0 {
		return "", fmt.Errorf("phpser: at byte %d: bad length", p.pos)
	}
	p.pos = colon + 1
	if err := p.want(`"`); err != nil {
		return "", err
	}
	if len(p.data)-p.pos < n+2 {
		return "", fmt.Errorf("phpser: at byte %d: string runs past the end", p.pos)
	}
	s := string(p.data[p.pos : p.pos+n])
	if string(p.data[p.pos+n:p.pos+n+2]) != `";` {
		return "", fmt.Errorf("phpser: at byte %d: string length disagrees with its bytes", p.pos)
	}
	p.pos += n + 2
	return s, nil
}

func (p *parser) count(prefix string) (int, error) {
	if err := p.want(prefix); err != nil {
		return 0, err
	}
	colon := -1
	for i := p.pos; i < len(p.data); i++ {
		if p.data[i] == ':' {
			colon = i
			break
		}
		if p.data[i] < '0' || p.data[i] > '9' {
			break
		}
	}
	if colon < 0 {
		return 0, fmt.Errorf("phpser: at byte %d: no count", p.pos)
	}
	n, err := strconv.Atoi(string(p.data[p.pos:colon]))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("phpser: at byte %d: bad count", p.pos)
	}
	p.pos = colon + 1
	return n, nil
}

func (p *parser) array(depth int) (value, error) {
	n, err := p.count("a:")
	if err != nil {
		return value{}, err
	}
	if err := p.want("{"); err != nil {
		return value{}, err
	}
	v := value{kind: kArray}
	for i := 0; i < n; i++ {
		k, err := p.value(depth + 1)
		if err != nil {
			return value{}, err
		}
		item, err := p.value(depth + 1)
		if err != nil {
			return value{}, err
		}
		v.keys = append(v.keys, k)
		v.items = append(v.items, item)
	}
	if err := p.want("}"); err != nil {
		return value{}, err
	}
	return v, nil
}

func (p *parser) object(depth int) (value, error) {
	if err := p.want("O:"); err != nil {
		return value{}, err
	}
	n, err := p.digits()
	if err != nil {
		return value{}, err
	}
	if err := p.want(`"`); err != nil {
		return value{}, err
	}
	if len(p.data)-p.pos < n+2 {
		return value{}, fmt.Errorf("phpser: at byte %d: class name runs past the end", p.pos)
	}
	class := string(p.data[p.pos : p.pos+n])
	if string(p.data[p.pos+n:p.pos+n+2]) != `":` {
		return value{}, fmt.Errorf("phpser: at byte %d: class name length disagrees with its bytes", p.pos)
	}
	p.pos += n + 2
	props, err := p.digits()
	if err != nil {
		return value{}, err
	}
	if err := p.want("{"); err != nil {
		return value{}, err
	}
	v := value{kind: kObject, class: class}
	for i := 0; i < props; i++ {
		k, err := p.value(depth + 1)
		if err != nil {
			return value{}, err
		}
		item, err := p.value(depth + 1)
		if err != nil {
			return value{}, err
		}
		v.keys = append(v.keys, k)
		v.items = append(v.items, item)
	}
	if err := p.want("}"); err != nil {
		return value{}, err
	}
	return v, nil
}

// digits reads a decimal count and the colon after it.
func (p *parser) digits() (int, error) {
	start := p.pos
	for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
		p.pos++
	}
	if p.pos == start || p.pos >= len(p.data) || p.data[p.pos] != ':' {
		return 0, fmt.Errorf("phpser: at byte %d: no count", start)
	}
	n, err := strconv.Atoi(string(p.data[start:p.pos]))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("phpser: at byte %d: bad count", start)
	}
	p.pos++
	return n, nil
}

type encoder struct {
	buf     []byte
	changed bool
}

func (e *encoder) value(v value, fn Rewrite) {
	switch v.kind {
	case kString:
		s := v.str
		if fn != nil {
			if next, changed := fn(s); changed {
				s = next
				e.changed = true
			}
		}
		e.buf = append(e.buf, 's', ':')
		e.buf = strconv.AppendInt(e.buf, int64(len(s)), 10)
		e.buf = append(e.buf, ':', '"')
		e.buf = append(e.buf, s...)
		e.buf = append(e.buf, '"', ';')
	case kInt, kFloat, kBool, kNull:
		e.buf = append(e.buf, v.raw...)
	case kArray:
		e.buf = append(e.buf, 'a', ':')
		e.buf = strconv.AppendInt(e.buf, int64(len(v.items)), 10)
		e.buf = append(e.buf, ':', '{')
		for i := range v.items {
			e.value(v.keys[i], fn)
			e.value(v.items[i], fn)
		}
		e.buf = append(e.buf, '}')
	case kObject:
		e.buf = append(e.buf, 'O', ':')
		e.buf = strconv.AppendInt(e.buf, int64(len(v.class)), 10)
		e.buf = append(e.buf, ':', '"')
		e.buf = append(e.buf, v.class...)
		e.buf = append(e.buf, '"', ':')
		e.buf = strconv.AppendInt(e.buf, int64(len(v.items)), 10)
		e.buf = append(e.buf, ':', '{')
		for i := range v.items {
			e.value(v.keys[i], fn)
			e.value(v.items[i], fn)
		}
		e.buf = append(e.buf, '}')
	}
}
