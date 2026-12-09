# Adding an app

An app is one entry in the chart's catalog, one workload, and whatever the chart and the
wiring Job need to run it. This is the order to add one in. Every row names the check that
fails until it is done; a row with no check says what the reviewer reads instead.

The checks are `go test ./...`, `hack/validate-chart.sh` and the draft pull request's e2e.

## The chart

1. **`charts/s5n/catalog.yaml`** — one entry: `description` (one line), `group`, `default`,
   `instances`, `exposure` (`path`, or `host` for a UI that writes absolute asset paths),
   `login` (`portal`, or `own` for an app that signs its users in), `oidc` for an app that
   signs in through the box's provider, `calls` (every in-release app it dials), `requires`
   (each entry a set of apps, one of which must be on), `clientPaths` (the prefixes a phone or
   reader app reaches with its own credential), `snapshot` (the globs an image upgrade may
   rewrite) and `ports` (each node port the grant owns). The file's own comment is the field
   reference.
   Guard: `internal/catalog` `TestRealChartManifestLoads`. The decode is strict and every field
   is checked; the message names the key.

2. **`charts/s5n/values.yaml`** — `apps.<app>`: `enabled` (`false` unless it is on by default),
   `image.variant: default`, `port`, `instances` for an app with more than one, and the app's
   own tuning (a route switch, a rewrite switch, `env`).
   Guard: `internal/catalog` `TestRealChartManifestLoads` — the catalog and values must name
   the same apps in both directions.

3. **`charts/s5n/values.schema.json`** — a property under `properties.apps.properties`, usually
   `$ref` to `simpleApp` or `arr`, plus any key only this app has. Its `required` list holds
   `enabled`, `image` and `port`; `additionalProperties` is `false` so a typo'd key is refused.
   Guard: `hack/newapp` `TestEveryCatalogAppHasASchemaEntry`, and `hack/validate-chart.sh`
   for the values themselves.

4. **`charts/s5n/variants.yaml`** — the blessed images, `default` first: `repository`, `tag`
   and a `sha256` digest. A non-default variant is an alternate build, and the e2e must run it
   before it ships. The admission policy's blessed-repository list is generated from this file.
   Guard: `hack/newapp` `TestEveryCatalogAppHasABlessedVariant` (an entry, a repository, a tag
   that is not `latest` or `rolling`, and a digest); `internal/catalog`
   `TestABlessedRepositoryBelongsToOneApp`; the render fails by name when a variant is missing.

5. **`charts/s5n/ci/all-apps-values.yaml`** — turn the app on. This is the one render that
   carries every pod and every NetworkPolicy edge at once, and `hack/validate-chart.sh` renders
   it against 1.30, 1.34 and 1.37.
   Guard: `hack/newapp` `TestEveryCatalogAppIsOnInTheAllAppsRender`.

6. **`charts/s5n/templates/workloads.yaml`** — a per-app branch for the port and environment
   the image reads (`PORT`, `PLEX_*`, a base path), a sidecar for a second process (rTorrent's
   ruTorrent tier, Deluge's web UI), and a readiness path in `_helpers.tpl`'s
   `s5n.readinessPath` when the app's health route is not the default.
   Guard: `hack/validate-chart.sh` proves it renders; the app's e2e cell proves the pod is
   Ready and its route answers.

7. **`charts/s5n/templates/networkpolicy.yaml`** — a branch only for an edge that is not HTTP
   on the Service port: rTorrent's filtered RPC, Deluge's daemon port and the filter's SCGI
   listener for a Flood that drives rTorrent are the three. Everything else is derived from
   `calls`, inverted into the callee's ingress. The route, the
   login in front of it and the client-path exemptions are likewise derived from `exposure`,
   `login`, `clientPaths` and `oidc`.
   Guard: `hack/e2egroups` `TestEveryCatalogEdgeIsInAGroup` for the HTTP edges, `internal/catalog`
   `TestTheChartsClientAPIPaths` for the exemptions; a new non-HTTP port is a reviewer's row.

## In the cluster

8. **`internal/apps/<app>.go`** — the API client, shared by the wiring Job and `box migrate`,
   when either calls the app.
   Guard: none; the compiler and the wiring step's own test.

9. **`internal/<x>conf`** — a pre-start config seeder for a file the app only reads at boot
   (the port, URL base, its own login off, a reverse-proxy header). Add its `cmd/s5n` command
   and the init container in `workloads.yaml` beside it.
   Guard: `hack/changes` `TestEveryAllowlistEntryIsInTheTree` — every `internal/*conf`
   directory needs its `confPackages` entry.

10. **`internal/wiring/config.go` and `templates/wiring.yaml`** — the block the chart renders
    into `wiring.json` and the step that reconciles it, its `owned.json` ids and its receipt
    row.
    Guard: `internal/wiring` `TestConfigRefusesAKeyItDoesNotReconcile` fails the Job on a chart
    key with no field; `hack/e2egroups` `TestEveryEdgeInsideAGroupIsWrittenOrExplained` demands
    the receipt row for every catalog edge.

## Migration

11. **`internal/migrate/<app>`** — a rewriter for the app's config, registered under its
    catalog name. Every catalog app migrates; `notMoved` in `cmd/box` is the only exemption and
    each entry names what it waits on.
    Guard: `cmd/box` `TestEveryCatalogAppHasARewriterInTheBinary`.

12. **`hack/changes`** — a package named for the catalog app selects that app with no entry.
    An oddly named one (the Arrs' shared `arr`, qBittorrent's `qbit`, Calibre-Web's
    `calibreweb`, jfa-go's `jfago`, PeerBanHelper's `peerbanhelper`) needs its `migrateDirs`
    or `confPackages` line.
    Guard: `hack/changes` `TestEveryAllowlistEntryIsInTheTree` for the entries that exist; a
    differently named migrate directory is a reviewer's row.

## The e2e

13. **`hack/e2e/apps/<app>.sh`** — three functions: `e2e_app_<app>_values` turns it on,
    `_source` seeds a source install for the migration, `_check` reads its state back through
    its own API.
    Guard: `hack/e2eapps` `TestEveryCatalogAppHasAnE2EFile`.

14. **`hack/e2e/groups.yaml`** — a group carrying both ends of every `calls` edge, and the app
    beside the stack the edge needs to mean anything.
    Guard: `hack/e2egroups` `TestEveryCatalogEdgeIsInAGroup`,
    `TestEveryGroupAppIsACatalogApp`, `TestEveryEdgeInsideAGroupIsWrittenOrExplained`.

## The docs and the site

15. **`site/src/content/docs/apps/<app>.mdx`**, **`site/src/assets/apps/<app>.svg`** (or
    `.png`) and **`site/src/data/app-links.yaml`** — the page, its icon, and where the project
    lives upstream.
    Guard: the site build (`site/src/lib/apps.ts`, `site/src/components/AppList.astro`) throws
    naming the app. A catalog change runs that build.

16. **`docs/box.md`**, the group table — the app in its group's row, which is what a person
    reads to decide a grant's `allow:`.
    Guard: `hack/newapp` `TestEveryCatalogAppIsInItsGroupsBoxDocRow`.

17. **`docs/architecture.md`**, the catalog list — the app in "on by default", "opt-in" or
    "coming".
    Guard: none (review).

## Not every app, but check

- **`internal/seedbox/grant.go`**: a new `ports:` entry needs its three grant rules — the
  port, the Service type, and the annotations block as a unit — and its row in the chart's
  port list. `internal/catalog` `TestEveryDeclaredPortHasItsGrantRules` and
  `TestTheChartsNodePortsAreTheTorrentAndSyncPorts` fail until both are there.
- **A box release is not needed**: `box configure`, `box apply` and the grant read the
  catalog, so the app appears in the picker and the `allow:` list by its entry alone.
  A new *kind* of question is the one catalog change that needs a box release.
- **`charts/s5n/Chart.yaml`**: a catalog field a released box cannot read raises `min-box`,
  and `hack/release`'s floors check refuses a release that needs a newer box than it allows.
- **`.github/renovate.json`**: nothing for an image. The variants manager matches the whole
  file, so a new block is bumped with no rule. A variant that must never automerge (an
  architecture the e2e cannot run) gets its own `packageRules` entry.
- **`templates/secret.yaml`**: a generated credential the Job needs (an Arr's API key, a
  password) is a key in the release Secret and a file in `wiring.json`; never a value.
- **`hack/e2e/groups.yaml`'s timeout**: twice the group's measured job time, raised in the
  same change that adds a slow app to it.

- **`catalog.yaml`'s top-level `groups:`**: the picker shows apps by group in this order,
  in catalog order within a group. An app in an existing group needs nothing here; a new
  group is a new entry in the list. `internal/catalog` `TestTheGroupsListIsChecked` fails on
  a group no app has, an app whose group is unlisted, or a repeat.
