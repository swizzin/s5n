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

On a cluster box did not install, the first apply proves the cluster enforces
`NetworkPolicy` before any app starts: the apps behind the login answer any pod that
reaches them. That proof runs the release's own `s5n` image, so a chart older than box
cannot make it, and the apply stops with a row naming `--trust-network-policy`. Pass that
flag when you know the cluster enforces policy; box installs, says it proved nothing, and
the first chart whose image can run the proof makes it.

`box apply` also makes what an app needs on the host: one directory per instance under the
config path, owned by the box's uid and gid. Switching an app on in the values is enough;
box names the directory in the plan, makes it after you answer yes, and does it before
anything in the cluster changes. A directory from an older install that the box's ids do
not own is named in the plan too, and handed back to them the same way.

The two paths themselves are settled once, at install: each one backs a volume that box
does not change in place. A re-run shows them without asking, and a different `--data-path`
or `--config-path` is refused. Moving one is manual: stop the apps, move the files, edit the
grant, remove the claim and its volume, then `box apply`. The five steps, with the commands,
are in [box's architecture notes](https://github.com/swizzin/s5n/blob/main/docs/box.md)
under "Storage".

A grant can carry more than the data root: `storage.mounts.<name>.path` is one host
directory root granted, served at `/data/<name>` in every app, so a second disk stays where
it is. `box configure --mount <name>=<dir>` grants one and `--mount <name>=` drops it; the
next apply deletes a dropped mount's claim and volume and leaves its files where they are.

## A release that failed

`box apply` reads the two files and tries the failing change again, so fix what it names
first. A release with no revision running — a first install that failed, or a `helm rollback`
that failed — is refused, and the row prints the one command that clears it. `helm uninstall`
keeps your data and config, and the next apply installs onto them. When a revision did run,
the row names a `helm rollback` with `--server-side=false`: box owns the fields it applies,
and Helm's server-side rollback would conflict with them.

## App settings

Each app's own settings, such as qBittorrent's build or a second Sonarr for 4K, are on
[its page](/apps/).

## Themes

box draws its dialogs, and the sign-in page, in one of seven themes, s5n's mint by
default. The `theme` key in your values picks it.
