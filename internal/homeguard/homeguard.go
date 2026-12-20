// Package homeguard refuses a host directory box must not mount into app pods:
// a login home named in the passwd file, or a directory holding .ssh, .kube or
// .config/box. The same host-aware check is used by migration discovery, plan
// validation and configure/apply's path checks.
package homeguard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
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
	if dir == "" {
		return ""
	}
	check := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(check); err == nil {
		check = resolved
	}
	if inside := markerInPath(check); inside != "" {
		return fmt.Sprintf("is the %s directory%s", inside, why)
	}
	user := passwdHome(check)
	var held []string
	for _, marker := range markers {
		probe := filepath.Join(check, marker)
		_, err := os.Lstat(probe)
		switch {
		case err == nil:
			held = append(held, filepath.ToSlash(marker))
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		default:
			return fmt.Sprintf("cannot be checked for %s (%s): %v%s", marker, probe, err, why)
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
	return what + why
}

// why is the sentence every home-guard refusal ends with.
const why = ": box cannot mount it into apps; moving the data trees out of it means repointing each app's paths to them, until the swizzin reader does the move itself"

// markerInPath names the credential directory check is or lies inside, empty
// when it is neither.
func markerInPath(check string) string {
	slash := filepath.ToSlash(check)
	for _, marker := range markers {
		ms := filepath.ToSlash(marker)
		if strings.HasSuffix(slash, "/"+ms) || strings.Contains(slash, "/"+ms+"/") {
			return ms
		}
	}
	return ""
}

// User is one entry of the host's passwd file.
type User struct {
	Name  string
	UID   int
	GID   int
	Home  string
	Shell string
}

// ReadPasswd parses one passwd file into its users, skipping blank, comment and
// malformed lines.
func ReadPasswd(path string) ([]User, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []User
	for _, text := range strings.Split(string(raw), "\n") {
		line := strings.TrimSpace(text)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 7 || fields[0] == "" {
			continue
		}
		uid, err := strconv.Atoi(fields[2])
		if err != nil {
			continue
		}
		gid, err := strconv.Atoi(fields[3])
		if err != nil {
			continue
		}
		home := fields[5]
		if strings.TrimSpace(home) == "" {
			continue
		}
		out = append(out, User{
			Name:  fields[0],
			UID:   uid,
			GID:   gid,
			Home:  filepath.Clean(home),
			Shell: strings.TrimSpace(fields[6]),
		})
	}
	return out, nil
}

// Users reads this host's passwd database.
func Users() ([]User, error) {
	users, err := ReadPasswd(passwdFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return users, err
}

// LoginUsers is this host's real login accounts: uid 1000 or above with a shell
// that is not empty or one of nologin, false, sync, shutdown or halt.
func LoginUsers() ([]User, error) {
	users, err := Users()
	if err != nil {
		return nil, err
	}
	out := make([]User, 0, len(users))
	for _, u := range users {
		if u.IsLogin() {
			out = append(out, u)
		}
	}
	return out, nil
}

// IsLogin reports whether u is a real login account: uid 1000 or above and a
// shell other than empty, nologin, false, sync, shutdown or halt.
func (u User) IsLogin() bool {
	if u.UID < 1000 {
		return false
	}
	switch filepath.Base(strings.TrimSpace(u.Shell)) {
	case "", ".", "/", "nologin", "false", "sync", "shutdown", "halt":
		return false
	}
	return true
}

// HomeOf returns the home of the named user in users, as the passwd entry
// spells it.
func HomeOf(users []User, name string) (string, bool) {
	for _, u := range users {
		if u.Name == name && strings.TrimSpace(u.Home) != "" {
			return filepath.Clean(u.Home), true
		}
	}
	return "", false
}

// passwdHome is the user whose login home is dir, empty when none names it.
func passwdHome(dir string) string {
	users, err := Users()
	if err != nil {
		return ""
	}
	for _, u := range users {
		home := strings.TrimSpace(u.Home)
		if home == "" {
			continue
		}
		clean := filepath.Clean(home)
		if clean == dir {
			return u.Name
		}
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved == dir {
			return u.Name
		}
	}
	return ""
}
