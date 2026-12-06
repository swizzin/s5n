---
title: Roadmap
description: What comes next for s5n, in order.
---

In order. Nothing here is built yet.

1. **Parity with swizzin.** swizzin's main packages, including the torrent clients that
   need an image or a port of their own (Deluge, rTorrent with ruTorrent). Every app
   arrives with its `box migrate` support.
2. **A front door.** A page at the box's address, behind the login, listing its apps.
3. **More `box migrate` sources.** A bare-metal swizzin install, then a Docker one.
4. **1.0.**
5. **More than one person on a server.** `box adduser`, `box chpasswd`, `box deluser`.

Commands still to come, alongside the steps above:

- `box doctor`, and the slow probes behind `box status`
- `box install` and `box remove` per app
- `box restart`
- `box update <app>`: one app at a time
- Backup and restore, on the same snapshot a migration writes
- `box uninstall`

[`docs/architecture.md`](https://github.com/swizzin/s5n/blob/main/docs/architecture.md)
holds the architecture, and
[`docs/box.md`](https://github.com/swizzin/s5n/blob/main/docs/box.md) describes how box
behaves, with each part marked decided, proposed or planned.
