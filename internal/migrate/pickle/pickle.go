// Package pickle walks a Python pickle without executing it and re-encodes only the
// string literals a caller changes. Deluge keeps each torrent's place in its queue in
// state/torrents.state, a pickled object graph whose save_path a migration must move;
// the alternative is unpickling a file the app wrote, which is running code, so this
// package reads the opcode stream instead and copies every opcode through.
//
// It refuses anything it cannot walk -- an unknown opcode, a truncated argument, a
// frame header it cannot account for -- rather than writing a file the app cannot load.
// Protocols 0 through 5 are read: 1.3 wrote protocol 0 (cPickle.dump's default,
// torrentmanager.py:739 at 1.3.15) and 2.2.0 writes protocol 2 (:977).
package pickle

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Rewrite copies the pickle at in, calling fn on every string literal and writing back
// the value it answers. A rewrite that changes nothing returns the input byte for
// byte.
//
// A frame header (protocol 4 and later) is dropped rather than repaired: frames are a
// buffering hint, and the size in one no longer describes the opcodes after a literal
// changed length.
func Rewrite(in []byte, fn func(string) (string, bool)) ([]byte, error) {
	var out bytes.Buffer
	changed := false
	err := walk(in, func(value *literal) error {
		if value == nil || value.text == nil {
			return nil
		}
		next, move := fn(*value.text)
		if !move || next == *value.text {
			return nil
		}
		encoded, err := value.encode(next)
		if err != nil {
			return err
		}
		value.out = encoded
		value.dirty = true
		changed = true
		return nil
	}, &out)
	if err != nil {
		return nil, err
	}
	if !changed {
		// Nothing moved, so the file is returned as it was, frames and all.
		return in, nil
	}
	return out.Bytes(), nil
}

// Strings collects every string literal in stream order. It is how a caller reads what
// a pickle holds without giving it a meaning: a test, a report row, a rewrite's check.
func Strings(in []byte) ([]string, error) {
	var values []string
	err := walk(in, func(value *literal) error {
		if value != nil && value.text != nil {
			values = append(values, *value.text)
		}
		return nil
	}, nil)
	if err != nil {
		return nil, err
	}
	return values, nil
}

// literal is one string opcode: how its value is encoded and what this run writes in
// its place. text is nil for an opcode that holds bytes rather than a string: a Python 3
// bytes object is not a path, and rewriting one would invent a type.
type literal struct {
	op    byte
	text  *string
	quote byte
	out   []byte
	dirty bool
}

// encode writes value back under the literal's own opcode.
func (l *literal) encode(value string) ([]byte, error) {
	switch l.op {
	case opShortBinUnicode, opBinUnicode, opBinUnicode8:
		raw := []byte(value)
		var size int
		switch l.op {
		case opShortBinUnicode:
			size = 1
		case opBinUnicode:
			size = 4
		default:
			size = 8
		}
		if size == 1 && len(raw) > math.MaxUint8 {
			return nil, fmt.Errorf("a rewritten string is %d bytes, and the SHORT_BINUNICODE opcode holds %d; nothing was written", len(raw), math.MaxUint8)
		}
		if size == 4 && uint64(len(raw)) > math.MaxUint32 {
			return nil, fmt.Errorf("a rewritten string is %d bytes, too long for the BINUNICODE opcode", len(raw))
		}
		var buf bytes.Buffer
		buf.WriteByte(l.op)
		writeCount(&buf, size, uint64(len(raw)))
		buf.Write(raw)
		return buf.Bytes(), nil
	case opUnicode:
		return append([]byte{opUnicode}, append(rawUnicodeEscape(value), '\n')...), nil
	case opString:
		return append([]byte{opString}, append(quoteBytes(value, l.quote), '\n')...), nil
	case opBinString, opShortBinString:
		raw := []byte(value)
		size := 4
		if l.op == opShortBinString {
			size = 1
		}
		if size == 1 && len(raw) > math.MaxUint8 {
			return nil, fmt.Errorf("a rewritten string is %d bytes, and the SHORT_BINSTRING opcode holds %d", len(raw), math.MaxUint8)
		}
		var buf bytes.Buffer
		buf.WriteByte(l.op)
		writeCount(&buf, size, uint64(len(raw)))
		buf.Write(raw)
		return buf.Bytes(), nil
	}
	return nil, fmt.Errorf("opcode 0x%02x holds no string this package rewrites", l.op)
}

// walk reads the stream, hands each literal to fn, and writes the result to out when one
// is given. A nil literal is one that holds bytes.
func walk(in []byte, fn func(*literal) error, out *bytes.Buffer) error {
	reader := &decode{in: in}
	for {
		if reader.pos >= len(reader.in) {
			return fmt.Errorf("the pickle ends without STOP")
		}
		op := in[reader.pos]
		switch op {
		case opStop:
			// Python stops at STOP and ignores what follows; a tail would be a file this
			// package has not read.
			if reader.pos+1 != len(in) {
				return fmt.Errorf("%d bytes follow STOP, which this package cannot walk", len(in)-reader.pos-1)
			}
			if out != nil {
				out.WriteByte(op)
			}
			return nil
		case opFrame:
			// Drop the header: its length describes the opcodes it framed, and one of them
			// may be about to change. The opcodes themselves follow.
			reader.pos++
			if err := reader.fixed(8); err != nil {
				return fmt.Errorf("FRAME: %w", err)
			}
			continue
		}
		raw, value, err := reader.opcode(op)
		if err != nil {
			return err
		}
		if value != nil {
			if err := fn(value); err != nil {
				return err
			}
			if value.dirty {
				raw = value.out
			}
		} else if fn != nil {
			if err := fn(nil); err != nil {
				return err
			}
		}
		if out != nil {
			out.Write(raw)
		}
	}
}

// decode reads one opcode's argument at a time.
type decode struct {
	in  []byte
	pos int
}

// opcode consumes one opcode and answers its bytes and, for a string literal, the
// literal itself.
func (d *decode) opcode(op byte) ([]byte, *literal, error) {
	start := d.pos
	d.pos++
	if err := d.argument(op); err != nil {
		return nil, nil, err
	}
	raw := d.in[start:d.pos]
	value, err := d.literal(op, raw)
	if err != nil {
		return nil, nil, err
	}
	return raw, value, nil
}

// argument consumes the opcode's own argument, if it has one.
func (d *decode) argument(op byte) error {
	switch op {
	case opInt, opLong, opFloat, opPersID, opPut, opGet:
		return d.line()
	case opGlobal, opInst:
		if err := d.line(); err != nil {
			return err
		}
		return d.line()
	case opBinInt, opLongBinGet, opLongBinPut, opExt4:
		return d.fixed(4)
	case opExt2:
		return d.fixed(2)
	case opBinInt1, opBinInt2, opBinGet, opBinPut, opExt1, opProto:
		return d.fixed(1)
	case opBinFloat:
		return d.fixed(8)
	case opLong1, opShortBinBytes, opShortBinString, opShortBinUnicode:
		return d.blob(1)
	case opBinString, opBinUnicode, opBinBytes, opLong4:
		return d.blob(4)
	case opBinUnicode8, opBinBytes8, opByteArray8:
		return d.blob(8)
	case opString, opUnicode:
		return d.line()
	case opMark, opStop, opPop, opPopMark, opDup, opNone, opBinPersID, opReduce,
		opAppend, opBuild, opDict, opEmptyDict, opAppends, opList, opEmptyList,
		opObj, opSetItem, opTuple, opEmptyTuple, opSetItems, opNewObj,
		opTuple1, opTuple2, opTuple3, opNewTrue, opNewFalse, opEmptySet,
		opAddItems, opFrozenSet, opNewObjEx, opStackGlobal, opMemoize,
		opNextBuffer, opReadOnlyBuffer:
		return nil
	}
	return fmt.Errorf("opcode 0x%02x is not one this package knows, at byte %d", op, d.pos-1)
}

// line consumes one newline-terminated argument.
func (d *decode) line() error {
	i := bytes.IndexByte(d.in[d.pos:], '\n')
	if i < 0 {
		return fmt.Errorf("a text argument at byte %d has no newline", d.pos)
	}
	d.pos += i + 1
	return nil
}

// fixed consumes size bytes of argument, which carry no length of their own.
func (d *decode) fixed(size int) error {
	if d.pos+size > len(d.in) {
		return fmt.Errorf("a %d-byte argument at byte %d runs past the end", size, d.pos)
	}
	d.pos += size
	return nil
}

// blob consumes a count of size bytes and the data it names. Pickle's counts are
// little-endian (Lib/pickle.py's calc_binsize, and the pure-Python loaders' unpack
// formats).
func (d *decode) blob(size int) error {
	if d.pos+size > len(d.in) {
		return fmt.Errorf("a %d-byte count at byte %d runs past the end", size, d.pos)
	}
	count := uint64(0)
	for i := 0; i < size; i++ {
		count |= uint64(d.in[d.pos+i]) << (8 * i)
	}
	d.pos += size
	if count > uint64(len(d.in)-d.pos) {
		return fmt.Errorf("an argument names %d bytes at byte %d, more than the %d left", count, d.pos, len(d.in)-d.pos)
	}
	d.pos += int(count)
	return nil
}

// literal decodes a string opcode's value. The raw bytes are the opcode and its
// argument, with the argument at the end.
func (d *decode) literal(op byte, raw []byte) (*literal, error) {
	switch op {
	case opShortBinUnicode, opBinUnicode, opBinUnicode8:
		rawText, err := lastCounted(raw, map[byte]int{opShortBinUnicode: 1, opBinUnicode: 4, opBinUnicode8: 8}[op])
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(rawText) {
			return nil, fmt.Errorf("a unicode literal at byte %d is not UTF-8", d.pos)
		}
		text := string(rawText)
		return &literal{op: op, text: &text}, nil
	case opUnicode:
		line := raw[1 : len(raw)-1]
		text, err := rawUnicodeUnescape(line)
		if err != nil {
			return nil, err
		}
		return &literal{op: op, text: &text}, nil
	case opString:
		line := raw[1 : len(raw)-1]
		text, quote, err := unquoteBytes(line)
		if err != nil {
			return nil, err
		}
		return &literal{op: op, text: &text, quote: quote}, nil
	case opBinString, opShortBinString:
		size := 4
		if op == opShortBinString {
			size = 1
		}
		data, err := lastCounted(raw, size)
		if err != nil {
			return nil, err
		}
		text := string(data)
		return &literal{op: op, text: &text}, nil
	}
	return nil, nil
}

// lastCounted splits an opcode's bytes into its own byte and the data its count names.
func lastCounted(raw []byte, size int) ([]byte, error) {
	if len(raw) < 1+size {
		return nil, fmt.Errorf("a string opcode is %d bytes, shorter than its count", len(raw))
	}
	count := uint64(0)
	for i := 0; i < size; i++ {
		count |= uint64(raw[1+i]) << (8 * i)
	}
	if int(count) > len(raw)-1-size {
		return nil, fmt.Errorf("a string opcode names %d bytes, more than it carries", count)
	}
	return raw[1+size:], nil
}

// writeCount writes a count the way pickle does: little-endian, size bytes wide.
func writeCount(buf *bytes.Buffer, size int, count uint64) {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], count)
	buf.Write(b[:size])
}

// unquoteBytes reads a Python 2 repr of a bytes value: one quote character, escapes, and
// the same quote at the end. It answers the bytes and the quote used, so a rewrite keeps
// the file's own style.
func unquoteBytes(line []byte) (string, byte, error) {
	if len(line) < 2 {
		return "", 0, fmt.Errorf("a STRING literal is not quoted")
	}
	quote := line[0]
	if quote != '\'' && quote != '"' {
		return "", 0, fmt.Errorf("a STRING literal starts with %q, not a quote", quote)
	}
	if line[len(line)-1] != quote {
		return "", 0, fmt.Errorf("a STRING literal does not end with its own quote")
	}
	var out []byte
	for i := 1; i < len(line)-1; i++ {
		c := line[i]
		if c != '\\' {
			out = append(out, c)
			continue
		}
		i++
		if i >= len(line)-1 {
			return "", 0, fmt.Errorf("a STRING literal ends in a backslash")
		}
		switch e := line[i]; e {
		case '\\', '\'', '"':
			out = append(out, e)
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'a':
			out = append(out, 7)
		case 'b':
			out = append(out, 8)
		case 'f':
			out = append(out, 12)
		case 'v':
			out = append(out, 11)
		case 'x':
			if i+2 >= len(line) {
				return "", 0, fmt.Errorf("a STRING literal holds a short \\x escape")
			}
			v, err := strconv.ParseUint(string(line[i+1:i+3]), 16, 8)
			if err != nil {
				return "", 0, fmt.Errorf("a STRING literal holds a malformed \\x escape")
			}
			out = append(out, byte(v))
			i += 2
		case '0', '1', '2', '3', '4', '5', '6', '7':
			v := uint64(e - '0')
			n := 1
			for n < 3 && i+n < len(line)-1 && line[i+n] >= '0' && line[i+n] <= '7' {
				v = v*8 + uint64(line[i+n]-'0')
				n++
			}
			out = append(out, byte(v))
			i += n - 1
		default:
			return "", 0, fmt.Errorf("a STRING literal holds the escape \\%c, which this package does not read", e)
		}
	}
	return string(out), quote, nil
}

// quoteBytes writes a Python 2 repr of value in the file's own quote character.
func quoteBytes(value string, quote byte) []byte {
	if quote == 0 {
		quote = '\''
	}
	out := []byte{quote}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c == '\\' || c == quote:
			out = append(out, '\\', c)
		case c == '\n':
			out = append(out, '\\', 'n')
		case c == '\r':
			out = append(out, '\\', 'r')
		case c == '\t':
			out = append(out, '\\', 't')
		case c < 0x20 || c >= 0x7f:
			out = append(out, []byte(fmt.Sprintf("\\x%02x", c))...)
		default:
			out = append(out, c)
		}
	}
	return append(out, quote)
}

// rawUnicodeUnescape reads a Python 3 UNICODE literal: raw-unicode-escape, where
// \uXXXX and \UXXXXXXXX name a code point and a raw byte is its own Latin-1 character.
func rawUnicodeUnescape(line []byte) (string, error) {
	var out strings.Builder
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c != '\\' || i+1 >= len(line) {
			out.WriteByte(c)
			continue
		}
		switch e := line[i+1]; e {
		case '\\':
			out.WriteByte('\\')
			i++
		case 'u':
			r, err := hexRune(line[i+2:], 4)
			if err != nil {
				return "", err
			}
			out.WriteRune(r)
			i += 5
		case 'U':
			r, err := hexRune(line[i+2:], 8)
			if err != nil {
				return "", err
			}
			out.WriteRune(r)
			i += 9
		default:
			out.WriteByte(c)
		}
	}
	return out.String(), nil
}

func hexRune(tail []byte, size int) (rune, error) {
	if len(tail) < size {
		return 0, fmt.Errorf("a UNICODE literal holds a short escape")
	}
	v, err := strconv.ParseUint(string(tail[:size]), 16, 32)
	if err != nil {
		return 0, fmt.Errorf("a UNICODE literal holds a malformed escape")
	}
	r := rune(v)
	if utf16.IsSurrogate(r) {
		return 0, fmt.Errorf("a UNICODE literal holds a lone surrogate")
	}
	return r, nil
}

// rawUnicodeEscape writes value the way Python 3 does for protocol 0.
func rawUnicodeEscape(value string) []byte {
	var out []byte
	for _, r := range value {
		switch {
		case r < 0x80:
			out = append(out, byte(r))
		case r <= 0xff:
			out = append(out, byte(r)) // raw-unicode-escape keeps Latin-1 as itself
		case r <= 0xffff:
			out = append(out, []byte(fmt.Sprintf("\\u%04x", r))...)
		default:
			out = append(out, []byte(fmt.Sprintf("\\U%08x", r))...)
		}
	}
	return out
}

// The opcodes this package reads, spelled once with their byte from Python's pickle
// module (Lib/pickle.py at 3.12: the constants named here).
const (
	opMark            = '('
	opStop            = '.'
	opPop             = '0'
	opPopMark         = '1'
	opDup             = '2'
	opFloat           = 'F'
	opInt             = 'I'
	opBinInt          = 'J'
	opBinInt1         = 'K'
	opLong            = 'L'
	opBinInt2         = 'M'
	opNone            = 'N'
	opPersID          = 'P'
	opBinPersID       = 'Q'
	opReduce          = 'R'
	opString          = 'S'
	opBinString       = 'T'
	opShortBinString  = 'U'
	opUnicode         = 'V'
	opBinUnicode      = 'X'
	opAppend          = 'a'
	opBuild           = 'b'
	opGlobal          = 'c'
	opDict            = 'd'
	opEmptyDict       = '}'
	opAppends         = 'e'
	opGet             = 'g'
	opBinGet          = 'h'
	opInst            = 'i'
	opLongBinGet      = 'j'
	opList            = 'l'
	opEmptyList       = ']'
	opObj             = 'o'
	opPut             = 'p'
	opBinPut          = 'q'
	opLongBinPut      = 'r'
	opSetItem         = 's'
	opTuple           = 't'
	opEmptyTuple      = ')'
	opSetItems        = 'u'
	opBinFloat        = 'G'
	opProto           = 0x80
	opNewObj          = 0x81
	opExt1            = 0x82
	opExt2            = 0x83
	opExt4            = 0x84
	opTuple1          = 0x85
	opTuple2          = 0x86
	opTuple3          = 0x87
	opNewTrue         = 0x88
	opNewFalse        = 0x89
	opLong1           = 0x8a
	opLong4           = 0x8b
	opBinBytes        = 'B'
	opShortBinBytes   = 'C'
	opShortBinUnicode = 0x8c
	opBinUnicode8     = 0x8d
	opBinBytes8       = 0x8e
	opEmptySet        = 0x8f
	opAddItems        = 0x90
	opFrozenSet       = 0x91
	opNewObjEx        = 0x92
	opStackGlobal     = 0x93
	opMemoize         = 0x94
	opFrame           = 0x95
	opByteArray8      = 0x96
	opNextBuffer      = 0x97
	opReadOnlyBuffer  = 0x98
)

// SetBoolAfter sets the boolean stored under every string literal equal to key, and
// answers how many it changed. It is how a rehearsal stops every torrent: Deluge's state
// holds one TorrentState per torrent and reads its `paused` attribute when it loads them
// (torrentmanager.py:854 at 2.2.0), and each value follows its key in the stream, with
// only memo opcodes between them.
//
// A key whose value is not a boolean is refused rather than skipped: the caller asked
// for a guarantee, and a value this package does not understand is not that guarantee.
func SetBoolAfter(in []byte, key string, value bool) ([]byte, int, error) {
	reader := &decode{in: in}
	var out bytes.Buffer
	armed := false
	changed := 0
	for {
		if reader.pos >= len(in) {
			return nil, 0, fmt.Errorf("the pickle ends without STOP")
		}
		op := in[reader.pos]
		switch op {
		case opStop:
			if reader.pos+1 != len(in) {
				return nil, 0, fmt.Errorf("%d bytes follow STOP, which this package cannot walk", len(in)-reader.pos-1)
			}
			out.WriteByte(op)
			return out.Bytes(), changed, nil
		case opFrame:
			reader.pos++
			if err := reader.fixed(8); err != nil {
				return nil, 0, fmt.Errorf("FRAME: %w", err)
			}
			continue
		}
		raw, lit, err := reader.opcode(op)
		if err != nil {
			return nil, 0, err
		}
		if lit != nil && lit.text != nil && *lit.text == key {
			armed = true
			out.Write(raw)
			continue
		}
		if armed {
			done := false
			raw, done, changed, err = boolValue(raw, key, value, changed)
			if err != nil {
				return nil, 0, err
			}
			if done {
				armed = false
			}
		}
		out.Write(raw)
	}
}

// boolValue rewrites one boolean value, and answers done=false for the memo opcode that
// may sit between a key and its value.
func boolValue(raw []byte, key string, value bool, changed int) ([]byte, bool, int, error) {
	op := raw[0]
	switch op {
	case opNewFalse, opNewTrue:
		want := byte(opNewFalse)
		if value {
			want = opNewTrue
		}
		if op != want {
			changed++
		}
		return []byte{want}, true, changed, nil
	case opInt:
		// Protocol 0 writes a boolean as INT + "00" or "01".
		digits := strings.TrimSuffix(string(raw[1:]), "\n")
		if digits != "00" && digits != "0" && digits != "01" && digits != "1" {
			return nil, false, changed, fmt.Errorf("the value under %q is %q, not a boolean", key, digits)
		}
		want := "00"
		if value {
			want = "01"
		}
		if len(digits) == 1 {
			want = want[1:]
		}
		if digits != want {
			changed++
		}
		return []byte(string(opInt) + want + "\n"), true, changed, nil
	case opMemoize, opPut, opBinPut, opLongBinPut, opGet, opBinGet, opLongBinGet:
		return raw, false, changed, nil
	}
	return nil, false, changed, fmt.Errorf("the value under %q is opcode 0x%02x, not a boolean", key, op)
}
