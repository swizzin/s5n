<h1>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/s5n-dark.svg">
    <img alt="s5n" src="docs/brand/s5n-light.svg" width="240">
  </picture>
</h1>

[swizzin](https://github.com/swizzin/swizzin) re-imagined for a modern era, powered by Kubernetes. A free, self-hosted seedbox environment, installed and managed by `box`. Apps wired for minimal config, hardlink-friendly, and locked down by default. Your media server isn't a pet -- stop treating it like one.

You don't need to know Kubernetes. `box`, your familiar friend since 2017, finds or installs the
cluster, asks you a few questions, and runs the stack. s5n is built on Kubernetes to address
swizzin's pain points:

- **Updates are tested before you get them.** If an app won't start on its new version, box will put
  the old one back.
- **You choose the Linux distribution.**
- **Apps are isolated** from unrelated apps.
- **Upgrading _all the things_ is one command,** and box does it for you by default.

> [!NOTE]
> s5n isn't 1.0 yet, so file locations and settings can still change. `box update` will handle
> that for you, and the release notes will tell you if you need to do anything. For now, s5n
> supports one user per server (see the [roadmap](https://s5n.swizzin.ltd/project/roadmap/)).

**Documentation: https://s5n.swizzin.ltd**

## Coming from swizzin

`box migrate` can move a single-user swizzin server to s5n. It keeps your apps' settings, your
torrents and your library. Follow [the guide](https://s5n.swizzin.ltd/guides/migrate-swizzin/)
instead of the steps below.

## Install

You need a Linux server (amd64 or arm64) you're root on, and a DNS name pointing at it.

```sh
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fLO "https://github.com/swizzin/s5n/releases/latest/download/box-linux-${arch}"
curl -fLO https://github.com/swizzin/s5n/releases/latest/download/sha256sums.txt
sha256sum --ignore-missing -c sha256sums.txt
sudo install -m 0755 "box-linux-${arch}" /usr/local/bin/box
sudo box bootstrap
```

What bootstrap does, the apps it can install, keeping a box current, migrating an existing
install and using the chart without box are all on [the site](https://s5n.swizzin.ltd).

## Development

```sh
hack/e2e-kind.sh   # the chart: build, install everything on kind, assert, tear down
hack/e2e-box.sh    # the same stack through box, one scenario at a time: fresh, update,
                   # upgrade, migrate and more (the script's usage lists them)
```

`AGENTS.md` is the working brief: the layout of the repo, the rules every change follows,
and what CI checks. `docs/architecture.md` holds the architecture, and `docs/box.md` describes how box behaves.
The site is in `site/`; [Development](https://s5n.swizzin.ltd/project/development/) has the
rest.

## AI disclosure

s5n is built with the assistance of Anthropic's Claude and DeepSeek. The maintainer directs
the design, reviews the work, and is responsible for every commit. `AGENTS.md` is the brief
those assistants work from.

## Licence

GPL-3.0, like swizzin. See `LICENSE`.
