---
title: Development
description: The end-to-end tests, CI, and the brief contributors work from.
---

```sh
hack/e2e-kind.sh   # the chart: build, install everything on kind, assert, tear down
hack/e2e-box.sh    # the same stack through box: fresh, jellyfin, preinstalled,
                   # foreign-gateway, update, upgrade, migrate, migrate-keep, migrate-home,
                   # migrate-swizzin, plain-helm
hack/grab-test.sh  # against a kept cluster: a real grab, imported as a hardlink
```

Open pull requests against `main`. CI runs both e2e scripts on every push to a release
branch. On `main`, a push and a pull request alike run them unless every path changed is
documentation, a Go test, box's help text, a non-test workflow, `hack/changes` itself or
`hack/validate-chart.sh`. Otherwise the diff scopes the e2e to the app cells and scenarios
it can reach, or every app for a shared path.

The e2e runs the wiring twice and fails if the second run changes anything. The `update`
scenario moves a box to a later release and watches a crashlooping app get put back;
`migrate` takes an install box didn't make onto a box after the source's cluster is thrown
away, and `migrate-keep` installs onto the source's own cluster with its apps left stopped.

`grab-test.sh` sends a synthetic torrent from a local mock indexer through Prowlarr, Sonarr
and qBittorrent, and checks that it lands in the library as a hardlink. It needs TVDB, so it
stays out of CI; run it after `hack/e2e-kind.sh --keep`. The e2e scripts keep their
kubeconfigs under `${XDG_CACHE_HOME:-~/.cache}/s5n-e2e/` (override with
`S5N_E2E_KUBECONFIG`) and never read or write `~/.kube/config`.

The release's own steps are a script too (`hack/release.sh`), and CI runs it in the rehearsal
job on pull requests that change the chart or release path, so a bug in the release path
fails before a tag rather than after one.

[`AGENTS.md`](https://github.com/swizzin/s5n/blob/main/AGENTS.md) is the working brief: the
layout of the repo, the rules every change follows, and what CI checks.

## This site

The site is [Starlight](https://starlight.astro.build) in `site/`. Run it locally with:

```sh
cd site
npm ci
npm run dev
```

It deploys from `main`, so it always describes what has been released.
