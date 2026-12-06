package rpcfilter

import (
	"errors"
	"strings"
)

// maxCommandName is rTorrent's own buffer for a command name: 128 bytes,
// rpc/parse_commands.cc:101-113 at v0.16.29.
const maxCommandName = 127

// maxValueLen is the longest a plain argument may be. A path or a label is a
// few hundred bytes; a base64 torrent file is capped by --max-body instead.
const maxValueLen = 64 << 10

// errNotPlain says the string is more than one command naming at most one
// literal value: a block, a function reference, a second command, or a `$`
// reference rTorrent would expand into a command.
var errNotPlain = errors.New("not a single command with literal arguments")

// rtCommand is one rTorrent command string: a name, '=', and the arguments
// rpc/parse.cc:117-168 reads at v0.16.29.
type rtCommand struct {
	name string
	args []string
}

// readCommand reads the rTorrent command grammar, and refuses everything that
// grammar makes more than a name and literal values: '{' blocks and '('
// function references are parsed objects rTorrent calls (rpc/parse.cc:189-238),
// ';' starts another command (:28), an unquoted ',' splits arguments (:19), and
// a value starting with '$' is itself run (rpc/parse_commands.cc:57-80).
func readCommand(s string) (rtCommand, error) {
	if len(s) > maxValueLen {
		return rtCommand{}, errNotPlain
	}
	i := skipSpace(s, 0)
	start := i
	if i == len(s) || !isLetter(s[i]) {
		return rtCommand{}, errNotPlain
	}
	for i < len(s) && isNameChar(s[i]) {
		i++
	}
	name := s[start:i]
	if len(name) > maxCommandName {
		return rtCommand{}, errNotPlain
	}
	i = skipSpace(s, i)
	if i == len(s) || s[i] != '=' {
		return rtCommand{}, errNotPlain
	}
	args, err := readArgs(s, i+1)
	if err != nil {
		return rtCommand{}, err
	}
	return rtCommand{name: name, args: args}, nil
}

func readArgs(s string, i int) ([]string, error) {
	i = skipSpace(s, i)
	if i == len(s) {
		// "d.name=" is one empty argument, not none: parse_object on an empty
		// input yields the empty string (rpc/parse.cc:189-238).
		return []string{""}, nil
	}
	var args []string
	for {
		arg, next, err := readArg(s, i)
		if err != nil {
			return nil, err
		}
		args = append(args, arg)
		i = next
		if i == len(s) {
			return args, nil
		}
		switch s[i] {
		case ',':
			i++
		case ' ', '\t':
			i = skipSpace(s, i)
			if i == len(s) {
				return args, nil
			}
			if s[i] != ',' {
				// A space ends an unquoted argument, and only ',' may follow it;
				// anything else is the junk rTorrent refuses at parse.cc:150-155.
				return nil, errNotPlain
			}
			i++
		default:
			return nil, errNotPlain
		}
	}
}

// readArg reads one argument and returns the index just past it.
func readArg(s string, i int) (string, int, error) {
	if i >= len(s) {
		// A trailing ',' leaves one empty argument, as parse_list's last
		// parse_object reads an empty string.
		return "", i, nil
	}
	if s[i] == '"' {
		var b strings.Builder
		for i++; i < len(s); i++ {
			switch c := s[i]; c {
			case '"':
				return b.String(), i + 1, nil
			case '\\':
				i++
				if i == len(s) {
					return "", 0, errNotPlain
				}
				// An escaped '$' is still a '$' once unquoted, and a value
				// starting with it is a command rTorrent runs.
				if s[i] == '$' {
					return "", 0, errNotPlain
				}
				b.WriteByte(s[i])
			case '$', '\x00':
				return "", 0, errNotPlain
			default:
				b.WriteByte(c)
			}
		}
		return "", 0, errNotPlain
	}

	var b strings.Builder
	for i < len(s) {
		switch c := s[i]; c {
		case ',', ';', ' ', '\t', ')', '}':
			return b.String(), i, nil
		case '{', '(', '$', '\n', '\r', '\x00':
			return "", 0, errNotPlain
		case '\\':
			i++
			if i == len(s) {
				return "", 0, errNotPlain
			}
			if s[i] == '$' {
				return "", 0, errNotPlain
			}
			b.WriteByte(s[i])
		default:
			b.WriteByte(c)
		}
		i++
	}
	return b.String(), i, nil
}

// plainValue reports whether one already-split argument is a value rTorrent
// reads as data: no `$` anywhere (the filter refuses it in every argument), and
// short enough that a command string stays a command string.
func plainValue(v string) bool {
	return len(v) <= maxValueLen && !strings.ContainsRune(v, '$')
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

// isLetter and isNameChar are the character sets of parse_command_name
// (rpc/parse_commands.cc:101-113 at v0.16.29).
func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isNameChar(c byte) bool {
	return isLetter(c) || c >= '0' && c <= '9' || c == '_' || c == '.'
}
