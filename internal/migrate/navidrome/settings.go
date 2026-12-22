package navidrome

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

const (
	settingsFile  = "navidrome.toml"
	boxBackupPath = "/config/backups"
)

// boxSets are the settings that name the old server: its addresses, folders,
// certificates, programs and login proxy. The names are conf.Options'
// (conf/configuration.go:32-265 at v0.65.0), as settingName spells them.
// ReverseProxyWhitelist and ReverseProxyUserHeader are the old names of the ExtAuth
// pair (conf/configuration.go:540-541 at v0.65.0).
var boxSets = map[string]bool{
	"address": true, "port": true, "unixsocketperm": true, "baseurl": true,
	"musicfolder": true, "datafolder": true, "cachefolder": true, "dbpath": true, "logfile": true,
	"tlscert": true, "tlskey": true,
	"ffmpegpath": true, "mpvpath": true, "pluginsfolder": true,
	"extauth": true, "extauthtrustedsources": true, "extauthuserheader": true,
	"reverseproxywhitelist": true, "reverseproxyuserheader": true,
}

const (
	backupPath        = "backuppath"
	artistImageFolder = "artistimagefolder"
)

type withSettings struct{ db rewrite.Rewriter }

func (w withSettings) Check(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	rep, err := w.db.Check(ctx, in)
	if err != nil {
		return rep, err
	}
	_, _, err = settings(in, &rep)
	return rep, err
}

func (w withSettings) Write(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	rep, err := w.db.Write(ctx, in)
	if err != nil {
		return rep, err
	}
	out, mode, err := settings(in, &rep)
	if err != nil || out == nil {
		return rep, err
	}
	if err := atomicfile.Write(filepath.Join(in.Dir, settingsFile), out, mode); err != nil {
		return rep, fmt.Errorf("navidrome: %w", err)
	}
	return rep, nil
}

func settings(in rewrite.Input, rep *rewrite.Report) ([]byte, fs.FileMode, error) {
	raw, err := os.ReadFile(filepath.Join(in.Dir, settingsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("navidrome: %w", err)
	}
	info, err := os.Stat(filepath.Join(in.Dir, settingsFile))
	if err != nil {
		return nil, 0, fmt.Errorf("navidrome: %w", err)
	}
	out, tally := rewriteSettings(raw, func(p string) (string, bool) { return in.Plan.Rewrite(in.App, p) })
	if len(tally) == 0 {
		return nil, 0, nil
	}
	rep.Changes = append(rep.Changes, tally.Changes()...)
	return out, info.Mode(), nil
}

func rewriteSettings(raw []byte, move func(string) (string, bool)) ([]byte, rewrite.Tally) {
	tally := rewrite.Tally{}
	var out bytes.Buffer
	table := ""
	value := openValue{}
	drop := false
	for _, line := range bytes.SplitAfter(raw, []byte("\n")) {
		trimmed := strings.TrimSpace(string(line))
		if value.open() {
			value.next(trimmed)
			if !drop {
				out.Write(line)
			}
			continue
		}
		drop = false
		if strings.HasPrefix(trimmed, "[") {
			table, _, _ = strings.Cut(strings.Trim(trimmed, "["), "]")
			table += "."
			out.Write(line)
			continue
		}
		key, text, ok := strings.Cut(trimmed, "=")
		if !ok || strings.HasPrefix(trimmed, "#") {
			out.Write(line)
			continue
		}
		key, text = strings.TrimSpace(key), strings.TrimSpace(text)
		value.start(text)
		full := table + key
		next, changed := boxValue(settingName(full), text, move)
		drop = changed
		switch {
		case !changed:
			out.Write(line)
		case next == "":
			tally.Add(settingsFile, full, "removed")
		default:
			tally.Add(settingsFile, full, "path")
			out.WriteString(key + " = " + strconv.Quote(next) + "\n")
		}
	}
	return out.Bytes(), tally
}

type openValue struct {
	quote string
	depth int
}

func (v *openValue) open() bool { return v.quote != "" || v.depth > 0 }

func (v *openValue) start(text string) {
	for _, quote := range []string{`"""`, `'''`} {
		if rest, opens := strings.CutPrefix(text, quote); opens && !strings.Contains(rest, quote) {
			v.quote = quote
		}
	}
	if strings.HasPrefix(text, "[") {
		v.depth = nesting(text)
	}
}

func (v *openValue) next(text string) {
	switch {
	case v.quote == "":
		v.depth += nesting(text)
	case strings.Contains(text, v.quote):
		v.quote = ""
	}
}

func boxValue(name, value string, move func(string) (string, bool)) (string, bool) {
	if boxSets[name] {
		return "", true
	}
	inline := strings.HasPrefix(value, "{") && (name == "backup" || name == "plugins")
	if inline {
		return "", true
	}
	if name != backupPath && name != artistImageFolder {
		return "", false
	}
	old, known := tomlString(value)
	if known && old == "" {
		return "", false
	}
	if name == backupPath {
		return boxBackupPath, old != boxBackupPath
	}
	next, covered := move(old)
	if !covered {
		return "", true
	}
	return next, next != old
}

func nesting(line string) int {
	depth := 0
	var quote rune
	for _, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '#':
			return depth
		case r == '[':
			depth++
		case r == ']':
			depth--
		}
	}
	return depth
}

// settingName folds the spellings Navidrome takes for one name: any case, quoted, and
// ND_BACKUP_PATH for Backup.Path (conf/configuration.go:588-618 at v0.65.0).
func settingName(raw string) string {
	name := strings.ToLower(strings.TrimSpace(raw))
	name = strings.TrimPrefix(strings.Trim(name, `"'`), "nd_")
	return strings.NewReplacer("_", "", ".", "", `"`, "", "'", "", " ", "").Replace(name)
}

func tomlString(value string) (string, bool) {
	if value == "" || (value[0] != '"' && value[0] != '\'') {
		return "", false
	}
	end := strings.IndexByte(value[1:], value[0])
	if end < 0 {
		return "", false
	}
	return value[1 : end+1], true
}
