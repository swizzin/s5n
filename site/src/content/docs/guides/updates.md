---
title: Keeping it current
description: Automatic updates, rollbacks, and the notices box sends.
---

`box update` moves the seedbox to the newest chart release and leaves your values alone;
`box apply` keeps the release you're on. `box update --check` says what it would move to,
and what else the run would do — turning the host guard on for a box that never answered
that question, for one — and writes nothing.

## The update timer

On a host with systemd, bootstrap leaves a timer behind; anywhere else it prints the cron
line that does the same job. Root's `/etc/s5n/box.yaml` says whether it runs
(`update.timer: off` stops it), how often it checks (`update.interval`, an hour by default),
and where notices go.

## A way back

An app that won't start on its new image is put back on the one it ran, and held there
until a release ships a different image for it. `box rollback <app>` is the same by hand,
from the copy box took before it moved the app, and it says how old that copy is before it
changes anything. A pinned app stays where its pin says.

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
pinned version. `box status` prints each pin: `follows 5.3-lt2.1` or `frozen at sha256:…`.

## box itself

box updates itself too, but only from a release whose checksums are signed. `--hold-box`,
or `update.hold-box` in root's file, keeps the box you have; `box update --rollback-box`
puts the previous one back.

## Status and notices

`box status` is one line: the release, what the last update did, when the next check is,
and anything held.

Notices go to one address: an update, a rollback, an update that stopped, an app that
stopped being healthy or got better. Slack, Mattermost and Discord show them as a plain
sentence. `box configure` asks for the address; leave it empty and there are no notices.
