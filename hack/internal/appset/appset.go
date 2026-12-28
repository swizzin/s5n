// Package appset is the apps an e2e cell installs for one catalog app.
package appset

import (
	"slices"

	"github.com/swizzin/s5n/internal/catalog"
)

const Downloader = "qbittorrent"

var NeedDownloader = []string{"autobrr", "qui", "pbh"}

func Installed(cat *catalog.Catalog, name string) []string {
	apps := Closure(cat, name)
	needs := slices.ContainsFunc(apps, func(app string) bool { return slices.Contains(NeedDownloader, app) })
	if needs && !slices.Contains(apps, Downloader) {
		apps = append([]string{Downloader}, apps...)
	}
	return apps
}

func Closure(cat *catalog.Catalog, name string) []string {
	byName := make(map[string]catalog.App, len(cat.Apps()))
	for _, app := range cat.Apps() {
		byName[app.Name] = app
	}
	return closure(byName, name)
}

func closure(byName map[string]catalog.App, name string) []string {
	var out []string
	seen := map[string]bool{}
	var add func(string)
	add = func(app string) {
		if seen[app] {
			return
		}
		seen[app] = true
		if entry, ok := byName[app]; ok {
			for _, group := range entry.Requires {
				if len(group) > 0 {
					add(group[0])
				}
			}
		}
		out = append(out, app)
	}
	add(name)
	return out
}
