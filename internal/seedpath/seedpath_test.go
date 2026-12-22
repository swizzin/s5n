package seedpath

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/homeguard"
)

type testHost struct {
	links   map[string]string
	problem func(string) string
}

func (h testHost) Resolve(p string) (string, error) {
	p = filepath.Clean(p)
	for from, to := range h.links {
		if p == from {
			return to, nil
		}
		if strings.HasPrefix(p, from+"/") {
			return filepath.Join(to, strings.TrimPrefix(p, from)), nil
		}
	}
	return p, nil
}

func (h testHost) HomeProblem(dir string) string {
	if h.problem != nil {
		return h.problem(dir)
	}
	return ""
}

func TestChooseHomeFollowsTheHomeFilesystem(t *testing.T) {
	users := []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	rootMount := []Mount{{Major: 8, Minor: 1, Point: "/", FSType: "ext4"}}
	homeMount := append(append([]Mount{}, rootMount...), Mount{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"})
	for _, tc := range []struct {
		name       string
		home       string
		mounts     []Mount
		host       testHost
		wantRoot   string
		wantFall   bool
		wantReason string
	}{
		{"home own mount", "/home/alice", homeMount, testHost{}, "/home/s5n/alice", false, "/home is its own filesystem"},
		{"home on root", "/home/alice", rootMount, testHost{}, "/srv/s5n/alice", true, "home is on /"},
		{"symlinked home base", "/home/alice", []Mount{
			{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
			{Major: 8, Minor: 2, Point: "/var/home", FSType: "ext4"},
		}, testHost{links: map[string]string{"/home": "/var/home"}}, "/var/home/s5n/alice", false, "/var/home is its own filesystem"},
		{"mount is passwd home", "/home/alice", []Mount{
			{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
			{Major: 8, Minor: 2, Point: "/home/alice", FSType: "ext4"},
		}, testHost{}, "/srv/s5n/alice", true, "passwd home"},
		{"relative home", "home/alice", homeMount, testHost{}, "/srv/s5n/alice", true, "not absolute"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ChooseHome(tc.host, users, tc.mounts, "alice", tc.home)
			if err != nil {
				t.Fatalf("ChooseHome: %v", err)
			}
			if got.Root != tc.wantRoot || got.Fallback != tc.wantFall {
				t.Fatalf("got root %q fallback %v, want %q %v (reason %q)", got.Root, got.Fallback, tc.wantRoot, tc.wantFall, got.Reason)
			}
			if !strings.Contains(got.Reason, tc.wantReason) {
				t.Errorf("reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if got.Data() != filepath.Join(tc.wantRoot, "data") || got.Config() != filepath.Join(tc.wantRoot, "config") {
				t.Errorf("data/config = %q, %q", got.Data(), got.Config())
			}
		})
	}
}

func TestChooseHomeRefusesUnsafeSrvFallback(t *testing.T) {
	users := []homeguard.User{{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"}}
	users = append(users, homeguard.User{Name: "srvuser", UID: 1002, GID: 1002, Home: "/srv", Shell: "/bin/bash"})
	_, err := ChooseHome(testHost{}, users, []Mount{{Major: 8, Minor: 1, Point: "/", FSType: "ext4"}}, "alice", "/home/alice")
	if err == nil || !strings.Contains(err.Error(), "/srv is the home of srvuser") {
		t.Fatalf("ChooseHome = %v, want the /srv refusal", err)
	}
}

func TestASystemUsersHomeUnderSrvDoesNotStopTheSeedbox(t *testing.T) {
	users := []homeguard.User{
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
		{Name: "ftp", UID: 104, GID: 107, Home: "/srv/ftp", Shell: "/usr/sbin/nologin"},
	}
	host := testHost{problem: func(dir string) string {
		if dir == "/srv" {
			return "contains the login home of ftp (/srv/ftp)"
		}
		return ""
	}}
	got, err := ChooseHome(host, users, []Mount{{Major: 8, Minor: 1, Point: "/", FSType: "ext4"}}, "alice", "/home/alice")
	if err != nil || got.Root != "/srv/s5n/alice" {
		t.Fatalf("ChooseHome = %+v, %v; want /srv/s5n/alice", got, err)
	}
}

func TestRootOnMountAndPasswdHomeOwner(t *testing.T) {
	users := []homeguard.User{
		{Name: "alice", UID: 1000, GID: 1000, Home: "/home/alice", Shell: "/bin/bash"},
		{Name: "bob", UID: 1001, GID: 1001, Home: "/data/home", Shell: "/bin/bash"},
	}
	if got := PasswdHomeOwner(testHost{}, users, "/home/alice"); got != "alice" {
		t.Errorf("PasswdHomeOwner = %q, want alice", got)
	}
	if got := PasswdHomeOwner(testHost{}, users, "/home"); got != "" {
		t.Errorf("PasswdHomeOwner(/home) = %q, want empty: it holds homes rather than being one", got)
	}
	root, ok, why := RootOnMount(testHost{}, users, "/home", "alice", "")
	if !ok || root != "/home/s5n/alice" || why != "" {
		t.Errorf("RootOnMount = %q, %v, %q", root, ok, why)
	}
	if _, ok, _ := RootOnMount(testHost{}, users, "/data/home", "carol", ""); ok {
		t.Error("RootOnMount accepted a mount that is bob's passwd home")
	}
}

func TestSeedboxRoot(t *testing.T) {
	for _, tc := range []struct{ mount, name, want string }{
		{"/", "alice", "/srv/s5n/alice"},
		{"", "alice", "/srv/s5n/alice"},
		{"/home", "alice", "/home/s5n/alice"},
		{"/var/home", "bob", "/var/home/s5n/bob"},
	} {
		if got := SeedboxRoot(tc.mount, tc.name); got != tc.want {
			t.Errorf("SeedboxRoot(%q, %q) = %q, want %q", tc.mount, tc.name, got, tc.want)
		}
	}
}
