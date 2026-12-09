<h1>
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/s5n-dark.svg">
    <img alt="s5n" src="docs/brand/s5n-light.svg" width="240">
  </picture>
</h1>

[swizzin](https://github.com/swizzin/swizzin) re-imagined for a modern era, powered by Kubernetes. A free, self-hosted seedbox environment, installed and managed by `box`. Applications wired for minimal config, hardlink-friendly, and locked down by default. Your media server isn't a pet -- stop treating it like one.

You never type `kubectl`. `box`, your familiar friend since 2017, finds or installs the cluster, asks
you a few questions, and runs the stack. s5n is built on Kubernetes to address current
limitations and pain points of swizzin: continuous updates tested and deployed with CI/CD, the freedom to choose
your Linux distribution of choice, applications managed by charts, meaningful application
isolation, ease of upgrading _all the things_ and a way back when something breaks.

> [!WARNING]
> s5n is in early PoC stages. While v0.8.0 is currently public, it's not quite ready for public consumption.
> The commands `adduser`, `chpasswd`, `deluser`, `doctor`, `restart`, `backup`, `restore`,
> `uninstall` and `update <app>` are not written yet, and a box has one user's login for now. Try it on a VM or a spare box, not on the seedbox you depend on.
> Expect nothing yet. No support, a shifting layout with no migration path, etc.
> The bar for support will rise once this is my daily driver.

**Documentation: https://s5n.swizzin.ltd**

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
