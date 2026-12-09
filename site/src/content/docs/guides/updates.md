---
title: Keeping it current
description: Automatic updates, rollbacks, and the notices box sends.
---

`box update` moves the seedbox to the newest chart release and leaves your values alone;
`box apply` keeps the release you're on. It moves the platform layer — Envoy Gateway,
MetalLB, cert-manager and the Gateway box wrote — to the new release's pins before the
seedbox moves, and never touches a component it doesn't manage. `box update --check` says
what it would move to, and what else the run would do — the platform's components that
would move, and turning the host guard on for a box that never answered that question, for
one — and writes nothing.

## The update timer

On a host with systemd, bootstrap leaves a timer behind; anywhere else it prints the cron
line that does the same job. The timer runs `/usr/local/bin/box`, and bootstrap copies the
binary it is running there when it isn't already, so a run from a download directory still
leaves a timer systemd will start. Root's `/etc/s5n/box.yaml` says whether it runs
(`update.timer: off` stops it), how often it checks (`update.interval`, an hour by default),
and where notices go.

## A way back

An app that won't start on its new image is put back on the one it ran, and held there
until a release ships a different image for it. `box rollback <app>` is the same by hand,
from the copy box took before it moved the app, and it says how old that copy is before it
changes anything. A pinned app stays where its pin says.

## A release that failed

An update that fails its health or wiring check holds that release: the timer passes over
it until a newer one is published, so an unattended box is not moved onto it again and
again. `box update --retry` takes the newest held release once more, with the hold lifted
for that run only; a run that passes clears it, and one that fails again holds it again.

A box that already runs the failed release is put back per app: `box rollback <app>`
returns one app to the image and the copy it had before the move. `box status` names what
is held.

## Pin an app

A tracker that allows only some client versions is the usual reason to pin. `box pin <app>
<ref>` writes the pin into your values file and applies it; `box unpin <app>` removes it.

| ref | example | the app runs |
|---|---|---|
| a minor version | `box pin qbittorrent 5.3` | 5.3, with its patch releases and rebuilds |
| a version | `box pin qbittorrent 5.3.1` | 5.3.1, with its rebuilds |
| a tag | `box pin qbittorrent 5.3-lt2.1` | that tag, as given |
| a digest | `box pin qbittorrent sha256:…` | that one image, frozen |

A version takes the shape of the build your values select: `5.3` on `lt2.1-10g` is the tag
`5.3-lt2.1-10g`. `box pin` refuses a tag or digest the registry doesn't have, before it
changes anything.

`box update` checks a pinned tag on every run and moves the app when the tag was rebuilt,
with the same copy and rollback as any update. It says when the release has moved past a
pinned version. `box status` marks a pinned app at the end of its row: `pinned (follows
5.3-lt2.1)`, or `pinned` when a digest freezes it.

### Sonarr, Radarr, Lidarr and Prowlarr

s5n follows upstream for these four, prereleases included. There is no stable-only setting.
When a major version such as Sonarr 5 or Radarr 7 becomes stable, nothing changes: the app
keeps its version, then moves to upstream's next one.

To stay on a version, pin it. `box status` shows the version each app runs.

```sh
sudo box pin sonarr <version>
```

Do not pin a version older than the one the app runs. An Arr upgrades its database when it
starts, and an older version may not read it.

## box itself

box updates itself too, but only from a release whose checksums are signed. `--hold-box`,
or `update.hold-box` in root's file, keeps the box you have; `box update --rollback-box`
puts the previous one back.

## Status and notices

`box status` is the screen that answers "is my box okay?", from cheap reads: no registry,
no app API. It opens with two lines: what the box is on, and a summary -- the problem
count, the guard, the last update, the next check, and anything held.

```
box 0.7.0 · tv.example.com · s5n 0.7.0
  ● 1 problem   guard on   last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:12   held: radarr (rolled back from 6.3)
```

Then a block per thing it read. `apps` lists every instance, ready ones included, with the
image it runs, how long its pod has been ready, and `pinned (follows 5.3-lt2.1)` or `held:
rolled back from 6.3` at the end of its row; a pod that is not ready says why and names the
command that shows the logs, and a box with no apps says `none`. Under `seedbox`, `wiring`
is the last run and what it changed, and `storage` is both host paths: what the data path is
using and how much room the config path has.

A problem is a release that failed, an app that is not ready, a wiring run that failed, a storage path at 90%
used or more, or an update that failed. `box status` exits 0 when you are fine, 1 when it
listed a problem, and 2 when it could not read the box -- so a script can ask it without
reading the screen:

```sh
box status >/dev/null || echo "something needs a look"
```

`box logs <app>` prints an app's last 100 lines; `<app>` is the name on its row. `--lines`
takes a count, `--follow` keeps printing until Ctrl-C or the app stops, and `--previous`
prints the run before the last restart.

Notices go to one address: an update, a rollback, an update that stopped, an app that
stopped being healthy or got better. Slack, Mattermost and Discord show them as a plain
sentence. `box configure` asks for the address; leave it empty and there are no notices.
