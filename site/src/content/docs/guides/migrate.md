---
title: Coming from another install
description: Move a seedbox you already run on Kubernetes or a single-user classic swizzin host onto s5n, keeping its apps' settings, torrents and media servers.
---

`box migrate` takes a seedbox you already run on Kubernetes (your own manifests or another
chart) and imports your apps into box's management, in one guided run. Key settings and
connections are rewritten to match box's setup.

Your library moves into box's layout, and every app follows it. The downloads and media
directories take box's names, and each library directory inside media is renamed to the
category box uses for it. For example:

```text
library/Downloads -> library/downloads
library/Media -> library/media
library/media/Movies -> library/media/movies
library/media/4K/TV -> library/media/tv-4k
```

Data is only moved within the existing media mount, so every hardlink survives. Downloads
are never moved beyond a top-level directory rename.

## 1. Read the source cluster

```bash
sudo box migrate discover
```

`--source swizzin` reads a classic swizzin host instead of a cluster. Without `--source`, box detects swizzin and Kubernetes and refuses if both are present; pass `--source swizzin` or `--source kubernetes` to pick one. Only single-user boxes are supported. A box with more than one swizzin user is refused. Cutover proves nginx and the swizzin units are stopped before it writes the final snapshot, and apply moves the data trees into box's layout.

This reads the cluster, or manifests you saved from it (`--from-dir`), and writes a
migration snapshot: every supported app it found, the paths and addresses they use, and
what it would change. Where it can only guess (for example, an address that belonged to a
pod, or a library directory two apps saw differently), it proposes a value, says why, and
asks you to confirm.

If the source runs no download client, box can't tell where your data lives. It asks for
the directory your downloads and library are under, and suggests the parent your library
mounts share. Pass `--data-path` to answer it unattended.

Nothing is stopped at this stage, and only the snapshot is written.

## 2. Prepare for the cutover

Cutover is typically a two-step process. The first run is usually on a cluster that's
still running. If the apps are still running, cutover provides the commands to stop them:

```bash
sudo box migrate cutover
```

box prints a personalized command to stop the apps on the source platform it found. For
safety reasons, it will not take this step for you.

The final snapshot holds each app's settings. Plex's and Jellyfin's metadata, artwork and
previews stay where they are, and the install copies them straight from there, so tens of
gigabytes never pass through the snapshot.

If you will apply the snapshot on another machine, take it with `--export`. This puts
everything in the snapshot, the media servers' metadata included:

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

Passing `--replace-cluster` at this step tells the migration that k0s will become a managed
installation. Cutover provides its best guess at the commands you need to run to put the
server into the expected state (for example `k0s reset`).

You may need to restart your server to fully reset any lingering firewall rules that were
previously managed by Kubernetes.

Once the server is free of Kubernetes, apply the migration snapshot:

```bash
sudo box migrate apply
```

s5n will walk you through any remaining questions (user, domain, password, etc), then
bootstrap itself from the snapshot. The apply command takes a snapshot by filename. If no
filename is supplied, it uses the most recent snapshot in `/var/lib/s5n/migrate/`.

You can use this method to migrate your configuration to a new host, but you'll need to
move the data path yourself. Take the snapshot with `--export` so it carries Plex's and
Jellyfin's metadata. Without it, the new host builds the artwork, thumbnails and previews
again.

### Keep

Once the apps are down, run the command again:

```bash
# Plan to leave your cluster self-managed
sudo box migrate cutover
```

This takes the final snapshot with your apps stopped and consistent. It refuses if
anything it plans to move is still running. The existing cluster still has to pass the
same pre-flight checks (for example: ports 80/443 free, and no auto-updaters like Flux or
Keel watching box's namespaces).

If everything passes, the migration is applied.

If a migration fails before the new apps are switched on, move the data back with `--rollback`:

```bash
sudo box migrate apply --rollback ./migrate-final.tar.gz
```

This renames the migrated data back in reverse order, removes the `~/data` link and empty directories the migration made, and prints how to restart the source. It refuses once a new-box app is switched on or new data exists.

## Try it first

```bash
box migrate discover --rehearsal
```

This adds a copy of the source's settings to the snapshot, and gives you the opportunity
to test the snapshot on a throwaway host. Media servers bring only their settings and
databases, and build their artwork again on the rehearsal box.

A rehearsal is locked down: it cannot reach the internet, and torrents start stopped,
because a rehearsal is intended to be run without your data files.

This is a trial to watch the migration work and understand how s5n's opinions will merge
with your own. A rehearsal box is completely disposable. The real run starts from a final
snapshot on a clean host.

## What a migration keeps

- **Every app's settings and connections.** API keys stay as they are. The apps find each
  other at box's addresses (an Arr's download clients, Prowlarr's apps, Seerr's servers).
  Clients the source already had are taken over, not duplicated.
- **Plex's state and libraries.** Preferences, libraries and watch history come across,
  along with the metadata, artwork and thumbnails it spent hours building.
- **Jellyfin's state and libraries.** Settings, users, libraries, playlists, collections and
  plugins come across. Metadata, trickplay and artwork come across if there is room.
- **Emby's config directory, whole,** caches and artwork included. A migrated Emby serves
  the libraries the plan moved to the accounts the source had.
- **Your torrents, where they are.** qBittorrent, Transmission, Deluge and rTorrent keep
  their torrents (qBittorrent its categories too), with each torrent's save path moved to
  `/data/downloads`. Downloads aren't moved, so seeding carries on from the same files and
  every import is still a hardlink.
- **Your library, in box's layout.** Library directories inside media are renamed in
  place (`Movies` becomes `movies`, `4K/TV` becomes `tv-4k`), so hardlinks survive. The Arrs' root
  folders, Plex's libraries and Seerr's root folders follow them.
- **Your apps' accounts.** autobrr's and qui's account is replaced by box's login.
  Jellyfin and Emby keep their accounts, so you sign in with the passwords you already
  used.

A snapshot never includes caches, logs or other files a media server rebuilds or
downloads again. If there isn't room (or you pass `--minimal`), Plex and Jellyfin carry
only the state that can't be rebuilt, and build the rest again. Emby's config directory is
always carried whole.

These apps are covered:

- **Torrent clients and their tools:** qBittorrent, Transmission, Deluge, rTorrent with
  ruTorrent, Flood, qui, PeerBanHelper
- **Usenet clients:** SABnzbd, NZBGet
- **Indexers:** Prowlarr, Jackett, NZBHydra2
- **Automation:** Sonarr, Radarr, Lidarr, Bazarr, autobrr
- **Media servers:** Plex, Jellyfin, Emby, Navidrome
- **Around the media servers:** Seerr, Tautulli, Maintainerr, jfa-go
- **Everything else:** FileBrowser Quantum, Syncthing, Netronome, Calibre-Web

Syncthing keeps its device ID, so its peers don't need to pair again. Netronome keeps its
account, its results, and its schedules and saved servers.

Anything else the source runs is left alone and listed in the report.

:::note
Migrating from a Docker install (such as Saltbox) is on the [roadmap](/project/roadmap/).
:::
