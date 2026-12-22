package rewrite

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

const (
	appJackett   = "jackett"
	appProwlarr  = "prowlarr"
	appNZBHydra2 = "nzbhydra2"
)

// feedPaths are the end of the feed address each indexer app serves, which says which
// indexer it is: Jackett's /api/v2.0/indexers/<id>/results/torznab
// (src/Jackett.Server/Controllers/ResultsController.cs:189 at v0.25.232), Prowlarr's
// /<id>/api (src/Prowlarr.Api.V1/Indexers/NewznabController.cs:61 at v3.2.0.5840) and
// NZBHydra2's /torznab.
var feedPaths = map[string]*regexp.Regexp{
	appJackett:   regexp.MustCompile(`/api/v2\.0/indexers/.*$`),
	appProwlarr:  regexp.MustCompile(`/[0-9]+(/api)?/?$`),
	appNZBHydra2: regexp.MustCompile(`/(torznab|api)(/api)?/?$`),
}

// Feed is an indexer address on the box, and whether the stored one named an app this
// run moves.
func (in Input) Feed(stored string) (moved string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(stored))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", false
	}
	app := ""
	if res := in.ResolveURL(u); res.Verdict == plan.Rewrite {
		app = res.App
	} else if Loopback(u.Hostname()) {
		if feedPaths[appJackett].MatchString(u.Path) {
			app, _ = in.Sole(appJackett)
		}
		if app == "" {
			return "", false
		}
	}
	end, known := in.Targets[app]
	if !known {
		return "", false
	}
	moved = end.URL()
	if tail := feedPaths[app]; tail != nil {
		moved += tail.FindString(u.Path)
	}
	if u.RawQuery != "" {
		moved += "?" + u.RawQuery
	}
	return moved, true
}

// Origin is a feed address without its path, query or login: any of them can hold a key.
func Origin(stored string) string {
	u, err := url.Parse(strings.TrimSpace(stored))
	if err != nil {
		return "an address"
	}
	return u.Scheme + "://" + u.Host
}

// OnlyOne says which app a client was pointed at because it is the only one of its kind.
func OnlyOne(name, stored, app string) string {
	return fmt.Sprintf("%q used %s, and will use %s on s5n: it is the only one here. If that was another %s, change it in the app", name, stored, app, app)
}

// Stranded is the report's line for a connection no pass moved, when its address is on the
// old server or looks like it: an app's port or an app's path under any other name.
func (in Input) Stranded(file, where, what, stored, app string) (Left, bool) {
	u, err := url.Parse(strings.TrimSpace(stored))
	if err != nil || u.Hostname() == "" {
		return Left{}, false
	}
	left := Left{File: file, Where: where, What: Origin(stored)}
	if Loopback(u.Hostname()) {
		left.Why = "no app on s5n answers there"
		left.Detail = fmt.Sprintf("%s uses %s, and no app on s5n answers there, so it won't work. Change its address in %s", what, left.What, app)
		return left, true
	}
	if in.ResolveURL(u).Verdict == plan.Leave || !in.looksMoved(u) {
		return Left{}, false
	}
	left.Why = "box cannot tell if that is this server"
	left.Detail = fmt.Sprintf("%s uses %s. If that is this server, it won't work after the move: change its address in %s", what, left.What, app)
	return left, true
}

func (in Input) looksMoved(u *url.URL) bool {
	if in.Plan != nil && in.Plan.Claimed(URLPort(u)) || feedPaths[appJackett].MatchString(u.Path) {
		return true
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if first == "nzbhydra" {
		first = appNZBHydra2
	}
	_, ok := in.Targets[first]
	return ok
}
