---
title: Changing things
description: The two files box keeps for each seedbox, and how to change them.
---

box keeps two files per seedbox:

- **The grant,** `/etc/s5n/seedboxes/<login>.yaml`. Root owns it. It holds what a seedbox is
  allowed:
  - its namespace, uid and gid
  - host paths and ports
  - the domain and the login's name
  - which apps and instances the box may run

  These are the immutable aspects of a user and will help lock down the applications users
  are allowed to install in future releases.
- **Your values,** `~/.config/s5n/values.yaml`. Everything else about the apps and how
  they're set up, including which allowed apps are switched on.
  - For example: an image pinned to a version, or another build of an app.

`<login>` is the login name you chose, and `~` is the home of the user who owns your files.
If that user has no Linux account, box makes a home beside your data. For data in
`/srv/alice/data`, it is `/srv/alice/home-alice`.

Older installs have these files at `/etc/s5n/seedboxes/root.yaml` and
`~/.config/box/values.yaml`. The next `box update` will move both.

Edit the values file by hand, then run `box apply`. box shows the diff and asks before
changing anything. Running `box configure` again asks the same questions, with your current
answers filled in. Refer to the [values reference](/reference/values/) for more information.

To go back to the defaults, empty the values file. If you delete it, box stops and asks you to
restore it, because it may be on a disk that isn't mounted.

`box apply` also creates a config directory for each app instance, owned by the box's uid
and gid. You don't need to create them yourself. The plan shows each directory before it is
created. If a directory from an older install has the wrong owner, the plan shows that too,
and box fixes the ownership when you answer yes.

## Network policy on your own cluster

If box didn't install your cluster, the first apply checks that the cluster enforces
`NetworkPolicy` before any app starts. Without it, apps behind the login can be reached by
any pod.

The check runs from the chart's own image, so a chart older than box can't run it. In that
case the apply stops and names `--trust-network-policy`. Pass it only if you know your
cluster enforces network policy. box installs without checking, and the first chart that
can run the check will run it.

## AppArmor

`box configure` also checks whether the host enforces AppArmor and has its parser,
`/sbin/apparmor_parser`. If both are there, every pod runs under the runtime's default
profile. If not, no profile is named, because kubelet or containerd refuses a pod that
names one.

If you install the `apparmor` package later, restart the server, then run `sudo box update`.
The cluster only looks for the parser when it starts.

## Storage paths

The data and config paths are set once, at install. A re-run shows them without asking,
and a different `--data-path` or `--config-path` is refused.

Moving a path is manual:

1. Stop the apps.
2. Move the files.
3. Edit the grant.
4. Remove the claim and its volume.
5. Run `box apply`.

The commands for each step are in
[box's architecture notes](https://github.com/swizzin/s5n/blob/main/docs/box.md) under
"Storage".

## Extra mounts

You can grant more host directories than the data path, for example a second disk.
Each mount is served at `/data/<name>` in every app, and its files stay where they are.

| command | what it does |
|---|---|
| `box configure --mount <name>=<dir>` | grants `<dir>` as `/data/<name>` |
| `box configure --mount <name>=` | drops the mount |

You can also mount a disk in a folder inside your data path yourself. Your apps will see it
without a restart. Hardlinks don't work between two disks, so keep each download on the same
disk as its library.

When a mount is dropped, the next apply deletes its claim and volume. The files are left
alone.

## A release that failed

`box apply` retries the failed change, so fix the problem it names first.

If the first install failed, apply can't retry it. Run `sudo box bootstrap` again. It will
ask first, then remove what the failed install left and install again. Your downloads, media
and app settings are kept.

If a revision did run, apply prints a `helm rollback` command with `--server-side=false`.
box owns the fields it applies, and Helm's server-side rollback would conflict with them.

## App settings

Each app's own settings, such as qBittorrent's build or a second Sonarr for 4K, are on
[its page](/apps/).

## Themes

The `theme` key in your values sets the theme for box's dialogs and the sign-in page.
The default is `s5n`. The others are `minimal`, `swizzin`, `catppuccin`, `solarized`,
`gruvbox`, `nord` and `dracula`.
