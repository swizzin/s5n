---
title: Keeping it current
description: Automatic updates, rollbacks, and the notices box sends.
---

`box update` moves the seedbox to the newest chart release and leaves your values alone;
`box apply` keeps the release you're on. `box update --check` says what it would move to and
writes nothing.

## The update timer

On a host with systemd, bootstrap leaves a timer behind; anywhere else it prints the cron
line that does the same job. Root's `/etc/s5n/box.yaml` says whether it runs
(`update.timer: off` stops it), how often it checks (`update.interval`, an hour by default),
and where notices go.

## A way back

An app that won't start on its new image is put back on the one it ran, and held there
until a release ships a different image for it. `box rollback <app>` is the same by hand,
from the copy box took before it moved the app, and it says how old that copy is before it
changes anything. An app you pin in your values (`apps.radarr.image.digest`) stays on that
image until you remove the pin.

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
