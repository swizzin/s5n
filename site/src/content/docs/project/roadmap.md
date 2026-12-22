---
title: Roadmap
description: What comes next for s5n, in order.
---

In order. The first step is under way and the second is built.

1. **Parity with swizzin.** swizzin's main packages, including the torrent clients that
   need an image or a port of their own (Deluge, rTorrent with ruTorrent). Every app
   arrives with its `box migrate` support. Most are in already. The [app list](/apps/)
   shows which.
2. **A front door.** A page at the box's address, behind the login, listing its apps.
   It only shows status when an app is down. Built.
3. **More `box migrate` sources.** A Docker install is next. Single-user swizzin servers already
   work.
4. **1.0.**
5. **More than one person on a server.** `box adduser`, `box chpasswd`, `box deluser`.

Commands still to come, alongside the steps above:

- `box doctor`, and the slow probes behind `box status`
- `box restart`
- `box update <app>`: one app at a time
- Backup and restore, on the same snapshot a migration writes
- `box uninstall`

[`docs/architecture.md`](https://github.com/swizzin/s5n/blob/main/docs/architecture.md)
holds the architecture, and
[`docs/box.md`](https://github.com/swizzin/s5n/blob/main/docs/box.md) describes how box
behaves, with each part marked decided, proposed, open or planned.
