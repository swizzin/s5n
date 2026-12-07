package setup

// --mount: a host directory root grants beside the data root. It is the grant's record,
// written like the two roots, and the directory a nested mount hides under /data is
// configure's to make.

import (
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// grantWithMounts is reRunGrant with the mounts a test names, appended to storage.
func grantWithMounts(mounts string) string {
	return strings.Replace(reRunGrant, "  config:\n    path: /srv/s5n/config\n",
		"  config:\n    path: /srv/s5n/config\n  mounts:\n"+mounts, 1)
}

// mountUnattended is a --yes run whose transient questions are answered: the fixture
// catalog asks beta's token, and an unattended run must supply it.
func mountUnattended(h *harness) Options {
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok"}
	return opts
}

// --mount is written into the grant, and the directory it lands on under the data root
// is made and owned by the box, so the nested mount covers box's own directory.
func TestConfigureRecordsAGrantedMount(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, reRunGrant)
	write(t, h.valuesPath, reRunValues)
	h.host.dirs["/mnt/hdd"] = true
	opts := mountUnattended(h)
	opts.Mounts = map[string]string{"hdd": "/mnt/hdd"}
	opts.MountsSet = true

	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("configure: %v\n%s", err, h.out)
	}
	grant := h.read(h.grantPath)
	for _, want := range []string{"mounts:", "hdd:", "path: /mnt/hdd"} {
		if !strings.Contains(grant, want) {
			t.Errorf("the grant is missing %q:\n%s", want, grant)
		}
	}
	if got := h.host.owners["/srv/s5n/data/hdd"]; got.uid != 1000 || got.gid != 1000 {
		t.Errorf("the mount point is owned by %+v, want this box's 1000:1000", got)
	}
	if !contains(res.Created, "/srv/s5n/data/hdd") {
		t.Errorf("Created = %v, want the mount point", res.Created)
	}
	// The report shows it as its own row, named as a mount.
	shown := strings.Join(h.prompt.notes, "\n")
	if !strings.Contains(shown, "mount hdd") || !strings.Contains(shown, "/mnt/hdd") {
		t.Errorf("the report does not name the mount:\n%s", shown)
	}
	if len(h.applied) != 1 {
		t.Fatalf("apply ran %d times, want 1", len(h.applied))
	}
}

// A run with no --mount keeps the grant's mounts and makes their mount points.
func TestConfigureWithoutTheFlagKeepsTheMounts(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, grantWithMounts("    hdd:\n      path: /mnt/hdd\n"))
	write(t, h.valuesPath, reRunValues)
	h.host.dirs["/mnt/hdd"] = true
	before := h.read(h.grantPath)
	opts := h.unattended()
	opts.Domain = "old.example.com"
	opts.Apps = []string{"alpha"}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("configure: %v\n%s", err, h.out)
	}
	if got := h.read(h.grantPath); got != before {
		t.Errorf("a run with no --mount rewrote the grant:\n%s", got)
	}
	if !h.host.dirs["/srv/s5n/data/hdd"] {
		t.Error("the mount point was not made")
	}
}

// `--mount hdd=` is how a mount goes: the grant loses it, and the host directory keeps
// everything in it.
func TestConfigureDropsAMountWithAnEmptyAnswer(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, grantWithMounts("    hdd:\n      path: /mnt/hdd\n"))
	write(t, h.valuesPath, reRunValues)
	h.host.dirs["/mnt/hdd"] = true
	opts := mountUnattended(h)
	opts.Mounts = map[string]string{"hdd": ""}
	opts.MountsSet = true

	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("configure: %v\n%s", err, h.out)
	}
	grant := h.read(h.grantPath)
	if strings.Contains(grant, "mounts:") || strings.Contains(grant, "/mnt/hdd") {
		t.Errorf("the dropped mount is still in the grant:\n%s", grant)
	}
	for _, want := range []string{"path: /srv/s5n/data", "path: /srv/s5n/config"} {
		if !strings.Contains(grant, want) {
			t.Errorf("dropping the mount took %q with it:\n%s", want, grant)
		}
	}
	if !contains(res.GrantChanged, "storage.mounts") {
		t.Errorf("GrantChanged = %v, want the removed branch", res.GrantChanged)
	}
}

// Everything --mount can get wrong is refused before the first write: a missing
// directory, a name the pod cannot carry, an overlap with a root, a directory that
// already holds files, and a mount point that is not a plain directory.
func TestConfigureRefusesAMountItCannotServe(t *testing.T) {
	cases := []struct {
		name  string
		grant string
		setup func(*harness)
		opts  func(*Options)
		want  string
	}{
		{
			name:  "a directory that is not there",
			opts:  func(o *Options) { o.Mounts = map[string]string{"hdd": "/mnt/absent"}; o.MountsSet = true },
			want:  "/mnt/absent does not exist",
			setup: func(h *harness) {},
		},
		{
			name:  "a name the pod cannot carry",
			opts:  func(o *Options) { o.Mounts = map[string]string{"HDD": "/mnt/hdd"}; o.MountsSet = true },
			want:  "lowercase letters, digits and dashes",
			setup: func(h *harness) { h.host.dirs["/mnt/hdd"] = true },
		},
		{
			name:  "a contract directory",
			opts:  func(o *Options) { o.Mounts = map[string]string{"media": "/mnt/hdd"}; o.MountsSet = true },
			want:  "one of the data contract's directories",
			setup: func(h *harness) { h.host.dirs["/mnt/hdd"] = true },
		},
		{
			name:  "inside the data root",
			opts:  func(o *Options) { o.Mounts = map[string]string{"hdd": "/srv/s5n/data/hdd"}; o.MountsSet = true },
			want:  "overlaps --data-path",
			setup: func(h *harness) {},
		},
		{
			name:  "one directory twice",
			grant: grantWithMounts("    hdd:\n      path: /mnt/hdd\n    slow:\n      path: /mnt/hdd\n"),
			want:  "one host directory is one mount",
			setup: func(h *harness) { h.host.dirs["/mnt/hdd"] = true },
		},
		{
			name:  "a mount point that holds files",
			grant: grantWithMounts("    hdd:\n      path: /mnt/hdd\n"),
			want:  "would hide them",
			setup: func(h *harness) {
				h.host.dirs["/mnt/hdd"] = true
				h.host.dirs["/srv/s5n/data/hdd"] = true
				h.host.listing["/srv/s5n/data/hdd"] = []DirEntry{{Name: "old.mkv"}}
			},
		},
		{
			name:  "a mount point that is a link",
			grant: grantWithMounts("    hdd:\n      path: /mnt/hdd\n"),
			want:  "is not a plain directory",
			setup: func(h *harness) {
				h.host.dirs["/mnt/hdd"] = true
				h.host.links["/srv/s5n/data/hdd"] = "/mnt/elsewhere"
			},
		},
		{
			name:  "a host directory that is a file",
			grant: grantWithMounts("    hdd:\n      path: /mnt/hdd\n"),
			want:  "is not a plain directory",
			setup: func(h *harness) { h.host.files["/mnt/hdd"] = 0 },
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			grant := c.grant
			if grant == "" {
				grant = reRunGrant
			}
			write(t, h.grantPath, grant)
			write(t, h.valuesPath, reRunValues)
			if c.setup != nil {
				c.setup(h)
			}
			before := h.read(h.grantPath)
			opts := mountUnattended(h)
			if c.opts != nil {
				c.opts(&opts)
			}
			_, err := h.run(opts)
			if err == nil {
				t.Fatalf("configure accepted the mount:\n%s", h.out)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
			if got := h.read(h.grantPath); got != before {
				t.Errorf("a refusal rewrote the grant:\n%s", got)
			}
			if len(h.host.mkdirs) > 0 {
				t.Errorf("a refusal made directories: %v", h.host.mkdirs)
			}
			if len(h.applied) > 0 {
				t.Error("a refusal handed over to apply")
			}
		})
	}
}

// One run can drop a mount and add another: the grant loses the dropped branch and
// still holds the new one.
func TestConfigureDropsOneMountAndAddsAnother(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, grantWithMounts("    hdd:\n      path: /mnt/hdd\n"))
	write(t, h.valuesPath, reRunValues)
	h.host.dirs["/mnt/hdd"] = true
	h.host.dirs["/mnt/slow"] = true
	opts := mountUnattended(h)
	opts.Mounts = map[string]string{"hdd": "", "slow": "/mnt/slow"}
	opts.MountsSet = true

	if _, err := h.run(opts); err != nil {
		t.Fatalf("configure: %v\n%s", err, h.out)
	}
	grant := h.read(h.grantPath)
	if strings.Contains(grant, "/mnt/hdd") {
		t.Errorf("the dropped mount is still in the grant:\n%s", grant)
	}
	for _, want := range []string{"mounts:", "slow:", "path: /mnt/slow"} {
		if !strings.Contains(grant, want) {
			t.Errorf("the grant is missing %q:\n%s", want, grant)
		}
	}
	if !h.host.dirs["/srv/s5n/data/slow"] {
		t.Error("the new mount's point was not made")
	}
}

// A mount already backing a volume cannot point at another directory: the volume's
// path is fixed, so the run refuses and names the two steps that move it.
func TestConfigureRefusesMovingAMountOnAnInstalledBox(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, grantWithMounts("    hdd:\n      path: /mnt/hdd\n"))
	write(t, h.valuesPath, reRunValues)
	h.host.dirs["/mnt/hdd"] = true
	h.host.dirs["/mnt/new"] = true
	h.installedOn(true)
	before := h.read(h.grantPath)
	opts := mountUnattended(h)
	opts.Mounts = map[string]string{"hdd": "/mnt/new"}
	opts.MountsSet = true

	_, err := h.run(opts)
	if err == nil {
		t.Fatalf("configure moved a mount's volume:\n%s", h.out)
	}
	for _, want := range []string{"never changes in place", "/mnt/hdd", "/mnt/new", "--mount hdd="} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	if got := h.read(h.grantPath); got != before {
		t.Errorf("a refused move rewrote the grant:\n%s", got)
	}
	if len(h.applied) > 0 {
		t.Error("a refused move handed over to apply")
	}
}

// The warning is the hardlink contract's: only a box with both a download client and a
// media server can lose an import to a mount on another filesystem, and it says it once.
func TestTheMountFilesystemWarningNeedsBothEnds(t *testing.T) {
	for _, c := range []struct {
		name string
		apps []string
		want bool
	}{
		{"a client and a server", []string{"qbittorrent", "plex"}, true},
		{"the other usenet client and a server", []string{"nzbget", "jellyfin"}, true},
		{"a client only", []string{"qbittorrent"}, false},
		{"a server only", []string{"jellyfin"}, false},
		{"an Arr without a server", []string{"qbittorrent", "sonarr"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.host.mounts = []Mount{
				{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
				{Major: 8, Minor: 2, Point: "/mnt/hdd", FSType: "ext4"},
			}
			var out strings.Builder
			h.decision.Say = &say.Plain{W: &out}
			h.decision.warnMountFilesystems([]mountTarget{{name: "hdd", path: "/mnt/hdd"}},
				Mount{Major: 8, Minor: 1, Point: "/", FSType: "ext4"}, c.apps, "/srv/s5n/data")
			said := strings.Contains(out.String(), "downloads cannot hardlink into /data/hdd")
			if said != c.want {
				t.Fatalf("warning said = %v, want %v:\n%s", said, c.want, out.String())
			}
		})
	}
}

// The grant rule stays root's: a mount's path is BoxOnly, its claim name box's.
func TestAMountsPathIsAGrantKey(t *testing.T) {
	rule, ok := seedbox.GrantRule([]string{"storage", "mounts", "hdd", "path"})
	if !ok || !rule.BoxOnly {
		t.Fatalf("rule = %+v (found %v), want BoxOnly", rule, ok)
	}
}
