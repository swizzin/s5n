package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/snapshot"
	"github.com/swizzin/s5n/internal/update"
	"github.com/swizzin/s5n/internal/wiring"
)

// statusTest is the docs/box.md screen's facts: a box on 0.7.0, the timer on, the
// guard on, every app ready but radarr, a wiring run with nothing to do, and one
// pinned app. Each case changes one thing, so what a segment is for is visible.
func statusTest() statusFacts {
	last := time.Date(2026, 11, 30, 3, 12, 0, 0, time.Local)
	readyAt := time.Date(2026, 11, 18, 3, 12, 0, 0, time.Local)
	now := last.Add(48 * time.Minute)
	restartedAt := now.Add(-4 * time.Minute)
	return statusFacts{
		BoxVersion: "0.7.0",
		Name:       "s5n",
		Domain:     "tv.example.com",
		Installed:  "0.7.0",
		Timer:      true, TimerInstalled: true, Interval: time.Hour,
		Now: last.Add(48 * time.Minute),
		State: update.State{LastCheck: last.Add(2 * time.Minute), LastStep: &update.StepRecord{
			From: "0.6.7", To: "0.7.0", At: last, Outcome: update.OutcomeOK,
		}},
		Guard: true, GuardSet: true,
		Apps: []update.Instance{
			{App: "qbittorrent", Name: "qbittorrent", Image: imageRef("ghcr.io/example/qbittorrent", "5.3.1-lt2.1", ""), Ready: true, Since: readyAt},
			{App: "radarr", Name: "radarr", Image: imageRef("ghcr.io/example/radarr", "6.2.0", ""), Reason: "CrashLoopBackOff", Restarts: 3, LastRestart: restartedAt},
			{App: "sonarr", Name: "sonarr", Image: imageRef("ghcr.io/example/sonarr", "4.0.15", ""), Ready: true, Since: readyAt},
		},
		Wiring: wiring.Result{Status: "ok", FinishedAt: last.Add(2 * time.Minute)},
		Storage: []statusStorage{
			{Kind: "data", Path: "/srv/s5n/data", Used: 20014478984970, Total: 26388279066624,
				Free: 6373799081654},
			{Kind: "config", Path: "/srv/s5n/config", Used: 41 * 1024 * 1024 * 1024, Total: 100 * 1024 * 1024 * 1024, Free: 59 * 1024 * 1024 * 1024},
		},
	}
}

// imageRef is one image an instance reports: a tag, a digest, or both.
func imageRef(repository, tag, digest string) snapshot.ImageRef {
	return snapshot.ImageRef{Repository: repository, Tag: tag, Digest: digest}
}

// statusScreenText is the screen a test reads back.
func statusScreenText(f statusFacts) string {
	var buf bytes.Buffer
	statusScreen(f, &say.Plain{W: &buf})
	return buf.String()
}

func TestStatusHeader(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*statusFacts)
		want string
	}{
		{
			name: "a box that is serving",
			want: "box 0.7.0 · tv.example.com · s5n 0.7.0",
		},
		{
			name: "a grant with no domain",
			edit: func(f *statusFacts) { f.Domain = "" },
			want: "box 0.7.0 · s5n 0.7.0",
		},
		{
			name: "the cluster cannot be read",
			edit: func(f *statusFacts) { f.Unreachable = true },
			want: "box 0.7.0 · tv.example.com · s5n ? (cluster not reachable)",
		},
		{
			name: "the release failed",
			edit: func(f *statusFacts) {
				f.Installed, f.Failed = "", &say.Subject{Name: "s5n", Facts: []string{"revision 1", "failed"}}
			},
			want: "box 0.7.0 · tv.example.com · s5n ? (revision 1, failed)",
		},
		{
			name: "no release is deployed",
			edit: func(f *statusFacts) { f.Installed = "" },
			want: "box 0.7.0 · tv.example.com · s5n ? (no release is deployed)",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := statusTest()
			if c.edit != nil {
				c.edit(&f)
			}
			if got := statusHeader(f); got != c.want {
				t.Fatalf("statusHeader = %q, want %q", got, c.want)
			}
		})
	}
}

// TestStatusSummary: the problem count opens the line, then the guard, the last
// update, the next check and what is held, three spaces apart.
func TestStatusSummary(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*statusFacts)
		want string
	}{
		{
			name: "one app not ready is the problem",
			want: "  ● 1 problem   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:14",
		},
		{
			name: "a healthy box",
			edit: func(f *statusFacts) { f.Apps = f.Apps[:1] },
			want: "  ● ok   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:14",
		},
		{
			name: "several problems",
			edit: func(f *statusFacts) {
				f.Wiring.Status = "failed"
				f.Storage[0].Used = f.Storage[0].Total
			},
			want: "  ● 3 problems   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:14",
		},
		{
			name: "a failed step is the problem and keeps its wording",
			edit: func(f *statusFacts) {
				f.Apps = f.Apps[:1]
				f.State.LastStep.Outcome = update.OutcomeFailed
				f.State.LastStep.Gate = "health"
			},
			want: "  ● 1 problem   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 failed (health)   next check ~04:14",
		},
		{
			name: "a step that rolled an app back and passed",
			edit: func(f *statusFacts) {
				f.Apps = f.Apps[:1]
				f.State.LastStep.RolledBack = []string{"radarr"}
			},
			want: "  ● ok   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok, radarr rolled back   next check ~04:14",
		},
		{
			name: "a box that has never stepped",
			edit: func(f *statusFacts) { f.Apps = f.Apps[:1]; f.State.LastStep = nil },
			want: "  ● ok   guard on   " +
				"last update none   next check ~04:14",
		},
		{
			name: "the guard has not been asked about yet",
			edit: func(f *statusFacts) { f.Apps = f.Apps[:1]; f.GuardSet = false },
			want: "  ● ok   guard not set (box bootstrap sets it)   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:14",
		},
		{
			name: "the guard is off",
			edit: func(f *statusFacts) { f.Apps = f.Apps[:1]; f.Guard = false },
			want: "  ● ok   guard off   last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:14",
		},
		{
			name: "the next check is due",
			edit: func(f *statusFacts) { f.Apps = f.Apps[:1]; f.Now = f.State.LastCheck.Add(90 * time.Minute) },
			want: "  ● ok   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check within 15m",
		},
		{
			name: "the timer is off in root's config",
			edit: func(f *statusFacts) { f.Apps = f.Apps[:1]; f.Timer = false },
			want: "  ● ok   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   timer off",
		},
		{
			name: "the timer's unit is not on this host",
			edit: func(f *statusFacts) { f.Apps = f.Apps[:1]; f.TimerInstalled = false },
			want: "  ● ok   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   timer not installed",
		},
		{
			name: "a skipped check sits beside the last update",
			edit: func(f *statusFacts) {
				f.Apps = f.Apps[:1]
				f.State.Skipped = &update.Skip{At: f.Now, Reason: "box preset was running"}
			},
			want: "  ● ok   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   " +
				"last check skipped Nov 30 04:00: box preset was running   next check ~04:14",
		},
		{
			name: "everything held at once",
			edit: func(f *statusFacts) {
				f.HoldBox = true
				f.State.Failed = []string{"0.7.1"}
				f.Holds = []snapshot.Hold{{App: "radarr", Avoiding: snapshot.ImageRef{Repository: "ghcr.io/example/radarr", Tag: "6.3"}}}
			},
			want: "  ● 1 problem   guard on   " +
				"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:14   " +
				"held: box, release 0.7.1 (failed), radarr (rolled back from 6.3)",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := statusTest()
			if c.edit != nil {
				c.edit(&f)
			}
			if got := statusSummary(f); got != c.want {
				t.Fatalf("statusSummary:\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// TestStatusScreen is the whole screen docs/box.md prints: the header, the summary,
// then a block each, with every app listed.
func TestStatusScreen(t *testing.T) {
	f := statusTest()
	f.Pins = map[string]valuePin{"qbittorrent": {Tag: "5.3-lt2.1"}}
	want := strings.Join([]string{
		"box 0.7.0 · tv.example.com · s5n 0.7.0",
		"  ● 1 problem   guard on   " +
			"last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:14",
		"",
		"apps",
		"· qbittorrent    5.3.1-lt2.1  ready 12d · pinned (follows 5.3-lt2.1)",
		"✗ radarr         6.2.0        not ready: restarting (3×, last 4m ago)",
		"                              $ box logs radarr",
		"· sonarr         4.0.15       ready 12d",
		"seedbox",
		"✓ wiring         ok Nov 30 03:14, nothing to change",
		"· storage        data /srv/s5n/data 18.2 TiB of 24.0 TiB (76%) · config /srv/s5n/config 41.0 GiB of 100.0 GiB (41%)",
		"",
	}, "\n")
	if got := statusScreenText(f); got != want {
		t.Fatalf("screen:\n%s\nwant:\n%s", got, want)
	}
}

// TestStatusAppImageTag: an app row is the image it runs, as the tag part; a
// digest-only image names the digest, and nothing runs when the release asks for
// no image at all.
func TestStatusAppImageTag(t *testing.T) {
	for _, c := range []struct {
		name  string
		image snapshot.ImageRef
		want  string
	}{
		{"a tag", imageRef("ghcr.io/example/sonarr", "4.0.15", "sha256:bbbbbbbbbb"),
			"· sonarr         4.0.15    ready 1h30m"},
		{"a digest only", imageRef("ghcr.io/example/sonarr", "", "sha256:abcdef1234567890"),
			"· sonarr         @sha256:abcdef12  ready 1h30m"},
		{"no image", snapshot.ImageRef{}, "· sonarr         ready 1h30m"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := statusTest()
			f.Apps = []update.Instance{{App: "sonarr", Name: "sonarr", Image: c.image, Ready: true,
				Since: f.Now.Add(-90 * time.Minute)}}
			if got := statusScreenText(f); !strings.Contains(got, c.want+"\n") {
				t.Fatalf("the app row is not %q:\n%s", c.want, got)
			}
		})
	}
}

// TestStatusAppsListsEveryInstance: healthy apps are on the screen, restarts on a
// ready app are information, and a not-ready app carries the command that shows why.
func TestStatusAppsListsEveryInstance(t *testing.T) {
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.Local)
	readyAt := now.Add(-90 * time.Minute)
	booted := now.Add(-10 * time.Minute)
	for _, c := range []struct {
		name string
		app  update.Instance
		want []string
	}{
		{
			name: "ready",
			app:  update.Instance{App: "sonarr", Name: "sonarr", Ready: true, Since: readyAt},
			want: []string{"· sonarr         ready 1h30m"},
		},
		{
			name: "ready for days",
			app:  update.Instance{App: "sonarr", Name: "sonarr", Ready: true, Since: now.Add(-12 * 24 * time.Hour)},
			want: []string{"· sonarr         ready 12d"},
		},
		{
			name: "ready after a restart is information",
			app:  update.Instance{App: "sonarr", Name: "sonarr", Ready: true, Since: readyAt, Restarts: 2},
			want: []string{"· sonarr         ready 1h30m, 2 restarts"},
		},
		{
			name: "restarting",
			app: update.Instance{App: "radarr", Name: "radarr-4k", Restarts: 3,
				LastRestart: now.Add(-4 * time.Minute), Reason: "CrashLoopBackOff"},
			want: []string{
				"✗ radarr-4k      not ready: restarting (3×, last 4m ago)",
				"                 $ box logs radarr-4k",
			},
		},
		{
			name: "starting after a reboot, whose end is dated after the boot",
			app: update.Instance{App: "radarr", Name: "radarr", Restarts: 4,
				LastRestart: booted.Add(19 * time.Second), LastRunStarted: booted.Add(-time.Hour)},
			want: []string{
				"✗ radarr         not ready: starting",
				"                 $ box logs radarr",
			},
		},
		{
			name: "its container being created after a reboot is starting",
			app: update.Instance{App: "radarr", Name: "radarr", Restarts: 1, Reason: "ContainerCreating",
				LastRunStarted: booted.Add(-time.Hour)},
			want: []string{"✗ radarr         not ready: starting"},
		},
		{
			name: "an image that will not pull after a reboot is named",
			app: update.Instance{App: "radarr", Name: "radarr", Restarts: 1, Reason: "ImagePullBackOff",
				LastRunStarted: booted.Add(-time.Hour)},
			want: []string{"✗ radarr         not ready: ImagePullBackOff"},
		},
		{
			name: "a crash since the boot is restarting",
			app: update.Instance{App: "radarr", Name: "radarr", Restarts: 2,
				LastRestart: now.Add(-4 * time.Minute), LastRunStarted: booted.Add(30 * time.Second)},
			want: []string{"✗ radarr         not ready: restarting (2×, last 4m ago)"},
		},
		{
			name: "a crash loop is restarting whenever its last run started",
			app: update.Instance{App: "radarr", Name: "radarr", Restarts: 5, Reason: "CrashLoopBackOff",
				LastRestart: now.Add(-4 * time.Minute), LastRunStarted: booted.Add(-time.Hour)},
			want: []string{"✗ radarr         not ready: restarting (5×, last 4m ago)"},
		},
		{
			name: "starting after a reboot that the login did not answer",
			app: update.Instance{App: "filebrowser", Name: "filebrowser", Restarts: 1,
				LastRunStarted: booted.Add(-time.Hour), LoginWait: "the login did not answer"},
			want: []string{"✗ filebrowser    not ready: starting, the login did not answer"},
		},
		{
			name: "restarting with no exit time recorded",
			app:  update.Instance{App: "radarr", Name: "radarr", Restarts: 1},
			want: []string{
				"✗ radarr         not ready: restarting (1×)",
				"                 $ box logs radarr",
			},
		},
		{
			name: "not running for another reason",
			app:  update.Instance{App: "plex", Name: "plex", Reason: "ImagePullBackOff"},
			want: []string{
				"✗ plex           not ready: ImagePullBackOff",
				"                 $ box logs plex",
			},
		},
		{
			name: "waiting for the login replaces the pod's initializing reason",
			app: update.Instance{App: "filebrowser", Name: "filebrowser", Reason: "PodInitializing",
				LoginWait: "waiting for the login", LoginWaiting: true},
			want: []string{
				"✗ filebrowser    not ready: waiting for the login",
				"                 $ box logs filebrowser",
			},
		},
		{
			name: "waiting for the login after a reboot says nothing of the restart it counted",
			app: update.Instance{App: "filebrowser", Name: "filebrowser", Reason: "PodInitializing",
				Restarts: 1, LastRestart: now.Add(-6 * time.Minute),
				LoginWait: "waiting for the login", LoginWaiting: true},
			want: []string{
				"✗ filebrowser    not ready: waiting for the login",
				"                 $ box logs filebrowser",
			},
		},
		{
			name: "restarting, and the login is why it waits now",
			app: update.Instance{App: "filebrowser", Name: "filebrowser", Restarts: 2,
				LastRestart: now.Add(-4 * time.Minute),
				LoginWait:   "the login at https://box.example.com/auth did not answer in 3m0s: status 503"},
			want: []string{
				"✗ filebrowser    not ready: restarting (2×, last 4m ago), the login at https://box.example.com/auth did not answer in 3m0s: status 503",
			},
		},
		{
			name: "no pod at all",
			app:  update.Instance{App: "plex", Name: "plex", NoPod: true},
			want: []string{
				"✗ plex           not ready: no pod",
				"                 $ box logs plex",
			},
		},
		{
			name: "scaled to zero is nothing to do",
			app:  update.Instance{App: "plex", Name: "plex", Ready: true, Scaled: true, NoPod: true},
			want: []string{"· plex           scaled to zero"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := statusTest()
			f.Now, f.Booted, f.Apps = now, booted, []update.Instance{c.app}
			got := statusScreenText(f)
			for _, line := range c.want {
				if !strings.Contains(got, line+"\n") {
					t.Fatalf("the apps block does not have %q:\n%s", line, got)
				}
			}
		})
	}
}

// TestParseBooted: the boot time is /proc/stat's btime, and unknown is zero.
func TestParseBooted(t *testing.T) {
	for stat, want := range map[string]time.Time{
		"cpu  1 2 3\nbtime 1796233027\nprocesses 9\n": time.Unix(1796233027, 0),
		"cpu  1 2 3\n": {},
		"btime soon\n": {},
	} {
		if got := parseBooted(stat); !got.Equal(want) {
			t.Errorf("parseBooted(%q) = %v, want %v", stat, got, want)
		}
	}
}

// TestStatusEmptyBox: a box with no apps prints the heading and no problem.
func TestStatusEmptyBox(t *testing.T) {
	f := statusTest()
	f.Apps = nil
	got := statusScreenText(f)
	if !strings.Contains(got, "\napps\n· none\nseedbox\n✓ wiring") {
		t.Fatalf("an empty box does not say it has no apps:\n%s", got)
	}
	if strings.Contains(got, "✗") {
		t.Fatalf("an empty box prints a failure:\n%s", got)
	}
	if code := statusCode(f); code != 0 {
		t.Fatalf("an empty box exits %d, want 0", code)
	}
}

// TestStatusAppsBlockUnreadable: a block that cannot be read says why and the rest
// of the screen still prints.
func TestStatusAppsBlockUnreadable(t *testing.T) {
	f := statusTest()
	f.Apps, f.AppsReason = nil, "not allowed to read it"
	got := statusScreenText(f)
	if !strings.Contains(got, "· ? (not allowed to read it)\n") {
		t.Fatalf("the apps block does not say why:\n%s", got)
	}
	if strings.Contains(got, "· sonarr") {
		t.Fatal("the unreadable apps block printed an app anyway")
	}
}

func TestStatusWiring(t *testing.T) {
	at := time.Date(2026, 11, 30, 3, 14, 0, 0, time.Local)
	for _, c := range []struct {
		name string
		edit func(*statusFacts)
		want string
	}{
		{
			name: "nothing to change",
			want: "✓ wiring         ok Nov 30 03:14, nothing to change",
		},
		{
			name: "writes",
			edit: func(f *statusFacts) { f.Wiring.Writes.Created = 1; f.Wiring.Writes.Updated = 2 },
			want: "✓ wiring         ok Nov 30 03:14, 3 writes",
		},
		{
			name: "one write",
			edit: func(f *statusFacts) { f.Wiring.Writes.Created = 1 },
			want: "✓ wiring         ok Nov 30 03:14, 1 write",
		},
		{
			name: "checks that wait on a person read pending",
			edit: func(f *statusFacts) {
				f.Wiring.Steps = []wiring.Step{
					{Name: "qbittorrent/login", Result: "ok"},
					{Name: "plex/claim", Result: "pending"},
					{Name: "seerr/plex", Result: "pending"},
					{Name: "sabnzbd/servers", Result: "pending"},
				}
			},
			want: "! wiring         pending Nov 30 03:14, 3 checks wait on a person",
		},
		{
			name: "one check that waits on a person reads singular",
			edit: func(f *statusFacts) {
				f.Wiring.Steps = []wiring.Step{{Name: "plex/claim", Result: "pending"}}
			},
			want: "! wiring         pending Nov 30 03:14, 1 check waits on a person",
		},
		{
			name: "a failed run names the check it stopped at",
			edit: func(f *statusFacts) {
				f.Wiring.Status = "failed"
				f.Wiring.Steps = []wiring.Step{{Name: "sonarr/downloadclient", Result: "failed"}}
			},
			want: "✗ wiring         failed Nov 30 03:14, sonarr/downloadclient",
		},
		{
			name: "a failed run with no step names its error",
			edit: func(f *statusFacts) {
				f.Wiring.Status = "failed"
				f.Wiring.Error = "no such app"
			},
			want: "✗ wiring         failed Nov 30 03:14, no such app",
		},
		{
			name: "no receipt",
			edit: func(f *statusFacts) { f.Wiring, f.WiringReason = wiring.Result{}, "no wiring receipt" },
			want: "· wiring         ? (no wiring receipt)",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := statusTest()
			f.Wiring.FinishedAt = at
			if c.edit != nil {
				c.edit(&f)
			}
			got := statusScreenText(f)
			if !strings.Contains(got, c.want+"\n") {
				t.Fatalf("the wiring row is not %q:\n%s", c.want, got)
			}
		})
	}
}

// TestStatusStorage: one line for both paths, binary units with one decimal, and a
// volume at 90% is a problem.
func TestStatusStorage(t *testing.T) {
	const gib = int64(1024 * 1024 * 1024)
	for _, c := range []struct {
		name string
		edit func(*statusFacts)
		want string
	}{
		{
			name: "room to spare",
			want: "· storage        data /srv/s5n/data 18.2 TiB of 24.0 TiB (76%) · config /srv/s5n/config 41.0 GiB of 100.0 GiB (41%)",
		},
		{
			name: "exactly at the threshold",
			edit: func(f *statusFacts) {
				f.Storage = []statusStorage{{Kind: "data", Path: "/srv/s5n/data", Used: 90 * gib, Total: 100 * gib, Free: 10 * gib}}
			},
			want: "! storage        data /srv/s5n/data 90.0 GiB of 100.0 GiB (90%)",
		},
		{
			name: "below the threshold",
			edit: func(f *statusFacts) {
				f.Storage = []statusStorage{{Kind: "data", Path: "/srv/s5n/data", Used: 89 * gib, Total: 100 * gib, Free: 11 * gib}}
			},
			want: "· storage        data /srv/s5n/data 89.0 GiB of 100.0 GiB (89%)",
		},
		{
			name: "a path that cannot be read",
			edit: func(f *statusFacts) {
				f.Storage = []statusStorage{{Kind: "data", Path: "/srv/s5n/data", Err: "no such file or directory"}}
			},
			want: "· storage        data /srv/s5n/data ? (no such file or directory)",
		},
		{
			name: "a granted mount has a row of its own",
			edit: func(f *statusFacts) {
				f.Storage = append(f.Storage, statusStorage{Kind: "mount-hdd", Mount: "hdd", Path: "/mnt/hdd", Used: 10 * gib, Total: 100 * gib, Free: 90 * gib})
			},
			want: "· mount hdd      /mnt/hdd",
		},
		{
			name: "a mount at the threshold is a problem",
			edit: func(f *statusFacts) {
				f.Storage = append(f.Storage, statusStorage{Kind: "mount-hdd", Mount: "hdd", Path: "/mnt/hdd", Used: 95 * gib, Total: 100 * gib, Free: 5 * gib})
			},
			want: "! mount hdd      /mnt/hdd 95.0 GiB of 100.0 GiB (95%)",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := statusTest()
			if c.edit != nil {
				c.edit(&f)
			}
			got := statusScreenText(f)
			if !strings.Contains(got, c.want+"\n") {
				t.Fatalf("the storage row is not %q:\n%s", c.want, got)
			}
			if c.name == "a granted mount has a row of its own" && strings.Contains(strings.SplitN(got, "\n· storage", 2)[0], "mount hdd") {
				t.Fatalf("the mount is on the roots' line:\n%s", got)
			}
		})
	}
}

// TestStatusAppRowsSayPinnedOrHeld: a pinned or held app says so at the end of
// its row, in the values and the holds status already reads, and there is no
// separate block for pins.
func TestStatusAppRowsSayPinnedOrHeld(t *testing.T) {
	f := statusTest()
	f.Pins = map[string]valuePin{
		"qbittorrent": {Tag: "5.3-lt2.1"},
		"radarr":      {Digest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
	}
	f.Holds = []snapshot.Hold{{App: "sonarr", Avoiding: snapshot.ImageRef{Tag: "6.3"}}}
	if got := statusPin(statusFacts{Pins: map[string]valuePin{"radarr": {Tag: "6.2.0", Digest: "sha256:bb"}}}, "radarr"); got != "pinned" {
		t.Errorf("a tag with a digest says %q, want pinned: the digest wins", got)
	}
	got := statusScreenText(f)
	want := []string{
		"· qbittorrent    5.3.1-lt2.1  ready 12d · pinned (follows 5.3-lt2.1)",
		"✗ radarr         6.2.0        not ready: restarting (3×, last 4m ago) · pinned",
		"· sonarr         4.0.15       ready 12d · held: rolled back from 6.3",
	}
	for _, line := range want {
		if !strings.Contains(got, line+"\n") {
			t.Fatalf("the apps block does not have %q:\n%s", line, got)
		}
	}
	if strings.Contains(got, "\npins\n") {
		t.Fatalf("the screen still has a pins block:\n%s", got)
	}
	if strings.Contains(statusSummary(f), "pinned") {
		t.Fatalf("the summary folds pins into held: %s", statusSummary(f))
	}
}

func TestStatusPlaybackHoldRowsAndSummary(t *testing.T) {
	f := statusTest()
	deadline := f.Now.Add(4 * time.Hour)
	wholeDeadline := f.Now.Add(2 * time.Hour)
	f.State.Playback = []update.PlaybackHold{
		{App: "sonarr", FirstHeld: f.Now, Deadline: deadline, Target: "0.7.1", Streams: 1, Reason: "image-only"},
		{App: "jellyfin", Whole: true, FirstHeld: f.Now, Deadline: wholeDeadline, Target: "0.7.1", Streams: 2, Reason: "pod changes beyond its image"},
	}
	got := statusScreenText(f)
	for _, want := range []string{
		"held: update waiting for 1 stream until " + deadline.Local().Format("Jan 2 15:04"),
		"held: update waiting until " + wholeDeadline.Local().Format("Jan 2 15:04") + " (pod changes beyond its image)",
		"jellyfin",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("status screen missing %q:\n%s", want, got)
		}
	}
	summary := statusSummary(f)
	if !strings.Contains(summary, "held: sonarr, jellyfin") {
		t.Fatalf("summary = %q, want the playback held names", summary)
	}
	// A playback hold is information, never a problem.
	f.Apps = f.Apps[:1]
	if n := statusProblemCount(f); n != 0 {
		t.Fatalf("problems = %d, want 0: a playback hold is not a problem", n)
	}
	if code := statusCode(f); code != 0 {
		t.Fatalf("status exit code = %d, want 0", code)
	}
}

func TestStatusNextCheckIsLocalTime(t *testing.T) {
	f := statusTest()
	at := time.Date(2026, 11, 15, 3, 12, 0, 0, time.Local)
	f.State.LastCheck = at
	f.Now = at
	if got := statusNextCheck(f); got != "next check ~04:12" {
		t.Fatalf("next check = %q, want the local clock time", got)
	}
}

func TestValuePins(t *testing.T) {
	pins := valuePins(loadStatusSeedbox(t, `apps:
  sonarr:
    enabled: true
    image:
      tag: "4.0.14"
  radarr:
    enabled: true
    image:
      digest: "sha256:abc"
  plex:
    enabled: true
`))
	if len(pins) != 2 || pins["sonarr"].Tag != "4.0.14" || pins["radarr"].Digest != "sha256:abc" {
		t.Fatalf("pins = %v", pins)
	}
	if _, ok := pins["plex"]; ok {
		t.Fatal("an app with no pin is named as pinned")
	}
}

// loadStatusSeedbox loads a seedbox whose grant is the minimum and whose values
// file is the document given: status reads pins from it and nothing else.
func loadStatusSeedbox(t *testing.T, values string) *seedbox.Seedbox {
	t.Helper()
	dir := t.TempDir()
	grant := filepath.Join(dir, "grant.yaml")
	grantYAML := "namespace: testbox\ngateway:\n  host: box.example.com\nallow: [all]\nstorage:\n  data:\n    path: " + filepath.Join(dir, "data") +
		"\n  config:\n    path: " + filepath.Join(dir, "config") + "\n"
	if err := os.WriteFile(grant, []byte(grantYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	valuesPath := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(valuesPath, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	sb, err := seedbox.Load(grant, valuesPath)
	if err != nil {
		t.Fatal(err)
	}
	return sb
}

func TestStatusHeldNamesItsReason(t *testing.T) {
	f := statusTest()
	f.Holds = []snapshot.Hold{{App: "radarr", Avoiding: snapshot.ImageRef{Tag: "6.3"}}}
	got := statusHeld(f)
	if !strings.Contains(got, "radarr (rolled back from 6.3)") {
		t.Fatalf("held = %q", got)
	}
}

// TestStatusExitCode: 0 healthy, 1 a problem listed, 2 nothing could be read. The
// screen is the same whatever the code.
func TestStatusSaysAnAppIsStarting(t *testing.T) {
	f := statusTest()
	f.Apps = []update.Instance{{App: "sonarr", Name: "sonarr", NoPod: true, Starting: true}}
	rows := statusAppRows(f)
	if len(rows) != 1 || rows[0].Mark != say.MarkNote || rows[0].Command != "" || rows[0].Facts[0] != "starting" {
		t.Errorf("rows = %+v, want a note that says starting", rows)
	}
}

func TestStatusKeepsAPendingSignInWhileTheAppStarts(t *testing.T) {
	f := statusTest()
	f.Apps = []update.Instance{{App: "jfa-go", Name: "jfa-go", Starting: true}}
	f.Wiring.Steps = []wiring.Step{{Name: "jellyfin/login", Result: "pending", Detail: "sign in to Jellyfin"}}
	if got := statusScreenText(f); !strings.Contains(got, "not ready: jellyfin/login is pending") || statusCode(f) != 1 {
		t.Errorf("status %d hides the sign-in a person has to fix:\n%s", statusCode(f), got)
	}
}

func TestStatusExitCode(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*statusFacts)
		want int
	}{
		{"healthy", func(f *statusFacts) { f.Apps = f.Apps[:1] }, 0},
		{"an app not ready", func(f *statusFacts) {}, 1},
		{"an app an apply is restarting", func(f *statusFacts) {
			f.Apps = []update.Instance{{App: "sonarr", Name: "sonarr", NoPod: true, Starting: true}}
		}, 0},
		{"a stopped app whose rollout isn't done", func(f *statusFacts) {
			f.Apps = []update.Instance{{App: "sonarr", Name: "sonarr", NoPod: true, Starting: true, StoppedToCopy: true}}
		}, 1},
		{"wiring failed", func(f *statusFacts) { f.Apps = f.Apps[:1]; f.Wiring.Status = "failed" }, 1},
		{"the last update failed", func(f *statusFacts) {
			f.Apps = f.Apps[:1]
			f.State.LastStep.Outcome = update.OutcomeFailed
		}, 1},
		{"a volume at 90%", func(f *statusFacts) {
			f.Apps = f.Apps[:1]
			f.Storage[0].Used = f.Storage[0].Total
		}, 1},
		{"nothing held is not a problem", func(f *statusFacts) {
			f.Apps = f.Apps[:1]
			f.Holds = []snapshot.Hold{{App: "radarr", Avoiding: snapshot.ImageRef{Tag: "6.3"}}}
			f.GuardSet = false
		}, 0},
		{"a skipped check is not a problem", func(f *statusFacts) {
			f.Apps = f.Apps[:1]
			f.State.Skipped = &update.Skip{At: f.Now, Reason: "box preset was running"}
		}, 0},
		{"the cluster cannot be read", func(f *statusFacts) {
			f.Apps = f.Apps[:1]
			f.Unreachable = true
		}, 2},
		{"a failed release", func(f *statusFacts) {
			f.Apps = f.Apps[:1]
			f.Failed = &say.Subject{Name: "s5n", Facts: []string{"revision 1", "failed"}}
		}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := statusTest()
			c.edit(&f)
			if got := statusCode(f); got != c.want {
				t.Fatalf("statusCode = %d, want %d", got, c.want)
			}
		})
	}
}

// TestStatusRunExitsTwoOnAFileItNeeds: a file box cannot read is 2, and the error
// is the whole screen.
func TestStatusRunExitsTwoOnAFileItNeeds(t *testing.T) {
	dir := t.TempDir()
	var out, errOut bytes.Buffer
	plain := &say.Plain{W: &out, Err: &errOut}
	code := statusRun(context.Background(), &statusFlags{
		record:     statusPtr(filepath.Join(dir, "cluster.yaml")),
		grantPath:  statusPtr(filepath.Join(dir, "no-such-grant.yaml")),
		valuesPath: statusPtr(filepath.Join(dir, "values.yaml")),
		kubeconfig: statusPtr(""),
	}, dir, plain, statusSources{})
	if code != 2 {
		t.Fatalf("statusRun = %d, want 2", code)
	}
	if out.Len() != 0 {
		t.Fatalf("a run that read nothing printed a screen:\n%s", out.String())
	}
	if !strings.Contains(errOut.String(), "no-such-grant.yaml") {
		t.Fatalf("the failure does not name the file:\n%s", errOut.String())
	}
}

// TestStatusRunIsOneScreen is the command end to end over fakes: the files, the
// host's room and one cluster read.
func TestStatusRunIsOneScreen(t *testing.T) {
	dir := t.TempDir()
	grant := filepath.Join(dir, "grant.yaml")
	grantYAML := "namespace: testbox\ngateway:\n  host: box.example.com\nallow: [all]\nstorage:\n  data:\n    path: /srv/s5n/data" +
		"\n  config:\n    path: /srv/s5n/config\n"
	if err := os.WriteFile(grant, []byte(grantYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	values := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(values, []byte("apps:\n  sonarr:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const gib = int64(1024 * 1024 * 1024)
	src := statusSources{
		Cluster: func(context.Context, string) (clusterFacts, error) {
			return clusterFacts{
				Release: release.ReleaseState{Exists: true, ChartVersion: "0.7.0"},
				Apps:    []update.Instance{{App: "sonarr", Name: "sonarr", Ready: true, Since: time.Now()}},
				Wiring:  wiring.Result{Status: "ok", FinishedAt: time.Now()},
			}, nil
		},
		StatFS: func(path string) (int64, int64, error) { return 100 * gib, 50 * gib, nil },
	}
	var out, errOut bytes.Buffer
	code := statusRun(context.Background(), &statusFlags{
		record:     statusPtr(filepath.Join(dir, "cluster.yaml")),
		grantPath:  statusPtr(grant),
		valuesPath: statusPtr(values),
		kubeconfig: statusPtr(""),
	}, dir, &say.Plain{W: &out, Err: &errOut}, src)
	if code != 0 {
		t.Fatalf("statusRun = %d, want 0:\n%s%s", code, out.String(), errOut.String())
	}
	screen := out.String()
	for _, want := range []string{
		"box dev · box.example.com · s5n 0.7.0\n  ● ok",
		"\napps\n· sonarr         ready 0s\n",
		"\n· storage        data /srv/s5n/data 50.0 GiB of 100.0 GiB (50%) · config /srv/s5n/config 50.0 GiB of 100.0 GiB (50%)\n",
	} {
		if !strings.Contains(screen, want) {
			t.Fatalf("the screen does not have %q:\n%s", want, screen)
		}
	}
}

// statusPtr is a flag's value in a test's statusFlags.
func statusPtr(v string) *string { return &v }

func TestStatusClusterReadIsBounded(t *testing.T) {
	t.Run("a server that never answers", func(t *testing.T) {
		var passed context.Context
		read := func(ctx context.Context) (clusterFacts, error) {
			passed = ctx
			<-ctx.Done()
			return clusterFacts{}, ctx.Err()
		}
		start := time.Now()
		facts, unreachable, err := readCluster(context.Background(), 20*time.Millisecond, read)
		if err != nil {
			t.Fatalf("a read that ran out of time returned %v, want the screen's answer", err)
		}
		if !unreachable {
			t.Fatal("a server that never answered was not cluster not reachable")
		}
		if facts.Release.ChartVersion != "" {
			t.Fatalf("installed = %q, want nothing", facts.Release.ChartVersion)
		}
		if deadline, ok := passed.Deadline(); !ok || deadline.After(start.Add(2*time.Second)) {
			t.Fatalf("the read got no deadline of its own: %v", passed)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("the read took %v: the deadline did not reach it", elapsed)
		}
	})

	t.Run("the whole read is inside the one budget", func(t *testing.T) {
		// The release, the workloads and the receipt are one read: a fake that
		// records its context proves the deadline covers all of them.
		f := statusTest()
		var passed context.Context
		src := statusSources{
			Cluster: func(ctx context.Context, namespace string) (clusterFacts, error) {
				passed = ctx
				return clusterFacts{Release: release.ReleaseState{Exists: true, ChartVersion: f.Installed}}, nil
			},
			StatFS: func(string) (int64, int64, error) { return 1, 1, nil },
		}
		dir := t.TempDir()
		grant := filepath.Join(dir, "grant.yaml")
		if err := os.WriteFile(grant, []byte("namespace: testbox\ngateway:\n  host: box.example.com\nallow: [all]\nstorage:\n  data:\n    path: /data"+
			"\n  config:\n    path: /config\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		values := filepath.Join(dir, "values.yaml")
		if err := os.WriteFile(values, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		o := &statusFlags{record: statusPtr(filepath.Join(dir, "cluster.yaml")), grantPath: statusPtr(grant),
			valuesPath: statusPtr(values), kubeconfig: statusPtr("")}
		got, err := readStatus(context.Background(), o, dir, src)
		if err != nil {
			t.Fatalf("readStatus: %v", err)
		}
		if got.Installed != f.Installed {
			t.Fatalf("installed = %q, want %q", got.Installed, f.Installed)
		}
		if _, ok := passed.Deadline(); !ok {
			t.Fatal("the cluster read ran with no deadline: the budget does not cover it")
		}
	})

	t.Run("the operator pressed Ctrl-C", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		read := func(ctx context.Context) (clusterFacts, error) {
			cancel()
			<-ctx.Done()
			return clusterFacts{}, ctx.Err()
		}
		if _, unreachable, err := readCluster(ctx, time.Minute, read); !errors.Is(err, context.Canceled) {
			t.Fatalf("readCluster = %v, want the cancellation", err)
		} else if unreachable {
			t.Fatal("a cancelled read was reported as an unreachable cluster")
		}
	})
}

// The guard's segment is the answer root's file holds: on, off, or the question
// box has not asked yet, and never the networks it keeps out.
func TestStatusGuardIsOnOffOrTheQuestion(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*statusFacts)
		want string
	}{
		{"not set", func(f *statusFacts) { f.GuardSet, f.Guard = false, false },
			"guard not set (box bootstrap sets it)"},
		{"off", func(f *statusFacts) { f.GuardSet, f.Guard = true, false }, "guard off"},
		{"on", func(f *statusFacts) { f.GuardSet, f.Guard = true, true }, "guard on"},
		{"on, kernel cannot filter", func(f *statusFacts) { f.GuardSet, f.Guard, f.GuardCannot = true, true, true },
			"guard off · kernel can't filter"},
		{"off beats the record", func(f *statusFacts) { f.GuardSet, f.Guard, f.GuardCannot = true, false, true }, "guard off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := statusTest()
			tc.edit(&f)
			if got := statusGuard(f); got != tc.want {
				t.Fatalf("statusGuard = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStatusNeverSaysOkWithoutAnAnswer: an unread cluster and a failed release are
// both on the summary, and the failed one names the command that clears it.
func TestStatusNeverSaysOkWithoutAnAnswer(t *testing.T) {
	f := statusTest()
	f.Apps = f.Apps[:1]
	f.Unreachable = true
	if got := statusProblems(f); got != "● unknown" {
		t.Fatalf("an unread cluster's summary = %q, want ● unknown", got)
	}

	f.Unreachable, f.Installed = false, ""
	f.Failed = &say.Subject{Name: "s5n", Facts: []string{"revision 1", "failed"},
		Why:     "there is no earlier revision to roll back to",
		Command: "sudo box bootstrap"}
	if got := statusProblems(f); got != "● 1 problem" {
		t.Fatalf("a failed release's summary = %q, want ● 1 problem", got)
	}
	var buf bytes.Buffer
	statusScreen(f, &say.Plain{W: &buf})
	for _, want := range []string{"revision 1", "failed", "$ sudo box bootstrap"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("the screen does not have %q:\n%s", want, buf.String())
		}
	}
}

func TestStatusRootRowNamesAnOutdatedKey(t *testing.T) {
	if rows := statusRootRows(statusFacts{}); rows != nil {
		t.Fatalf("a P-384 root printed %v", rows)
	}
	rows := statusRootRows(statusFacts{RootKey: "P-256"})
	if len(rows) != 1 || rows[0].State != "P-256 key" || rows[0].Command != sudoBootstrap {
		t.Fatalf("a P-256 root's row = %+v", rows)
	}
	if n := statusProblemCount(statusFacts{RootKey: "P-256"}); n != 0 {
		t.Fatalf("an outdated root counted as %d problems", n)
	}
}

// status refuses an old or no-allow grant with a nonzero exit and the refusal,
// before it prints a healthy screen.
func TestStatusRunRefusesOldAndNoAllowGrants(t *testing.T) {
	cases := []struct {
		name  string
		build func(string) string
		want  string
	}{
		{
			name: "an old grant",
			build: func(dir string) string {
				return "namespace: testbox\ngateway:\n  host: box.example.com\nstorage:\n  data:\n    path: " + filepath.Join(dir, "data") +
					"\n  config:\n    path: " + filepath.Join(dir, "config") + "\napps:\n  sonarr:\n    enabled: true\n"
			},
			want: "apps.sonarr.enabled",
		},
		{
			name: "no allow list",
			build: func(dir string) string {
				return "namespace: testbox\ngateway:\n  host: box.example.com\nstorage:\n  data:\n    path: " + filepath.Join(dir, "data") +
					"\n  config:\n    path: " + filepath.Join(dir, "config") + "\n"
			},
			want: "allow is missing",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			grant := filepath.Join(dir, "grant.yaml")
			if err := os.WriteFile(grant, []byte(tc.build(dir)), 0o600); err != nil {
				t.Fatal(err)
			}
			values := filepath.Join(dir, "values.yaml")
			if err := os.WriteFile(values, []byte("apps:\n  sonarr:\n    enabled: true\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, errOut bytes.Buffer
			code := statusRun(context.Background(), &statusFlags{
				record:     statusPtr(filepath.Join(dir, "cluster.yaml")),
				grantPath:  statusPtr(grant),
				valuesPath: statusPtr(values),
				kubeconfig: statusPtr(""),
			}, dir, &say.Plain{W: &out, Err: &errOut}, statusSources{
				Cluster: func(context.Context, string) (clusterFacts, error) {
					return clusterFacts{
						Release: release.ReleaseState{Exists: true, ChartVersion: "0.7.0"},
						Apps:    []update.Instance{{App: "sonarr", Name: "sonarr", Ready: true, Since: time.Now()}},
						Wiring:  wiring.Result{Status: "ok", FinishedAt: time.Now()},
					}, nil
				},
				StatFS: func(string) (int64, int64, error) { return 100, 50, nil },
			})
			if code == 0 {
				t.Fatalf("statusRun = 0, want nonzero with the refusal:\n%s", out.String())
			}
			if out.Len() != 0 {
				t.Fatalf("a refused status printed a screen:\n%s", out.String())
			}
			if !strings.Contains(errOut.String(), tc.want) {
				t.Fatalf("status refusal does not name %q:\n%s", tc.want, errOut.String())
			}
		})
	}
}
