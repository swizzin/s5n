---
title: Roadmap
description: What comes next for s5n, roughly in order.
---

None of these are built yet. Roughly in order:

- `box doctor`, and the slow probes behind `box status`
- `install` and `remove` per app
- App logs and a restart: `box logs`, `box restart`
- Moving one app at a time: `box update <app>`
- Backup and restore, on the same snapshot a migration writes
- More users on one server (`adduser`)
- Changing and removing a user: `box chpasswd`, `box deluser`
- `box migrate` from a Docker or a bare-metal swizzin install
- `box uninstall`

[`PLAN.md`](https://github.com/swizzin/s5n/blob/main/PLAN.md) holds the plan, and
[`docs/box.md`](https://github.com/swizzin/s5n/blob/main/docs/box.md) describes how box
behaves, with each part marked decided, proposed or planned.
