// Package mediaroot rewrites the library folders Jellyfin and Emby keep beside
// their database, under root/default.
package mediaroot

import (
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

const root = "root/default"

var escape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

type Edit struct {
	File, Where, Rewrote string
	Count                int
}

func Analyse(in rewrite.Input) ([]Edit, []plan.Uncovered, error) {
	libraries, err := os.ReadDir(filepath.Join(in.Dir, filepath.FromSlash(root)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", root, err)
	}
	var edits []Edit
	var uncovered []plan.Uncovered
	for _, library := range libraries {
		if !library.IsDir() {
			continue
		}
		dir := path.Join(root, library.Name())
		files, err := os.ReadDir(filepath.Join(in.Dir, filepath.FromSlash(dir)))
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", dir, err)
		}
		for _, f := range files {
			file := path.Join(dir, f.Name())
			// https://github.com/jellyfin/jellyfin/blob/v10.11.0/Emby.Server.Implementations/Library/LibraryManager.cs
			// AddMediaPathInternal names a link after its media folder, not the library.
			link := strings.HasSuffix(f.Name(), ".mblink")
			if !f.Type().IsRegular() || (!link && f.Name() != "options.xml") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(in.Dir, filepath.FromSlash(file)))
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", file, err)
			}
			if !link {
				rewrote, count, missed := options(in, file, raw)
				uncovered = append(uncovered, missed...)
				if count > 0 {
					edits = append(edits, Edit{File: file, Where: "PathInfos", Rewrote: rewrote, Count: count})
				}
				continue
			}
			if edit, missed := linkEdit(in, file, string(raw)); missed != nil {
				uncovered = append(uncovered, *missed)
			} else if edit != nil {
				edits = append(edits, *edit)
			}
		}
	}
	return edits, uncovered, nil
}

func linkEdit(in rewrite.Input, file, raw string) (*Edit, *plan.Uncovered) {
	stored := strings.TrimSpace(raw)
	if stored == "" {
		return nil, nil
	}
	moved, ok := in.Plan.Rewrite(in.App, stored)
	switch {
	case !ok:
		return nil, &plan.Uncovered{App: in.App, File: file, Key: "path", Path: stored}
	case moved == stored:
		return nil, nil
	}
	// The file is the path and nothing else: a newline added here would be read
	// as part of it.
	return &Edit{File: file, Where: "path", Rewrote: strings.Replace(raw, stored, moved, 1), Count: 1}, nil
}

func Note(u plan.Uncovered) string {
	return fmt.Sprintf("%s: %s names %s, which the new box doesn't have. Remove that folder from the library if it's gone", u.App, u.File, u.Path)
}

func Write(dir string, edits []Edit) error {
	for _, e := range edits {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(e.File)), []byte(e.Rewrote), 0o644); err != nil { //nolint:forbidigo // the staged copy of a file the app wrote
			return fmt.Errorf("write %s: %w", e.File, err)
		}
	}
	return nil
}

// options rewrites every library path the options declare, leaving the
// document's other bytes as they are: the app writes this file and reads it back,
// and a shape this package re-serialised would be a file Jellyfin does not expect.
func options(in rewrite.Input, file string, raw []byte) (string, int, []plan.Uncovered) {
	var uncovered []plan.Uncovered
	const open, close = "<Path>", "</Path>"
	text := string(raw)
	var out strings.Builder
	count := 0
	rest := text
	for {
		start := strings.Index(rest, open)
		if start < 0 {
			out.WriteString(rest)
			break
		}
		end := strings.Index(rest[start:], close)
		if end < 0 {
			out.WriteString(rest)
			break
		}
		end += start
		stored := rest[start+len(open) : end]
		out.WriteString(rest[:start+len(open)])
		trimmed := html.UnescapeString(strings.TrimSpace(stored))
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			out.WriteString(stored)
		} else {
			moved, covered := in.Plan.Rewrite(in.App, trimmed)
			if !covered {
				uncovered = append(uncovered, plan.Uncovered{App: in.App, File: file, Key: "PathInfos", Path: trimmed})
			}
			if covered && moved != trimmed {
				out.WriteString(escape.Replace(moved))
				count++
			} else {
				out.WriteString(stored)
			}
		}
		rest = rest[end:]
	}
	return out.String(), count, uncovered
}

// SetUp says the source finished its first-run wizard. The chart's startup-wizard asks the same
// file, and sets no password when it has (#577).
func SetUp(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "config", "system.xml"))
	return err == nil && strings.Contains(string(raw), "<IsStartupWizardCompleted>true<")
}
