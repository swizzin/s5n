package swizzin

// apps.go maps the installed swizzin apps onto box's catalog apps: owners come
// from swizdb, units and config directories (never /root/*.info), the multi-user
// refusal comes before any app is built, and each app's ConfigTree normalizes
// swizzin's home layout onto the chart's config root.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/linktree"
	"github.com/swizzin/s5n/internal/migrate/discover"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rtorrent"
	"github.com/swizzin/s5n/internal/seedpath"
)

type ownership int

const (
	perUserOwned ownership = iota
	singleOwned
	systemOwned
)

// spec is one supported swizzin app's mapping.
type spec struct {
	catalog string
	own     ownership
	// homeDirs are paths relative to the owner's home that evidence a per-user
	// app (config files/dirs) or the single-owner config directory (first one).
	homeDirs []string
	// systemDirs are fixed config directories for system-account apps.
	systemDirs []string
	// defaultPort and defaultBase are the installer's documented fallbacks when
	// neither the app's config nor nginx names them.
	defaultPort int
	defaultBase string
}

// rutorrentLock is swizzin's companion lock and nginx config name for rtorrent.
const rutorrentLock = "rutorrent"

//nolint:goconst // the map keys and catalog names are swizzin's own words and the catalog's own names.
var specs = map[string]spec{
	"qbittorrent":  {catalog: "qbittorrent", own: perUserOwned, homeDirs: []string{".config/qBittorrent"}, defaultBase: "/qbittorrent"},
	"transmission": {catalog: "transmission", own: perUserOwned, homeDirs: []string{".config/transmission-daemon"}, defaultPort: 9091, defaultBase: "/transmission"}, //nolint:goconst // swizzin lock name
	"rtorrent":     {catalog: "rtorrent", own: perUserOwned, homeDirs: []string{".rtorrent.rc", ".sessions"}, defaultBase: "/rutorrent"},
	"deluge":       {catalog: "deluge", own: perUserOwned, homeDirs: []string{".config/deluge"}, defaultPort: 8112, defaultBase: "/deluge"},
	"sabnzbd":      {catalog: "sabnzbd", own: singleOwned, homeDirs: []string{".config/sabnzbd"}, defaultPort: 65080, defaultBase: "/sabnzbd"},
	"nzbget":       {catalog: "nzbget", own: perUserOwned, homeDirs: []string{"nzbget"}, defaultPort: 6789, defaultBase: "/nzbget"},
	"autobrr":      {catalog: "autobrr", own: perUserOwned, homeDirs: []string{".config/autobrr"}, defaultBase: "/autobrr"},
	"qui":          {catalog: "qui", own: perUserOwned, homeDirs: []string{".config/qui"}, defaultBase: "/qui"},
	"flood":        {catalog: "flood", own: perUserOwned, homeDirs: []string{".config/flood"}, defaultPort: 3000, defaultBase: "/flood"},
	"netronome":    {catalog: "netronome", own: perUserOwned, homeDirs: []string{".config/netronome"}, defaultPort: 7575, defaultBase: "/netronome"},
	"sonarr":       {catalog: "sonarr", own: singleOwned, homeDirs: []string{".config/Sonarr"}, defaultPort: 8989, defaultBase: "/sonarr"},
	"radarr":       {catalog: "radarr", own: singleOwned, homeDirs: []string{".config/Radarr"}, defaultPort: 7878, defaultBase: "/radarr"},
	"prowlarr":     {catalog: "prowlarr", own: singleOwned, homeDirs: []string{".config/Prowlarr"}, defaultPort: 9696, defaultBase: "/prowlarr"},
	"lidarr":       {catalog: "lidarr", own: singleOwned, homeDirs: []string{".config/Lidarr"}, defaultPort: 8686, defaultBase: "/lidarr"},
	"jackett":      {catalog: "jackett", own: singleOwned, homeDirs: []string{".config/Jackett"}, defaultPort: 9117, defaultBase: "/jackett"},
	"nzbhydra":     {catalog: "nzbhydra2", own: singleOwned, homeDirs: []string{".config/nzbhydra2"}, defaultPort: 5076, defaultBase: "/nzbhydra"},
	"plex":         {catalog: "plex", own: systemOwned, systemDirs: []string{"/var/lib/plexmediaserver/Library/Application Support/Plex Media Server"}, defaultPort: 32400},
	"tautulli":     {catalog: "tautulli", own: systemOwned, systemDirs: []string{"/opt/tautulli"}, defaultPort: 8181, defaultBase: "/tautulli"},
	"navidrome":    {catalog: "navidrome", own: singleOwned, homeDirs: []string{".config/navidrome"}, defaultPort: 4533, defaultBase: "/navidrome"},
	"syncthing":    {catalog: "syncthing", own: perUserOwned, homeDirs: []string{".config/syncthing", ".local/state/syncthing"}, defaultPort: 8384, defaultBase: "/syncthing"},
	"jfago":        {catalog: "jfa-go", own: systemOwned, systemDirs: []string{"/opt/jfago/config"}, defaultPort: 8056, defaultBase: "/jfa-go"},
	"calibreweb":   {catalog: "calibre-web", own: systemOwned, systemDirs: []string{"/opt/calibreweb"}, defaultPort: 8083, defaultBase: "/calibreweb"}, //nolint:goconst // swizzin lock name
	"bazarr":       {catalog: "bazarr", own: systemOwned, systemDirs: []string{"/opt/bazarr/data"}, defaultPort: 6767, defaultBase: "/bazarr"},
	"jellyfin":     {catalog: "jellyfin", own: systemOwned, systemDirs: []string{"/etc/jellyfin"}, defaultPort: 8096, defaultBase: "/jellyfin"},
	"emby":         {catalog: "emby", own: systemOwned, systemDirs: []string{"/var/lib/emby"}, defaultPort: 8096, defaultBase: "/emby"},
}

// absentFromSwizzin are catalog apps swizzin 1bb1321 never installs.
//
//nolint:goconst // the keys are swizzin lock names and the values the catalog's names.
var absentFromSwizzin = map[string]string{
	"seerr":         "seerr",
	"peerbanhelper": "peerbanhelper",
	"pbh":           "peerbanhelper",
	"maintainerr":   "maintainerr",
}

// layoutRefusal checks the named refused rows before any owner is resolved.
//
//nolint:gocognit // one case per refused row: each names the paths and the reason it is refused.
func (r *Reader) layoutRefusal(lock string) error {
	switch lock {
	case "bazarr":
		data := "/opt/bazarr/data"
		legacy := path.Join(data, "config/config.ini")
		if ok, err := r.exists(legacy); err != nil {
			return err
		} else if ok {
			return fmt.Errorf("bazarr uses swizzin's legacy layout %s, while box's bazarr config is config/config.yaml with db/bazarr.db: this layout is not migrated", legacy)
		}
		okYAML, err := r.exists(path.Join(data, "config/config.yaml"))
		if err != nil {
			return err
		}
		okDB, err := r.exists(path.Join(data, "db/bazarr.db"))
		if err != nil {
			return err
		}
		if !okYAML || !okDB {
			return fmt.Errorf("bazarr's swizzin layout has neither %s nor %s (it has legacy %s or no matching DB): box's bazarr config is config/config.yaml with db/bazarr.db, so this layout is not migrated", path.Join(data, "config/config.yaml"), path.Join(data, "db/bazarr.db"), legacy)
		}
	case "jellyfin":
		db := "/var/lib/jellyfin/data/jellyfin.db"
		if err := requireSplitDB(r, lock, "/etc/jellyfin", db, "data/jellyfin.db"); err != nil {
			return err
		}
	case "emby":
		db := "/var/lib/emby/data/library.db"
		if ok, err := r.exists(db); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("emby has no library database at %s. Open Emby in swizzin once, then run discover again", db)
		}
	}
	return nil
}

// requireSplitDB refuses the split /etc + /var/lib layout unless the matching
// library database is there under the chart's data/ name.
func requireSplitDB(r *Reader, app, etcDir, dbPath, expected string) error {
	okEtc, err := r.exists(etcDir)
	if err != nil {
		return err
	}
	okDB, err := r.exists(dbPath)
	if err != nil {
		return err
	}
	if okEtc && okDB {
		return nil
	}
	return fmt.Errorf("%s's swizzin install keeps settings under %s and data under %s, while box's %s config expects one config root with %s: the expected DB %s is missing, so the old library is not converted", app, etcDir, path.Dir(path.Dir(dbPath)), app, expected, dbPath)
}

// buildSnapshot resolves owners, refuses multi-user boxes and builds each app.
//
//nolint:gocognit // resolves owners, refuses multi-user boxes and builds every app in one read.
func (r *Reader) buildSnapshot(ctx context.Context, s *snapshot, byName map[string]homeguard.User) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.owners = map[string]string{}
	s.unitStates = map[string]string{}

	// Reject locks swizzin never ships before treating them as outside apps.
	for _, lock := range s.installed {
		if name, absent := absentFromSwizzin[lock]; absent {
			return fmt.Errorf("lock .%s.lock is present, but swizzin does not ship %s: a classic swizzin source cannot contribute %s", lock, name, name)
		}
	}

	var supported []string
	for _, lock := range s.installed {
		if lock == "filebrowser" {
			s.skipped = append(s.skipped, discover.Skipped{
				Workload: "swizzin/" + lock,
				Why:      "box can't read the settings of swizzin's FileBrowser. Turn on box's own after the migration",
			})
			continue
		}
		if err := r.layoutRefusal(lock); err != nil {
			return err
		}
		if _, ok := specs[lock]; ok {
			supported = append(supported, lock)
			continue
		}
		s.skipped = append(s.skipped, discover.Skipped{
			Workload: "swizzin/" + lock,
			Why:      fmt.Sprintf("swizzin app %s has no catalog app, so migrate does not touch it", lock),
		})
	}
	if len(supported) == 0 {
		names := strings.Join(s.installed, ", ")
		return fmt.Errorf("no swizzin app found: installed locks (%s) are all outside box's catalog", names)
	}

	// Phase 1: every app's owner candidates, validated against passwd, collected
	// across apps so the multi-user refusal names every swizzin user at once.
	chosen := map[string]homeguard.User{}
	userSet := map[string]homeguard.User{}
	addUser := func(u homeguard.User) { userSet[u.Name] = u }
	for _, lock := range supported {
		sp := specs[lock]
		users, err := r.ownerCandidates(lock, sp, s, byName)
		if err != nil {
			return err
		}
		if len(users) == 0 {
			return fmt.Errorf("%s has no owner: swizdb %s/owner is absent and no unit or config directory names one (swizzin's /root/*.info is never read)", lock, lock)
		}
		for _, u := range users {
			addUser(u)
		}
		if len(users) == 1 {
			chosen[lock] = users[0]
		}
	}
	// Also count homes that hold swizzin config/data for installed per-user apps
	// even without an app owner (a second user's trees still make the box multi-user).
	for _, u := range r.scanHomeUsers(s, supported) {
		addUser(u)
	}
	if len(userSet) > 1 {
		return multiUserRefusal(userSet)
	}
	if len(userSet) == 0 {
		return fmt.Errorf("no swizzin owner found: no installed app names a login user (swizzin's /root/*.info is never read)")
	}
	var owner homeguard.User
	for _, u := range userSet {
		owner = u
	}
	for _, lock := range supported {
		if _, ok := chosen[lock]; !ok {
			chosen[lock] = owner
		}
	}

	// Choose the seedbox tree for the single owner's passwd home.
	if err := r.chooseLayout(s, owner); err != nil {
		return err
	}

	// Phase 2: build each app in catalog name order for deterministic plans.
	sort.Slice(supported, func(i, j int) bool {
		a, b := specs[supported[i]], specs[supported[j]]
		if a.catalog != b.catalog {
			return a.catalog < b.catalog
		}
		return supported[i] < supported[j]
	})
	packages := r.installedPackages()
	ports := map[int]string{}
	for _, lock := range supported {
		app, ep, err := r.buildApp(lock, specs[lock], chosen[lock], s, ports)
		if err != nil {
			return err
		}
		app.Version = r.installedVersion(lock, chosen[lock], packages)
		s.apps = append(s.apps, app)
		if ep != nil {
			s.endpoints = append(s.endpoints, *ep)
		}
	}

	// Activity and stop recipe over every installed unit and shared nginx.
	units := r.installedUnits(s)
	states, activity, err := r.unitStates(units)
	if err != nil {
		return err
	}
	s.unitStates, s.activity = states, activity
	var stateLines []string
	for _, u := range units {
		stateLines = append(stateLines, u+" "+s.unitStates[u])
	}
	if len(stateLines) > 0 {
		r.raw["unit-state"] = []byte(strings.Join(stateLines, "\n") + "\n")
	}
	sort.Slice(s.skipped, func(i, j int) bool { return s.skipped[i].Workload < s.skipped[j].Workload })
	return nil
}

// multiUserRefusal is the decided single-user refusal line naming the users.
func multiUserRefusal(users map[string]homeguard.User) error {
	names := make([]string, 0, len(users))
	for name := range users {
		names = append(names, name)
	}
	sort.Strings(names)
	return fmt.Errorf("this box has %d swizzin users: box migrates a single-user box today; multi-user migration comes with `box adduser` (users: %s)",
		len(users), strings.Join(names, ", "))
}

// ownerCandidates collects every plausible owner for one supported app.
//
//nolint:gocognit // one evidence source per ownership kind, each naming the user it found.
func (r *Reader) ownerCandidates(lock string, sp spec, s *snapshot, byName map[string]homeguard.User) ([]homeguard.User, error) {
	found := map[string]homeguard.User{}
	var homes []string
	switch sp.own {
	case perUserOwned:
		if lock == "syncthing" {
			// syncthing@<user>.service or its config directory.
			for _, u := range s.units {
				if u.App == "syncthing" && u.Instance != "" {
					homes = append(homes, u.Instance)
				}
			}
		}
		for _, u := range s.units {
			if u.App != lock {
				continue
			}
			if u.Instance != "" {
				homes = append(homes, u.Instance)
			} else if sp.own == perUserOwned && u.User != "" && !isSystemUser(byName[u.User]) {
				homes = append(homes, u.User)
			}
		}
		for user, apps := range s.nginx.perUser {
			if _, ok := apps[lock]; ok {
				homes = append(homes, user)
			}
		}
		for _, u := range s.users {
			if !u.IsLogin() || u.Home == "" || !strings.HasPrefix(path.Clean(u.Home), "/") {
				continue
			}
			for _, rel := range sp.homeDirs {
				logical := path.Join(u.Home, rel)
				ok, err := r.exists(logical)
				if err != nil {
					return nil, err
				}
				if ok {
					homes = append(homes, u.Name)
					break
				}
			}
		}
	case singleOwned:
		if v := s.swizdb[lock+"/owner"]; v != "" {
			homes = append(homes, v)
		}
		for _, u := range s.units {
			if u.App != lock {
				continue
			}
			if u.Instance != "" {
				homes = append(homes, u.Instance)
			} else if u.User != "" {
				homes = append(homes, u.User)
			} else if u.Home != "" {
				homes = append(homes, u.Home)
			}
		}
		for _, u := range s.users {
			if !u.IsLogin() || u.Home == "" {
				continue
			}
			for _, rel := range sp.homeDirs {
				logical := path.Join(u.Home, rel)
				ok, err := r.exists(logical)
				if err != nil {
					return nil, err
				}
				if ok {
					homes = append(homes, u.Name)
					break
				}
			}
		}
	case systemOwned:
		if v := s.swizdb[lock+"/owner"]; v != "" {
			homes = append(homes, v)
		}
		if lock == "calibreweb" {
			if v := s.swizdb["calibre/library_user"]; v != "" {
				homes = append(homes, v)
			}
		}
		for _, u := range s.units {
			if u.App != lock {
				continue
			}
			if u.Instance != "" {
				homes = append(homes, u.Instance)
			} else if u.User != "" {
				if owner, ok := byName[u.User]; ok && !isSystemUser(owner) {
					homes = append(homes, u.User)
				}
			}
		}
		if len(homes) == 0 {
			for _, u := range r.swizzinEvidenceUsers(s, byName) {
				homes = append(homes, u.Name)
			}
		}
		if len(homes) == 0 {
			for _, u := range s.users {
				if u.IsLogin() && u.Home != "" {
					homes = append(homes, u.Name)
				}
			}
			if len(homes) > 1 {
				sort.Strings(homes)
				return nil, fmt.Errorf("box can't tell which user %s belongs to: this server has %s. Run `swizdb set %s/owner <user>`, then run discover again", lock, strings.Join(homes, ", "), lock)
			}
		}
	}
	for _, name := range homes {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		u, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("%s names user %q, who is not in /etc/passwd", lock, name)
		}
		if !u.IsLogin() {
			return nil, fmt.Errorf("%s names user %q, who is not a login account", lock, name)
		}
		if sp.own == systemOwned && isSystemUser(u) {
			return nil, fmt.Errorf("%s's swizdb owner %q is a system account, not the seedbox user", lock, name)
		}
		found[u.Name] = u
	}
	var out []homeguard.User
	for _, u := range found {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func isSystemUser(u homeguard.User) bool {
	return u.UID >= 0 && u.UID < 1000
}

// swizzinEvidenceUsers is every login user the installed apps or their configs
// name, the master-user fallback for an app that records no owner of its own.
func (r *Reader) swizzinEvidenceUsers(s *snapshot, byName map[string]homeguard.User) []homeguard.User {
	found := map[string]homeguard.User{}
	addName := func(name string) {
		name = strings.TrimSpace(name)
		if u, ok := byName[name]; ok && u.IsLogin() {
			found[u.Name] = u
		}
	}
	for key, value := range s.swizdb {
		if strings.HasSuffix(key, "/owner") {
			addName(value)
		}
	}
	for _, u := range s.units {
		addName(u.Instance)
		addName(u.User)
		addName(u.Home)
	}
	for user := range s.nginx.perUser {
		addName(user)
	}
	for _, lock := range s.installed {
		sp, ok := specs[lock]
		if !ok || sp.own != perUserOwned {
			continue
		}
		for _, u := range s.users {
			if !u.IsLogin() || u.Home == "" {
				continue
			}
			for _, rel := range sp.homeDirs {
				if ok, err := r.exists(path.Join(u.Home, rel)); err == nil && ok {
					found[u.Name] = u
					break
				}
			}
		}
	}
	out := make([]homeguard.User, 0, len(found))
	for _, u := range found {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// scanHomeUsers finds login users whose homes hold swizzin config/data for an
// installed per-user app even when no owner evidence named them.
func (r *Reader) scanHomeUsers(s *snapshot, supported []string) []homeguard.User {
	var out []homeguard.User
	for _, lock := range supported {
		sp := specs[lock]
		if sp.own != perUserOwned {
			continue
		}
		for _, u := range s.users {
			if !u.IsLogin() || u.Home == "" {
				continue
			}
			for _, rel := range sp.homeDirs {
				ok, err := r.exists(path.Join(u.Home, rel))
				if err == nil && ok {
					out = append(out, u)
					break
				}
			}
		}
	}
	return out
}

// chooserHost is the seedpath.Host over the reader's root seam and passwd.
type chooserHost struct {
	r     *Reader
	users []homeguard.User
}

func (h chooserHost) Resolve(p string) (string, error) {
	p = path.Clean(p)
	rel, err := h.r.resolve(p)
	if err != nil {
		return "", err
	}
	return "/" + rel, nil
}

func (h chooserHost) HomeProblem(dir string) string {
	dir = path.Clean(dir)
	want, _ := h.Resolve(dir)
	var same string
	var above []homeguard.User
	for _, u := range h.users {
		if u.Home == "" {
			continue
		}
		home, _ := h.Resolve(u.Home)
		switch {
		case home == want:
			if same == "" {
				same = u.Name
			}
		case home != want && strings.HasPrefix(home, want+"/"):
			above = append(above, u)
		}
	}
	var held []string
	for _, marker := range []string{".ssh", ".kube", ".config/box"} {
		if ok, err := h.r.exists(path.Join(dir, marker)); err == nil && ok {
			held = append(held, marker)
		}
	}
	why := ": box cannot mount it into apps; moving the data trees out of it means repointing each app's paths to them, until the swizzin reader does the move itself"
	var parts []string
	if same != "" {
		parts = append(parts, fmt.Sprintf("is the login home of %s", same))
	}
	if len(above) > 0 {
		sort.Slice(above, func(i, j int) bool { return above[i].Home < above[j].Home })
		if len(above) == 1 {
			parts = append(parts, fmt.Sprintf("contains the login home of %s (%s)", above[0].Name, above[0].Home))
		} else {
			var names []string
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

// chooseLayout runs the shared #451 chooser for the single owner's passwd home.
func (r *Reader) chooseLayout(s *snapshot, owner homeguard.User) error {
	mounts := r.opts.Mounts
	if mounts == nil && r.root == "/" {
		ms, err := readLiveMounts()
		if err != nil {
			return fmt.Errorf("read the mount table for the seedbox default paths: %w", err)
		}
		mounts = ms
	}
	host := chooserHost{r: r, users: s.users}
	choice, err := seedpath.ChooseHome(host, s.users, mounts, owner.Name, owner.Home)
	if err != nil {
		return err
	}
	s.layout = &discover.SeedLayout{
		User: owner.Name, Home: owner.Home,
		DataRoot: choice.Data(), ConfigRoot: choice.Config(), Reason: choice.Reason,
		Users: append([]homeguard.User(nil), s.users...),
	}
	s.notes = append(s.notes, fmt.Sprintf("the seedbox tree is %s: data %s, config %s (%s)",
		choice.Root, choice.Data(), choice.Config(), choice.Reason))
	// The ~/data link target must not exist (lstat, including a dangling symlink).
	linkPath := path.Join(owner.Home, "data")
	if _, err := r.lstat(linkPath); err == nil {
		return fmt.Errorf("%s already exists, and apply creates the ~/data link there for the home move target %s: move or remove it and run discover again", linkPath, choice.Data())
	}
	s.notes = append(s.notes, fmt.Sprintf("~/data (%s) is absent; apply creates the link to %s", linkPath, choice.Data()))
	return nil
}

// buildApp builds one supported app's observation.
//
//nolint:gocognit // builds one app's tree, port, URL base, owner and stored paths in one read.
func (r *Reader) buildApp(lock string, sp spec, owner homeguard.User, s *snapshot, ports map[int]string) (discover.App, *discover.Endpoint, error) {
	tree, err := r.buildTree(lock, sp, owner)
	if err != nil {
		return discover.App{}, nil, err
	}
	if err := tree.Validate(); err != nil {
		return discover.App{}, nil, fmt.Errorf("%s's config tree: %w", lock, err)
	}
	host := discover.HostConfig{Root: r.root}
	port, ok, err := discover.ConfigPort(sp.catalog, tree, host)
	if err != nil {
		return discover.App{}, nil, fmt.Errorf("%s's config port: %w", lock, err)
	}
	if !ok {
		port = 0
	}
	nginxPort := 0
	var nginxLoc string
	nginxKeys := []string{lock}
	if lock == "rtorrent" {
		nginxKeys = []string{rutorrentLock, "rtorrent"}
	}
	for _, key := range nginxKeys {
		if na, ok := s.nginx.perUser[owner.Name][key]; ok {
			if nginxPort == 0 {
				nginxPort = na.Port
			}
			if nginxLoc == "" {
				nginxLoc = na.Location
			}
		}
		if appN, ok := s.nginx.apps[key]; ok {
			if nginxPort == 0 {
				nginxPort = appN.Port
			}
			if nginxLoc == "" {
				nginxLoc = appN.Location
			}
		}
	}
	switch {
	case ok && nginxPort > 0 && port != nginxPort:
		s.notes = append(s.notes, fmt.Sprintf("nginx proxies %s to port %d while its config names %d; the plan uses the config port %d", lock, nginxPort, port, port))
	case !ok && nginxPort > 0:
		port = nginxPort
	case !ok:
		port = sp.defaultPort
	}
	if port < 1 || port > 65535 {
		return discover.App{}, nil, fmt.Errorf("%s's port cannot be read from its config, nginx or the installer's documented default", lock)
	}
	if other, dup := ports[port]; dup {
		return discover.App{}, nil, fmt.Errorf("two swizzin instances claim port %d: %s and %s (port conflicts make localhost rewriting ambiguous)", port, other, lock)
	}
	ports[port] = lock

	configBase := configURLBase(lock, tree, host)
	base := normalizeBase(configBase)
	nginxBase := normalizeBase(nginxLoc)
	switch {
	case base != "" && nginxBase != "" && base != nginxBase:
		s.notes = append(s.notes, fmt.Sprintf("nginx serves %s at %s while its config names %s; the plan uses %s", lock, nginxBase, base, base))
	case base == "" && nginxBase != "":
		base = nginxBase
	case base == "":
		base = normalizeBase(sp.defaultBase)
	}
	ownerDis := discover.Owner{Name: owner.Name, UID: owner.UID, GID: owner.GID, Known: true}
	app := discover.App{
		Name: sp.catalog, Catalog: sp.catalog, Source: lock, Kind: plan.Swizzin,
		Owner: ownerDis, Config: tree,
		Paths: []discover.PathMap{{Visible: "/", Host: "/"}},
		Home:  owner.Home, HomeHost: owner.Home,
		Ports: []int{port},
	}
	if lock == "calibreweb" {
		libUser := strings.TrimSpace(s.swizdb["calibre/library_user"])
		libPath := strings.TrimSpace(s.swizdb["calibre/library_path"])
		home := ""
		if h, ok := homeguard.HomeOf(s.users, libUser); ok {
			home = h
		}
		switch {
		case libPath != "":
			if expanded, ok := plan.ExpandHome(home, libPath); ok && expanded != "" {
				app.StoredPaths = append(app.StoredPaths, expanded)
			}
		case home != "":
			app.StoredPaths = append(app.StoredPaths, path.Join(home, "Calibre Library"))
		}
	}
	var ep *discover.Endpoint
	if base != "" {
		app.Routes = []discover.Route{{Path: base, Port: port, Public: s.nginx.present}}
		ep = &discover.Endpoint{Host: "", Path: base, Port: port, App: sp.catalog, Public: s.nginx.present}
	}
	return app, ep, nil
}

func (r *Reader) deadLink(dir, name string) (bool, error) {
	rel, err := r.resolve(dir)
	if err != nil {
		return false, err
	}
	root, err := r.openRoot()
	if err != nil {
		return false, err
	}
	defer root.Close()
	target, err := root.Readlink(path.Join(rel, name))
	if err != nil {
		return false, err
	}
	if res, err := linktree.Resolve(dir, name, target); err == nil && res.Skip {
		return true, nil
	}
	leads := target
	if !path.IsAbs(leads) {
		leads = path.Join(dir, target)
	}
	if ok, err := r.exists(leads); err != nil || !ok {
		return err == nil, err
	}
	folder, err := r.isDir(leads)
	if err != nil {
		return false, err
	}
	if folder || path.IsAbs(target) {
		return false, fmt.Errorf("%s is a link to %s, and box can't copy settings through a link. Replace it with the real file or folder, then run discover again", path.Join(dir, name), target)
	}
	return false, nil
}

func (r *Reader) holdersOf(dirs []string) (map[string][]string, error) {
	holders := map[string][]string{}
	for _, dir := range dirs {
		list, _, err := r.readDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range list {
			if e.Type()&(fs.ModeSocket|fs.ModeNamedPipe) != 0 {
				continue
			}
			if e.Type()&fs.ModeSymlink != 0 {
				if dead, err := r.deadLink(dir, e.Name()); err != nil {
					return nil, err
				} else if dead {
					continue
				}
			}
			holders[e.Name()] = append(holders[e.Name()], path.Join(dir, e.Name()))
		}
	}
	return holders, nil
}

func (r *Reader) mergeDirs(entries *[]discover.ConfigEntry, dirs []string, to string) error {
	holders, err := r.holdersOf(dirs)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(holders))
	for name := range holders {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		from := holders[name]
		var trees []string
		for _, p := range from {
			ok, err := r.isDir(p)
			if err != nil {
				return err
			}
			if ok {
				trees = append(trees, p)
			}
		}
		target := path.Join(to, name)
		if len(trees) > 1 {
			if err := r.mergeDirs(entries, trees, target); err != nil {
				return err
			}
			continue
		}
		*entries = append(*entries, discover.ConfigEntry{From: from[0], To: target, Dir: len(trees) == 1 && trees[0] == from[0]})
	}
	return nil
}

// buildTree maps one swizzin app's config files onto the chart's config root.
//
//nolint:gocognit // one case per supported app mapping its swizzin layout onto the chart config root.
func (r *Reader) buildTree(lock string, sp spec, owner homeguard.User) (discover.ConfigTree, error) {
	home := owner.Home
	addDir := func(entries *[]discover.ConfigEntry, logical, to string, required bool) error {
		ok, err := r.isDir(logical)
		if err != nil {
			return err
		}
		if !ok {
			if required {
				return fmt.Errorf("%s: config directory %s is missing or not a directory", lock, logical)
			}
			return nil
		}
		*entries = append(*entries, discover.ConfigEntry{From: logical, To: to, Dir: true})
		return nil
	}
	addFile := func(entries *[]discover.ConfigEntry, logical, to string, required bool) error {
		fi, err := r.lstat(logical)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				if required {
					return fmt.Errorf("%s: config file %s is missing", lock, logical)
				}
				return nil
			}
			return err
		}
		if fi.IsDir() {
			return fmt.Errorf("%s: config file %s is a directory", lock, logical)
		}
		*entries = append(*entries, discover.ConfigEntry{From: logical, To: to})
		return nil
	}
	// fileInDir requires a file inside a directory entry through exists.
	requireFile := func(dir, rel string) error {
		logical := path.Join(dir, rel)
		ok, err := r.exists(logical)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%s: expected config file %s is missing", lock, logical)
		}
		return nil
	}
	var entries []discover.ConfigEntry
	fail := func(err error) (discover.ConfigTree, error) { return discover.ConfigTree{}, err }
	switch lock {
	case "qbittorrent":
		// https://github.com/qbittorrent/qBittorrent/blob/release-5.3.0/src/base/profile_p.cpp#L77-L105
		dir := path.Join(home, ".config/qBittorrent")
		if err := r.mergeDirs(&entries, []string{dir, path.Join(home, ".local/share/qBittorrent")}, "qBittorrent"); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "qBittorrent.conf"); err != nil {
			return fail(err)
		}
	case "transmission":
		dir := path.Join(home, ".config/transmission-daemon")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "settings.json"); err != nil {
			return fail(err)
		}
	case "rtorrent":
		rcPath := path.Join(home, ".rtorrent.rc")
		if err := addFile(&entries, rcPath, ".rtorrent.rc", true); err != nil {
			return fail(err)
		}
		sessionRel := ""
		raw, ok, err := r.readFile(rcPath)
		if err != nil {
			return fail(err)
		}
		if ok {
			session := rtorrent.SessionPath(raw)
			if session != "" {
				if expanded, ok := plan.ExpandHome(home, session); ok {
					session = expanded
				}
				if !path.IsAbs(session) && home != "" {
					session = path.Join(home, session)
				}
				session = path.Clean(session)
				rel, underHome := strings.CutPrefix(session, path.Clean(home)+"/")
				if !underHome || rel == "" {
					return fail(fmt.Errorf("rtorrent: session.path.set is %s, outside %s. Move the session directory into the home and update .rtorrent.rc", session, home))
				}
				sessionRel = rel
				if err := addDir(&entries, session, sessionRel, false); err != nil {
					return fail(err)
				}
			}
		}
		if sessionRel == "" {
			if err := addDir(&entries, path.Join(home, ".sessions"), ".sessions", false); err != nil {
				return fail(err)
			}
			if err := addDir(&entries, path.Join(home, "sessions"), "sessions", false); err != nil {
				return fail(err)
			}
		}
		profile := path.Join("share/users", owner.Name)
		if err := addDir(&entries, path.Join("/srv/rutorrent", profile), path.Join(rutorrentLock, profile), false); err != nil {
			return fail(err)
		}
	case "deluge":
		dir := path.Join(home, ".config/deluge")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "core.conf"); err != nil {
			return fail(err)
		}
	case "sabnzbd":
		dir := path.Join(home, ".config/sabnzbd")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "sabnzbd.ini"); err != nil {
			return fail(err)
		}
	case "nzbget":
		dir := path.Join(home, "nzbget")
		if err := addFile(&entries, path.Join(dir, "nzbget.conf"), "nzbget.conf", true); err != nil {
			return fail(err)
		}
		if err := addDir(&entries, path.Join(dir, "scripts"), "scripts", false); err != nil {
			return fail(err)
		}
	case "autobrr":
		dir := path.Join(home, ".config/autobrr")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "config.toml"); err != nil {
			return fail(err)
		}
	case "qui":
		dir := path.Join(home, ".config/qui")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "config.toml"); err != nil {
			return fail(err)
		}
	case "flood":
		dir := path.Join(home, ".config/flood")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
	case "netronome":
		dir := path.Join(home, ".config/netronome")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "config.toml"); err != nil {
			return fail(err)
		}
	case "sonarr", "radarr", "prowlarr", "lidarr":
		cap := strings.ToUpper(lock[:1]) + lock[1:]
		dir := path.Join(home, ".config", cap)
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "config.xml"); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, lock+".db"); err != nil {
			return fail(err)
		}
	case "jackett":
		dir := path.Join(home, ".config/Jackett")
		if err := addDir(&entries, dir, "Jackett", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "ServerConfig.json"); err != nil {
			return fail(err)
		}
		// Jackett deletes an indexer whose definition is gone, and reads a person's own
		// from here (src/Jackett.Common/Services/ConfigurationService.cs:214-221 at
		// v0.25.232).
		if err := addDir(&entries, path.Join(home, ".config/cardigann/definitions"), "cardigann/definitions", false); err != nil {
			return fail(err)
		}
	case "nzbhydra":
		dir := path.Join(home, ".config/nzbhydra2")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "nzbhydra.yml"); err != nil {
			return fail(err)
		}
	case "plex":
		dir := sp.systemDirs[0]
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
	case "tautulli":
		dir := sp.systemDirs[0]
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "config.ini"); err != nil {
			return fail(err)
		}
	case "navidrome":
		dir := path.Join(home, ".config/navidrome")
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "navidrome.toml"); err != nil {
			return fail(err)
		}
	case "syncthing":
		// https://github.com/syncthing/syncthing/blob/v2.0.0/lib/locations/locations.go unixConfigDir
		dir := path.Join(home, ".config/syncthing")
		if ok, err := r.exists(path.Join(dir, "config.xml")); err != nil {
			return fail(err)
		} else if !ok {
			dir = path.Join(home, ".local/state/syncthing")
		}
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "config.xml"); err != nil {
			return fail(err)
		}
	case "jfago":
		dir := "/opt/jfago/config"
		if err := addDir(&entries, dir, ".", true); err != nil {
			return fail(err)
		}
		if err := requireFile(dir, "config.ini"); err != nil {
			return fail(err)
		}
	case "calibreweb":
		if err := addFile(&entries, "/opt/calibreweb/app.db", "app.db", true); err != nil {
			return fail(err)
		}
		if err := addFile(&entries, "/opt/calibreweb/.key", ".key", false); err != nil {
			return fail(err)
		}
	case "bazarr":
		if err := addFile(&entries, "/opt/bazarr/data/config/config.yaml", "config/config.yaml", true); err != nil {
			return fail(err)
		}
		if err := addDir(&entries, "/opt/bazarr/data/db", "db", true); err != nil {
			return fail(err)
		}
	case "jellyfin":
		if err := addDir(&entries, "/etc/jellyfin", "config", true); err != nil {
			return fail(err)
		}
		if err := addDir(&entries, "/var/lib/jellyfin/data", "data", true); err != nil {
			return fail(err)
		}
		for _, dir := range []string{"root", "plugins", "metadata"} {
			if err := addDir(&entries, path.Join("/var/lib/jellyfin", dir), dir, false); err != nil {
				return fail(err)
			}
		}
	case "emby":
		for _, dir := range []string{"config", "data"} {
			if err := addDir(&entries, path.Join("/var/lib/emby", dir), dir, true); err != nil {
				return fail(err)
			}
		}
		for _, dir := range []string{"root", "plugins", "metadata"} {
			if err := addDir(&entries, path.Join("/var/lib/emby", dir), dir, false); err != nil {
				return fail(err)
			}
		}
	default:
		return fail(fmt.Errorf("%s is not a supported swizzin app", lock))
	}
	if len(entries) == 0 {
		return fail(fmt.Errorf("%s has no config entries", lock))
	}
	return discover.ConfigTree{Visible: "/config", Entries: entries}, nil
}

// configURLBase reads an app's own URL-base setting from its normalized tree.
func configURLBase(lock string, tree discover.ConfigTree, host discover.ConfigHost) string {
	var file, key string
	switch lock {
	case "autobrr", "qui":
		file, key = "config.toml", "baseUrl"
	case "netronome":
		file, key = "config.toml", "base_url"
	case "navidrome":
		file, key = "navidrome.toml", "BaseUrl"
	default:
		return ""
	}
	rd, err := tree.Open(host)
	if err != nil {
		return ""
	}
	defer rd.Close()
	data, err := rd.ReadFile(file)
	if err != nil {
		return ""
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		if v != "" {
			return v
		}
	}
	return ""
}

// normalizeBase gives a URL base its leading slash and no trailing slash.
func normalizeBase(base string) string {
	base = strings.TrimSpace(base)
	if base == "" || base == "/" {
		return ""
	}
	if !strings.HasPrefix(base, "/") {
		base = "/" + base
	}
	return strings.TrimSuffix(base, "/")
}

var writesToMovedFolders = map[string]bool{
	"btsync": true, "calibrecs": true, "filebrowser": true, "medusa": true,
	"mylar": true, "rapidleech": true, "sickchill": true, "sickgear": true,
}

// installedUnits lists the unit names the stop recipe covers: shared nginx and
// the unit instances and companions of every app box moves or whose folders it moves.
func (r *Reader) installedUnits(s *snapshot) []string {
	installed := map[string]bool{}
	for _, lock := range s.installed {
		if _, moves := specs[lock]; moves || writesToMovedFolders[lock] {
			installed[lock] = true
		}
	}
	companions := map[string]string{
		"deluge-web":      "deluge",
		"deluged":         "deluge",
		"plexmediaserver": "plex",
		"tautulli":        "tautulli",
		"jfago":           "jfago",
		"calibreweb":      "calibreweb",
		"jellyfin":        "jellyfin",
		"emby":            "emby",
		"emby-server":     "emby",
		"resilio-sync":    "btsync",
	}
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, u := range s.units {
		if u.Name == "nginx.service" {
			if s.nginx.present {
				add(u.Name)
			}
			continue
		}
		if u.Instance == "" && strings.Contains(u.Name, "@.") {
			continue
		}
		if installed[u.App] {
			add(u.Name)
			continue
		}
		if lock, ok := companions[u.App]; ok && installed[lock] {
			add(u.Name)
		}
	}
	if s.nginx.present {
		add("nginx.service")
	}
	sort.Strings(out)
	return out
}
