// Package homeguard refuses a host directory box must not mount into app pods:
// a login home named in the passwd file, a directory containing one, or a
// directory holding .ssh, .kube, .config/box or .config/s5n. The same check is
// used by migration discovery, plan validation and configure/apply's path
// checks. It reads /etc/passwd directly, not NSS (LDAP, sssd): a login home
// known only to NSS is not matched unless a credential marker names it.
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

// Markers are the entries whose presence says a directory is a user's home,
// even when the passwd database does not name it.
var Markers = []string{".ssh", ".kube", filepath.Join(".config", "box"), filepath.Join(".config", "s5n")}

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
	users, err := Users()
	if err != nil {
		return fmt.Sprintf("cannot be checked against the passwd database: %v%s", err, why)
	}
	user := ""
	var above []User
	for _, u := range users {
		home := strings.TrimSpace(u.Home)
		if home == "" {
			continue
		}
		home = canonicalPath(filepath.Clean(home))
		switch {
		case home == check:
			if user == "" {
				user = u.Name
			}
		case under(check, home):
			above = append(above, User{Name: u.Name, Home: u.Home})
		}
	}
	var held []string
	for _, marker := range Markers {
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
	var parts []string
	if user != "" {
		parts = append(parts, fmt.Sprintf("is the login home of %s", user))
	}
	if len(above) > 0 {
		sort.Slice(above, func(i, j int) bool {
			if above[i].Home != above[j].Home {
				return above[i].Home < above[j].Home
			}
			return above[i].Name < above[j].Name
		})
		if len(above) == 1 {
			parts = append(parts, fmt.Sprintf("contains the login home of %s (%s)", above[0].Name, above[0].Home))
		} else {
			names := make([]string, 0, len(above))
			for _, u := range above {
				names = append(names, fmt.Sprintf("%s (%s)", u.Name, u.Home))
			}
			parts = append(parts, "contains the login homes of "+strings.Join(names, ", "))
		}
	}
	if len(held) > 0 {
		sort.Strings(held)
		parts = append(parts, "holds "+strings.Join(held, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " and ") + why
}

// canonicalPath resolves the links in the part of p that exists; a missing
// home keeps its clean path.
func canonicalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	return p
}

// under reports whether home is strictly below root, at a path boundary.
func under(root, home string) bool {
	if root == "/" {
		return strings.HasPrefix(home, "/") && home != "/"
	}
	return strings.HasPrefix(home, root+string(filepath.Separator))
}

// why is the sentence every home-guard refusal ends with.
const why = ": box cannot mount it into apps; moving the data trees out of it means repointing each app's paths to them, until the swizzin reader does the move itself"

// markerInPath names the credential directory check is or lies inside, empty
// when it is neither.
func markerInPath(check string) string {
	slash := filepath.ToSlash(check)
	for _, marker := range Markers {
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
	return ParsePasswd(raw), nil
}

// ParsePasswd parses passwd file contents into its users, skipping blank,
// comment and malformed lines.
func ParsePasswd(raw []byte) []User {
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
		home := strings.TrimSpace(fields[5])
		if home != "" {
			home = filepath.Clean(home)
		}
		out = append(out, User{
			Name:  fields[0],
			UID:   uid,
			GID:   gid,
			Home:  home,
			Shell: strings.TrimSpace(fields[6]),
		})
	}
	return out
}

// Users reads this host's passwd database.
func Users() ([]User, error) {
	return ReadPasswd(passwdFile)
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
