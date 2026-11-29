# AGENTS.md — working on s5n

Read `PLAN.md` first. It is the architecture; this file is how to work in the repo.

## What exists (Phase 0 done, Phase 1 in progress)

- `charts/s5n/` — the chart. qBittorrent, Prowlarr, Sonarr, Radarr (HD + optional 4K
  instance per Arr). Storage claims, generated credentials Secret, StatefulSets,
  Services, HTTPRoutes, NetworkPolicies, and `values.schema.json`, which rejects unknown
  keys, floating image tags and malformed values before anything renders.
- `cmd/s5n/` — the one binary the image ships. Subcommands: `wiring` (the Job),
  `qbt-config` (qBittorrent's init container), `version`. It stays stdlib-only (stdlib
  plus `internal/{apps,atomicfile,qbtconf,ttlconf,wiring}`): `box` gets its own binary,
  `cmd/box/`, in the same module, so the Helm SDK and client-go never reach the
  distroless image the Job and the init container run.
- `internal/apps/` — schema-driven HTTP clients for qBittorrent (`/api/v2`), Sonarr and
  Radarr (`/api/v3`) and Prowlarr (`/api/v1`). Every `Ensure…` reads live state, writes
  only what differs, and returns `Created`/`Updated`/`Unchanged`.
- `internal/wiring/` — the reconciler: config, steps, the hardlink proof on `/data` (one
  per distinct download/library pair, since a nested mount can break just one), and
  the receipt published into the `<release>-wiring` ConfigMap (`status.json`,
  `summary.txt`).
- `internal/qbtconf/` — qBittorrent 5 credential hashing and `qBittorrent.conf` editing.
- `internal/seedbox/` — the grant/values contract from `docs/box.md`: loads both files,
  merges them with the grant winning, validates against a chart release's `values.yaml`
  + `values.schema.json`, diffs for `apply`, and edits by splicing one key's bytes so
  comments and indentation survive. Keys box writes itself (the claim names,
  `auth.edge`) go in last, in `Effective`, which has the release being applied:
  `auth.edge` is written only when that release's schema declares it, so a new box
  still applies to every release back to `upgrade-from` (`testdata/chart-0.2.0.*` are
  verbatim from the tag). `grant.go` is the only list of what the grant owns:
  a new values key that decides isolation needs a rule there, and
  `TestGrantKeysAreRealKeys` fails if a rule names a key the chart does not have. Only
  this package, `internal/admission` and `internal/catalog` may import `go.yaml.in/yaml/v3`, and only this
  package the JSON-schema library; `cmd/s5n` must stay stdlib-only.
- `internal/admission/` — the admission contract root writes. `Render` turns one grant
  (namespace, torrent nodePort, Service type) into the params ConfigMap in `s5n-system`
  and the two bindings, reading the blessed list from a chart's `variants.yaml`;
  `UnblessedImages` applies the policies' image rule to pods that already exist, because
  a binding never re-checks a running pod. Pure: no client-go. Its goldens are the
  output of the Python renderer it replaced, and one renders the real `variants.yaml`,
  so re-blessing an image fails a test on purpose.
- `charts/s5n/catalog.yaml` — the catalog manifest: one entry per app under `apps:`
  (description, whether it takes instances, whether configure preselects it, its setup
  questions). Chart-owned beside `variants.yaml`; values cannot override it. A question
  names a user-owned values path only, never a grant key, and its kind (`string`,
  `secret`, `bool`, `transient`) must match `values.schema.json`.
- `internal/catalog/` — reads that manifest as untrusted input: strict decode, 256 KiB
  cap, exactly one entry per app in `values.yaml`, every question key a schema leaf the
  grant does not own. Errors name the entry.
- `internal/setup/` — `box configure`'s decision over `Prompter` (the UI seam) and `PathHost`
  (stat, statfs, mountinfo, mkdir, chown). A re-run asks with the current answers filled
  in and splices only changed keys; nothing is written until the last question; a cancel
  writes nothing and says "oh heck, nvm". `LinePrompt` is configure's plain implementation.
  A box with no apps is an answer: the picker's minimum is zero, `--apps none` is the
  unattended empty list (`--apps ""` is still "not given" and still refused on a fresh
  box), configure says once that nothing runs yet, and `charts/s5n/ci/no-apps-values.yaml`
  keeps a zero-app render validated.
- `internal/say/` — box's one output seam. The flow packages emit events (a phase, a
  plan item, a step that starts and finishes, a timed wait with its budget, a confirm,
  a wiring receipt, a final card) and a reporter decides how they look. `say.Plain` is
  the byte-for-byte transcript every non-TTY, `--plain` and `TERM=dumb` run reads;
  `internal/tui` is the live one. `say.Plain` also owns the plain yes/no prompt
  (`Confirm`, asked as `Ask`); `cmd/box` gives it a reader only when
  `term.IsTerminal(stdin)`, because a character device is not a terminal (`/dev/null`
  is one). Dependency-free on purpose: bootstrap and platform may not import a TUI.
- `internal/tui/` — configure's dialogs and the live reporter: huh behind `setup.Prompter`,
  with box's masthead, accent and step header drawn by box, and the same events above
  drawn with a spinner, wrapped plans and the success card. The only package that
  imports huh, lipgloss or bubbletea. `tui.Decide` picks the UI: no terminal on stdin is
  unattended, `TERM=dumb`, `--plain` or a piped stdout get `LinePrompt` and `say.Plain`,
  `NO_COLOR` keeps the form and the live layout without colour.
- `internal/kube/` — how every host-side client is built: `Config` (a kubeconfig path,
  required, because an empty one would make client-go fall back to `KUBECONFIG`,
  `~/.kube/config` or in-cluster), `ProbeClient` for bytes bootstrap already holds, and
  Helm's `Flags`, each with `rest.NoWarnings` set on the config. It also holds the one
  SelfSubjectAccessReview preflight and the ownership strings (field manager `box`,
  `app.kubernetes.io/managed-by: box`, `part-of: s5n`, the `box-tls-` prefix). With
  `internal/platform`, `internal/release` and `internal/bootstrap` (clientcmd only, for
  the no-current-context refusal), the only packages that import Helm or client-go;
  only `cmd/box` links them.
- `internal/wait/` — the one deadline-and-poll loop (`Until`, `UntilClock` with an
  injected clock). A new wait brings a budget, a poll interval and its own sentence,
  never a loop. An error ends the wait; a site that retries a refusal keeps the last one
  itself and reports it only when nothing answered (check `Waited.Done`).
- `internal/atomicfile/` — the one atomic write: temp file beside the target, fsync,
  chmod, rename, fsync the directory. The grant and values edits, the cluster record and
  `cmd/s5n`'s two config writes use it; each caller creates the parent directory with
  its own mode.
- `internal/release/` — `box apply`'s decision over `ChartSource`, `ReleaseClient` and
  `Confirmer`, with the Helm v4 implementation in `helm.go`. It creates a missing
  seedbox namespace (Pod Security `restricted`, managed-by `box`) before the first
  volume, and removes only the volumes it created if a run fails before the release.
  box pulls its chart by version from `oci://ghcr.io/swizzin/charts/s5n` (`oci.go`,
  `chart.go`) through `fetch.Transport`, with the archive size cap outside the retry so
  every attempt's body is capped; `minbox.go` is the chart's `box.s5n/min-box` rule,
  refused before any cluster client opens.
- `internal/bootstrap/` — the cluster decision, and on a clean host the k0s
  installer: the release and its sha256 per architecture are pinned in `policy.go`, the
  download is verified and renamed into `/usr/local/bin/k0s`, then `k0s install
  controller --single` and `k0s start`, and bootstrap waits for `/readyz` *and* a Ready
  node before it records the cluster. After a failure it names what it left and the
  undo (`k0s stop; k0s reset`); it never runs the reset. A record is re-probed, never
  trusted: the full probe chain and every gate run again on the cluster it names. An
  explicit path never replaces it: `--kubeconfig`/`KUBECONFIG` naming the record's own
  kubeconfig is the recorded re-run, and any other file stops before a probe or write,
  naming the record file (`RecordStore.RecordPath()`). Candidates carry
  `DistributionOwned` (`source.go`): a distribution-owned kubeconfig that exists but
  fails `/version` or the SSAR blocks the install, while a dead `~/.kube/config` or a
  dry run's remote skip does not. The host scan includes the kubelet binary and unit.
  The prober and the readiness check build their client through `kubeClient`, which
  refuses a kubeconfig with no current-context by name (box never picks a context) and
  then calls `kube.ProbeClient`, so tokens, tokenFile, client certificates and exec
  plugins work as under kubectl and as for box's writers.
- `internal/platform/` — bootstrap's write half. It applies only what the decision says
  to install: Envoy Gateway from its OCI chart, MetalLB (the node's InternalIP as a /32
  pool, L2 advertisement), cert-manager from its OCI chart (CRDs and
  `config.gatewayAPI.enabled`) with box's ClusterIssuers `s5n-letsencrypt` and
  `s5n-selfsigned`, the GatewayClass and Gateway, the admission policy. It prints the
  plan, checks RBAC with SelfSubjectAccessReview for create *and* patch
  (`kube.VerbApply`: box writes by server-side apply, which a re-run authorizes as
  patch), asks once, then writes with bounded readiness waits. A release already at its
  pin is verified, never upgraded (`AtPin`: semver, so `1.9.3` and `v1.9.3` are one
  pin, and `+k0s.N` build metadata is compared explicitly), so a re-run makes no Helm
  revision. An existing cert-manager is used only when its webhook answers, it is at
  least 1.15 and its controller has Gateway API enabled; one without it stops bootstrap
  naming the setting. `certificates.go` is root's TLS for a run: every decided host's
  port-80 listener, its no-login Allow and its Certificate in `s5n-gateway` are written
  first, one wait covers all of them under a single `CertificateTimeout`, then each Ready
  host gets field manager `box-tls-<host>` listeners `https-<host>` (443) and
  `http-<host>` (80, routes from `s5n-gateway` only) as a partial Gateway, plus the port-80
  redirect. A host that is not Ready keeps only port 80 and gets the warning, so a run waits
  at most one timeout whatever the number of names. Ready means Ready for the Certificate's current
  generation (`CertificateStatus`): cert-manager leaves the previous certificate's
  `Ready=True` in place until it reconciles a new spec, so a move to another issuer must
  not read as done before the new certificate exists. The generic `http` listener is `gateway.yaml`'s
  (manager `box`) and no TLS apply touches it. Every chart fetch (platform or apply)
  runs Helm on a private, empty home: settings
  built as a literal inside a 0700 temp dir removed when the fetch ends. Never
  `cli.New()`, never `repo.FindChartInRepoURL` (it writes into helmpath's
  environment-derived cache), so root's Helm environment can't redirect, cache or break
  what box installs.
- `internal/fetch/` — the retrying transport for every bootstrap download and `box
  apply`'s chart pull: GET/HEAD only, on 5xx/429 or a refused, reset or timed-out
  connection, four attempts at 1s/2s/4s, ctx honoured. A 404 or a certificate error is
  the answer on the first try.
- `internal/hostconf/` — root's config `box.yaml`, beside the record
  (`/etc/s5n/box.yaml`, 0600: `update.timer` on|off, `update.interval` 15m or more,
  default 1h, `update.hold-box`, `notices.url`), and the timer's two systemd units. Stdlib
  only: a hand-written strict two-level parser (an unknown key, a bad value or a repeat stops
  the command naming file, line and key), the template bootstrap writes once and never
  rewrites, `SetNoticeURL` splicing one line, `Redact` = scheme://host. The units
  `box-update.{service,timer}` (0644; oneshot, `TimeoutStartSec=0`; OnBootSec 10min,
  OnUnitActiveSec 15min, RandomizedDelaySec 10min) run `box update --timer --record …
  --grant … --values …`, with no chart repo and no dev flags. systemctl runs only as root on
  a host with `/run/systemd/system`; `--unit-dir` (a `takeDevFlag` switch) writes the files
  and runs none; any other host gets one line naming the cron command.
- `internal/hostroot/` — the one spelling of box's host paths: `Dir` (`/etc/s5n`),
  `RecordPath`, `ConfigName`, `SeedboxDir`, and `LegacyDir` (`/etc/swizzin`).
  `bootstrap.RecordPath`, `seedbox.GrantDir` and `hostconf.FileName` come from it. `Look`
  answers what an old host means: files only at the old root refuse (the `mkdir`/`mv`,
  checked first), both roots read the new one and name the stale copy once, and a run
  whose `--record`/`--grant` name another directory is left alone. `cmd/box/hostfiles.go`
  asks once per process, at the top of bootstrap, configure, apply, update, status, rollback
  and migrate apply.
- `internal/archive/` — the one snapshot file: tar + gzip, the manifest last with a size
  and sha256 per entry, 0600, refuses an existing path; `Create` streams a tree in
  (`AddFile`, `AddTree`, skipped kernel links and a running app's own socket or fifo
  reported) and `Open` verifies then extracts
  0700/0600, refusing a missing/truncated archive, an entry the manifest does not name
  (and vice versa), a bad size/sum, an absolute path, `..`, a link that leaves the tree,
  a device/fifo/hardlink/socket. Its mode says what apply may do with it: `survey` (plan +
  report + source, no `config/`), `rehearsal`, `final`. Migration snapshots and `box backup`
  are this file; `restore`
  is `migrate apply` of one. It is not `internal/snapshot/`, which is the per-app state
  an image update rewrites.
- `internal/linktree/` — the one rule for a symlink in a copied config tree: an inside
  link is carried (an absolute one written relative), a kernel-filesystem link is
  skipped, one that leaves the tree is refused. `internal/migrate/apply`'s staging copy
  and `internal/archive` both call it.
- `internal/migrate/bundle/` — the shape inside a migrate snapshot (plan.yaml, report.txt,
  source/, config/<instance>/): `migrate-<UTC yyyymmddThhmmssZ>-<mode>.tar.gz` in
  `/var/lib/s5n/migrate/` (0700, box-made only), never written over; `Newest` is what apply
  picks with no file named (surveys skipped).
- `internal/migrate/discover/` — the read half of `box migrate`. It reads every pod template
  nothing owns above it (Deployment, StatefulSet, DaemonSet, an ownerless ReplicaSet, a bare
  Pod) from a live cluster or from saved manifests, and each app's config and data root off
  the host through a read-only `fs.FS`, and it writes the plan's defaults: the addresses the
  apps reached each other by (Services in every DNS form, a Service's cluster addresses, an
  Ingress host and path; a host serving several apps resolves by the longest path prefix),
  the domain (the one Ingress name, or the domain several share), the blessed variant a
  source image already is (`Options.Variants` is the chart's variants.yaml, parsed by
  `internal/admission`, never a second list), a single node's name as `source.host`, and the
  uid:gid every planned app agrees on as `source.owner`. `Source.Pods` and `Nodes` (with the
  kubelet version) are what `stopped.go` and cutover's reset recipe read; there is no second
  pod lister. It opens no app's stored config: the rewriters do that, on a staged copy.
- `internal/migrate/rewrite/` — the contract between migrate and the per-app rewriters.
  `Check` writes nothing and `Write` makes exactly what the `Check` before it reported.
  `Uncovered`/`Unclassified` are gaps and block; `Left` is a decision that blocks nothing
  (a disabled client, a client of a type box does not run, a database column that names two
  apps), carrying the reason only; `Defaults` is a proposal for the one app a field can only
  mean (a PeerBanHelper qBittorrent downloader is the box's qBittorrent). Only `apply.Settle`
  turns those into plan rules.
- `internal/migrate/apply/settle.go` — the read-only pass before an install: every rewriter's
  `Check` over a private copy of each app's config, and a new plan in which every value the
  checks did not settle is a rule with `default: true` and a one-line `why` naming the action.
  A rewrite is written only where a rewriter's `Defaults` names the app; everywhere else the
  rule is an identity, "left as it is". `Settled` is the called-out list, grouped by decision
  (`Lines()` is the report.txt block). A hand-written rule is never edited or shadowed, and
  the caller's plan is never modified. `discover` and `cutover` run it over the source's own
  config directories before they write a snapshot, so the plan they write is Settle's plan;
  every default the plan carries (discovery's pod-address rules too) is called out, a guided
  run asks about each address (`Decide` writes the answer in; a path default is shown but
  not asked, identity being its only answer), and an unattended run takes them all and lists
  them as its last screen. `plan.Defaults()` is what `box migrate apply`'s confirm shows,
  with each rewriter's `Left` lines.
- `internal/notice/` — the one JSON body a notice posts (`text` == `content` == one
  sentence, plus event, box, seedbox, from, to, apps, gate, error, command) and the
  readiness-flip comparison. Stdlib only. `internal/update` fires `Notify` events and builds
  no sentences; `cmd/box` posts them (10s, one attempt; a failure is one warning, never a
  failed update).
- `install/platform/` — the manifests box installs (`gateway/`, `admission/`,
  `cert-manager/`'s issuers), each with its `embed.go` beside the file, because go:embed
  can't reach a sibling tree. The bytes box compiles in are the bytes the e2e applies;
  product code never imports `hack/`. `versions.yaml` is the one file every version box
  installs (k0s and each platform chart): box reads it through `embed.go` beside it
  (package `platformassets`), the e2e through `go run ./hack/versions`. A new platform
  component adds a key there with its `# renovate:` comment, never a Go constant and
  never a literal in `hack/`. `.github/renovate.json` watches it and the digest-pinned
  test images in `hack/`, with no automerge.
- `cmd/box/` — the host CLI. `bootstrap` decides the cluster, installs k0s when there
  is none, applies the platform layer, then runs configure for root in the same process
  with configure's flags (`--record` moves the record off `/etc/s5n/cluster.yaml` for the
  non-root e2e); `configure` asks a seedbox's questions, writes the two files and hands over
  to `apply`; `apply` loads root's grant and values, checks them against the chart's
  schema, diffs against the deployed release, confirms, installs or upgrades release
  `s5n` in the grant's namespace, and prints the wiring receipt. `init` is `configure`'s
  first name, kept as a hidden alias: it runs `configure`, its run log is named
  `configure`, and no help page lists it. `migrate` is three verbs
  over one snapshot: `discover` writes a survey (or `--rehearsal`, with configs) and changes
  nothing; `cutover` proves every planned app stopped (`discover/stopped.go`: no replicas and
  no pod left, Terminating counts as running), writing a survey first when it refuses, then
  writes the final snapshot and either continues into the install or, with
  `--replace-cluster`, stops with the source distribution's reset and the next command;
  `apply [<snapshot>]` runs a final snapshot, and on a host with no `/etc/s5n` record it is
  the installer: bootstrap, the platform, then configure answered from the plan (`--apps none`,
  the data root, the owner; `setup.Options.Adopting` keeps configure's empty-box line quiet) with
  only the domain, the login, the password and the config path from flags
  (`--box-namespace` names the target). Every verb takes `--values`; discover and cutover
  load the chart (the blessed variants are the chart's). client-go's klog never reaches the
  terminal: it writes nowhere until a command opens its run log, then into it,
  `client-go: `-prefixed and redacted like every other line (`cmd/box/clientlog.go`); a
  command that opens no output, such as `status`, keeps no log.
- `Dockerfile` — static binary on distroless; the image the wiring Job and the
  qBittorrent init container run.
- `hack/grab-test.sh` — the end-to-end grab: a local mock indexer (`hack/mock-indexer.py`,
  `hack/make-torrent.py`) serves one synthetic torrent, Prowlarr syncs it to Sonarr,
  Sonarr grabs it into qBittorrent, and the test completes the download on disk so
  Sonarr does a real import. It asserts `nlink == 2` on the imported file. Opt-in, not
  part of CI: it needs TMDB/TVDB metadata, and everything it handles is synthetic
  (ffmpeg noise filed under a public-domain work).
- `hack/e2e-kind.sh` — the acceptance test. Creates a kind cluster, installs Envoy
  Gateway (which brings the Gateway API CRDs) and MetalLB (L2, with a small pool carved
  from the kind docker network), enforces Pod Security `restricted`, builds and loads the
  image, installs the chart, then asserts: pods Ready, routes Accepted, every app answers
  through the Gateway's LoadBalancer address, the peers Service gets its own
  LoadBalancer address and accepts a TCP connect, `/data` hardlinks work, NetworkPolicy
  allows Prowlarr→Sonarr and blocks an outside pod, the wiring Job connects everything,
  and a second `helm upgrade` performs **zero writes** with app state identical before
  and after. The 4K Radarr runs on category `4K/Movies`, so a nested category meets real
  qBittorrent and a real Arr root folder on every run. `--keep` leaves the cluster up.
- `hack/e2e-box.sh` — the same install done by box instead of helm, through `box
  bootstrap` on three kind clusters: `fresh` (box installs the whole platform; Pebble in
  the cluster proves HTTP-01 through the Gateway: HTTPS answers, port 80 redirects, a
  forced renewal goes through the redirect with a new serial, each listener has one
  owner in managedFields, port 80 is sampled during a second bootstrap, and a host
  with no certificate is still served on plain HTTP), `preinstalled` (MetalLB already
  there, so box adds none; the self-signed issuer, then the move to the ACME issuer:
  CoreDNS answers every name it installs, every host's serial must change, and configure's two
  re-runs fail past a budget under `CertificateTimeout`) and `foreign-gateway` (Gateway API
  v1.6.3 + NGINX Gateway Fabric 2.8.1: bootstrap refuses it by class and controller,
  writes nothing, and refuses the same way on a re-run). `fresh` and `preinstalled`
  assert a second `--yes` run changes no Helm revision, spec or label (spec and
  labels, not resourceVersion: controllers rewrite status). `fresh` also runs configure's
  no-op re-run, a one-key `box apply` edit and a `helm uninstall` that keeps the
  claims, and ends by turning every app off with `box configure --apps none`: the receipt is
  ok with no writes, no app pod is left, and `box status` still names the deployed
  release. Platform versions come from `hack/versions`. `all` (the default) runs the
  three and prints each wall time. The chart is packaged from the same commit, pushed to a
  distribution registry container on 127.0.0.1, and pulled by box through
  `--chart-repo`/`--chart-version`; there is no local-chart flag. box under test is
  built with `-X main.version=<chart version>`, and the run fails on the dev-build
  notice. CI runs each scenario as its own job.
- `hack/render-grant/` — `internal/admission` as a command, the e2e's caller until
  `box adduser` exists.
- `hack/changes/` — whether a push needs the e2e: `changes e2e BASE HEAD` prints
  `e2e=true|false` with the reason on stderr. It skips only when every changed path is a
  `.md`, under `docs/` or under `site/`, and runs the e2e on a first push, a force push or
  an empty diff.
  CI passes develop's last green run as BASE, never the push's own `before`.
- `.github/workflows/ci.yaml` / `test.yaml` — every PR and push to main or develop, every
  job at once: gofmt/vet/`go test -race`, golangci-lint over what the branch adds since
  develop, `hack/validate-chart.sh` on 1.30/1.34/1.37, the release rehearsal,
  `hack/e2e-kind.sh`, and `hack/e2e-box.sh` as one job per scenario (`fail-fast: false`).
  The e2e jobs wait only for `changes`: a push to develop that is documentation only since
  develop's last green run skips them (`hack/changes`); main, pull requests and the
  post-release develop run always run everything. A newer push cancels a pull request's or
  develop's running run, never main's. Each compiling job restores its own Go build cache
  (`go-test`, `go-lint`, `go-build`); setup-go's cache is off, because it keys on go.sum
  alone and the first job to finish saved an empty entry every job then hit. Actions are
  pinned by commit SHA.
- `.github/workflows/release.yaml` — a `v*` tag publishes the image (amd64 + arm64,
  digest captured), the chart with that digest stamped into the packaged copy and
  validated before `helm push`, then box's binaries and `sha256sums.txt` as a GitHub
  release. It fails unless Chart.yaml's version and appVersion equal the tag. Nothing
  publishes from a branch.

## Commands

```sh
gofmt -l . && go vet ./... && go test ./...
golangci-lint run ./...       # .golangci.yml; CI fails only on what a branch adds since develop
hack/validate-chart.sh 1.30.0  # helm lint + kubeconform for every charts/s5n/ci/*-values.yaml
docker build -t s5n:e2e .     # what the e2e uses
hack/e2e-kind.sh              # full smoke; needs docker, kind, helm, kubectl
hack/e2e-box.sh [fresh|preinstalled|foreign-gateway|all]  # through box bootstrap; same needs
go run ./hack/versions        # the platform pins box installs; the e2e reads them here
go run ./hack/changes e2e <base> <head>  # whether CI would run the e2e for that range
```

Run lint + kubeconform against 1.30, 1.34 and 1.37 before every commit. Run the e2e before
calling any chart change done. A change is not done until the e2e prints PASS.

`helm template` renders the wiring Job but *not* the API-server egress policy, because that
one needs a live `lookup`. The e2e asserts the policy exists in the cluster.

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

- Every help page is in `cmd/box/help.go`. A command's summary is one sentence. A flag's
  text says what its value is and what the default is. Mechanism, rationale and history go
  in `docs/box.md`, never in help.
- Every flag that takes a value shows a placeholder (`--puid <uid>`). Common flags come
  first, and plumbing goes under Advanced. Each page ends with examples and a `Docs:` link.
- s5n is the platform and box is the command: "onto s5n", "a box", "`box configure`".
- A PR that adds, removes or changes a command or flag also updates, in the same PR, its
  help page, the site page linked from the `Docs:` line, and `docs/box.md` where it
  describes the behaviour.
- The site reads what the chart holds (apps, addresses, images, rollback files, versions)
  at build time. Never copy those facts into a page.

## Invariants — do not break these

1. **One release = one namespace = one seedbox.** No hardcoded release names, namespaces,
   ports or paths. A second release in another namespace must install cleanly.
2. **Distribution-agnostic.** Nothing may depend on k0s, k3s or kind specifics.
   `kubeVersion` in Chart.yaml is a floor, never a pin. No Ingress objects; HTTP is
   Gateway API `HTTPRoute` only (ingress-nginx is retired).
3. **The data contract.** Every app mounts the same data claim at `/data`
   (`/data/downloads/<category>`, `/data/media/<category>`) and its config at `/config`
   via `subPath: <instance-name>`. Never add a second data mount, a remote path mapping,
   or a per-app data volume. That is what keeps hardlinks working. The claims are not
   the chart's: `storage.{data,config}.existingClaim` name claims that already exist, and
   `storage` accepts nothing else (no hostPath, storage class or size). box creates the
   static PV and claim from the grant's `storage.<kind>.path`; a plain `helm install`
   brings its own. No CSI or provisioner: a volume per claim splits `/data`. A category
   is one qBittorrent category and one directory name in each tree: letters, digits,
   `.`, `_`, `-`, and at most one `/` for a subcategory (`4K/Movies`). It lives only in
   `wiring.json`, never in an object name, label or port name; the wiring Job creates
   the intermediate directory in both trees, owned like the leaf. The schema accepts
   the names an existing seedbox already uses, because migrate renames nothing.
4. **Pod Security `restricted` must admit every pod.** No hostPath in pod specs (the only
   hostPath is in the static PV box creates), no hostPort, no hostNetwork, no privileged,
   no root. Security contexts come only from `s5n.podSecurity` / `s5n.containerSecurity`
   in `_helpers.tpl`; do not write ad-hoc ones in templates.
5. **One pod spec.** `workloads.yaml` is the only place an app pod spec is written.
   Per-app differences are values (`apps.<name>`), or a small `if eq $inst.app` branch when
   unavoidable. Adding an app = a values entry plus its `apps.<name>` definition in
   `values.schema.json`. `s5n.instances` derives the workload list from those keys, so
   no template edit is needed for a generic app; an app that acts like an Arr also
   needs its kind in `internal/wiring` and its peers in `networkpolicy.yaml`. The wiring Job and the qBittorrent init container are separate
   templates because they are not app replicas.
6. **Images are blessed variants, pinned by tag + digest.** Each app's image comes from
   `charts/s5n/variants.yaml` (chart-owned, read with `.Files.Get`), never from values.
   `apps.<app>.image.variant` names one and may pin a tag or digest inside that variant's
   repository; `values.schema.json` rejects `repository`. No `:latest`, no `:rolling`,
   no keel, no arbitrary registry.
7. **No secrets in values, ConfigMaps, the repo, or logs.** Credentials live in the Secret
   (`secret.yaml`, preserved across upgrades via `lookup`). The wiring config points at
   *file paths* in the mounted Secret, never at values. One exception, by design: a
   *transient* answer (the Plex claim token, which expires minutes after issue) reaches
   one apply through `release.Options.AfterConfirm`, is never written to either file and
   is dropped from diffs by `Options.TransientKeys`. Helm stores the values it renders,
   so it sits in the release Secret until the next apply.
8. **Enterprise features stay out** (quotas, metering, multi-tenancy, SSH, shells).
   See PLAN.md "Non-goals".
9. **Nothing personal or private enters the repo.** Commit identity comes from the repo's
   git config; never override it. No personal names beyond the maintainer's handle, no
   real hostnames, IPs, domains, cluster names or details of anyone's own infrastructure,
   in code, docs, examples, test fixtures or commit messages. Use `example.com` and
   generic names.
10. **Secrets never round-trip through an API.** Sonarr, Radarr and Prowlarr return
    passwords and API keys masked (`********`). An `Ensure…` compares only fields it may
    compare, never treats a masked value as a difference, and never writes one back. The
    proof that the secret still works is the app's own `/test` endpoint — called *before*
    the write, with the existing `id` carried, or Arr reports "Name should be unique"
    against the object being tested.
11. **The wiring Job owns narrowly.** It owns only objects it created, and on them only
    the data-contract fields (host, port, credentials, category, save paths, hardlink
    import). An update is the *live* object with those fields overlaid, never a fresh
    schema template, so a user's other settings survive every upgrade. Objects the user
    added are never touched. Ownership is the object id recorded in the `<release>-wiring`
    ConfigMap (`owned.json`): on the first run an existing object with the expected name
    is adopted, and after that the id is authoritative, so a rename is the user's
    business. A drifted owned field is restored and the receipt names the old and new
    value; a deleted owned object is recreated and reported. If the ConfigMap is gone,
    fall back to adoption by name. A failed *read* of it is not "gone": the run stops
    and the existing record is left alone, because adopting by name after an API blip
    would duplicate a renamed client and then record the duplicate.
    **Never use tags as the ownership marker.** In Sonarr and Radarr a tag on a download
    client restricts it to series/films carrying that tag, and in Prowlarr a tag on an
    application restricts which indexers sync to it. A marker tag would silently stop
    grabs and indexer sync.
12. **The grant is enforced in the cluster, not only by box.** Root installs
    `install/platform/admission/policy.yaml` at bootstrap and binds both policies per user
    namespace at adduser, with params in a ConfigMap in the root-owned `s5n-system`
    namespace: never the user's namespace, never a global binding (root's own seedbox is
    unbound). The blessed repository list is generated from `variants.yaml`; there is no
    second list in Go, `install/` or docs. Changing a policy or its params means changing
    the e2e admission asserts in the same commit.
13. **box apply writes only what it showed.** The files are loaded, merged and checked
    before a cluster client exists, so a refusal (grant key in values, schema violation,
    no chart, no cluster) opens no connection, and an empty diff returns before Helm is
    called. The diff compares the effective values (chart defaults, then values, then
    grant) with the values Helm stored on the deployed release. Tests assert the client
    was never opened, not just the message. A first install's plan names the namespace
    box will create; a volume this run wrote is removed if the run fails before the
    release, and a pre-existing volume never is.

## Gotchas already hit

- box trusts the kubeconfig path `box bootstrap` recorded, not the cluster behind it:
  changing that file's current-context retargets `apply`. No cluster identity check yet.
- A release named `s5n` that box did not install is adopted, and Helm stored only the
  flags it was given, so the first apply shows box's whole model as added. A release
  left `failed` makes `apply` refuse (`exists but is not deployed`): recover with
  `helm rollback`, never by deleting release Secrets.
- The chart's `lookup "v1" "Endpoints"` (`templates/networkpolicy.yaml`) makes client-go
  print a deprecation line through klog. `internal/kube` sets `rest.NoWarnings` on every
  config it hands out (`Config`, `ProbeClient`, Helm's `Flags`), never process-wide, so
  box's output stays its own; `hack/e2e-box.sh` greps apply output for klog lines.
- A ValidatingAdmissionPolicy takes effect a moment after its binding is created and
  never re-checks running objects. An e2e that asserts a denial right after `kubectl apply`
  races the binding: poll for a dry-run denial. A pod admitted before the binding keeps
  running, but its next replacement is refused.
- A VAP resource rule for `pods` does not match `pods/ephemeralcontainers` (`kubectl
  debug`); name the subresource. On it, `object` is the whole Pod, so a pre-binding pod
  still running an unblessed image cannot be updated or debugged until it is replaced.
- CEL in a VAP is type-checked against every kind in `matchConstraints`; one policy can't
  read Service and Pod fields behind a ternary without permanent warnings. One policy per
  resource shape.
- `--set apps.sonarr.instances[1].enabled=true` replaces the whole list, so the render
  fails the schema; use a values file (`charts/s5n/ci/`). And kubeconform reports
  "0 resources" as success, including for a path without a `.yaml` extension.
  `hack/validate-chart.sh` fails unless every rendered object was validated.
- Helm templates are not valid YAML. Editors/linters that YAML-validate `templates/*.yaml`
  will refuse them; that is expected — write templates with a script, not a YAML-aware
  editor.
- `values.schema.json` is validated by Helm with gojsonschema, whose regexes are Go RE2:
  lookahead such as `^(?!latest$).+$` fails the metaschema check. Express "not this tag"
  as `"not": {"enum": ["latest", "rolling"]}` instead.
- `lookup` returns nothing under `helm template` / `--dry-run`, so offline renders show
  fresh credentials every time and omit the API-server egress policy. Only a live
  install/upgrade preserves credentials or renders that policy.
- Arr apps get their port, URL base, API key and auth mode from env
  (`SONARR__SERVER__URLBASE`, `SONARR__AUTH__APIKEY`, ...). qBittorrent has no URL base,
  so its HTTPRoute uses a `ReplacePrefixMatch` rewrite.
- Arr readiness is `GET <urlbase>/ping` (no auth). qBittorrent's API answers **403 on
  every endpoint, including `/api/v2/app/version`, until you log in** — a readiness probe
  must accept any status, or the Job waits forever.
- qBittorrent 5 keeps settings in sections: `[WebUI] Password_PBKDF2`, not
  `[Preferences] WebUI\Password`. The hash is PBKDF2-HMAC-SHA512(password, salt 16 B,
  100 000 iterations, 64 B) stored as `"@ByteArray(<salt-b64>:<hash-b64>)"`. Its image
  only generates a config when the file is *absent*, so the init container writes the
  whole `[WebUI]` section (Address, Port, ServerDomains, HostHeaderValidation,
  LocalHostAuth, whitelist, CSRF), not just credentials.
- qBittorrent's image re-applies its own save path at runtime, so seeding
  `qBittorrent.conf` is not enough: a fresh install still reports `/config/Downloads`,
  which is on the config volume and can never be hardlinked. The wiring Job sets
  `save_path`, `temp_path` and `use_category_paths_in_manual_mode` through
  `app/setPreferences` after the app is up, then reads them back and fails if they did
  not stick (`setPreferences` answers 200 either way). Paths are compared exactly, not
  by prefix: `/data/media` is under `/data` and still wrong. That step is what makes
  the data contract true rather than aspirational.
- The session keys are QSettings-escaped in the file: `[Preferences]` with
  `Session\DefaultSavePath` (two backslashes on disk), not a `[Session]` section.
- Never retry a rejected qBittorrent login: five failures ban the client IP for an hour,
  and the ban answers 403 on everything, which looks like a routing fault.
- NetworkPolicy is evaluated *after* kube-proxy DNATs a Service, so the wiring Job's
  API-server rule needs the `kubernetes` Endpoints IPs and the endpoint port (6443 on
  k0s/k3s/kind, 443 behind a load balancer), not the ClusterIP alone. The chart looks up
  both and falls back to `networkPolicy.apiServerCIDRs`.
- Secrets mounted into a pod are owned root:fsGroup, so `defaultMode: 0440` is what a
  non-root process can read. `0400` locks it out.
- Prowlarr does not default an indexer's `enable` to true on create, and a disabled
  indexer is silently absent from the Arr's searches — no error, no results.
- Sonarr and Radarr reject a release whose parsed title is not the series/film being
  searched for, and refuse to import a file with no audio track or a runtime far below
  the episode's (it reads as a sample). A test fixture has to look like the real thing.
- The wiring Job is a Helm hook, so it is not a tracked release resource:
  `helm upgrade --wait` waits for it, `helm rollback` does not revert its ConfigMap
  changes, and `helm uninstall` leaves `<release>-wiring` behind.
- Pod template labels must not duplicate keys from `s5n.labels`
  (`app.kubernetes.io/instance` is already there).
- Host directories must exist and be owned by puid:pgid *before* install; the PV uses
  `type: Directory`. `box apply` stats both paths and refuses before any write if one is
  missing; `--paths-in-node` skips that only for the kind e2e, whose paths are inside the
  node. `box configure` creates them on real hosts: it asks first in guided mode (a disk that
  didn't mount leaves an empty directory on `/`) and refuses a missing path unattended.
- A kubelet creating a missing `subPath` makes it root-owned, so the app starts and can't
  save its settings. `box configure` creates `<config>/<instance>` for every enabled instance,
  owned puid:pgid; the data categories stay the wiring Job's, which creates them as puid
  before qBittorrent or any Arr is touched (`internal/wiring/dirs.go`), because an Arr
  refuses a root folder whose directory doesn't exist. One receipt line per directory,
  `ok (created)` or `ok (exists)`.
- The hardlink proof doesn't create the directories it checks. A proof that prepared its
  own subject is what hid the empty-data-path first install. `hack/e2e-*.sh` pre-create
  only what `box configure` makes on a real host (the data and config roots,
  `config/<instance>`), and both fail if the category trees exist before install.
- `box configure --puid/--pgid` track whether the flag was given: the default comes from the
  invoking user, and a re-run keeps the grant's ids instead of re-chowning to whoever ran
  it.
- A fresh cluster has no seedbox namespace. `apply` checks with a SelfSubjectAccessReview
  and refuses before any write when the kubeconfig can't create one (a user's is
  namespace-scoped; root makes it at `adduser`). An existing namespace is never
  relabelled; one whose `enforce` isn't `restricted` gets a warning, not a change.
- huh's accessible mode silently returns an empty secret when its reader isn't a real
  terminal, so box never uses it. A huh form knows nothing of the flow: box prints the
  masthead, step counter and breadcrumb itself, and Esc has to be added to
  `huh.KeyMap.Quit`.
- `os.File.ReadDir(n)` with n > 0 reports the end of a directory as `io.EOF`, not nil;
  a probe that doesn't swallow it reads every empty directory as a failure.
- The e2e scripts own their kubeconfig (`$S5N_E2E_KUBECONFIG`, default
  `~/.cache/s5n-e2e/kubeconfig`): kind rewrites the file it's given and leaves no
  current-context after a delete, so they never touch `~/.kube/config`. Point
  `KUBECONFIG` at that file to reach a `--keep` cluster.
- MetalLB's webhook endpoint can be Ready while the server still refuses connections, so
  the e2e retries the pool apply rather than trusting the endpoint.
- The LoadBalancer probe is the Gateway's own status. After applying the Gateway, box
  gives it 15s (`AddressTimeout`): AddressNotAssigned with no address installs MetalLB.
  Anything else at 15s (Envoy reports NoResources while its proxy starts, with the
  address already assigned) is still settling and gets the rest of 60s
  (`ProbeTimeout`) before box judges; anything but Programmed then stops bootstrap.
  External mode gets the whole 60s at once. A cluster box has just installed (k0s
  hands out no addresses) gets MetalLB without the question.
- An address isn't a working platform. box sends an HTTP GET to `http://<address>:80/`
  from the host and stops, naming the address, if nothing answers; an empty Envoy's 404
  passes.
- box supports only Envoy Gateway: a GatewayClass counts only when its controller is
  `gateway.envoyproxy.io/gatewayclass-controller`. Any other Accepted class stops
  bootstrap before the record or any write, naming the class and its controller; there
  is no feature check and no override, and a record still carrying
  `assumeGatewayFeatures` is refused by name. On k3s with Traefik the stop names
  `--disable=traefik`. An Accepted Envoy class beside a foreign one is used and the
  foreign one left alone.
- box always applies its own Gateway `s5n-gateway/s5n` on the class it chose. It writes
  GatewayClass `eg` only when it installs Envoy Gateway and never rewrites another
  controller's class. Platform Helm releases carry `app.kubernetes.io/managed-by=box`;
  an unmarked release of the same name is the operator's and is never upgraded.
- A recorded GatewayClass is kept only while the cluster still serves it (Accepted, by
  Envoy Gateway's controller). A vanished non-`eg` class, or a missing class while another
  implementation is accepted, stops rather than moving the routes; a vanished `eg` with
  no accepted class is box's own implementation missing, and is reinstalled. A record
  whose kubeconfig no longer answers stops naming it, and never falls through to the
  k0s installer. The record path never rewrites the record.
- A fresh k0s node is Ready only after its kube-router CNI pod starts, so readiness is
  `/readyz` plus a Ready node; `/readyz` alone is early.
- k0s in a container whose root is overlayfs needs `/var/lib/k0s` on a real filesystem:
  containerd's overlay snapshotter can't nest (`mount source: overlay … invalid
  argument`).
- box never changes a static PV in place. A PV of box's name that backs another path or
  claim, or a claim pinned to another volume, is refused with both sides named. The
  pre-claims chart named its PV `<ns>-<fullname>-<kind>`, the same as box's for release
  `s5n`, but bound to the old claim, so an existing install refuses until `migrate`
  adopts it.
- The torrent port is a LoadBalancer Service by default (31111): with MetalLB on the
  platform layer it gets its own address, no hostPort. NodePort stays available (it must
  then sit in the cluster's NodePort range, 30000–32767 by default); `nodePort` is only
  rendered for NodePort.
- The Gateway's proxy runs wherever its implementation puts it: Envoy Gateway in the
  controller's namespace (`envoy-gateway-system`), NGINX Gateway Fabric v2 in the
  Gateway's own. So `networkPolicy.gatewayFrom` is box's (a key no file may set),
  derived on every apply from the Service holding the Gateway's address; a node address
  becomes an ipBlock /32. Never assume `envoy-gateway-system`.
- MetalLB `allow-shared-ip` cannot share one address between the Gateway's Service and
  the peers Service the way PLAN once hoped. Envoy Gateway's proxy Service and the peers
  Service are both `externalTrafficPolicy: Local` (needed to keep real peer source IPs),
  and MetalLB only shares an IP between Services that are both `Cluster` or select the
  exact same pods. Both-Local with different selectors → the second Service gets
  `AllocationFailed` ("can't change sharing key … address also in use by …") and no IP.
  Both-`Cluster` shares the IP, but kube-proxy SNATs peer traffic at the node (conntrack
  shows the pod replying to the node's IP, not the peer's), so qBittorrent loses real
  peer IPs. The e2e gives the two Services separate pool addresses; a single-IP VPS must
  solve this some other way.
- Sonarr/Radarr/Prowlarr's `PUT`/`POST` on `downloadclient`/`applications` run the same
  validation as the UI's save button — a warning (e.g. an unused but still-present field,
  or a value the schema flags but does not hard-reject) can fail the request outright. The
  real API accepts `?forceSave=true` on those calls to save anyway, same as the UI's own
  "Save Anyway" prompt; the e2e's hand-edits through the app APIs use it so a test
  fixture's quirks do not block the thing actually under test.
- Overlaying owned fields onto the *live* object (instead of a fresh schema template) means
  a masked secret (`********`) is never read as the live value — `MatchesFields`'s masked-value
  skip still matters, but the overlay itself goes one step further and never even compares a
  secret field; it always writes the spec's real value over whatever was there, masked or not.
  The one failure mode to watch for is the reverse: never write the *masked placeholder* back
  as if it were the secret. Since the overlay source of truth for a secret field is always
  `spec.Password`/`spec.APIKey`, not the live value, this cannot happen by construction — but
  it is exactly the invariant the apps-level tests assert directly (`internal/apps/arr_test.go`'s
  `TestEnsureDownloadClientNeverLeaksMaskedSecret`), because the overlay is new code and it
  would have been easy to accidentally route the live (masked) value back into the PUT body.
- Helm's chart-repo getter takes only a concrete `*http.Transport` and builds its own
  client, so its retry wraps `Getter.Get` and reads the status from Helm's error text.
  `TestGetterStatusReadsTheStatusHelmReturns` pins that wording, so a Helm bump fails a
  test instead of silently disabling retries. `Retry-After` is honoured only where box
  sees headers (k0s download, OCI); on the chart-repo path the backoff is box's own.
- Helm's registry client still opens `$DOCKER_CONFIG/config.json` when it is built (no
  option disables it); the anonymous authorizer means nothing from it is ever sent.
- `go.mod` carries `distribution/v3` for the in-process OCI registry in
  `TestOCIRoundTrip` only. Its ~45 indirect requirements must never reach
  `go list -deps ./cmd/...`.
- `--dry-run` refuses any API server the prober can't prove is this machine: loopback,
  or an IP literal on one of this host's interfaces (kubeadm's admin.conf names the
  node's own address), never a hostname, which would need DNS. The check runs in the
  prober's `get`/`post`, before the first request and therefore before client-go runs an
  exec plugin. Keep the guard there, not in a transport wrapper.
- clientcmd sends no credentials (token, certificate, exec) to a plain `http://`
  server, exactly as kubectl does. A fake API over HTTP proves reachability, not
  authentication; auth tests need TLS.
- Which kubeconfigs are distribution-owned is `source.go`'s answer. Don't add path
  matching in `decision.go`.
- Every values file the chart renders must set `auth.edge: true`: there is no default,
  and missing or false is refused at render. box writes it (seedbox rule BoxSets +
  Fixed) and refuses it in either file; `charts/s5n/ci/*-values.yaml`,
  `hack/e2e-values.yaml` and any new render fixture set it explicitly.
- The Arrs run `External` auth, set only by `<PREFIX>__AUTH__METHOD=External`; the login
  lives at the edge, never in the app. Don't set `__AUTH__REQUIRED` (no effect under
  External) and never `__AUTH__ENABLED` (it forces Forms in Sonarr, Radarr and Prowlarr
  alike).
- No field has two box managers. box applies with `Force: true`, so two of its own
  managers setting one field (a shared listener's `allowedRoutes`) never conflict; they
  overwrite each other on every run while the e2e stays green. A per-host change gets its
  own list item under its own manager.
- Never force a renewal in an e2e by deleting the TLS Secret (Envoy drops :443 until it
  returns); set the Certificate's Issuing condition, as `cmctl renew` does.
- `--acme-server` is development-only: `takeDevFlag` removes it from the arguments before
  flag parsing, so it never appears in `--help`, and it marks only the e2e's test issuer
  skipTLSVerify.
- Charts publish their own spelling of a version (`1.9.3`, `v1.21.3`). Never compare a
  deployed chart version to a pin with `==`; use `AtPin`. semver's Equal ignores build
  metadata, so `+k0s.N` is compared separately.
- An e2e that patches CoreDNS names every host the install serves. A name with no answer
  in the cluster is a certificate that can never issue, and `box configure` then spends the
  whole `CertificateTimeout` on it while the scenario stays green.
- Never edit a `hack/*.sh` while its e2e is running: bash reads a script as it goes, so
  the run is meaningless. Under `set -euo pipefail` a failing `code=$(curl …)` exits with
  no message; end such captures with `|| true` and assert the captured value.
- A timer wake is not a check: `box-update.timer` wakes box every 15 minutes and
  `box update --timer` decides from update.json's LastCheck and `update.interval`. Off is
  read by the wake, so box.yaml is the only switch and systemd is never touched. Health is
  read after the update whatever it returned, and once: a failed check leaves LastCheck
  unwritten, so without that read a registry outage would silence every health notice.
  `--timer` cannot be `--check`. `updateCharts` returns its error; only `runUpdate` exits.
- Every run that reads box.yaml parses it strictly before anything else: bootstrap right
  after its flags (so `--dry-run` reports it too), configure before its first question. A
  missing file is the defaults; only bootstrap writes it, once.
- `notices.url` is a secret. Only `hostconf.Redact` may print it, and net/http's
  `*url.Error` embeds the whole URL, query included, so the poster unwraps it first.
- `box status` is one line from disk plus Helm's deployed release; its strings are pinned
  in `cmd/box/status_test.go`. Its cluster read is bounded by client-go's request timeout
  (`kube.WithRequestTimeout`, `release.NewHelmWithTimeout`): Helm's release storage reads
  with `context.Background()`, so a ctx deadline bounds nothing there.
- `hack/e2e-box.sh fresh` passes `--unit-dir "$WORK/units"` through the shared
  `bootstrap()` helper's `UNIT_ARGS`; `update`'s notice receiver binds 127.0.0.1:0 and is
  killed by pid in its block and in `cleanup()` (`NOTICE_PID`).
- An e2e wait loop checks for a running script with `ps -eo args | grep -E '^bash
  (\./)?hack/e2e'`, never `ps aux | grep '[h]ack/e2e'`: a loop whose own command line names
  `hack/e2e-box.sh` matches itself forever and blocks every other lane's check.
- puid:pgid are settled inside configure, after the data path is asked for: flag, the grant
  on a re-run, the data path's owner when it holds files, `$SUDO_UID`/`$SUDO_GID`, the
  invoking user. 0 is refused (asked guided, flags named unattended), a symlinked data
  path is not read through (counts as no data, with a warning), and the web login
  defaults to the OS account behind puid. Neither bootstrap nor configure creates an OS
  account; `TestTheHostSeamCannotCreateAnOSUser` pins the seam.
- A stored pod address is a hint, never an answer: discover writes it with `default: true`
  and a `why` saying the action, narrowed to the app's own ports. Every default the plan
  carries has a reason; apply never acts on one silently.
- A localhost address is settled by the apps' ports and never by a rule (`plan.checkHosts`
  refuses one), so `Settle` stops and names it when the ports do not settle it.
- An Arr stores "this provider is on" in a different column per table:
  `DownloadClients.Enable`, an import list's `EnableAutomaticAdd`, a Prowlarr application's
  `SyncLevel`; Notifications store none. Off with an unsettled address = left, never refused.
- Seerr root folders move by the Arr they belong to: `override_rule` by
  `radarrServiceId`/`sonarrServiceId` (written only when every named Arr agrees),
  `media_request` by `type`+`serverId`.
- A live app keeps IPC in its config dir (qBittorrent's `ipc-socket`): `AddTree` and
  `apply.copyForCheck` leave a socket or fifo out and report it, because a rehearsal and a
  check are taken from a running source; `copyTree`, which stages what lands in the
  release, still refuses one.
- A rewriter that reads a URL asks `Input.ResolveURL` and writes `Endpoint.URL()`: one name
  can serve several apps under paths, and box's URL base replaces the path the source stored.
- A proposal (`Report.Defaults`) names an app only when the plan has exactly one instance of
  it (`Input.Sole`); two instances leave the address called out as left.
- `--out` names a file; a snapshot's directory is 0700 only when box made it.
- Every help screen is a file under `cmd/box/testdata/help/` (one per command, plus `box.txt`
  and `migrate.txt`). `TestHelpScreens` fails when a screen differs from its file or a file
  names no screen. A help change regenerates them with
  `go test ./cmd/box -run TestHelpScreens -update`, and the diff shows the screen text. A new
  command adds its row to `helpScreens` in `cmd/box/help_test.go`.

## Next work

The proof of concept: box takes a fresh host from nothing to a running, wired stack.
The code path exists (k0s, platform layer, configure, wiring on an empty data path). What's
left:

1. A run on a clean VM. The image, the chart and box's binaries are published from
   `v*` tags and pull anonymously, so a host needs no checkout and no side-loaded image.

Then: logins (Authelia on the platform layer, `docs/box.md` "Logins"), the upgrade
e2e, and `adduser`. The product decisions are
in `docs/box.md`, marked decided, proposed or open.

In parallel, outside this repo: `swizzin/qbittorrent`, the userdocs static recipe plus
`build/libtorrent/` patches, published as `<qbit>-lt<libtorrent>` for amd64 and arm64.

Keep commits small. Each commit: lint + kubeconform green; chart-changing commits also
e2e green.
