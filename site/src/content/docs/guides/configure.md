---
title: Changing things
description: The two files box keeps, and how a change reaches the seedbox.
---

box keeps two files per seedbox:

- **The grant,** `/etc/s5n/seedboxes/root.yaml`. Root owns it. It holds what a seedbox is
  allowed: its namespace, uid and gid, host paths, ports, domain, the login's name, and
  which apps are switched on.
- **Your values,** `~/.config/box/values.yaml`. Everything else about the apps and how
  they're set up.

Edit the values file by hand, then run `box apply`. box shows the diff and asks before
changing anything. Running `box init` again asks the same questions, with your current
answers filled in. Every key is in the [values reference](/reference/values/).

## qBittorrent builds

qBittorrent's build is a values edit too: `apps.qbittorrent.image.variant` picks one of
swizzin's own:

| Variant | Build |
| --- | --- |
| `lt1.2`, `lt2.1` | libtorrent 1.2 or 2.1 |
| `lt1.2-10g`, `lt2.1-10g` | the same, with larger peer buffers for a 10 Gbit link |
| `lt1.2-10g-znver3`, `lt2.1-10g-znver3` | the 10 Gbit builds for AMD Zen 3 (amd64 only) |

`box apply` moves it.

## Themes

box draws its dialogs, and the sign-in page, in one of seven themes, s5n's mint by
default. The `theme` key in your values picks it.
