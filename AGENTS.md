# AGENTS.md — working on s5n

Read `docs/architecture.md` first. Product decisions are in `docs/box.md`, each
marked decided, proposed or open; a proposed one is not built until the maintainer marks it
decided. What box prints follows `docs/output.md`.

This file holds what no single package says: the layout, the boundaries between packages,
the invariants, and the gotchas that cross packages or bite in tests and CI. Each package's
doc comment says what it owns; read it before changing the package. A fact about one app's
API, a platform component or an upstream quirk is a comment beside the code that relies on
it, with its `path:line at tag`: read those before changing a client, and put new ones
there, not here.

## Layout

- `charts/s5n/` — the chart. `templates/workloads.yaml` is the one pod spec;
  `values.schema.json` rejects unknown keys, floating image tags and malformed values before
  anything renders. Chart-owned files values cannot override: `catalog.yaml` (one entry per
  app: description, instances, default, exposure, login, oidc, `calls`, `requires`,
  questions), `variants.yaml` (the blessed images) and `platform.yaml` (every version box
  installs: k0s with its per-architecture sha256, each platform chart, each with its
  `# renovate:` comment). Chart.yaml's `box.s5n/min-box` and `box.s5n/upgrade-from` say which
  boxes may install it and which releases it upgrades from.
- `cmd/s5n/` — the one binary the image ships: `wiring` (the Job), the init containers'
  `qbt-config`, `tautulli-config`, `bazarr-config`, `sabnzbd-config` and `jellyfin-config`,
  `probe` (the network proofs' dialler and target), `version`.
- `cmd/box/` — the host CLI: `bootstrap`, `configure` (`init` is its hidden alias), `apply`,
  `update`, `status`, `pin`/`unpin`, `rollback`, `migrate discover|cutover|apply`. It parses
  flags, picks the UI (`tui.Decide`), opens the run log and calls the flows below.
- `internal/`, by area:
  - host and cluster: `bootstrap` (the cluster decision; on a clean host, the k0s
    installer), `platform` (Envoy Gateway, MetalLB, cert-manager and box's issuers, per-host
    TLS, the admission policy, the host guard's step), `hostguard` (+ `nft`), `hostconf`
    (`/etc/s5n/box.yaml` and the update timer's units), `hostroot` (box's host paths),
    `kube` (every client box builds, the field manager and ownership labels), `netproof`,
    `fetch` (the one retrying transport), `wait` (the one deadline-and-poll loop).
  - one seedbox: `seedbox` (the grant/values contract; `grant.go` is the only list of what
    the grant owns), `catalog`, `setup` (configure), `release` (apply), `settingsdirs`,
    `update`, `selfupdate`, `snapshot` (app state, holds and pin records), `pin`, `notice`,
    `login` and `authelia` (root's login), `admission`.
  - the apps: `apps` (the HTTP clients), `wiring` (the Job's reconciler and its receipt in
    `<release>-wiring`), and the pre-start config seeders `qbtconf`, `ttlconf`, `bazconf`,
    `sabconf`, `jellyconf`.
  - migrate: `migrate/{discover,plan,rewrite,apply,bundle,carry,space,work,report}`, one
    rewriter per app, `sqlitedb`, `bencode`, `fastresume`, plus `archive` (box's one archive
    file) and `linktree` (the one symlink rule for a copied tree).
  - files and output: `safefs`, `atomicfile`, `runlog`, `say` (box's one output seam),
    `tui`, `theme`, `brand`.
- `install/platform/` — the manifests box writes, each embedded by an `embed.go` beside it
  (go:embed cannot reach a sibling tree). The bytes box compiles in are the bytes the e2e
  applies.
- `hack/` — `e2e-kind.sh`, `e2e-box.sh`, `dev-box.sh`, `validate-chart.sh`, `release.sh` and
  `release-rehearsal.sh`, and the Go helpers the workflows and e2e call (`changes`,
  `versions`, `release`, `k0s-sums`, `sign`, `render-grant`, `appcalls`). Product code never
  imports `hack/`. `grab-test.sh` is opt-in, never CI.
- `.github/workflows/` — `test.yaml` runs every job on every pull request and push to main or
  develop; `ci.yaml` calls it, and on main may cut an automatic patch release of the chart;
  `release.yaml` publishes `s5n-v*` (image, chart, `chart.sig`) and `box-v*` (binaries,
  `sha256sums.txt`, its signature); `k0s-sums.yaml` writes k0s's sums into Renovate's pull
  requests; `docs.yaml` builds the site. Actions are pinned by commit SHA.

### Boundaries

- `cmd/s5n` is stdlib plus `internal/{apps,atomicfile,wiring}` and the `*conf` seeders. The
  Helm SDK and client-go never reach the distroless image.
- Helm: only `internal/platform` and `internal/release`. client-go: those, plus `cmd/box`,
  `internal/{bootstrap,kube,netproof,update}` and `internal/migrate/{discover,apply}`. Only
  `cmd/box` links them.
- `go.yaml.in/yaml/v3`: `internal/{seedbox,admission,catalog,authelia}`,
  `internal/migrate/plan`, `cmd/box` and `hack/release`. The JSON-schema library: only
  `internal/seedbox`. huh, lipgloss and bubbletea: only `internal/tui` (bootstrap and platform
  emit `say` events and never import a TUI). nftables: only `internal/hostguard/nft`. SQLite:
  only `internal/migrate/sqlitedb`.
- `distribution/v3` is in go.mod for `TestOCIRoundTrip` alone and must never appear in
  `go list -deps ./cmd/...`. go.mod is as `go mod tidy` leaves it (CI checks).
- A version box installs is a key in `charts/s5n/platform.yaml` with its `# renovate:`
  comment, read by box from the release it pulled and by the e2e through
  `go run ./hack/versions`: never a Go constant, never a literal in `hack/`.

## Commands

```sh
gofmt -l . && go vet ./... && go test ./...
golangci-lint run ./...                  # CI fails only on what a branch adds since develop
hack/validate-chart.sh 1.30.0            # and 1.34.0, 1.37.0: helm lint + kubeconform
docker build -t s5n:e2e .
hack/e2e-kind.sh                         # the chart through helm on kind
hack/e2e-box.sh [<scenario>|all]         # the chart through box; scenarios in ALL_SCENARIOS
hack/dev-box.sh build|serve              # a signed dev build for a real test machine
go run ./hack/versions                   # the platform pins, as the e2e reads them
go run ./hack/changes e2e|pr <base> <head>   # whether CI runs the e2e for that range
go test ./cmd/box -run TestHelpScreens -update   # regenerate the help goldens
```

Run lint and kubeconform on all three Kubernetes versions before every commit. A chart change
is not done until the e2e passes: a draft pull request into develop runs every scenario.
Keep commits small, each one green.

## Comments

A comment says what the code cannot: why, an invariant or hazard, an upstream fact with its
`path:line at tag`, security reasoning, and directives exactly as they are (`//go:`,
`//nolint:x // reason`, `# renovate:`, `# shellcheck`). Three lines is the cap; a longer reason
belongs in `docs/` and the comment points there. No change history ("no longer", "used to",
"now"), no designs that were dropped, no restating the line below or the test's name. An
exported identifier gets a one-line doc comment that starts with its name.

In a chart template a note is `{{- /* */}}`, never `#`: a `#` line renders into every
manifest and Helm's release Secret. A `#` inside a block scalar (a ConfigMap's file, a script
under `args:`) is the app's own content, and changing it changes the ConfigMap's checksum. In
shell, a `#` line inside a `python3 -c '...'` string is part of the string: an apostrophe
there ends it.

## Help and docs

`box`'s help screens are man pages, and the site's pages are written the same way. Both are
concise, declarative and factual.

- Every help page is in `cmd/box/help.go` and is a golden file under `cmd/box/testdata/help/`.
  A command's summary is one sentence. A flag's text says what its value is and what the
  default is. Mechanism, rationale and history go in `docs/box.md`, never in help.
- Every flag that takes a value shows a placeholder (`--puid <uid>`). Common flags come
  first, and plumbing goes under Advanced. Each page ends with examples and a `Docs:` link.
- A development switch (`--acme-server`, `--dns-file`, `--paths-in-node`, `--chart-releases`,
  `--unit-dir`, `--host-guard-plan-only`, …) is taken out of the arguments by `takeDevFlag`
  or a sibling before the FlagSet parses, because `flag.PrintDefaults` lists every registered
  flag.
- A question's hint is one clause saying what an empty answer does (`empty: box makes one`).
  A command in box's output is a `$` row, never a backticked phrase inside a sentence.
- s5n is the platform and box is the command: "onto s5n", "a box", "`box configure`".
- A PR that adds, removes or changes a command or flag also updates, in the same PR, its
  help page and golden, the site page linked from the `Docs:` line, and `docs/box.md`.
- The site reads what the chart holds (apps, addresses, images, versions) at build time.
  Never copy those facts into a page.

## Invariants — do not break these

1. **One release = one namespace = one seedbox.** No hardcoded release names, namespaces,
   ports or paths. A second release in another namespace must install cleanly.
2. **Distribution-agnostic.** Nothing may depend on k0s, k3s or kind specifics. `kubeVersion`
   in Chart.yaml is a floor, never a pin. No Ingress objects; HTTP is Gateway API `HTTPRoute`
   only.
3. **The data contract.** Every app mounts the same data claim at `/data`
   (`/data/downloads/<category>`, `/data/media/<category>`), with `mountPropagation:
   HostToContainer` so a disk mounted under the data path later reaches running apps, and its
   config at `/config` via `subPath: <instance-name>`. Never a second data mount, a remote
   path mapping or a per-app data volume: that is what keeps hardlinks working. The claims
   are not the chart's: `storage.{data,config}.existingClaim` name claims that exist, box
   creates the static PV and claim from the grant's paths, and a plain `helm install` brings
   its own. No CSI or provisioner. A category is one qBittorrent category and one directory
   name in each tree (letters, digits, `.`, `_`, `-`, at most one `/`), lives only in
   `wiring.json`, and the schema accepts the names an existing seedbox already uses. The
   wiring Job creates the category directories, a subcategory's parent included, as puid.
4. **Pod Security `restricted` admits every pod.** No hostPath in pod specs (only the static
   PV box creates), no hostPort, hostNetwork, privileged or root. Security contexts come only
   from `s5n.podSecurity` / `s5n.containerSecurity` in `_helpers.tpl`.
5. **One pod spec.** `workloads.yaml` is the only place an app pod spec is written. Per-app
   differences are values or a small `if eq $inst.app` branch. Adding an app is a values
   entry, its schema, its catalog entry and, if it is wired, its step in `internal/wiring`;
   `s5n.instances` derives the workload list. The wiring Job and the init containers are
   separate templates because they are not app replicas.
6. **Images are blessed variants, pinned by tag + digest.** Each image comes from
   `variants.yaml`, never from values. `apps.<app>.image.variant` names one and may pin a tag
   or digest inside its repository; a tag pin reaches Helm as `repo:tag@digest`. No `:latest`,
   no `:rolling`, no arbitrary registry.
7. **No secrets in values, ConfigMaps, the repo or logs.** Credentials live in the Secret
   (preserved across upgrades via `lookup`); the wiring config points at file paths in it. A
   *transient* answer (the Plex claim token) reaches one apply through
   `release.Options.AfterConfirm` and is dropped from diffs by `Options.TransientKeys`.
8. **No per-user limits or accounting.** s5n gives each person a seedbox; it does not meter,
   cap or bill them: no quotas, bandwidth accounting or account suspension. More than one
   person per box is on the roadmap, last.
9. **Nothing personal or private enters the repo.** Commit identity comes from the repo's git
   config. No personal names beyond the maintainer's handle, no real hostnames, IPs, domains
   or details of anyone's infrastructure, in code, docs, fixtures or commit messages. Use
   `example.com` and generic names.
10. **Secrets never round-trip through an API.** The Arrs and Prowlarr return passwords and
    API keys masked. An `Ensure…` never treats a masked value as a difference and never writes
    one back; the secret it writes is always the spec's. The proof a secret works is the app's
    own test endpoint, called before the write with the existing `id` carried. A secret the
    Job copies into another app is fingerprinted in `owned.json`, because masking makes a
    rotation otherwise invisible.
11. **The wiring Job owns narrowly.** It owns only objects it created, and on them only the
    data-contract fields; an update is the live object with those fields overlaid, so a
    user's other settings survive. Ownership is the object id in `<release>-wiring`'s
    `owned.json`: on the first run an existing object is adopted (by name, or by the address
    it dials where a migration leaves the operator's names), and after that the id is
    authoritative. A failed read of that ConfigMap stops the run; it is not "gone". **Never
    use tags as the ownership marker**: in the Arrs and Prowlarr a tag restricts what a
    client or application serves.
12. **The grant is enforced in the cluster, not only by box.** Root installs the admission
    policy at bootstrap and binds it per user namespace, with params in a ConfigMap in
    `s5n-system`, never the user's namespace and never a global binding. The blessed list is
    generated from `variants.yaml`. Changing a policy or its params changes the e2e's
    admission asserts in the same commit.
13. **box apply writes only what it showed.** The files are loaded, merged and checked before
    a cluster client exists, so a refusal opens no connection, and an empty diff returns
    before Helm is called. The diff compares the effective values with what Helm stored on
    the deployed release. A first install's plan names the namespace box will create. A
    volume this run wrote is removed if the run fails and Helm recorded no release; a
    release in any state, or an answer box could not read, keeps it, and a pre-existing
    volume is never removed. Tests assert the client was never opened, not just the message.

## Security rules

Each of these closed a real hole. A change that breaks one is refused in review.

- **Root never follows a link in a tree the seedbox's user can write** (the config root, the
  data root, a snapshot's staging, an extraction). Open the root once through
  `internal/safefs` and name everything inside it; act on the handle (`Fchown`, `Fchmod`,
  `Root.Rename`), never on a path, and never resolve a path or its parent a second time.
  `os.Root` follows a link that stays inside it, so the top of a tree is opened through its
  parent. A tree box is filling stays root's own and 0700 until it is whole; owner, mode and
  times are given deepest first. A copied tree's links follow `internal/linktree`. A path-based
  `os.MkdirAll`, `Chown`, `Lchown`, `Rename` or `RemoveAll` on such a tree is the bug, even
  after an `Lstat`.
- **A path-based write fails the lint.** `forbidigo` refuses `os`'s path-taking mutations
  everywhere but `internal/{safefs,atomicfile,linktree}`, tests and `hack/`; a write that really
  is a path carries `//nolint:forbidigo // <whose tree it is>`. The match is by package, so an
  import alias does not hide one.
- **Root runs only a file root alone controls.** A unit runs `/usr/local/bin/box`, which
  bootstrap installs by copying `/proc/self/exe`; box re-runs itself as `/proc/self/exe`. A run
  that started from anywhere else writes no unit unless `safefs.RootFile` accepts that file.
  The forbidigo lint does not catch an exec by path or an `ExecStart=`: review greps for them.
- **Root reads a tree another user owns through a handle on it** (migrate's discover reads
  each source app's config this way). A link at the directory itself is followed only when
  root alone could have made it (`safefs.RootLink`); a link inside that leads out is a report
  row, never a read.
- **A login password is at least 12 characters and not on `internal/setup/commonpw`'s list**
  (`ValidatePassword`, the one check). A stored login is a hash and is never re-checked.
- **What box runs is verified.** A box release is signed over `s5n box release box-v<version>`
  and the bytes of `sha256sums.txt`; a chart over its manifest digest (`chart.sig`). The
  signer refuses a key whose public half is not the committed `signing.pub`.
- **No secret reaches a log or the screen.** The run log redacts every line; a URL that can
  carry a credential prints only through `hostconf.Redact`, and net/http's `*url.Error`
  embeds the whole URL. Invariant 7 covers values, ConfigMaps and the repo.
- **A pod's egress never reaches link-local** (a cloud's metadata service is
  169.254.169.254): the public rule excepts 169.254.0.0/16, and only DNS on 53 may use it.
- **Trust by source address is box's to derive.** qBittorrent's login-skip list is computed
  on every apply from the cluster's own answer, is a key no file may set, and is never
  widened by hand; the host guard's networks are the cluster's own answer too. qBittorrent's
  CSRF check stays on.
- **The grant is the cluster's to enforce** (invariant 12), and every refusal happens before
  the first write (invariant 13).

## Gotchas already hit

### Kubernetes, Helm and the CNI

- box applies server-side as field manager `box` with `Force: true`, and pins Helm's manager
  to the same name (`fieldmanager.go`). A raw `helm upgrade` or `helm rollback` applies as
  `helm` and conflicts with every field box owns; `--force-conflicts` hands them to `helm`
  and the next `box apply` conflicts. A release left `failed` blocks apply only when no
  revision is deployed, and the refusal names the way out (`helm uninstall` when none ever
  ran, else `helm rollback <rev> --server-side=false`, then `box apply`). Never delete
  release Secrets.
- No field has two box managers: with `Force: true` they overwrite each other on every run
  while the e2e stays green. A per-host change gets its own list item under its own manager.
- The wiring Job is a Helm hook: not a tracked resource, `helm rollback` does not revert its
  ConfigMap, `helm uninstall` leaves `<release>-wiring`. Helm records the release before the
  hook runs, so an undo asks `ReleaseClient.Exists`, never `Deployed`.
- Helm's release storage reads with `context.Background()`: a cluster read is bounded by
  client-go's request timeout (`kube.WithRequestTimeout`, `release.NewHelmWithTimeout`),
  never by a ctx deadline.
- `lookup` returns nothing under `helm template` / `--dry-run`: offline renders show fresh
  credentials and omit the API-server egress policy, which the e2e asserts in the cluster.
- client-go prints API warnings through klog. `internal/kube` sets `rest.NoWarnings` on every
  config it hands out, never process-wide; klog writes only into the run log, and
  `hack/e2e-box.sh` greps apply output for klog lines.
- NetworkPolicy is evaluated after the Service is DNATed: a rule names the pod's port and the
  API server's EndpointSlice addresses. A CNI programs a new pod's policy a moment after it
  starts, so never prove or rely on a policy with one dial at pod start. A podSelector peer
  matches only the policy's own namespace.
- A ValidatingAdmissionPolicy takes effect a moment after its binding and never re-checks
  running objects: an e2e polls for a dry-run denial. A rule for `pods` does not match
  `pods/ephemeralcontainers`. CEL is type-checked against every kind a policy matches, so one
  policy per resource shape.
- A bound namespace admits a pod only at the grant's `puid:pgid`, so every pod box or an e2e
  creates there sets both: `netproof.Options.IDs` for box's probes, `hack/render-grant`'s last
  two arguments for the e2e's binding, matching what box installs with.
- `values.schema.json` is checked with Go RE2 (no lookahead): write "not this tag" as `not`
  + `enum`. `--set list[1]=…` replaces the whole list; use a values file under
  `charts/s5n/ci/`. kubeconform reports "0 resources" as success, so `validate-chart.sh`
  fails unless every object was validated.
- Helm templates are not YAML: write them with a script, not a YAML-aware editor. Pod
  template labels must not repeat keys from `s5n.labels`. Every values file the chart renders
  sets `auth.edge: true` (box writes it; fixtures set it).
- A Secret volume is root:fsGroup, so `defaultMode: 0440` is what a non-root app reads.
- The static PV is `type: Directory`: the data and config paths must exist, owned by
  puid:pgid, before install. `box apply` stats both and refuses before any write
  (`--paths-in-node` skips that for the kind e2e only); `box configure` creates them, asking
  first in guided mode, because a disk that did not mount leaves an empty directory on `/`.
- A kubelet that creates a missing `subPath` makes it root-owned and the app cannot save.
  `box configure` and `box apply` both make `<config>/<instance>` through
  `settingsdirs.Read` + `Own` and give a wrong-owned one back, after the confirm and before
  any cluster write; that alone is work but makes no Helm revision.
- `catalog.yaml` is decoded strictly by every box that reads a chart, so a new catalog field
  or a tighter rule is an interface change: the release that ships it raises `min-box`.
- Charts spell versions their own way (`1.9.3`, `v1.21.3`): compare with `AtPin`, never `==`;
  `+k0s.N` build metadata is compared separately.
- An automatic chart release publishes one patch above the last `s5n-v*` tag without
  committing Chart.yaml, so Chart.yaml lags the newest published chart. "Above everything
  published" reads both.
- Every chart box installs is verified first: `chart.sig` from the `s5n-v<version>` release
  over the manifest digest. `update` reads every release at or above the installed one, so
  an unsigned release in that range stops it; sign published charts with release.yaml's
  `sign` dispatch, oldest first, before a verifying box ships. `--chart-releases` is the dev
  flag that lets the e2e sign its own.

### Host, cluster and platform

- box trusts the kubeconfig path `box bootstrap` recorded, not the cluster behind it. A
  record is re-probed, never trusted; an explicit path that is not the record's stops before
  any probe. A release named `s5n` box did not install is adopted, and its first apply shows
  box's whole model as added.
- `--dry-run` refuses any API server it cannot prove is this machine (loopback, or an IP on
  this host's interfaces); the check is in the prober's `get`/`post`, before client-go runs
  an exec plugin. clientcmd sends no credentials to plain `http://`: auth tests need TLS.
- A fresh k0s node is Ready only after its CNI pod starts: readiness is `/readyz` plus a Ready
  node. In a container on overlayfs, `/var/lib/k0s` needs a real filesystem; bootstrap reads a
  non-empty `/var/lib/k0s` as an existing k0s.
- box supports only Envoy Gateway (class controller
  `gateway.envoyproxy.io/gatewayclass-controller`) and refuses any other accepted class by
  name before writing; on k3s with Traefik the stop names `--disable=traefik`. It writes class
  `eg` only when it installs Envoy Gateway, and never upgrades a platform release without
  `managed-by=box`. The Gateway's proxy runs where its implementation puts it, so
  `networkPolicy.gatewayFrom` is derived on every apply, never assumed.
- `box update` never re-applies a platform release's values, and `box bootstrap` leaves a
  release at its pinned version alone: a changed platform value reaches no existing box until
  that pin moves.
- The Gateway's own status is the LoadBalancer probe (15s for an address, then up to 60s to
  settle), then an HTTP GET to the address from the host; a cluster box just installed gets
  MetalLB without asking. MetalLB cannot share one address between two `Local` Services with
  different selectors, which is why the peers Service is a NodePort on the node's address.
- cert-manager leaves the previous `Ready=True` until it reconciles a new spec, so Ready means
  Ready for the current generation. It re-issues nothing when an issuer changes: set the
  Certificate's Issuing condition, as `cmctl renew` does, and never delete a TLS Secret
  (Envoy drops :443 until it returns). An e2e that patches CoreDNS names every host the
  install serves, or a certificate waits out its whole timeout while the scenario stays green.
- `box.yaml` is parsed strictly by every run that reads it, before anything else; only
  bootstrap writes it, once. `notices.url` is a secret: only `hostconf.Redact` prints it, and
  net/http's `*url.Error` embeds the whole URL. A timer wake is not a check: `box update
  --timer` decides from update.json and `update.interval`, and health is read once after the
  update whatever it returned.
- `box status` reads disk, Helm's deployed release, the release's pods (`update.Workloads`,
  the one pod lister: each app row shows the image the pod reports, and a pin or hold is a word
  on that row), `<release>-wiring`'s `status.json` and statfs on the grant's paths, all under
  one request timeout. It exits 0 healthy, 1 when it lists a problem, 2 when nothing could be
  read; its strings are pinned in `cmd/box/status_test.go`.
- On a host box installs itself, the host guard is on without a question (the plan says so and
  the install's confirm is the acknowledgement); a cluster box did not install is still asked.
- An installed box keeps its two host paths: configure shows them and refuses a different
  `--data-path`/`--config-path` before writing (`Decision.Installed`). Moving one is manual,
  in docs/box.md "Storage"; its first step deletes the wiring Job, whose finished pod still
  holds the data claim.
- `box apply`'s plan folds every change under an app that is off in both the new and the
  deployed values into one row; the header still counts every change, and `Result.Changes`
  keeps them all.
- puid:pgid are settled inside configure, after the data path: flag, the grant on a re-run,
  the data path's owner when it holds files, `$SUDO_UID`/`$SUDO_GID`, the invoking user. 0 is
  refused, and no command creates an OS account (`TestTheHostSeamCannotCreateAnOSUser`). A
  configure re-run answers its text questions from the files it has; only a fresh host needs
  `--domain`, `--data-path` and `--config-path`.
- huh's accessible mode returns an empty secret when its reader is not a terminal, so box
  never uses it; box draws the masthead and step header itself, and Esc is added to
  `huh.KeyMap.Quit`. `os.File.ReadDir(n)` with n > 0 reports the end as `io.EOF`.

### The apps

- Never retry a rejected qBittorrent login: five failures ban the address for an hour, and the
  ban answers 403 on everything, which looks like a routing fault. A readiness probe accepts
  any status. The WebUI's login-skip list is box's to derive (a key no file may set).
- The Arrs run `External` auth from `<PREFIX>__AUTH__METHOD=External` alone; never set
  `__AUTH__ENABLED` (it forces Forms). Their `PUT`/`POST` on clients and applications run the
  UI's validation; an e2e's hand edit passes `?forceSave=true`. Prowlarr does not default a
  new indexer's `enable` to true, and a disabled indexer is silently absent from searches.
- The wiring Job never removes or renames a Jellyfin library: one already over a path is
  adopted as it is (Jellyfin keeps what it knows about the media with the library), and a type
  that disagrees is a note. New libraries are named for people (`TV`, `Movies`, `4K TV`).
- Bazarr encrypts `plex.apikey` in place, so owned.json keeps the token's fingerprint, not the
  value. A copied credential prints as `(set)` or `(changed)` in the receipt, never its value.
- SABnzbd with no news server is a `pending` row naming `/sabnzbd/config/server/`; box never
  writes a server.

### Migrate

- A stored pod address is a hint, never an answer: discover writes it with `default: true` and
  a `why`, and apply never acts on a default silently. A localhost address is settled by the
  apps' ports, never by a rule. A proposal names an app only when the plan has one instance of
  it (`Input.Sole`).
- A rewriter that reads a URL asks `Input.ResolveURL` and writes `Endpoint.URL()`. A config's
  key case and the column that says "this provider is on" are each app's own; the rewriter's
  comments name them.
- A source may still be running: `AddTree` and `apply.copyForCheck` leave a socket or fifo out
  and report it; `copyTree`, which stages what lands in the release, refuses one.
- A snapshot's `carry: reference` is used only on the host that recorded it
  (`source.machineID`) and only while the recorded path walks to the recorded fingerprint;
  anything else carries the state alone, with one row naming the path. A survey records no
  tree, and a rehearsal carries each media server's state alone.
- A Jellyfin library is three things: rows in `data/jellyfin.db`, and
  `root/default/<name>/options.xml` plus its `.mblink`, which is what the server actually
  serves. A migration rewrites all three. A Jellyfin-mode Seerr keeps that server's address in
  `settings.json`'s `jellyfin` block.
- `migrate apply`'s pass before an install counts a trimmed config instead of copying it, so
  that app's check waits for the run after the install.
- `box migrate apply` refuses a downgrade before a host with a box is touched, and only when
  there is something to move (`apply.Applied`). A fresh host's one question defaults to yes;
  every question that changes a box already serving defaults to no.

### Tests, the e2e and CI

- `hack/e2e-box.sh migrate-apps` moves the apps `migrate` does not (Lidarr, Prowlarr, Bazarr,
  SABnzbd, Jellyfin, FileBrowser, Seerr, Maintainerr), each seeded and read back through its
  own API. A new app with a migrate rewriter joins one of the migrate scenarios.

- Never edit a `hack/*.sh` while its e2e runs: bash reads a script as it goes. Check with
  `ps -eo args | grep -E '^bash (\./)?hack/e2e'`, never `ps aux | grep '[h]ack/e2e'`, which
  matches its own loop forever.
- Under `set -euo pipefail` a failing `x=$(curl …)` exits with no message: end a capture with
  `|| true` and assert the value. An `awk` that exits on its match kills the command feeding it
  with SIGPIPE.
- The e2e scripts own their kubeconfig (`$S5N_E2E_KUBECONFIG`) and never touch
  `~/.kube/config`. They pre-create only what `box configure` makes on a real host, and fail
  if the category trees exist before install: a proof that prepares its own subject hides the
  bug.
- `hack/e2e-box.sh` passes `--host-guard-plan-only` on every box call that can reach
  bootstrap, and only to the tree's own box, or it writes nftables into the runner's host.
- box under test is built with `-X main.version=<chart version>` and `-overlay` for a
  throwaway signing key; a dev build is `<next patch>-dev.<sha>`, above every published chart's
  `min-box`.
- A tag that exists only inside a kind node cannot be a tag pin: pin `tag@digest` and tag the
  loaded image by digest in the node.
- `hack/release`'s tests clear `GIT_*` in `TestMain`: a rebase's environment otherwise turns a
  fixture's `git init` into the outer repository.
- A pull request into develop whose own commits are only `.md`, `docs/` or `site/` skips the
  e2e (`hack/changes pr`); a push compares against develop's last green run, never its own
  `before`.

## Next work

The order: the 0.7 and 0.8 apps, then box's own dashboard, then migration from swizzin, and
`adduser` (more than one seedbox per box) last. Open work is tracked as GitHub issues.

In parallel, outside this repo: `swizzin/qbittorrent`, the static qBittorrent builds published
as `<qbit>-lt<libtorrent>` for amd64 and arm64.
