package main

import (
	"strings"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

// showAppPasswords prints the app password on the run that first gives it to an account, and
// names the apps that take it. An older chart makes one password per app (#275).
func showAppPasswords(out say.Reporter, res release.Result) {
	var first, known []release.AppPassword
	for _, p := range res.Passwords {
		switch {
		case p.Password == "":
		case !p.Shared:
			redact(p.Password)
			out.Line(p.App + " password: " + p.Password + "  (shown once; sign in to " + p.Name + " as " + p.Login + ", and change it there if you like)")
		case p.Known:
			known = append(known, p)
		default:
			first = append(first, p)
		}
	}
	if len(first) > 0 {
		redact(first[0].Password)
		out.Line("app password: " + first[0].Password + "  (shown once, for " + signIns(first) + ")")
	}
	if len(known) > 0 {
		out.Line("app password: unchanged  (for " + signIns(known) + ")")
	}
}

// signIns is "Jellyfin and Emby as alice, Calibre-Web as admin".
func signIns(passwords []release.AppPassword) string {
	var logins []string
	apps := map[string][]string{}
	for _, p := range passwords {
		if apps[p.Login] == nil {
			logins = append(logins, p.Login)
		}
		apps[p.Login] = append(apps[p.Login], p.Name)
	}
	parts := make([]string, len(logins))
	for i, login := range logins {
		parts[i] = say.And(apps[login]) + " as " + login
	}
	return strings.Join(parts, ", ")
}
