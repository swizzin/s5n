package plan

// homes.go holds the optional plan v3 homeMoves list: rename-at-cutover moves of
// top-level data directories out of the single owner's home into the seedbox's
// data root, and the checks that keep those moves off homes, credentials and
// overlapping targets.

import (
	"fmt"
	"path"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
)

// HomeMove is one same-filesystem rename out of a login home: From is a data
// directory under the single swizzin owner's home and To is where it lands under
// the plan's primary data.root.
type HomeMove struct {
	From   string `yaml:"from"`
	To     string `yaml:"to"`
	Absent bool   `yaml:"absent,omitempty"`
}

// checkHomeMoves enforces §4.3: clean absolute from/to, from strictly under a
// passwd home and never the home or a dotfile/credential directory, to under the
// primary data root and safe for the home guard, no duplicates or overlaps, and
// path rules that cover every moved tree without mapping into a stale home.
func (p *Plan) checkHomeMoves() []string {
	if len(p.HomeMoves) == 0 {
		return nil
	}
	users, _ := homeguard.Users()
	primary := p.PrimaryData()
	var problems []string
	if primary == nil {
		problems = append(problems, "homeMoves: a plan with home moves needs a primary data entry to hold their targets")
	}
	for i := range p.HomeMoves {
		m := &p.HomeMoves[i]
		at := fmt.Sprintf("homeMoves[%d]", i)
		problems = append(problems, checkHomeMove(at, m, primary, users)...)
	}
	problems = append(problems, checkHomeMoveOverlaps(p.HomeMoves)...)
	root := ""
	if primary != nil {
		root = path.Clean(primary.Root)
	}
	problems = append(problems, p.checkHomeMoveRules(users, root)...)
	return problems
}

// checkHomeMove validates one move's endpoints.
func checkHomeMove(at string, m *HomeMove, primary *Data, users []homeguard.User) []string {
	var problems []string
	if m.From == "" || !path.IsAbs(m.From) {
		return []string{fmt.Sprintf("%s: from %q is not an absolute path", at, m.From)}
	}
	if m.To == "" || !path.IsAbs(m.To) {
		return []string{fmt.Sprintf("%s: to %q is not an absolute path", at, m.To)}
	}
	if path.Clean(m.From) != m.From {
		problems = append(problems, fmt.Sprintf("%s: from %q is not a clean path", at, m.From))
	}
	if path.Clean(m.To) != m.To {
		problems = append(problems, fmt.Sprintf("%s: to %q is not a clean path", at, m.To))
	}
	if m.From == "/" || isSystemRoot(m.From) {
		problems = append(problems, fmt.Sprintf("%s: from %s is not a directory inside a login home", at, m.From))
	}
	if marker := homeMoveForbiddenSegment(m.From); marker != "" {
		problems = append(problems, fmt.Sprintf("%s: from %s holds %s, which is never moved", at, m.From, marker))
	}
	if !underPasswdHome(m.From, users) {
		problems = append(problems, fmt.Sprintf("%s: from %s is not strictly under a passwd login home", at, m.From))
	}
	if problem := RootProblem(m.To); problem != "" {
		problems = append(problems, at+": "+problem)
	}
	if problem := homeguard.Problem(m.To); problem != "" {
		problems = append(problems, fmt.Sprintf("%s: to %s %s", at, m.To, problem))
	}
	if primary != nil && primary.Root != "" && path.IsAbs(primary.Root) {
		root := path.Clean(primary.Root)
		if m.To == root {
			problems = append(problems, fmt.Sprintf("%s: to %s is the data root itself; name a directory inside it", at, m.To))
		} else if !strings.HasPrefix(m.To, root+"/") {
			problems = append(problems, fmt.Sprintf("%s: to %s is not under the plan's data root %s", at, m.To, root))
		}
	}
	if m.From == m.To {
		problems = append(problems, fmt.Sprintf("%s: from and to are both %s", at, m.From))
	}
	return problems
}

// checkHomeMoveOverlaps refuses duplicates and ancestor/descendant relations
// between move sources and targets: ordering such moves is not representable.
func checkHomeMoveOverlaps(moves []HomeMove) []string {
	var problems []string
	seenFrom := map[string]int{}
	seenTo := map[string]int{}
	for i, m := range moves {
		if j, ok := seenFrom[m.From]; ok {
			problems = append(problems, fmt.Sprintf("homeMoves[%d]: from %q is also homeMoves[%d]'s from", i, m.From, j))
		} else {
			seenFrom[m.From] = i
		}
		if j, ok := seenTo[m.To]; ok {
			problems = append(problems, fmt.Sprintf("homeMoves[%d]: to %q is also homeMoves[%d]'s to", i, m.To, j))
		} else {
			seenTo[m.To] = i
		}
	}
	for i := range moves {
		for j := range moves {
			if i == j {
				continue
			}
			a, b := moves[i], moves[j]
			if isAncestor(a.From, b.From) {
				problems = append(problems, fmt.Sprintf("homeMoves[%d]: from %q contains homeMoves[%d]'s from %q, and both cannot be renamed", i, a.From, j, b.From))
			}
			if isAncestor(a.To, b.To) {
				problems = append(problems, fmt.Sprintf("homeMoves[%d]: to %q contains homeMoves[%d]'s to %q", i, a.To, j, b.To))
			}
			if a.To == b.From || a.From == b.To || isAncestor(a.From, b.To) || isAncestor(a.To, b.From) {
				problems = append(problems, fmt.Sprintf("homeMoves[%d]: %q and %q overlaps homeMoves[%d] (%q and %q)", i, a.From, a.To, j, b.From, b.To))
			}
		}
	}
	return problems
}

// checkHomeMoveRules enforces that the generated path rules cover every home tree
// that moves, agree with the move's target, and never point back into a home.
//
//nolint:gocognit // walks every app's rules once, checking home coverage, targets and consistency.
func (p *Plan) checkHomeMoveRules(users []homeguard.User, root string) []string {
	var problems []string
	for _, name := range p.appNames() {
		app := p.Apps[name]
		for i, r := range app.Paths {
			at := fmt.Sprintf("apps.%s paths[%d]", name, i)
			if r.Default && r.From == r.To && ruleEntersHome(r.To, loginUsers(users)) {
				problems = append(problems, fmt.Sprintf("%s uses %s, and box won't move that folder, so %s couldn't see it on s5n. Point %s at a folder you use for downloads or media, or remove it there, then run discover again", name, r.From, name, name))
				continue
			}
			if r.From != r.To && ruleEntersHome(r.To, users) || ruleEntersHome(r.To, loginUsers(users)) {
				problems = append(problems, fmt.Sprintf("%s: to %s maps into a login home, which box cannot mount into apps; map it under the data root", at, r.To))
			}
			if r.From == r.To || !underPasswdHome(r.From, users) {
				continue
			}
			if r.To == "/config" || strings.HasPrefix(r.To, "/config/") {
				// A config mapping under the login home (rTorrent's session
				// directory) belongs to the config root, not to the moved data.
				continue
			}
			owner := -1
			for mi, m := range p.HomeMoves {
				if r.From == m.From || isAncestor(m.From, r.From) {
					owner = mi
					break
				}
			}
			if owner < 0 {
				problems = append(problems, fmt.Sprintf("%s: from %s is under a login home and no homeMoves entry covers it", at, r.From))
				continue
			}
			rest := strings.TrimPrefix(r.From, p.HomeMoves[owner].From)
			target := p.HomeMoves[owner].To
			if root == "" || !strings.HasPrefix(target, root+"/") {
				continue
			}
			want := expectedRuleTarget(target, root, rest, p.PrimaryData())
			if r.To != want {
				problems = append(problems, fmt.Sprintf("%s: to %s does not follow homeMoves[%d] (want %s)", at, r.To, owner, want))
			}
		}
	}
	// Every move must be represented by at least one rule whose From is the moved tree.
	for mi, m := range p.HomeMoves {
		covered := false
		for _, app := range p.Apps {
			for _, r := range app.Paths {
				if r.From == m.From {
					covered = true
					break
				}
			}
		}
		if !covered {
			problems = append(problems, fmt.Sprintf("homeMoves[%d]: no app path rule starts at the moved tree %s, so the stored paths under it would not be repointed", mi, m.From))
		}
	}
	return problems
}

// expectedRuleTarget maps a rule starting at or under a moved tree to the
// container path the data contract gives it, applying category folder renames
// only inside the media tree.
func expectedRuleTarget(target, root, rest string, data *Data) string {
	base := "/data" + strings.TrimPrefix(target, root)
	rel := strings.TrimPrefix(rest, "/")
	full := target
	if rel != "" {
		full = path.Join(target, rel)
	}
	if data != nil && data.Media != "" {
		mediaTarget := path.Join(root, data.Media)
		if mediaRel, ok := trimDir(full, mediaTarget); ok {
			mediaRel = strings.TrimPrefix(mediaRel, "/")
			if mediaRel != "" {
				return path.Join("/data", data.Media) + folderRenamedRest(mediaRel, data)
			}
		}
	}
	if rel == "" {
		return base
	}
	return base + "/" + rel
}

// folderRenamedRest applies the plan's media folder renames to a path relative
// to the media directory.
func folderRenamedRest(rest string, data *Data) string {
	if data != nil {
		for _, f := range data.Folders {
			if rest == f.From {
				return "/" + f.To
			}
			if tail, ok := strings.CutPrefix(rest, f.From+"/"); ok {
				return "/" + f.To + "/" + tail
			}
		}
	}
	return "/" + rest
}

// underPasswdHome reports whether p is strictly inside a passwd login home.
// Users come from the host's passwd file; a path under /home/<name>/ is also
// accepted when the passwd database on the validating host does not list that
// fixture home, while the home itself is always refused.
func underPasswdHome(p string, users []homeguard.User) bool {
	if !path.IsAbs(p) || p == "/" {
		return false
	}
	for _, u := range users {
		home := strings.TrimSpace(u.Home)
		if home == "" || !path.IsAbs(home) {
			continue
		}
		home = path.Clean(home)
		if p == home {
			return false
		}
		if isAncestor(home, p) {
			return true
		}
	}
	rest, ok := strings.CutPrefix(p, "/home/")
	if !ok {
		return false
	}
	head, tail, ok := strings.Cut(rest, "/")
	return ok && head != "" && head != "s5n" && tail != ""
}

func loginUsers(users []homeguard.User) []homeguard.User {
	var out []homeguard.User
	for _, u := range users {
		if u.IsLogin() {
			out = append(out, u)
		}
	}
	return out
}

// ruleEntersHome reports whether a path rule's target is a login home or inside one.
func ruleEntersHome(p string, users []homeguard.User) bool {
	if !path.IsAbs(p) {
		return false
	}
	p = path.Clean(p)
	for _, u := range users {
		home := strings.TrimSpace(u.Home)
		if home == "" || !path.IsAbs(home) {
			continue
		}
		home = path.Clean(home)
		if p == home || isAncestor(home, p) {
			return true
		}
	}
	if p == "/root" || strings.HasPrefix(p, "/root/") {
		return true
	}
	if rest, ok := strings.CutPrefix(p, "/home/"); ok {
		name, _, _ := strings.Cut(rest, "/")
		if name != "" && name != "s5n" {
			return true
		}
	}
	return false
}

// isSystemRoot reports whether p is one of the top-level system trees.
func isSystemRoot(p string) bool {
	for _, sys := range SystemRoots {
		if p == sys {
			return true
		}
	}
	return false
}

// homeMoveForbiddenSegment names the dotfile or credential directory in a move
// source, empty when it is a plain data directory name.
func homeMoveForbiddenSegment(p string) string {
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if strings.HasPrefix(seg, ".") {
			return seg
		}
	}
	return ""
}

// isAncestor reports whether a is strictly an ancestor directory of b.
func isAncestor(a, b string) bool {
	return a != b && strings.HasPrefix(b, a+"/")
}
