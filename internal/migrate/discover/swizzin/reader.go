// Package swizzin reads a classic swizzin host as a discover.Source: installed
// lock files, swizdb owners, systemd units, nginx sites and the per-app config
// trees, all through a host-root seam so a fixture tree can stand in for a live
// host. It never reads /root or /etc/htpasswd*: credentials are refused at the
// guard before any open.
package swizzin

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/migrate/discover"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/seedpath"
)

// Options configures a reader. Root is the directory the host is mounted at:
// empty means "/" on a live host, and a fixture root in tests. Mounts and
// UnitState override the host filesystem for tests.
type Options struct {
	Root      string
	Mounts    []seedpath.Mount
	UnitState map[string]string
	// OpenHook is called with every logical host path the reader touches.
	OpenHook func(logical string)
	// Device returns the filesystem id of a logical host path, for the home
	// chooser's tests; nil reads the fixture's own stat.
	Device func(logical string) (uint64, error)
}

// Reader is one swizzin source. It is read once through Observe; Raw returns the
// whitelisted evidence of the same read.
type Reader struct {
	root string
	opts Options

	opened []string
	raw    map[string][]byte
	snap   *snapshot
}

// snapshot is what Observe read, kept for Raw and the plan construction.
type snapshot struct {
	users      []homeguard.User
	installed  []string
	locks      []string
	owners     map[string]string
	units      []unitInfo
	unitStates map[string]string
	nginx      nginxInfo
	swizdb     map[string]string
	apps       []discover.App
	endpoints  []discover.Endpoint
	notes      []string
	skipped    []discover.Skipped
	activity   discover.Activity
	layout     *discover.SeedLayout
	appStored  map[string][]string
}

// New returns a reader for the host mounted at root; empty is "/".
func New(root string) *Reader { return NewWith(Options{Root: root}) }

// NewWith returns a reader with fixture seams for tests.
func NewWith(opts Options) *Reader {
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		root = "/"
	}
	root = filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	return &Reader{root: root, opts: opts}
}

// Kind is the platform name a plan records.
func (r *Reader) Kind() string { return plan.Swizzin }

// HostRoot is the directory the source host is mounted at.
func (r *Reader) HostRoot() string { return r.root }

// Opened is every logical host path the reader has touched, in order.
func (r *Reader) Opened() []string { return append([]string(nil), r.opened...) }

// full resolves a logical host path under the root seam.
func (r *Reader) full(logical string) string {
	logical = path.Clean("/" + strings.TrimPrefix(logical, "/"))
	if r.root == "/" {
		return logical
	}
	return filepath.Join(r.root, filepath.FromSlash(strings.TrimPrefix(logical, "/")))
}

// record notes one host access and calls the test hook.
func (r *Reader) record(logical string) {
	logical = path.Clean(logical)
	r.opened = append(r.opened, logical)
	if r.opts.OpenHook != nil {
		r.opts.OpenHook(logical)
	}
}

// forbid refuses the swizzin credential files: never read, even as evidence.
func forbid(logical string) error {
	logical = path.Clean(logical)
	if logical == "/root" || strings.HasPrefix(logical, "/root/") {
		return errors.New("swizzin credential files under /root are never read")
	}
	if strings.HasPrefix(logical, "/etc/htpasswd") {
		return errors.New("swizzin htpasswd files are never read")
	}
	return nil
}

// logicalOf maps a resolved path under the root seam back to its logical host
// path, refusing anything outside the root.
func (r *Reader) logicalOf(resolved string) (string, error) {
	if r.root == "/" {
		return path.Clean("/" + strings.TrimPrefix(filepath.ToSlash(resolved), "/")), nil
	}
	rel, err := filepath.Rel(r.root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s resolves outside the source root %s", resolved, r.root)
	}
	return path.Clean("/" + filepath.ToSlash(rel)), nil
}

// resolve checks a logical path against the root seam and credential guard,
// following links through the deepest existing ancestor and returning the
// confined relative path under r.root.
func (r *Reader) resolve(logical string) (string, error) {
	logical = path.Clean("/" + strings.TrimPrefix(logical, "/"))
	if err := forbid(logical); err != nil {
		return "", err
	}
	full := r.full(logical)
	cur := full
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			resolvedLogical, lerr := r.logicalOf(resolved)
			if lerr != nil {
				return "", lerr
			}
			if ferr := forbid(resolvedLogical); ferr != nil {
				return "", ferr
			}
			r.record(resolvedLogical)
			return strings.TrimPrefix(resolvedLogical, "/"), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// openRoot opens the source host root for confined reads.
func (r *Reader) openRoot() (*os.Root, error) {
	return os.OpenRoot(r.root)
}

// readFile reads a whitelisted logical file; ok is false when it does not exist.
func (r *Reader) readFile(logical string) ([]byte, bool, error) {
	logical = path.Clean(logical)
	if err := forbid(logical); err != nil {
		return nil, false, err
	}
	r.record(logical)
	rel, err := r.resolve(logical)
	if err != nil {
		return nil, false, err
	}
	root, err := r.openRoot()
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	data, err := root.ReadFile(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return data, true, nil
}

// readDir lists a whitelisted logical directory; ok is false when it is absent.
func (r *Reader) readDir(logical string) ([]os.DirEntry, bool, error) {
	logical = path.Clean(logical)
	if err := forbid(logical); err != nil {
		return nil, false, err
	}
	r.record(logical)
	rel, err := r.resolve(logical)
	if err != nil {
		return nil, false, err
	}
	root, err := r.openRoot()
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, false, err
	}
	return entries, true, nil
}

// exists reports whether a logical path exists without opening it for reading.
func (r *Reader) exists(logical string) (bool, error) {
	logical = path.Clean(logical)
	if err := forbid(logical); err != nil {
		return false, err
	}
	r.record(logical)
	rel, err := r.resolve(logical)
	if err != nil {
		return false, err
	}
	root, err := r.openRoot()
	if err != nil {
		return false, err
	}
	defer root.Close()
	_, err = root.Lstat(rel)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	return false, err
}

// isDir reports whether a logical path is a directory.
func (r *Reader) isDir(logical string) (bool, error) {
	logical = path.Clean(logical)
	if err := forbid(logical); err != nil {
		return false, err
	}
	r.record(logical)
	rel, err := r.resolve(logical)
	if err != nil {
		return false, err
	}
	root, err := r.openRoot()
	if err != nil {
		return false, err
	}
	defer root.Close()
	info, err := root.Stat(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return false, nil
		}
		return false, err
	}
	return info.IsDir(), nil
}

// lstat returns an entry's info without following a link.
func (r *Reader) lstat(logical string) (fs.FileInfo, error) {
	logical = path.Clean(logical)
	if err := forbid(logical); err != nil {
		return nil, err
	}
	r.record(logical)
	rel, err := r.resolve(logical)
	if err != nil {
		return nil, err
	}
	root, err := r.openRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Lstat(rel)
}

// Detect reports whether the host root has swizzin evidence: at least one lock
// file under /install.
func Detect(root string) bool {
	r := New(root)
	entries, ok, err := r.readDir("/install")
	if err != nil || !ok {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), ".") && strings.HasSuffix(e.Name(), ".lock") {
			return true
		}
	}
	return false
}

// ReadPasswd parses the fixture or host passwd file through the shared reader.
func (r *Reader) ReadPasswd() ([]homeguard.User, error) {
	data, ok, err := r.readFile("/etc/passwd")
	if err != nil {
		return nil, fmt.Errorf("read /etc/passwd under %s: %w", r.root, err)
	}
	if !ok {
		return nil, fmt.Errorf("read /etc/passwd under %s: no such file", r.root)
	}
	return homeguard.ParsePasswd(data), nil
}

// Observe reads the swizzin host once.
func (r *Reader) Observe(ctx context.Context) (discover.Inventory, error) {
	if err := ctx.Err(); err != nil {
		return discover.Inventory{}, err
	}
	r.raw = map[string][]byte{}
	users, err := r.ReadPasswd()
	if err != nil {
		return discover.Inventory{}, err
	}
	byName := map[string]homeguard.User{}
	for _, u := range users {
		byName[u.Name] = u
	}
	installed, locks, err := r.readLocks()
	if err != nil {
		return discover.Inventory{}, err
	}
	if len(installed) == 0 {
		return discover.Inventory{}, errors.New("no swizzin app found: /install holds no .<app>.lock file")
	}
	rawLocks := "installed locks:\n" + strings.Join(locks, "\n") + "\n"
	r.raw["install/locks"] = []byte(rawLocks)

	owners, swizdb, err := r.readSwizdb(installed)
	if err != nil {
		return discover.Inventory{}, err
	}
	units, err := r.readUnits()
	if err != nil {
		return discover.Inventory{}, err
	}
	nginx, err := r.readNginx()
	if err != nil {
		return discover.Inventory{}, err
	}
	s := &snapshot{
		users:     users,
		installed: installed,
		locks:     locks,
		owners:    owners,
		units:     units,
		swizdb:    swizdb,
		nginx:     nginx,
		appStored: map[string][]string{},
	}
	if err := r.buildSnapshot(ctx, s, byName); err != nil {
		return discover.Inventory{}, err
	}
	r.snap = s
	inv := discover.Inventory{
		Host: discover.HostFacts{
			Root:   r.root,
			Owners: ownerList(s.apps),
		},
		Apps:      s.apps,
		Endpoints: s.endpoints,
		Activity:  s.activity,
		Layout:    s.layout,
		Skipped:   s.skipped,
		Notes:     s.notes,
	}
	return inv, nil
}

// readLocks lists the installed locks under /install.
func (r *Reader) readLocks() (installed, locks []string, err error) {
	entries, ok, err := r.readDir("/install")
	if err != nil {
		return nil, nil, fmt.Errorf("read /install: %w", err)
	}
	if !ok {
		return nil, nil, errors.New("no swizzin app found: /install does not exist")
	}
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".lock") {
			continue
		}
		lock := strings.TrimSuffix(strings.TrimPrefix(name, "."), ".lock")
		if lock == "" || lock == "nginx" || lock == rutorrentLock || lock == "delugeweb" {
			if lock == "nginx" || lock == rutorrentLock || lock == "delugeweb" {
				locks = append(locks, name)
			}
			continue
		}
		if seen[lock] {
			continue
		}
		seen[lock] = true
		installed = append(installed, lock)
		locks = append(locks, name)
	}
	sort.Strings(installed)
	sort.Strings(locks)
	return installed, locks, nil
}

// readSwizdb reads <app>/owner and the calibre keys, the only swizdb values a
// swizzin reader uses.
func (r *Reader) readSwizdb(installed []string) (owners map[string]string, all map[string]string, err error) {
	owners = map[string]string{}
	all = map[string]string{}
	readKey := func(app, key string) (string, error) {
		logical := path.Join("/var/lib/swizzin/db", app, key)
		data, ok, err := r.readFile(logical)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", nil
		}
		value := strings.TrimSpace(strings.Split(string(data), "\n")[0])
		if value != "" {
			all[app+"/"+key] = value
			rawKey := "swizdb/" + app + "/" + key
			r.raw[rawKey] = []byte(value + "\n")
		}
		return value, nil
	}
	for _, app := range installed {
		owner, err := readKey(app, "owner")
		if err != nil {
			return nil, nil, fmt.Errorf("read swizdb owner for %s: %w", app, err)
		}
		if owner != "" {
			owners[app] = owner
		}
	}
	for _, key := range []struct{ app, key string }{
		{"calibre", "library_user"},
		{"calibre", "library_path"},
	} {
		if _, err := readKey(key.app, key.key); err != nil {
			return nil, nil, fmt.Errorf("read swizdb %s/%s: %w", key.app, key.key, err)
		}
	}
	return owners, all, nil
}

// unitInfo is one systemd unit the swizzin host has installed.
type unitInfo struct {
	Name     string
	App      string
	Instance string
	Enabled  bool
	User     string
	Home     string
}

// readUnits reads the unit inventory under /etc/systemd/system without needing
// systemd: unit files and multi-user.target.wants links are the evidence.
func (r *Reader) readUnits() ([]unitInfo, error) {
	dirs := []string{"/etc/systemd/system", "/etc/systemd/system/multi-user.target.wants"}
	enabled := map[string]bool{}
	entries, ok, err := r.readDir(dirs[1])
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dirs[1], err)
	}
	if ok {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".service") {
				enabled[e.Name()] = true
			}
		}
	}
	entries, ok, err = r.readDir(dirs[0])
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dirs[0], err)
	}
	if !ok {
		return nil, nil
	}
	var out []unitInfo
	seen := map[string]bool{}
	add := func(name string, enabledUnit bool) error {
		if seen[name] || !strings.HasSuffix(name, ".service") {
			return nil
		}
		seen[name] = true
		base := strings.TrimSuffix(name, ".service")
		app, inst := base, ""
		if i := strings.IndexByte(base, '@'); i >= 0 {
			app, inst = base[:i], base[i+1:]
		}
		info := unitInfo{Name: name, App: app, Instance: inst, Enabled: enabledUnit || enabled[name]}
		logical := path.Join(dirs[0], name)
		data, present, err := r.readFile(logical)
		if err != nil {
			return err
		}
		if present {
			info.User, info.Home = unitUserAndHome(string(data), inst)
		}
		out = append(out, info)
		return nil
	}
	for _, e := range entries {
		if err := add(e.Name(), false); err != nil {
			return nil, err
		}
	}
	for name := range enabled {
		if err := add(name, true); err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	// Unit names in the raw evidence, never their bodies (which can carry env secrets).
	var lines []string
	for _, u := range out {
		state := "present"
		if u.Enabled {
			state = "enabled"
		}
		lines = append(lines, u.Name+" "+state)
	}
	if len(lines) > 0 {
		r.raw["systemd/units"] = []byte(strings.Join(lines, "\n") + "\n")
	}
	return out, nil
}

// unitUserAndHome reads User= and ExecStart's home/data flags from one unit body.
func unitUserAndHome(body, instance string) (user, home string) {
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "User=") {
			v := strings.TrimSpace(strings.TrimPrefix(line, "User="))
			if v == "%i" {
				v = instance
			}
			if v != "" && !strings.Contains(v, "%") {
				user = v
			}
		}
		if strings.HasPrefix(line, "ExecStart=") {
			for _, field := range strings.Fields(line) {
				for _, prefix := range []string{"-data=", "--data=", "--datafolder=", "-config=", "--config="} {
					if v, ok := strings.CutPrefix(field, prefix); ok {
						v = strings.Trim(v, `"'`)
						if strings.HasPrefix(v, "/home/") {
							home = homeUser(v)
						}
					}
				}
			}
		}
	}
	return user, home
}

// homeUser is the account name in a /home/<user>/... path.
func homeUser(p string) string {
	rest, ok := strings.CutPrefix(path.Clean(p), "/home/")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	return name
}

// nginxApp is one app's nginx location and upstream port.
type nginxApp struct {
	Location string
	Port     int
	File     string
}

// nginxInfo is what /etc/nginx/apps and conf.d hold.
type nginxInfo struct {
	present bool
	apps    map[string]nginxApp
	perUser map[string]map[string]nginxApp
}

// readNginx parses the shared nginx app and per-user upstream configs.
func (r *Reader) readNginx() (nginxInfo, error) {
	info := nginxInfo{present: false, apps: map[string]nginxApp{}, perUser: map[string]map[string]nginxApp{}}
	if ok, err := r.exists("/install/.nginx.lock"); err != nil {
		return info, err
	} else if ok {
		info.present = true
	}
	readConfDir := func(dir string, perUser bool) error {
		entries, ok, err := r.readDir(dir)
		if err != nil {
			return fmt.Errorf("read %s: %w", dir, err)
		}
		if !ok {
			return nil
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
				continue
			}
			logical := path.Join(dir, e.Name())
			data, present, err := r.readFile(logical)
			if err != nil {
				return err
			}
			if !present {
				continue
			}
			raw := []byte(redactNginx(string(data)))
			r.raw[strings.TrimPrefix(logical, "/")] = raw
			parsed := parseNginx(string(data))
			base := strings.TrimSuffix(e.Name(), ".conf")
			if !perUser {
				app := base
				info.apps[app] = nginxApp{Location: parsed.location, Port: parsed.port, File: logical}
				continue
			}
			user, app, ok := splitUserApp(base)
			if !ok {
				continue
			}
			if info.perUser[user] == nil {
				info.perUser[user] = map[string]nginxApp{}
			}
			info.perUser[user][app] = nginxApp{Location: parsed.location, Port: parsed.port, File: logical}
		}
		return nil
	}
	if err := readConfDir("/etc/nginx/apps", false); err != nil {
		return info, err
	}
	if err := readConfDir("/etc/nginx/conf.d", true); err != nil {
		return info, err
	}
	return info, nil
}

// redactNginx drops directives that name a credential file from raw evidence.
func redactNginx(body string) string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "auth_basic_user_file") {
			out = append(out, "# auth_basic_user_file omitted")
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// splitUserApp splits <user>.<app> at the first dot.
func splitUserApp(base string) (user, app string, ok bool) {
	user, app, ok = strings.Cut(base, ".")
	return user, app, ok && user != "" && app != ""
}

// parsedNginx is the fields the swizzin reader uses from one nginx config.
type parsedNginx struct {
	location string
	port     int
}

// nginxBlock is one location block as far as route selection needs it.
type nginxBlock struct {
	path     string
	port     int
	proxy    bool
	redirect bool
	static   bool
}

// parseNginx reads the location that serves the app and its proxy/upstream port
// from one config. Swizzin's configs put redirects and API aliases before the
// proxied app block, so the first location is not the app's route.
//
//nolint:gocognit // one line walk over nginx blocks: upstreams, locations and directives.
func parseNginx(body string) parsedNginx {
	upstreams := map[string]int{}
	type frame struct {
		upstream string
		block    *nginxBlock
	}
	var stack []frame
	var blocks []*nginxBlock
	current := func() *nginxBlock {
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i].block != nil {
				return stack[i].block
			}
		}
		return nil
	}
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "location ") && strings.Contains(line, "{") {
			loc := nginxLocation(line)
			if loc != "" {
				b := &nginxBlock{path: loc}
				blocks = append(blocks, b)
				stack = append(stack, frame{block: b})
			} else {
				stack = append(stack, frame{})
			}
			continue
		}
		if strings.HasPrefix(line, "upstream ") && strings.Contains(line, "{") {
			fields := strings.Fields(line)
			name := ""
			if len(fields) >= 2 {
				name = strings.TrimSpace(strings.TrimSuffix(fields[1], "{"))
			}
			stack = append(stack, frame{upstream: name})
			continue
		}
		if strings.HasPrefix(line, "}") {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if strings.HasSuffix(line, "{") {
			stack = append(stack, frame{})
			continue
		}
		if len(stack) > 0 && stack[len(stack)-1].upstream != "" {
			if strings.HasPrefix(line, "server ") {
				if port := hostPort(fieldAfter(line, "server")); port > 0 {
					upstreams[stack[len(stack)-1].upstream] = port
				}
			}
			continue
		}
		b := current()
		if b == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "proxy_pass "):
			b.proxy = true
			target := strings.TrimSuffix(fieldAfter(line, "proxy_pass"), ";")
			target = strings.TrimPrefix(target, "http://")
			target = strings.TrimPrefix(target, "https://")
			target = strings.SplitN(target, "/", 2)[0]
			if port := hostPort(target); port > 0 {
				b.port = port
			} else if p := upstreams[target]; p > 0 {
				b.port = p
			}
		case strings.HasPrefix(line, "return "):
			b.redirect = true
		case strings.HasPrefix(line, "alias "), strings.HasPrefix(line, "try_files "):
			b.static = true
		}
	}
	out := parsedNginx{}
	chosen := chooseNginxLocation(blocks)
	if chosen != nil {
		out.location = normalizeBase(chosen.path)
		out.port = chosen.port
	}
	if out.port == 0 {
		for _, b := range blocks {
			if b.port > 0 {
				out.port = b.port
				break
			}
		}
	}
	if out.port == 0 && len(upstreams) == 1 {
		for _, p := range upstreams {
			out.port = p
		}
	}
	return out
}

// chooseNginxLocation picks the app's own route: a proxied non-API location,
// then a static non-API location, then a plain non-API location, skipping
// redirects and API-only blocks where possible.
func chooseNginxLocation(blocks []*nginxBlock) *nginxBlock {
	type pick func(*nginxBlock) bool
	isAPI := func(p string) bool {
		p = strings.TrimSuffix(path.Clean("/"+strings.TrimPrefix(p, "/")), "/")
		return p == "/api" || strings.HasSuffix(p, "/api") || strings.Contains(p, "/api/")
	}
	choose := func(pick pick) *nginxBlock {
		var best *nginxBlock
		for _, b := range blocks {
			if b.path == "" || b.redirect || isAPI(b.path) || !pick(b) {
				continue
			}
			if best == nil || len(b.path) < len(best.path) || (len(b.path) == len(best.path) && b.path < best.path) {
				best = b
			}
		}
		return best
	}
	if b := choose(func(b *nginxBlock) bool { return b.proxy }); b != nil {
		return b
	}
	if b := choose(func(b *nginxBlock) bool { return b.static }); b != nil {
		return b
	}
	if b := choose(func(*nginxBlock) bool { return true }); b != nil {
		return b
	}
	// Last resort: any proxied block, even one whose path carries /api.
	for _, b := range blocks {
		if b.proxy {
			return b
		}
	}
	if len(blocks) > 0 {
		return blocks[0]
	}
	return nil
}

func fieldAfter(line, directive string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(line, directive))
	return strings.TrimSpace(rest)
}

// hostPort extracts a port from host:port, 127.0.0.1:1234 or localhost:1234.
func hostPort(addr string) int {
	addr = strings.TrimSpace(strings.TrimSuffix(addr, ";"))
	addr = strings.Trim(addr, `"'`)
	if fields := strings.Fields(addr); len(fields) > 0 {
		addr = fields[0]
	}
	i := strings.LastIndexByte(addr, ':')
	if i < 0 {
		return 0
	}
	port := 0
	for _, ch := range addr[i+1:] {
		if ch < '0' || ch > '9' {
			return 0
		}
		port = port*10 + int(ch-'0')
	}
	if port < 1 || port > 65535 {
		return 0
	}
	return port
}

// nginxLocation extracts the path from a location line.
func nginxLocation(line string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(line, "location"))
	rest = strings.TrimSuffix(rest, "{")
	fields := strings.Fields(rest)
	for _, f := range fields {
		if strings.HasPrefix(f, "/") {
			return f
		}
	}
	return ""
}

// The two systemd states the fixture and live command share.
const (
	unitActive       = "active"
	unitInactive     = "inactive"
	unitDeactivating = "deactivating"
)

// unitStates reads the fixture or host unit state. A live root with no fixture
// file asks systemctl is-active; a fixture root with no file is unknown.
//
//nolint:gocognit // fixture state, live systemctl and stop recipe in one read.
func (r *Reader) unitStates(units []string) (map[string]string, discover.Activity, error) {
	states := map[string]string{}
	if r.opts.UnitState != nil {
		for _, u := range units {
			states[u] = r.opts.UnitState[u]
		}
	} else {
		logical := "/var/lib/swizzin/unit-state"
		data, ok, err := r.readFile(logical)
		if err != nil {
			return nil, discover.Activity{}, err
		}
		if ok {
			for _, line := range strings.Split(string(data), "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					states[fields[0]] = fields[1]
				}
			}
		} else if r.root == "/" {
			for _, u := range units {
				state := "unknown"
				out, err := exec.Command("systemctl", "is-active", u).Output()
				if err == nil || len(out) > 0 {
					switch strings.TrimSpace(string(out)) {
					case unitActive, "activating", "reloading":
						state = unitActive
					case unitInactive, "failed", "stopped":
						state = unitInactive
					case unitDeactivating:
						state = "deactivating"
					}
				}
				states[u] = state
			}
		}
	}
	var stop discover.StopRecipe
	if len(units) > 0 && contains(units, "nginx.service") {
		stop.Commands = append(stop.Commands, "sudo systemctl stop nginx")
		stop.Notes = append(stop.Notes, "stop nginx first: it holds ports 80 and 443")
	}
	var appUnits []string
	for _, u := range units {
		if u != "nginx.service" {
			appUnits = append(appUnits, u)
		}
	}
	sort.Strings(appUnits)
	if len(appUnits) > 0 {
		stop.Commands = append(stop.Commands, "sudo systemctl stop "+strings.Join(appUnits, " "))
	}
	act := discover.Activity{State: discover.ActivityStopped, Stop: stop}
	running := false
	known := false
	var unknown []string
	for _, u := range units {
		switch states[u] {
		case unitActive, "activating", "reloading", unitDeactivating:
			running = true
			known = true
		case unitInactive, "failed", "stopped":
			known = true
		default:
			unknown = append(unknown, u)
		}
	}
	switch {
	case running:
		act.State = discover.ActivityRunning
	case len(unknown) > 0:
		act.State = discover.ActivityUnknown
		sort.Strings(unknown)
		if !known {
			if r.opts.UnitState != nil {
				act.Why = "the fixture recorded no state for the installed units"
			} else if r.root != "/" {
				act.Why = "no unit state file at /var/lib/swizzin/unit-state"
			} else {
				act.Why = "systemctl is-active did not answer for the installed units"
			}
		} else {
			act.Why = "the unit state is unknown for " + strings.Join(unknown, ", ")
		}
	case known:
		act.State = discover.ActivityStopped
	default:
		act.State = discover.ActivityUnknown
		act.Why = "the source names no units whose state can be proved"
	}
	return states, act, nil
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// readLiveMounts reads /proc/self/mountinfo for the live host's chooser.
func readLiveMounts() ([]seedpath.Mount, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return seedpath.ParseMountInfo(f)
}

// Raw returns the whitelisted evidence of the last Observe.
func (r *Reader) Raw(ctx context.Context) (map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.snap == nil {
		return nil, errors.New("swizzin reader: Raw called before Observe")
	}
	out := make(map[string][]byte, len(r.raw))
	for k, v := range r.raw {
		out[k] = append([]byte(nil), v...)
	}
	return out, nil
}

// ownerList is the distinct owners the observation named, sorted.
func ownerList(apps []discover.App) []discover.Owner {
	seen := map[string]bool{}
	var out []discover.Owner
	for _, app := range apps {
		if !app.Owner.Known {
			continue
		}
		key := fmt.Sprintf("%d:%d:%s", app.Owner.UID, app.Owner.GID, app.Owner.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, app.Owner)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
