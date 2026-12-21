---
title: Keeping it current
description: How box keeps your seedbox up to date, and how to check on it.
---

`box update` updates the seedbox to the newest release. Your values are left alone. It
updates the platform (Envoy Gateway, MetalLB, cert-manager) first, and ignores anything
box didn't install. `box apply` keeps the release you're on.

`box update --check` performs a dry run: it shows what an update would change, and
changes nothing.

## The update timer

On a server with systemd, bootstrap installs a timer that runs `box update`. Without
systemd, it prints a cron line for you to install.

The timer runs `/usr/local/bin/box`. If the first run is outside this path, bootstrap
moves the binary into place.

The timer can be managed by the following options in `/etc/s5n/box.yaml`:

| setting | default | what it does |
|---|---|---|
| `update.timer` | on | `off` stops the timer |
| `update.interval` | 1h | how often it checks |
| `update.playback-hold` | 24h | hold an update while someone is playing; `off` or `0s` disables |

## Playback holds

`box update` can wait while a video app is playing. The wait is capped by
`update.playback-hold` in `/etc/s5n/box.yaml`: 24 hours by default, and `off` or `0s`
turns holding off.

Before an update, box compares the rendered pod template of each enabled app that
declares playback, and asks only the apps whose pod template changes whether someone is
playing. A paused stream counts as playing, like any other. Torrent activity never holds
an update.

- If only the app's image changes, box moves the chart and the other apps, and keeps
  the playing app on its current image with a one-run overlay. Your values file is not
  changed.
- If anything else in the pod changes, such as its environment, probes, mounts,
  resources, pod labels or annotations, or an init image, box holds the whole release
  until nobody is playing that app or the deadline passes. Other apps do not move while
  the release is held.
- A pin in your values wins over the hold, so a pinned playing app holds the whole
  release instead.
- At the deadline box updates anyway, says so in a row, and clears the hold.
- If box cannot ask an app (a missing Secret key, a timeout or any probe error), it
  prints one warning and updates without a hold. Jellyfin's probe needs the
  `Authorization` header; a kubeconfig that authenticates with a bearer token cannot
  carry both it and the cluster's own header, so Jellyfin fails open there and a
  client-certificate kubeconfig (the default k0s admin one) is needed for Jellyfin
  playback holds.

A manual `box update` asks **Wait** or **Update now** when someone is playing among the
apps it would move. Wait applies nothing, records when the hold started if there was
none, and exits 0; the timer retries until the streams end or the deadline passes.
Update now applies the whole update including the playing app and clears the hold.
`--yes` proceeds like Update now, `--timer` never asks, and `--check` reports the
playing apps, the reason and the deadline without writing anything but the check time.

Plex needs the server token in `secrets.plexToken` in your values, stored as `plex-token`
in the release Secret. Without it Plex cannot be asked, so Plex fails open and is never
held. Emby signs in with `values.login` and the release Secret's `emby-user-password`.
Jellyfin signs in with its automation account and `jellyfin-box-password`.

## Rollbacks

If an app won't start on its new image, box reverts to the old one. It stays there until
a release ships a different image for it.

`box rollback <app>` does the same by hand. It tells you how old the copy is before it
changes anything. Pinned apps stay on their pin.

## Failed releases

If an update fails its checks, that release is held. The timer skips it until a newer
release is published.

`box update --retry` tries the held release again. If it passes, the hold is cleared. If
it fails, the release stays held.

If the failed release is already running, perform a manual rollback with
`box rollback <app>`. `box status` shows what is held.

## Pin an app

You can pin an app to a specific version or tag. This is likely desirable if your tracker
maintains an allowlist of acceptable clients and versions. `box pin <app> <ref>` adds the
pin to your values file and applies it. `box unpin <app>` removes it.

| ref | example | the app runs |
|---|---|---|
| a minor version | `box pin qbittorrent 5.3` | 5.3, with its patch releases and rebuilds |
| a version | `box pin qbittorrent 5.3.1` | 5.3.1, with its rebuilds |
| a tag | `box pin qbittorrent 5.3-lt2.1` | that tag |
| a digest | `box pin qbittorrent sha256:…` | that one image, frozen |

A version pin keeps your build: `5.3` on `lt2.1-10g` pins `5.3-lt2.1-10g`. `box pin`
refuses a tag or digest the registry doesn't have.

`box update` still updates a pinned app when its tag is rebuilt, and tells you the old
and new digest. When the release moves to a newer version than your pin, it warns you:
your tag only gets rebuilds while its publisher still builds that version.

`box status` marks pinned apps at the end of their row.

### Sonarr, Radarr, Lidarr and Prowlarr

These four track upstream, prereleases included. There is no stable-only setting. To stay
on a specific version, pin it:

```sh
sudo box pin sonarr <version>
```

:::caution
Don't pin a version older than the one running. The app upgrades its database when it
starts, and an older version may not read it!
:::

## Updating box

box updates itself, only from releases with signed checksums. To prevent box from
self-updating, use `--hold-box` or set `update.hold-box` in `/etc/s5n/box.yaml`.

A held box still updates the seedbox and its apps, up to the newest release it can
install. A release that needs a newer box is skipped until you let box update.

`box update --rollback-box` reverts to the previous box version.

## Status

`box status` shows the current status of s5n and if any issues need attention. It
doesn't query the registry or any app.

```
box 0.7.0 · tv.example.com · s5n 0.7.0
  ● 1 problem   guard on   last update 0.6.7 → 0.7.0 Nov 30 03:12 ok   next check ~04:12   held: radarr (rolled back from 6.3)
```

The first line is the versions and domain. The second is a summary. Below that:

- **apps:** every app, its image, how long it has been ready, and whether it is pinned or
  held. An app held while someone is playing says `held: update waiting for 1 stream` or
  `held: update waiting; pod changes beyond its image`, with the deadline when there is
  one. An app that isn't ready shows why.
- **wiring:** the last wiring run and what it changed.
- **storage:** how full the data and config paths are.

A problem is a failed release or update, an app that isn't ready, a failed wiring run, or
a path at 90% or more.

The exit codes of `box status` can be used to determine if box has encountered problems:

| exit code | meaning |
|---|---|
| 0 | no problems |
| 1 | at least one problem |
| 2 | couldn't read the box |

```sh
box status >/dev/null || echo "something needs a look"
```

## Logs

`box logs <app>` prints the app's last 100 lines. Use the name from `box status`. It
takes the following flags:

| flag | what it does |
|---|---|
| `--lines <n>` | print `n` lines |
| `--follow` | keep printing until Ctrl-C |
| `--previous` | print the run before the last restart |

## Notices

box can optionally be configured to send notices to a single webhook: updates,
rollbacks, failed updates, host guard changes, and apps that go down or come back. It takes
an ntfy topic or a chat webhook; Slack, Mattermost and Discord read its payload.
`box configure` asks for the address. Leave it empty for no notices.
