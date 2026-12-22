package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/seedpath"
)

func layoutFor(t *testing.T, h *fakeHost, opts Options) DefaultLayout {
	t.Helper()
	d := &Decision{Host: h}
	got, err := d.defaultLayout(opts, map[string]any{}, false)
	if err != nil {
		t.Fatalf("defaultLayout: %v", err)
	}
	return got
}

func TestDefaultPathFollowsTheHomeFilesystem(t *testing.T) {
	for _, tc := range []struct {
		name     string
		home     string
		mounts   []Mount
		wantRoot string
		wantWhy  string
	}{
		{
			name: "home mount",
			home: "/home/alice",
			mounts: []Mount{
				{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
				{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
			},
			wantRoot: "/home/s5n/alice",
			wantWhy:  "/home is its own filesystem",
		},
		{
			name: "provider home2",
			home: "/home2/alice",
			mounts: []Mount{
				{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
				{Major: 8, Minor: 2, Point: "/home2", FSType: "ext4"},
			},
			wantRoot: "/home2/s5n/alice",
			wantWhy:  "/home2 is its own filesystem",
		},
		{
			name: "fedora var home",
			home: "/var/home/alice",
			mounts: []Mount{
				{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
				{Major: 8, Minor: 2, Point: "/var/home", FSType: "ext4"},
			},
			wantRoot: "/var/home/s5n/alice",
			wantWhy:  "/var/home is its own filesystem",
		},
		{
			name: "data home under its mount",
			home: "/data/home/alice",
			mounts: []Mount{
				{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
				{Major: 8, Minor: 2, Point: "/data", FSType: "xfs"},
			},
			wantRoot: "/data/s5n/alice",
			wantWhy:  "/data is its own filesystem",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost()
			h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: tc.home, Shell: "/bin/bash"}}
			h.mounts = tc.mounts
			got := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "alice"})
			if got.Root != tc.wantRoot {
				t.Fatalf("root = %q, want %q", got.Root, tc.wantRoot)
			}
			if !strings.Contains(got.Reason, tc.wantWhy) {
				t.Fatalf("reason = %q, want %q", got.Reason, tc.wantWhy)
			}
			if got.Data() != filepath.Join(tc.wantRoot, "data") || got.Config() != filepath.Join(tc.wantRoot, "config") {
				t.Fatalf("paths = %q, %q", got.Data(), got.Config())
			}
		})
	}
}

// The kernel's filesystem device tells where the space is: a bind mount and a
// btrfs subvolume of / share its superblock, while a ZFS dataset has its own
// superblock even on the same pool. On a real host / and /home as btrfs subvolumes
// show different stat(2) st_dev values but the same mountinfo device, so the
// mount table is the test.
func TestHomeFilesystemCountsSuperblocksNotMountPoints(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mounts   []Mount
		wantRoot string
	}{
		{
			name: "bind mount of the root filesystem",
			mounts: []Mount{
				{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
				{Major: 8, Minor: 1, Point: "/home", FSType: "ext4", Source: "/dev/sda1[/srv/home]"},
			},
			wantRoot: "/srv/s5n/alice",
		},
		{
			name: "bind mount of another disk",
			mounts: []Mount{
				{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
				{Major: 8, Minor: 2, Point: "/mnt/disk", FSType: "ext4"},
				{Major: 8, Minor: 2, Point: "/home", FSType: "ext4", Source: "/dev/sdb1[/]"},
			},
			wantRoot: "/home/s5n/alice",
		},
		{
			name: "btrfs subvolume on the root filesystem",
			mounts: []Mount{
				{Major: 0, Minor: 36, Point: "/", FSType: "btrfs", Source: "/dev/nvme0n1p2"},
				{Major: 0, Minor: 36, Point: "/home", FSType: "btrfs", Source: "/dev/nvme0n1p2[/@home]"},
			},
			wantRoot: "/srv/s5n/alice",
		},
		{
			name: "zfs dataset on the root pool",
			mounts: []Mount{
				{Major: 0, Minor: 100, Point: "/", FSType: "zfs", Source: "rpool/ROOT/ubuntu"},
				{Major: 0, Minor: 101, Point: "/home", FSType: "zfs", Source: "rpool/USERDATA/home"},
			},
			wantRoot: "/home/s5n/alice",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost()
			h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
			h.mounts = tc.mounts
			got := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "alice"})
			if got.Root != tc.wantRoot {
				t.Fatalf("root = %q, want %q (reason %q)", got.Root, tc.wantRoot, got.Reason)
			}
		})
	}
}

func TestHomeFilesystemFollowsASymlinkedHomeBase(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/var/home", FSType: "ext4"},
	}
	h.links["/home"] = "/var/home"
	h.dirs["/var/home"] = true
	got := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "alice"})
	if got.Root != "/var/home/s5n/alice" {
		t.Fatalf("root = %q, want /var/home/s5n/alice", got.Root)
	}
}

func TestDefaultPathUsesTheUsersOwnHomeWhenHomesSpanFilesystems(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
		{Name: "bob", UID: 1001, GID: 1001, Home: "/home2/bob", Shell: "/bin/bash"},
	}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
		{Major: 8, Minor: 3, Point: "/home2", FSType: "ext4"},
	}
	alice := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "alice"})
	if alice.Root != "/home/s5n/alice" {
		t.Fatalf("alice root = %q, want /home/s5n/alice", alice.Root)
	}
	for _, want := range []string{"login homes span /home and /home2", "using /home for alice's home"} {
		if !strings.Contains(alice.Reason, want) {
			t.Fatalf("alice reason = %q, want %q", alice.Reason, want)
		}
	}
	bob := layoutFor(t, h, Options{PUID: 1001, DefaultLogin: "bob"})
	if bob.Root != "/home2/s5n/bob" {
		t.Fatalf("bob root = %q, want /home2/s5n/bob", bob.Root)
	}
	for _, want := range []string{"login homes span /home and /home2", "using /home2 for bob's home"} {
		if !strings.Contains(bob.Reason, want) {
			t.Fatalf("bob reason = %q, want %q", bob.Reason, want)
		}
	}
}

func TestDefaultPathWithoutAnAccountUsesTheConfiguredHomeBase(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home2", FSType: "ext4"},
	}
	h.homeBase = HomeBase{Path: "/home2", Source: "/etc/default/useradd"}
	got := layoutFor(t, h, Options{PUID: 1500, DefaultLogin: "bob"})
	if got.Root != "/home2/s5n/bob" {
		t.Fatalf("root = %q, want /home2/s5n/bob", got.Root)
	}
	for _, want := range []string{"account for uid 1500 does not exist yet", "HOME base /home2", "/home2 is its own filesystem"} {
		if !strings.Contains(got.Reason, want) {
			t.Fatalf("reason = %q, want %q", got.Reason, want)
		}
	}

	h.mounts = []Mount{{Major: 8, Minor: 1, Point: "/", FSType: "ext4"}}
	got = layoutFor(t, h, Options{PUID: 1500, DefaultLogin: "bob"})
	if got.Root != "/srv/s5n/bob" {
		t.Fatalf("root on / = %q, want /srv/s5n/bob", got.Root)
	}
	for _, want := range []string{"account for uid 1500 does not exist yet", "HOME base /home2 is on /"} {
		if !strings.Contains(got.Reason, want) {
			t.Fatalf("root reason = %q, want %q", got.Reason, want)
		}
	}
}

func TestDefaultPathRefusesAMountPointThatIsAPasswdHome(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	// Each home is mounted on its own filesystem, so the mount point is itself
	// the passwd home and cannot be the base of /s5n/<user>.
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home/alice", FSType: "ext4"},
	}
	got := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "alice"})
	if got.Root != "/srv/s5n/alice" {
		t.Fatalf("root = %q, want /srv/s5n/alice", got.Root)
	}
	if !strings.Contains(got.Reason, "/home/alice is a passwd home") {
		t.Fatalf("reason = %q, want the passwd-home refusal", got.Reason)
	}

	h = newFakeHost()
	h.users = []homeguard.User{
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
		{Name: "bob", UID: 1001, GID: 1001, Home: "/data/home", Shell: "/bin/bash"},
	}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
		{Major: 8, Minor: 3, Point: "/data/home", FSType: "ext4"},
	}
	h.homeBase = HomeBase{Path: "/data/home", Source: "/etc/adduser.conf"}
	got = layoutFor(t, h, Options{PUID: 1500, DefaultLogin: "carol"})
	if got.Root != "/srv/s5n/carol" {
		t.Fatalf("new account root = %q, want /srv/s5n/carol", got.Root)
	}
	if !strings.Contains(got.Reason, "/data/home is a passwd home") || !strings.Contains(got.Reason, "account for uid 1500 does not exist yet") {
		t.Fatalf("new account reason = %q", got.Reason)
	}
}

func TestHomeBaseReadsUseraddOrAdduserConf(t *testing.T) {
	dir := t.TempDir()
	useradd := filepath.Join(dir, "useradd")
	adduser := filepath.Join(dir, "adduser.conf")
	writeFile := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(useradd, "# defaults\nHOME=\"/srv/home\"\n")
	writeFile(adduser, "DHOME=/home2\n")
	if got := homeBaseFrom(useradd, adduser); got.Path != "/srv/home" || got.Source != useradd {
		t.Fatalf("useradd HOME base = %+v, want /srv/home from %s", got, useradd)
	}
	writeFile(useradd, "# HOME=/ignored\nSHELL=/bin/bash\n")
	if got := homeBaseFrom(useradd, adduser); got.Path != "/home2" || got.Source != adduser {
		t.Fatalf("adduser DHOME base = %+v, want /home2 from %s", got, adduser)
	}
	writeFile(adduser, "# DHOME=/ignored\n")
	if got := homeBaseFrom(useradd, adduser); got.Path != "/home" {
		t.Fatalf("fallback home base = %+v, want /home", got)
	}
}

func TestConfigureShowsTheChosenDefaultAndKeepsItsParentRootOwned(t *testing.T) {
	h := newHarness(t)
	h.host.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
	}
	h.host.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	h.host.dirs["/home"] = true
	h.prompt.inputs = []string{"box.example.com"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	reason := "/home is its own filesystem and holds alice's home"
	var dataField, configField *Input
	for i := range h.prompt.fields {
		switch h.prompt.fields[i].Key {
		case "storage.data.path":
			dataField = &h.prompt.fields[i]
		case "storage.config.path":
			configField = &h.prompt.fields[i]
		}
	}
	for _, tc := range []struct {
		field *Input
		key   string
		def   string
	}{
		{dataField, "storage.data.path", "/home/s5n/alice/data"},
		{configField, "storage.config.path", "/home/s5n/alice/config"},
	} {
		if tc.field == nil {
			t.Fatalf("%s was not asked", tc.key)
		}
		if tc.field.Default != tc.def {
			t.Errorf("%s default = %q, want %q", tc.key, tc.field.Default, tc.def)
		}
		for _, want := range []string{"default " + tc.def, reason} {
			if !strings.Contains(tc.field.Help, want) {
				t.Errorf("%s help = %q, want %q", tc.key, tc.field.Help, want)
			}
		}
	}
	grant := h.read(h.grantPath)
	for _, path := range []string{"/home/s5n/alice/data", "/home/s5n/alice/config"} {
		if !strings.Contains(grant, "path: "+path) {
			t.Fatalf("the grant does not hold %s:\n%s", path, grant)
		}
	}
	report := strings.Join(h.prompt.notes, "\n")
	for _, want := range []string{"default /home/s5n/alice", reason} {
		if !strings.Contains(report, want) {
			t.Fatalf("the path report does not show %q:\n%s", want, report)
		}
	}
	if got := h.host.owners["/home/s5n/alice"]; got != (owner{0, 1000}) {
		t.Fatalf("user directory owner = %+v, want root:1000", got)
	}
	if got := h.host.modes["/home/s5n/alice"]; got != 0o750 {
		t.Fatalf("user directory mode = %04o, want 0750", got)
	}
	if got := h.host.owners["/home/s5n/alice/data"]; got != (owner{1000, 1000}) {
		t.Fatalf("data root owner = %+v, want 1000:1000", got)
	}
	if got := h.host.owners["/home/s5n"]; got != (owner{0, 0}) {
		t.Fatalf("parent /home/s5n owner = %+v, want root:root", got)
	}
}

func TestConfigureReportsTheChosenDefaultWhenHomesSpanFilesystems(t *testing.T) {
	h := newHarness(t)
	h.host.users = []homeguard.User{
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
		{Name: "bob", UID: 1500, GID: 1500, Home: "/home2/bob", Shell: "/bin/bash"},
	}
	h.host.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
		{Major: 8, Minor: 3, Point: "/home2", FSType: "ext4"},
	}
	opts := h.options()
	opts.PUID, opts.PGID = 1500, 1500
	opts.DefaultLogin = "bob"
	h.prompt.inputs = []string{"box.example.com"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	report := strings.Join(h.prompt.notes, "\n")
	for _, want := range []string{"default /home2/s5n/bob", "login homes span /home and /home2", "using /home2 for bob's home"} {
		if !strings.Contains(report, want) {
			t.Fatalf("the path report does not show %q:\n%s", want, report)
		}
	}
}

func TestDefaultPathNamesThePuidAccountNotTheWebLogin(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
	}
	got := layoutFor(t, h, Options{PUID: 1000, Login: "webuser", DefaultLogin: "someoneelse"})
	if got.Root != "/home/s5n/alice" {
		t.Fatalf("root = %q, want the puid account's /home/s5n/alice", got.Root)
	}
}

func TestDefaultPathRefusesASystemHomeMountPoint(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{
		{Name: "svc", UID: 105, GID: 105, Home: "/data", Shell: "/usr/sbin/nologin"},
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
	}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/data", FSType: "ext4"},
	}
	h.homeBase = HomeBase{Path: "/data", Source: "/etc/default/useradd"}
	got := layoutFor(t, h, Options{PUID: 1500, DefaultLogin: "bob"})
	if got.Root != "/srv/s5n/bob" {
		t.Fatalf("root = %q, want /srv/s5n/bob: a service account's passwd home is still a passwd home", got.Root)
	}
	if !strings.Contains(got.Reason, "/data is a passwd home") {
		t.Fatalf("reason = %q, want the passwd-home refusal", got.Reason)
	}
}

func TestConfigureReportsAnAccountThatDoesNotExistYet(t *testing.T) {
	h := newHarness(t)
	h.host.users = nil
	h.host.homeBase = HomeBase{Path: "/home2", Source: "/etc/default/useradd"}
	h.host.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home2", FSType: "ext4"},
	}
	opts := h.options()
	opts.PUID, opts.PGID = 1500, 1500
	opts.DefaultLogin = "bob"
	h.prompt.inputs = []string{"box.example.com"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	report := strings.Join(h.prompt.notes, "\n")
	for _, want := range []string{"default /home2/s5n/bob", "account for uid 1500 does not exist yet", "HOME base /home2"} {
		if !strings.Contains(report, want) {
			t.Fatalf("the path report does not show %q:\n%s", want, report)
		}
	}
}

func TestRecordedPathsDoNotMoveToTheDefaultTree(t *testing.T) {
	h := newHarness(t)
	h.host.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
	}
	h.host.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	h.host.dirs["/home"] = true
	write(t, h.grantPath, reRunGrant)
	write(t, h.valuesPath, reRunValues)
	h.installedOn(true)
	h.prompt.inputs = []string{"old.example.com"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("a re-run was refused: %v\n%s", err, h.out)
	}
	grant := h.read(h.grantPath)
	for _, path := range []string{"/srv/s5n/data", "/srv/s5n/config"} {
		if !strings.Contains(grant, "path: "+path) {
			t.Fatalf("the re-run moved recorded path %s:\n%s", path, grant)
		}
	}
	if contains(h.host.mkdirs, "/home/s5n/alice") {
		t.Fatalf("a recorded box made the new default parent: %v", h.host.mkdirs)
	}
}

func TestDefaultPathRefusesWhenTheSrvFallbackIsAPasswdHome(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{
		{Name: "srvuser", UID: 1002, GID: 1002, Home: "/srv", Shell: "/bin/bash"},
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
	}
	h.mounts = []Mount{{Major: 8, Minor: 1, Point: "/", FSType: "ext4"}}
	d := &Decision{Host: h}
	_, err := d.defaultLayout(Options{PUID: 1000, DefaultLogin: "alice"}, map[string]any{}, false)
	if err == nil || !strings.Contains(err.Error(), "/srv is the home of srvuser") {
		t.Fatalf("defaultLayout = %v, want the /srv passwd-home refusal", err)
	}
}

// A data path already holding another account's files settles the account, so
// the config default follows that account's home filesystem too.
func TestConfigDefaultFollowsTheDataPathOwner(t *testing.T) {
	h := newHarness(t)
	h.host.users = []homeguard.User{
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
		{Name: "bob", UID: 1500, GID: 1500, Home: "/home2/bob", Shell: "/bin/bash"},
	}
	h.host.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
		{Major: 8, Minor: 3, Point: "/home2", FSType: "ext4"},
	}
	h.host.dirs["/home/existing"] = true
	h.host.owners["/home/existing"] = owner{1500, 1500}
	h.host.listing["/home/existing"] = []DirEntry{{Name: "downloads", IsDir: true}}
	h.prompt.inputs = []string{"box.example.com", "/home/existing"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	grant := h.read(h.grantPath)
	for _, want := range []string{"path: /home/existing", "path: /home2/s5n/bob/config"} {
		if !strings.Contains(grant, want) {
			t.Fatalf("the grant does not hold %q:\n%s", want, grant)
		}
	}
}

// An empty directory's owner does not settle the seedbox account, so it does not
// steer the config default either.
func TestAnEmptyDataPathOwnerDoesNotSteerTheConfigDefault(t *testing.T) {
	h := newHarness(t)
	h.host.users = []homeguard.User{
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
		{Name: "bob", UID: 1500, GID: 1500, Home: "/home2/bob", Shell: "/bin/bash"},
	}
	h.host.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
		{Major: 8, Minor: 3, Point: "/home2", FSType: "ext4"},
	}
	h.host.dirs["/mnt/empty"] = true
	h.host.owners["/mnt/empty"] = owner{1500, 1500}
	h.host.access["/mnt/empty"] = AccessWritable
	h.prompt.inputs = []string{"box.example.com", "/mnt/empty"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	grant := h.read(h.grantPath)
	for _, want := range []string{"path: /mnt/empty", "path: /home/s5n/alice/config"} {
		if !strings.Contains(grant, want) {
			t.Fatalf("the grant does not hold %q:\n%s", want, grant)
		}
	}
}

// A passwd entry with an empty home is still an entry: the default uses its
// name and falls back to /srv rather than treating the account as absent.
func TestDefaultPathNamesAnAccountWithNoPasswdHome(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "", Shell: "/bin/bash"}}
	h.homeBase = HomeBase{Path: "/home2", Source: "/etc/default/useradd"}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home2", FSType: "ext4"},
	}
	got := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "bob"})
	if got.Root != "/srv/s5n/alice" {
		t.Fatalf("root = %q, want /srv/s5n/alice", got.Root)
	}
	if !strings.Contains(got.Reason, "alice has no passwd home") || strings.Contains(got.Reason, "does not exist yet") {
		t.Fatalf("reason = %q, want the empty-home fallback for alice, not an absent account", got.Reason)
	}
}

// A relative HOME base or passwd home is not a host path: box ignores or refuses
// it instead of resolving it from /.
func TestDefaultPathIgnoresRelativeHomeValues(t *testing.T) {
	dir := t.TempDir()
	useradd := filepath.Join(dir, "useradd")
	adduser := filepath.Join(dir, "adduser.conf")
	if err := os.WriteFile(useradd, []byte("HOME=data/home\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adduser, []byte("DHOME=/home2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := homeBaseFrom(useradd, adduser); got.Path != "/home2" {
		t.Fatalf("homeBaseFrom = %+v, want the absolute adduser DHOME /home2", got)
	}

	h := newFakeHost()
	h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "home/alice", Shell: "/bin/bash"}}
	h.homeBase = HomeBase{Path: "data/home", Source: useradd}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
		{Major: 8, Minor: 3, Point: "/data", FSType: "ext4"},
	}
	got := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "alice"})
	if got.Root != "/srv/s5n/alice" {
		t.Fatalf("root = %q, want /srv/s5n/alice from a relative passwd home", got.Root)
	}
	if !strings.Contains(got.Reason, "not absolute") {
		t.Fatalf("reason = %q, want the relative-home fallback", got.Reason)
	}

	h.users = nil
	got = layoutFor(t, h, Options{PUID: 1500, DefaultLogin: "bob"})
	if got.Root == "/data/s5n/bob" {
		t.Fatalf("a relative HOME base chose %q; it must be ignored", got.Root)
	}
}

// A passwd name that is not one directory name is refused like DefaultLogin.
func TestDefaultPathRefusesAnInvalidPasswdName(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{{Name: "../bob", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
	}
	d := &Decision{Host: h}
	if got, err := d.defaultLayout(Options{PUID: 1000, DefaultLogin: "alice"}, map[string]any{}, false); err == nil {
		t.Fatalf("defaultLayout accepted passwd name ../bob and chose %q", got.Root)
	}
}

// The default per-user directory is root:<user> 0750 for the tree; it cannot be
// chosen as the data or config root itself.
func TestConfigureRefusesTheDefaultPerUserDirectoryAsAPath(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answers []string
	}{
		{"data path", []string{"box.example.com", "/home/s5n/alice", "/srv/s5n/config"}},
		{"config path", []string{"box.example.com", "/home/s5n/alice/data", "/home/s5n/alice"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.host.mounts = []Mount{
				{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
				{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
			}
			h.host.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
			h.host.dirs["/home"] = true
			h.prompt.inputs = tc.answers
			h.prompt.multis = [][]string{{"alpha"}}
			if _, err := h.run(h.options()); err == nil || !strings.Contains(err.Error(), "default per-user directory") {
				t.Fatalf("configure accepted the per-user directory as %s: err=%v\n%s", tc.name, err, h.out)
			}
		})
	}
}

// A mount like /home holds login homes as siblings of s5n/<user>; the default
// checks the per-user directory against the guard, not the whole mount.
func TestDefaultPathAcceptsAMountThatOnlyContainsLoginHomes(t *testing.T) {
	h := newFakeHost()
	h.users = []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
	}
	if clause := h.HomeProblem("/home"); clause == "" {
		t.Fatal("fixture HomeProblem(/home) = empty, want the login-home containment clause")
	}
	got := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "alice"})
	if got.Root != "/home/s5n/alice" {
		t.Fatalf("root = %q, want /home/s5n/alice", got.Root)
	}
}

// The shared #451 chooser that migrate calls selects the same root as
// configure's default path for a passwd account.
func TestDefaultPathMatchesTheSharedChooser(t *testing.T) {
	for _, tc := range []struct {
		name   string
		users  []homeguard.User
		mounts []Mount
	}{
		{"home mount", []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}, []Mount{
			{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
			{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
		}},
		{"home on root", []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}, []Mount{
			{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		}},
		{"mount is home", []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}, []Mount{
			{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
			{Major: 8, Minor: 2, Point: "/home/alice", FSType: "ext4"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeHost()
			h.users = tc.users
			h.mounts = tc.mounts
			got := layoutFor(t, h, Options{PUID: 1000, DefaultLogin: "alice"})
			choice, err := seedpath.ChooseHome(h, h.users, h.mounts, "alice", tc.users[0].Home)
			if err != nil {
				t.Fatalf("ChooseHome: %v", err)
			}
			if got.Root != choice.Root {
				t.Fatalf("setup root %q != shared chooser root %q", got.Root, choice.Root)
			}
		})
	}
}
