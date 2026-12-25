---
title: Coming from swizzin
description: Move a single-user swizzin server onto s5n, keeping your apps' settings, torrents and library.
---

`box migrate` moves a swizzin server onto s5n, on the same server. Your apps keep their
settings, your torrents keep seeding from the same files, and your library stays hardlinked.

:::caution
This is new. Back up anything you can't replace before you start, and expect your apps to
be down for the whole move.
:::

## Before you start

You need:

- A single swizzin user. box can't migrate a server with several users yet.
- A domain name pointing at the server, and a wildcard for the names under it
  (`example.com` and `*.example.com`).
- Room for a second copy of your apps' settings. Plex and Jellyfin metadata is usually the
  biggest part.
- Nothing else that needs nginx. s5n takes over ports 80 and 443, so any other site on the
  server will go offline.

The migration will have the best chance of success if you are well organized. Before you
start, we recommend:

- keeping downloads in one folder and media in another
- pointing your apps at real folders, not symlinks
- removing library folders and torrents whose files are gone

:::note[Two commands called box]
swizzin has its own `box` command. Once you install s5n's, `sudo box` runs s5n's. swizzin's
is still there as `sudo /usr/local/bin/swizzin/box`.
:::

## What moves

**Downloads and media.** box looks up the folders your apps use and moves them out of your
home. If your home is on its own disk, they go to `s5n/<user>` on that disk. If it isn't,
they go to `/srv/s5n/<user>`. For example:

| Before | After |
| --- | --- |
| `/home/alice/torrents` | `/home/s5n/alice/data/downloads` |
| `/home/alice/Media/TV` | `/home/s5n/alice/data/media/tv` |

Folders are renamed, not copied, so it takes seconds and keeps every hardlink. box adds a link at `~/data`, so you can still reach your files from your home.
Once your apps are on, it adds one at `~/config` for their settings too. If you already have a
`~/config`, box will leave it alone.

If you have more than one downloads folder, each keeps its name: `~/torrents` and `~/rwatch`
become `downloads/torrents` and `downloads/rwatch`. The same goes for media folders.

**Settings.** These are copied, and the copy is changed to use the new folders. swizzin's
own files aren't changed. If there isn't room for Plex's or Jellyfin's artwork, box will say
so, and the app will build it again.

s5n decides a few settings itself, so these will change:

- New downloads go to `/data/downloads`, with a folder for each category, such as
  `/data/downloads/tv`. Your current torrents stay where the move puts them.
- Sonarr and Radarr are connected to every download client you have on s5n.
- Indexers that use your Jackett, NZBHydra2 or Prowlarr will use the ones on s5n. If you set
  one up with your domain or IP address instead of `localhost`, box might not move it. The
  report lists the ones to change by hand.
- Each torrent client gets a new port for peers. If your server is behind a router or a
  firewall, [open the new ones](/guides/firewall/).
- Netronome keeps your results and schedules, but the settings in its `config.toml` go back
  to the defaults.
- Apps run the versions s5n ships. The report shows yours and s5n's for each app.
- Navidrome keeps the settings in `navidrome.toml`, except folders, addresses, certificates and
  login headers, which s5n sets. Its backups will go to `/config/backups`.

**These apps:**

- **Torrents:** qBittorrent, Transmission, Deluge, rTorrent with ruTorrent, Flood, qui
- **Usenet:** SABnzbd, NZBGet
- **Indexers:** Prowlarr, Jackett, NZBHydra2
- **Automation:** Sonarr, Radarr, Lidarr, Bazarr, autobrr
- **Media:** Plex, Jellyfin, Emby, Navidrome, Tautulli, jfa-go, Calibre-Web
- **Other:** Syncthing, Netronome

## What doesn't move

- **Any other swizzin app.** The report lists each one, and box doesn't change it. FTP will keep
  working, but anything you open through swizzin's web page won't, because nginx will be off.
  box will ask you to stop the ones that write to your downloads or library, such as Medusa,
  because those folders will have moved.
- **FileBrowser.** swizzin's version stores its settings in a way s5n's can't read. You can
  turn on s5n's FileBrowser afterwards.
- **Your swizzin password.** box asks for a new login, and it covers your apps. Plex,
  Jellyfin, Emby, Navidrome and Calibre-Web keep the accounts they have, so music apps that use
  Navidrome keep working with the same password.
- **Calibre-Web's `admin` account.** If no account has your box login's name, box will rename
  `admin` to it and keep the password. In your e-reader, change `/calibreweb` in the address to
  `/calibre-web` and sign in with the new name. If the password is still Calibre-Web's default,
  box will set a new one and print it after the move. If you miss it, open Calibre-Web in your
  browser and set your own on your account page.
- **NZBGet's queue.** Its settings, scripts and finished downloads move. Let the queue finish
  first.
- **SABnzbd's queue.** Its settings and finished downloads move. Let the queue finish first. The
  report says how many downloads are unfinished.
- **jfa-go with Emby.** s5n can only set up jfa-go with Jellyfin for now. If yours uses Emby,
  remove it in swizzin first.
- **Your home folder and SSH access.** Both stay as they are.
- **Folders outside your home, such as a second disk.** The files stay where they are. box adds
  the folder as an [extra mount](/guides/configure/#extra-mounts), and your apps will see it at
  `/data/<name>`. The report shows each one.

## 1. See what will happen

[Install box](/start/install/), but stop before `box bootstrap`. Then run:

```bash
sudo box migrate discover
```

box reads your swizzin server and writes a report. Nothing is stopped or moved. Check that:

- every app you care about is listed
- the folders it will move are the right ones

box will stop here if it finds something it can't move safely. The usual reasons are:

| box finds | What to do |
| --- | --- |
| `~/data` already exists | Rename it. box needs that name for its link. |
| One folder in your home holds both downloads and media | Move one of them to its own folder, and update the app that uses it. |
| Downloads or media in a hidden folder, such as `~/.downloads` | Move them to a normal folder, and update the app that uses it. |
| A downloads or media folder that is a link | Point the app at the real folder instead. If that's outside your home, it will stay where it is. |
| A second disk mounted inside your home, such as `~/disk2` | Mount it somewhere else, such as `/mnt/disk2`, and update the apps that use it. box will add it as an [extra mount](/guides/configure/#extra-mounts), and its files will stay on that disk. |
| An app that uses your whole home as a folder | Point it at a folder inside your home. |
| More than one login on the server, and an app box can't match to one | Run the `swizdb set` command box prints, with your swizzin user. |
| Your folders and the new ones are on different disks | Move the folder onto the disk box named. box won't copy it, because that would break your hardlinks. |
| An app set to a folder in your home that box won't move | Point it at a folder you use for downloads or media, or remove it from the app. |
| Bazarr's old `config.ini` | Update Bazarr in swizzin and open it once. |

Run `discover` again after each change.

box will also tell you if one of your apps is newer than s5n's. An older version may not be
able to read that app's database, so `cutover` won't start. Wait for an s5n release with your
version, or add `--yolo` to the `cutover` command to move anyway.

If an app can't start after the move, box will turn it off and finish moving the rest. It will tell
you which app is off and why, with the app's last log lines and the command that turns it back
on. The app's settings are kept. `box status` lists the app as off, and `box logs <app>` prints the
log lines again.
An app that needs one that can't start will also be turned off, such as Tautulli without Plex.

:::caution
box only checks the files and folders your apps have stored, not every file you have. A symlink
to a full path, such as `/home/alice/torrents/…`, will stop working after the move. If your
library is made of symlinks, replace them with hardlinks first.
:::

## 2. Stop swizzin

```bash
sudo box migrate cutover
```

While swizzin is running, box won't move anything. It will print the commands that stop nginx
and your apps. Run them yourself.

## 3. Move

Run the same command again:

```bash
sudo box migrate cutover
```

box will save a final snapshot in `/var/lib/s5n/migrate/` and show you the plan. Once you
agree, it will ask for your domain and a login. Then it will:

1. install s5n
2. copy each app's settings
3. move your folders
4. turn the apps on

If it stops partway, fix what it names and run `sudo box migrate apply` to carry on. If the
server restarted in between, swizzin will be running again, and box will ask you to stop it
first.

## 4. Keep swizzin off

Your old apps are stopped, but they'll start again at the next reboot. box will print the
command that turns them off for good. It looks like this, with your own services:

```bash
sudo systemctl disable nginx.service qbittorrent@alice.service sonarr.service
```

:::caution
Don't skip this. After a reboot, your old torrent client would start beside the new one,
with the same torrents and none of the files.
:::

## 5. Check your apps

Sign in at your domain. Check that your torrents are seeding and that Sonarr and Radarr can
see your library. Then run:

```bash
sudo box status
```

If you use Jellyfin with jfa-go or Bazarr, [give box an account in
Jellyfin](/apps/jellyfin/#an-account-for-box).

Leave swizzin's files in place until you're happy with everything.

## Going back

You can go back until your new apps are turned on. Use the final snapshot from step 3:

```bash
sudo box migrate apply --rollback /var/lib/s5n/migrate/<snapshot>
```

box will put your folders back where they were, and remove the `~/data` link and the settings it
copied. It will then print the commands that turn s5n off and restart the server. swizzin will
start by itself after the restart.

To try again, run `sudo box migrate cutover`. If s5n is turned off, box will print the command that
turns it on.

Once an app on the new box is on, rollback will refuse, because that app may have written
new data.
