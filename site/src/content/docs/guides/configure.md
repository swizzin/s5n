---
title: Changing things
description: The two files box keeps, and how a change reaches the seedbox.
---

box keeps two files per seedbox:

- **The grant,** `/etc/s5n/seedboxes/root.yaml`. Root owns it. It holds what a seedbox is
  allowed: its namespace, uid and gid, host paths, ports, domain, the login's name, and
  which apps are switched on. These are the immutable aspects of a user and will help
  lock down the applications users are allowed to install in future releases.
- **Your values,** `~/.config/box/values.yaml`. Everything else about the apps and how
  they're set up.
  - For example: an image pinned to a version, or another build of an app.

Edit the values file by hand, then run `box apply`. box shows the diff and asks before
changing anything. Running `box configure` again asks the same questions, with your current
answers filled in. Refer to the [values reference](/reference/values/) for more information.

`box apply` also makes what an app needs on the host: one directory per instance under the
config path, owned by the box's uid and gid. Switching an app on in the values is enough;
box names the directory in the plan, makes it after you answer yes, and does it before
anything in the cluster changes. A directory from an older install that the box's ids do
not own is named in the plan too, and handed back to them the same way.

## App settings

Each app's own settings, such as qBittorrent's build or a second Sonarr for 4K, are on
[its page](/apps/).

## Themes

box draws its dialogs, and the sign-in page, in one of seven themes, s5n's mint by
default. The `theme` key in your values picks it.
