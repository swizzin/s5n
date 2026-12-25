package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/homelink"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

func linkHome(out say.Reporter, grantPath, home string) {
	if geteuid() != 0 {
		return
	}
	sb, err := seedbox.Load(grantPath, "")
	if err != nil {
		out.Detail(fmt.Sprintf("home links: %v", err))
		return
	}
	uid, uerr := rollbackID(sb, "puid")
	gid, gerr := rollbackID(sb, "pgid")
	vols, verr := sb.Storage()
	if uerr != nil || gerr != nil || verr != nil {
		out.Detail(fmt.Sprintf("home links: puid %v, pgid %v, storage %v", uerr, gerr, verr))
		return
	}
	if home == "" {
		home = homeOfUID(uid)
	}
	if home == "" {
		out.Detail(fmt.Sprintf("home links: no login account has uid %d", uid))
		return
	}
	out.Rows(homeLinkRows(home, uid, gid, vols))
}

func homeOfUID(uid int) string {
	users, err := homeguard.LoginUsers()
	if err != nil {
		return ""
	}
	for _, u := range users {
		if u.UID == uid {
			return u.Home
		}
	}
	return ""
}

func homeLinkRows(home string, uid, gid int, vols []seedbox.Volume) []say.Row {
	var rows []say.Row
	for _, v := range vols {
		if v.Mount != "" || pathsOverlap(filepath.Join(home, v.Kind), v.Path) {
			continue
		}
		row := say.Row{Mark: say.MarkDone, Name: "~/" + v.Kind, Facts: []string{"links to " + v.Path}}
		made, err := homelink.Make(home, v.Kind, v.Path, uid, gid)
		switch {
		case err != nil:
			row.Mark, row.Facts, row.Why = say.MarkNote, []string{"not linked", "your files are in " + v.Path}, err.Error()
		case made == homelink.Already:
			continue
		case made == homelink.Taken:
			row.Mark, row.Facts = say.MarkNote, []string{"already exists, so box left it alone", "your files are in " + v.Path}
		}
		rows = append(rows, row)
	}
	return rows
}

func pathsOverlap(a, b string) bool {
	a, b = filepath.Clean(a)+"/", filepath.Clean(b)+"/"
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
