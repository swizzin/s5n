---
title: Install
description: From a bare Linux server to a running seedbox with one command.
---

You need a Linux server (amd64 or arm64) you're root on, and a DNS name pointing at it.

```sh
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fLO "https://github.com/swizzin/s5n/releases/latest/download/box-linux-${arch}"
curl -fLO https://github.com/swizzin/s5n/releases/latest/download/sha256sums.txt
sha256sum --ignore-missing -c sha256sums.txt
sudo install -m 0755 "box-linux-${arch}" /usr/local/bin/box
sudo box bootstrap
```

## What bootstrap does

`bootstrap` does three things, and every one of them is safe to run again:

1. **Finds a cluster or installs one.** On a clean host it installs a pinned k0s (single
   node). If the server already runs a usable single-node cluster, box uses that instead,
   and never installs a second one over it.
2. **Installs the platform layer** a bare cluster lacks: the Gateway API, Envoy Gateway,
   MetalLB, cert-manager and the login (Authelia). It uses whatever already works, and stops
   with the reason when something would conflict.
3. **Runs `box init`,** which asks for your domain, your data and config paths, which apps
   you want, the login's password (leave it empty and box makes one) and where box should
   post notices, then installs them.

:::note
0.6.0 doesn't upgrade a 0.5.0 box: install it again.
:::

## After the install

Open `https://<your domain>/sonarr` and sign in with the account box asked for (the one you
ran `sudo` as, by default). The gateway answers only on that name, not the bare IP. Open
ports 80, 443 and the torrent port box prints at the end. A name that isn't public gets a
self-signed certificate, and your browser will say so.

Your seedbox gets a namespace of its own, `s5n-<login>` by default, which is what will let a
second person on the same server have one beside yours.

## Unattended installs

Every question is a flag or a key in the values file. `--apps` is required: a comma
separated list of catalog names, or `none` for a box with nothing on it yet.
`--set-transient secrets.plexClaimToken=claim-...` carries the Plex claim token, which lives
in no file. Without `--password-file`, box generates the login's password and prints it
once:

```sh
sudo box bootstrap --yes --domain box.example.com \
  --data-path /srv/s5n/data --config-path /srv/s5n/config \
  --apps qbittorrent,sonarr,radarr,prowlarr,plex,tautulli,seerr
```

`box bootstrap --dry-run` prints what it would decide, and why, without changing anything.
