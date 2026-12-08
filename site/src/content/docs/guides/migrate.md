---
title: Coming from another install
description: Move a seedbox you already run on Kubernetes onto s5n, keeping its settings, torrents and Plex.
---

`box migrate` takes a seedbox you already run on Kubernetes (your own manifests or another
chart) and imports your applications into box's management, in one guided run. Key settings
and connections are rewritten to box's goal state.

The library moves into box's layout with every app following it; top level directories will be moved
to support the wiring strategy. For example:

```text
library/Downloads -> library/downloads
library/media/4K/TV -> library/media/tv-4k
```

Data is only moved within the existing mount points for the media mount, so every hardlink survives.
Downloads themselves are never moved beyond a top level directory rename.

## 1. Read the source cluster

```bash
sudo box migrate discover
```

Read the cluster, or the manifests you saved from it (`--from-dir`), and write a migration snapshot:
every supported app it found, the paths and addresses they use, and what it would change. Where it
can only guess (an address that was a pod's, a library directory two apps saw differently) it proposes
a value, says why, and asks how to resolve.

Where a source runs no download client, nothing in it names the data root, so box asks for the
directory its downloads and its library are under and offers the parent its library mounts share;
`--data-path` answers the same question unattended.

Nothing is stopped at this stage, and only the snapshot is written.

## 2. Prepare for the cut over

Cutover is typically a two-step process. The cutover command is typically first run on a cluster that's still
runnning. If the apps are still running, cutover provides the commands to get the cluster into goal state 
(applications stopped):

```bash
sudo box migrate cutover
```

box prints a personalized command to stop the applications on the source platform it found. For safety reasons,
it will not take this step for you. 

A cutover runs on the machine it reads from, so the final snapshot carries each app's
settings and leaves Plex's metadata, artwork and previews where they are: the run that
installs the box copies them from that directory, and never writes tens of gigabytes into a
snapshot and back out of it. If you will apply the snapshot on another machine, take it with
`--export`, which carries everything instead:

```bash
sudo box migrate cutover --export
```

## 3. Install

The migration process branches here:

1. Replace the cluster with box-managed k0s
2. Keep the existing cluster

### Replace

```bash
# Plan to replace the cluster with a box-managed k0s
sudo box migrate cutover --replace-cluster
```

Passing `--replace-cluster` at this step informs the migration process that k0s will become a managed installation.
The cutover process will provide its best guess at the commands you need to run to put the
server into the expected state (for example `k0s reset`).

You may need to restart your server to fully reset any lingering firewall rules that were previously managed
by Kubernetes.

Once the server is free of Kubernetes, apply the migration snapshot:

```bash
sudo box migrate apply
```

s5n will walk you through any remaining questions (user, domain, password, etc), then bootstrap itself
from the configuration snapshot. The apply command takes a snapshot by filename -- if no filename is
supplied, it uses the most recent snapshot in `/var/lib/s5n/migrate/`.

You can use this method to migrate your configuration to a new host, but you'll need to migrate the
data path yourself, and a snapshot that will be applied on another machine has to carry
Plex's metadata: take it with `--export`. Without it the snapshot holds the state alone, and
the host that applies it builds the artwork, thumbnails and previews again.

### Keep

Once the apps are down run the command again:

```bash
# Plan to leave your cluster self-managed
sudo box migrate cutover
```

This takes the final snapshot with your applications in a stopped and consistent state and
refuses if anything it plans to move is still running. The existing cluster still has to pass
the same pre-flight checks (for example: port 80/443 free, no auto-updates like flux or keel
watching box namespaces).

If everything passes, the changes are applied and the migration is finalized and applied.

## Try it first

```bash
box migrate discover --rehearsal
```
This adds a copy of the source's settings to the snapshot, and gives you the opportunity
to test the snapshot on a throwaway host. Media servers bring their settings and
databases only, and build their artwork again on the rehearsal box. A rehearsal is locked down: the rehearsal
cannot reach the internet, torrents start stopped because the rehearsal is intended to be
run without your data files.

This is a trial to watch the migration work and understand how s5n's opinions will merge
with your own. A rehearsal box is completely disposable. The real run starts from a final
snapshot on a clean host.

## What a migration keeps

- **Every app's settings and connections.** API keys stay as they are, and the apps find
  each other at the box's addresses (an Arr's download clients, Prowlarr's applications,
  Seerr's servers), with the clients the source already had taken over rather than
  duplicated.
- **Your media servers' own state, and the libraries they built.** Plex's preferences,
  libraries and watch history come across, and so do the metadata, artwork, chapter
  thumbnails and preview thumbnails it spent hours building. Jellyfin's settings, users,
  libraries, playlists, collections and plugins come across the same way, with its
  metadata, trickplay and artwork carried whenever there is room. A snapshot always leaves
  behind the caches, logs and other files the server rebuilds or downloads again. On a disk
  without the room (`--minimal`, or a snapshot that will not fit beside the config) it
  carries only the state which cannot be rebuilt and the server builds the rest again.
  Emby is the exception for now: its config directory travels whole, caches and artwork
  included, so `--minimal` does not apply to it. Its settings, users and libraries are in
  `data/library.db` and `data/users.db`, and a migrated one serves the libraries the plan
  moved to the accounts the source had.
- **Your torrents, where they are.** qBittorrent's torrents and the categories they are in
  are kept, and a Transmission source's resume store travels too, with every torrent's
  destination moved onto `/data/downloads`. Downloads are not moved, so seeding carries on
  from the same files and every import is still a hardlink.
- **Your library, in box's layout.** The source's library directories become box's own
  (`Movies` becomes `media/movies`, `4K/TV` becomes `tv-4k`), renamed in place so hardlinks
  survive, with the Arrs' root folders, Plex's libraries and Seerr's root folders following
  them.
- **Your apps' own accounts.** autobrr's and qui's single account becomes box's own, so you
  sign in through the box's login rather than the password you had. Jellyfin and Emby keep
  the accounts they had, so you sign in to those with the password you already used.

qBittorrent, Transmission, Flood, Sonarr, Radarr, Lidarr, Bazarr, SABnzbd, NZBGet,
Prowlarr, Jackett, NZBHydra2, Plex, Jellyfin, Emby, Navidrome, Seerr, Tautulli, autobrr, qui,
PeerBanHelper, Maintainerr, FileBrowser Quantum, Syncthing, Netronome and Calibre-Web are
all covered. Syncthing keeps its device ID, so its peers need no new pairing. Netronome
keeps its account, its results and the schedules and saved servers it measured with.
Anything else the source runs is left alone and listed in the report.

:::note
Migrating from a Docker (i.e. saltbox) or bare-metal swizzin install is on the
[roadmap](/project/roadmap/).
:::
