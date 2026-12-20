// Package homeguard refuses a host directory box must not mount into app pods:
// a login home named in the passwd file, or a directory holding .ssh, .kube or
// .config/box. The same host-aware check is used by migration discovery, plan
// validation and configure/apply's path checks.
package homeguard

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// passwdFile is the passwd database this host reads; a test points it at its
// own file to name a home the machine does not have.
var passwdFile = "/etc/passwd"

// markers are the entries whose presence says a directory is a user's home,
// even when the passwd database does not name it.
var markers = []string{".ssh", ".kube", filepath.Join(".config", "box")}

// Problem returns the clause a refusal uses for dir, empty when dir is safe to
// adopt. The check follows a link to the directory it names.
func Problem(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	check := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(check); err == nil {
		check = resolved
	}
	user := passwdHome(check)
	var held []string
	for _, marker := range markers {
		if _, err := os.Lstat(filepath.Join(check, marker)); err == nil {
			held = append(held, filepath.ToSlash(marker))
		}
	}
	if user == "" && len(held) == 0 {
		return ""
	}
	sort.Strings(held)
	var what string
	switch {
	case user != "" && len(held) > 0:
		what = fmt.Sprintf("is the login home of %s and holds %s", user, strings.Join(held, ", "))
	case user != "":
		what = fmt.Sprintf("is the login home of %s", user)
	default:
		what = fmt.Sprintf("holds %s", strings.Join(held, ", "))
	}
	return what + ": box cannot mount it into apps; moving the data trees out of it means repointing each app's paths to them, until the swizzin reader does the move itself"
}

// passwdHome is the user whose login home is dir, empty when none names it.
func passwdHome(dir string) string {
	f, err := os.Open(passwdFile)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 6 || fields[0] == "" {
			continue
		}
		home := strings.TrimSpace(fields[5])
		if home == "" {
			continue
		}
		clean := filepath.Clean(home)
		if clean == dir {
			return fields[0]
		}
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved == dir {
			return fields[0]
		}
	}
	return ""
}
