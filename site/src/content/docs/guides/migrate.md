---
title: Coming from another install
description: Move a seedbox you already run on Kubernetes onto box, keeping its settings, torrents and Plex.
---

`box migrate` takes a seedbox you already run on Kubernetes (your own manifests or another
chart) and puts its apps on a box, in one guided run. Their settings and connections are
rewritten to the box's, their data stays where it is so every hardlink survives, and the
library moves into box's layout with every app following it. Downloads are never moved.

## 1. Read the source

`sudo box migrate discover` reads the cluster, or the manifests you saved from it
(`--from-dir`), and writes one snapshot: every app it found, the paths and addresses they
use, and what it would change. Where it can only guess (an address that was a pod's, a
library directory two apps saw differently) it proposes a value, says why, and asks.
Nothing is stopped, and nothing outside the snapshot is written.

## 2. Stop it, then cut over

box prints the command to stop the source on the platform it found, and never stops it
itself. When the apps are down, `sudo box migrate cutover` takes the final snapshot; it
refuses while anything it plans to move still runs, so a cutover that starts has nothing
left to overwrite. On the source's own cluster it then installs, with the source's apps left
stopped.

`--replace-cluster` is the other road: the run stops after the snapshot with the command
that wipes the source's cluster, and `sudo box migrate apply` finishes on the clean host.

## 3. Install

On a host with no box, `box migrate apply` is the installer: it asks only for the domain,
the login, the password and where config should live (or takes all four as flags), and
everything else comes from the snapshot. On a host that already has a box, it adopts the
snapshot into it. With no file named it takes the newest snapshot in
`/var/lib/s5n/migrate/`; a snapshot from another host is the file you carry over and pass.

Everything a migration does is shown once, in one question, before anything changes: the
platform a bare host gets, then a row per app with what it carries and what changes, the
directories it renames, and what needs you. Answer no and the host is left exactly as it
was: no cluster, no platform, no files. The snapshot holds the whole report either way, and
`--details` prints every change column by column.

## Try it first

`box migrate discover --rehearsal` adds a copy of the source's settings to the snapshot, and
applying it on a throwaway host of its own gives a locked box: it reaches no internet, every
torrent starts stopped, and no data is renamed. It is how you watch the migration work
before the real one; a rehearsal box is disposable, and the real run starts from a final
snapshot on a clean host.

## What a migration keeps

- **Every app's settings and connections.** API keys stay as they are, and the apps find
  each other at the box's addresses (an Arr's download clients, Prowlarr's applications,
  Seerr's servers), with the clients the source already had taken over rather than
  duplicated.
- **Plex's own state, and the library it built.** Its preferences, libraries and watch
  history come across, and so do the metadata, artwork, chapter thumbnails and preview
  thumbnails it spent hours building. A snapshot carries them whenever the disk has room
  for them, and only Plex's caches, codecs, logs and crash reports always stay behind. On a
  disk without the room (`--plex-minimal`, or a snapshot that will not fit beside the
  config) it carries the state alone and Plex builds the rest again.
- **Your torrents, where they are.** qBittorrent's torrents and the categories they are in
  are kept, and downloads are not moved, so seeding carries on from the same files and
  every import is still a hardlink.
- **Your library, in box's layout.** The source's library directories become box's own
  (`Movies` becomes `media/movies`, `4K/TV` becomes `tv-4k`), renamed in place so hardlinks
  survive, with the Arrs' root folders, Plex's libraries and Seerr's root folders following
  them.
- **Your apps' own accounts.** autobrr's and qui's single account becomes box's own, so you
  sign in through the box's login rather than the password you had.

qBittorrent, Sonarr, Radarr, Lidarr, Bazarr, SABnzbd, Prowlarr, Plex, Seerr, Tautulli,
autobrr, qui, PeerBanHelper and Maintainerr are all covered. Anything else the source runs is
left alone and listed in the report.

:::note
Migrating from a Docker or bare-metal swizzin install is on the
[roadmap](/project/roadmap/).
:::
