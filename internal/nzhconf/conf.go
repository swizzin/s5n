// Package nzhconf writes the settings NZBHydra2's chart owns into nzbhydra.yml
// before the app starts. The file is the app's whole configuration: it loads it,
// then saves the whole object back at every start (BaseConfigHandler.java:60-65
// at v9.4.0), so only the keys the chart decides are replaced and every other
// byte keeps the value the operator or the app gave it.
//
// The chart owns how the app is reached and who may reach it: the port, the URL
// prefix, the login type and the update check. The API key, the indexers and the
// users are the operator's and are never written here, except a blank key: anyone
// could then use the API, so the app is left to make a new one.
package nzhconf

import (
	"fmt"
	"strconv"
	"strings"
)

// mainBlock is the top-level mapping the app's settings live under.
const mainBlock = "main"

const (
	apiKey = "apiKey"
	noKey  = "null"
)

// Config is the app's settings file, in the data folder its image starts with
// (--datafolder /config, apps/nzbhydra2/entrypoint.sh:22-23 at 9.4.0).
const Config = "nzbhydra.yml"

// Settings is what the chart decides: the port the app listens on and the prefix
// it serves itself under.
type Settings struct {
	Port    int
	URLBase string
	Host    string
}

// Change is one key the writer set, named as a dotted path.
type Change struct {
	Key  string
	What string
}

// setting is one key the chart owns, with the scalar it must hold and the word
// the report uses for it.
type setting struct {
	block, key string
	encoded    string
	value      string
	what       string
}

// Ensure returns the file the app reads at every start and the keys it changed.
//
// The keys it sets are the chart's:
//
//   - main.urlBase, the route's prefix (baseConfig.yml:350 at v9.4.0), which the
//     app applies as its servlet context path;
//   - main.port, so the Service and the app agree (baseConfig.yml:325);
//   - auth.authType NONE, because the login is the edge's and the NetworkPolicy
//     is the fence: with NONE every request is permitted
//     (auth/SecurityConfig.java:319-326 at v9.4.0);
//   - main.updateCheckEnabled false, because the image is pinned and box moves it
//     (baseConfig.yml:347).
func Ensure(existing []byte, s Settings) ([]byte, []Change, error) {
	if s.Port < 1 || s.Port > 65535 {
		return nil, nil, fmt.Errorf("port %d is not a port", s.Port)
	}
	if len(strings.TrimSpace(string(existing))) == 0 {
		return nil, nil, fmt.Errorf("%s holds nothing: the image writes its base config there on a first start, and the chart's defaults step fills it before this one", Config)
	}
	doc := split(existing)
	wants := []setting{
		{mainBlock, "urlBase", strconv.Quote(prefix(s.URLBase)), prefix(s.URLBase), "url base"},
		{mainBlock, "port", strconv.Itoa(s.Port), strconv.Itoa(s.Port), "port"},
		{mainBlock, "updateCheckEnabled", "false", "false", "update check"},
		{"auth", "authType", strconv.Quote("NONE"), "NONE", "own login"},
	}
	if s.Host != "" {
		wants = append(wants, setting{mainBlock, "host", strconv.Quote(s.Host), s.Host, "bind"})
	}
	var changes []Change
	for _, w := range wants {
		lines, changed, err := setKey(doc.lines, w)
		if err != nil {
			return nil, nil, err
		}
		doc.lines = lines
		if changed {
			changes = append(changes, Change{Key: w.block + "." + w.key, What: w.what})
		}
	}
	if key, ok := scalarOf(doc.render(), mainBlock, apiKey); ok && blank(key) {
		// NZBHydra2 makes a key only for null, and an empty one matches an empty key:
		// https://github.com/theotherp/nzbhydra2/blob/v9.6.0/core/src/main/java/org/nzbhydra/config/BaseConfigHandler.java#L61
		lines, _, err := setKey(doc.lines, setting{mainBlock, apiKey, noKey, noKey, "API key"})
		if err != nil {
			return nil, nil, err
		}
		doc.lines = lines
		changes = append(changes, Change{Key: mainBlock + "." + apiKey, What: "API key"})
	}
	if len(changes) == 0 {
		return existing, nil, nil
	}
	return doc.render(), changes, nil
}

func blank(key string) bool {
	value, _, err := Reveal(key)
	return err == nil && strings.TrimSpace(value) == ""
}

// Port is the port the file's main block holds, for a rewriter or a diagnostic to
// read the same key this package writes; ok is false for a file that is absent or
// says nothing.
func Port(raw []byte) (int, bool) {
	value, ok := scalarOf(raw, mainBlock, "port")
	if !ok {
		return 0, false
	}
	p, err := strconv.Atoi(value)
	if err != nil || p < 1 || p > 65535 {
		return 0, false
	}
	return p, true
}

func Host(raw []byte) string {
	host, _ := scalarOf(raw, mainBlock, "host")
	return host
}

// APIKey is the key the file's main block stores, as the file holds it: the app
// obfuscates it on save (SensitiveDataObfuscator at v9.4.0), so this is not the
// value an Arr sends.
func APIKey(raw []byte) (string, bool) {
	value, ok := scalarOf(raw, mainBlock, apiKey)
	if !ok || value == "" || value == noKey || value == "~" {
		return "", false
	}
	return value, true
}

// Indexers is how many indexers the file's top-level list holds. An empty list,
// or no list at all, is none.
func Indexers(raw []byte) int {
	doc := split(raw)
	start, end, ok := blockRange(doc.lines, "indexers")
	if !ok {
		return 0
	}
	itemIndent := -1
	n := 0
	for _, line := range doc.lines[start+1 : end] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || !strings.HasPrefix(trimmed, "- ") {
			continue
		}
		indent := leading(line)
		if itemIndent < 0 || indent < itemIndent {
			// A shallower item starts a new list level; deeper ones belong to a
			// nested list such as an indexer's schedule.
			itemIndent = indent
			n = 1
			continue
		}
		if indent == itemIndent {
			n++
		}
	}
	return n
}

// doc is a file split into lines, with the newline and the final-line convention
// it arrived with, so an unchanged file is byte-identical.
type doc struct {
	lines    []string
	newline  string
	trailing bool
}

func split(raw []byte) doc {
	text := string(raw)
	newline := "\n"
	if strings.Contains(text, "\r\n") {
		newline = "\r\n"
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	trailing := strings.HasSuffix(text, "\n")
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	return doc{lines: lines, newline: newline, trailing: trailing}
}

func (d doc) render() []byte {
	text := strings.Join(d.lines, d.newline)
	if d.trailing {
		text += d.newline
	}
	return []byte(text)
}

// setKey writes one owned key into its top-level block and reports whether the
// file disagreed with it.
func setKey(lines []string, w setting) ([]string, bool, error) {
	start, end, ok := blockRange(lines, w.block)
	if !ok {
		return lines, false, fmt.Errorf("%s has no %q block: not the YAML the app writes", Config, w.block)
	}
	indent := childIndent(lines[start+1 : end])
	i := childLine(lines, start, end, indent, w.key)
	if i >= 0 {
		raw := valueAfter(lines[i], w.key)
		if decode(raw) == w.value {
			return lines, false, nil
		}
		lines[i] = strings.Repeat(" ", indent) + w.key + ": " + w.encoded
		return lines, true, nil
	}
	at := end
	for at > start+1 && strings.TrimSpace(lines[at-1]) == "" {
		at--
	}
	line := strings.Repeat(" ", indent) + w.key + ": " + w.encoded
	lines = append(lines[:at], append([]string{line}, lines[at:]...)...)
	return lines, true, nil
}

// blockRange is a top-level block's header line and the line after its last one.
// A top-level key starts at column zero; a blank or comment line inside a block
// does not end it.
func blockRange(lines []string, name string) (start, end int, ok bool) {
	header := name + ":"
	for i, line := range lines {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		if strings.TrimSpace(line) != header {
			continue
		}
		start = i
		end = len(lines)
		for j := i + 1; j < len(lines); j++ {
			trimmed := strings.TrimSpace(lines[j])
			if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "- ") {
				continue
			}
			if !strings.HasPrefix(lines[j], " ") && !strings.HasPrefix(lines[j], "\t") {
				end = j
				break
			}
		}
		return start, end, true
	}
	return 0, 0, false
}

// childIndent is the indentation of a block's direct keys: the shallowest line
// under it that is a mapping key. A file with no children keeps the four spaces
// the app's own writer uses.
func childIndent(block []string) int {
	best := -1
	for _, line := range block {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "- ") {
			continue
		}
		indent := leading(line)
		if indent == 0 {
			continue
		}
		if best < 0 || indent < best {
			best = indent
		}
	}
	if best < 0 {
		return 4
	}
	return best
}

// childLine is the direct key's line in [start,end), or -1.
func childLine(lines []string, start, end, indent int, key string) int {
	for i := start + 1; i < end; i++ {
		if leading(lines[i]) != indent {
			continue
		}
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "- ") {
			continue
		}
		if strings.HasPrefix(trimmed, key+":") {
			return i
		}
	}
	return -1
}

// valueAfter is the scalar text after key's colon.
func valueAfter(line, key string) string {
	trimmed := strings.TrimSpace(line)
	return strings.TrimSpace(strings.TrimPrefix(trimmed, key+":"))
}

// scalarOf reads one key of a top-level block.
func scalarOf(raw []byte, block, key string) (string, bool) {
	doc := split(raw)
	start, end, ok := blockRange(doc.lines, block)
	if !ok {
		return "", false
	}
	indent := childIndent(doc.lines[start+1 : end])
	i := childLine(doc.lines, start, end, indent, key)
	if i < 0 {
		return "", false
	}
	return decode(valueAfter(doc.lines[i], key)), true
}

// decode is a YAML scalar's value for the shapes the app and this package write:
// a double- or single-quoted string, or a plain scalar.
func decode(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		if value, err := strconv.Unquote(raw); err == nil {
			return value
		}
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return strings.ReplaceAll(raw[1:len(raw)-1], "''", "'")
	}
	return raw
}

func leading(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

// prefix is a base path the way the app stores it: one leading slash and none
// after, and "/" for the site root (baseConfig.yml:350 at v9.4.0).
func prefix(base string) string {
	base = strings.TrimSpace(base)
	if base == "" || base == "/" {
		return "/"
	}
	return "/" + strings.Trim(base, "/")
}
