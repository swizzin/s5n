# s5n architecture

Name: **s5n** (swizzin → s5n). Licence: GPL-3.0, continuing swizzin's.

## What it is

A free, self-hosted replacement for the bare-metal `bash <(curl …swizzin)` install.
The user is the same person who runs swizzin today: one VPS or home box, Debian or
Ubuntu, no Kubernetes knowledge. They should never have to type `kubectl`.

What carries over from swizzin is the provisioning contract, not the apps:

- one data layout where hardlinks always work
- one uid/gid
- one place that knows how the client, the indexer manager and the Arrs talk to each other
- one values file that `box apply` makes true, and it is safe to run again

## Non-goals

A monitoring stack. s5n ships no Prometheus, Grafana or exporters. A user who runs their
own can scrape the apps; the chart's only obligation is that
`networkPolicy.extraHttpFrom` lets them in.

More than one person per box until the roadmap reaches it, last (site: Project → Roadmap). Until then a box
is one person's, and nothing built before it may make it harder (see "Constraints").

## How it fits together

```
curl installer ──► k0s (single node) ──► box (Go CLI)
                                          │  helm SDK
                                          ▼
                              chart: s5n      (one release = one namespace = one seedbox)
                                          │  post-install/post-upgrade hook
                                          ▼
                              wiring Job (Go, idempotent, reads the same values)
```

### Distribution: k0s is the opinion, not a requirement

The installer provisions k0s (single binary, no host packages, and what the maintainer runs).
The chart itself is distribution-agnostic: vanilla kubeadm, k0s, k3s and managed clusters
all work through plain `helm install`, and nothing in the chart may depend on a distro
add-on. `kubeVersion` is a floor only (`>=1.30`, where ValidatingAdmissionPolicy is GA),
never pinned to one release.
`box`, the installer's CLI, is stricter than the chart: it drives one seedbox on one node
it owns, and refuses managed and multi-node clusters by name (see cluster detection
below). The chart's licence to install anywhere is not `box`'s licence to manage it.

k0s ships no ingress, Gateway, or LoadBalancer, so the box carries a **platform layer**,
managed and on by default:

| component | role | why this one |
|---|---|---|
| Gateway API CRDs | standard channel | the routing contract the chart emits against; they ship inside Envoy Gateway's chart, at the channel its controller is built against |
| MetalLB (L2) | makes `type: LoadBalancer` work on bare metal | default pool is the node's own IPv4 address, and its IPv6 one on a dual-stack cluster, which works on any VPS with no extra addresses or ARP. The Gateway's Service takes that address on 80/443. Each node port the catalog declares (a torrent client's peer port, Syncthing's sync port, Deluge's daemon port) is a NodePort on the same node address with `externalTrafficPolicy: Local`, so one IP serves both and real peer IPs survive. MetalLB address sharing cannot do this: it only shares between Services that are both `Cluster` (which SNATs peers) or select the same pods (verified in kind). A box with a spare address can set the peers Service to LoadBalancer instead |
| Envoy Gateway | Gateway API implementation | the Envoy project's own Gateway controller, started by the Contour and Emissary teams on the same data plane, with a minor release roughly every quarter. Contour itself has had no minor release since 1.33 (Sept 2025), and almost all of its non-bot commits since May 2026 come from one maintainer |
| cert-manager | TLS | Gateway API support on; HTTP-01 through the Gateway when a domain is given, self-signed otherwise |

MetalLB, Envoy Gateway and cert-manager are each their own Helm release pinned by `box`;
the Gateway and the login are manifests box writes. Each component has a
`platform.<component>.mode`:

- `auto` (default): probe for a working instance; use it if found, install ours if not.
- `managed`: always ours. `box` installs, upgrades and removes it.
- `external`: the user's. `box` never installs or touches it, only verifies it.

Detection checks capability, never brand. "Traefik is running" is not evidence; "a
GatewayClass reports `Accepted` and a Gateway attached to it gets an address" is. The one
deliberate exception is the Gateway implementation itself, which must be Envoy Gateway
because the login is checked there (docs/box.md). The probes:

| component | counts as present when |
|---|---|
| Gateway API CRDs | the CRDs exist at or above the bundle version the chart needs (k3s now ships them itself) |
| LoadBalancer | box's own Gateway reports an address within 15s (60s to be Programmed) and answers HTTP from the host (MetalLB, k3s servicelb, a cloud provider, a host-networked Gateway all pass); see docs/box.md |
| Gateway | an Envoy Gateway GatewayClass is `Accepted` (any other implementation stops `box`); `platform.gateway.className` picks one when there are several |
| cert-manager | its webhook answers, its version supports Gateway API HTTP-01, and its controller has Gateway API enabled |

A component with no working instance is installed only in `auto` or `managed`; in
`external` mode a failed probe stops `box` with the reason. A probe that finds something
*conflicting* (an ingress controller already holding 80/443 on the only address, a second
LoadBalancer implementation) stops `box` in every mode: it reports and never fights it.

Distribution presets only fill in what probes cannot decide. On k3s, the bundled Traefik
holds 80/443 and box supports only Envoy Gateway (docs/box.md), so `box` stops and names
k3s's `--disable=traefik` rather than installing Envoy Gateway beside it. k3s servicelb
satisfies the LoadBalancer probe, so MetalLB is skipped. `box migrate` runs the same probes, so it uses what a box already has.

The chart itself stays platform-agnostic: it emits HTTPRoutes and one LoadBalancer or
NodePort Service per node port an app declares, and never depends on which implementation
sits behind them.
CI runs the chart on kind (vanilla) for every change the e2e runs for (below), with `helm
lint` and kubeconform against 1.30, 1.34 and 1.37 beside it. The kind e2e installs
Envoy Gateway (which brings the Gateway API CRDs) and MetalLB L2, then drives the apps
through the Gateway's LoadBalancer address.

### Routing: Gateway API, not Ingress

ingress-nginx was retired in March 2026, so a new project must not start on it. The chart
emits `HTTPRoute`s against one `Gateway`, served by Envoy Gateway, the one implementation
box supports (see the platform layer above; the chart itself attaches to any Gateway). Every app gets a path under one
host (`https://box.example.com/sonarr`), matching swizzin's URL habits; an app whose UI or
clients cannot follow a path gets a name of its own (`exposure: host` in the catalog).
TLS: cert-manager with Let's Encrypt HTTP-01 when a domain is given, self-signed otherwise.
Optional Tailscale exposure is a later add-on.

### The data contract (the most important decision in the project)

Every pod mounts the same data claim at the same path, `/data`:

```
/data/downloads/{tv,movies,tv-4k,movies-4k,music,prowlarr}
/data/media/{tv,movies,tv-4k,movies-4k,music}
```

That puts everything on one filesystem with one path, so hardlinks always work and no
remote path mappings are needed. This is the TRaSH single-mount layout, with `downloads` in place of `torrents` so
the name still fits once a Usenet client shares it. The download directory is
`downloads` by decision.

- `storage.data.existingClaim` / `storage.config.existingClaim`: the claims every pod
  mounts, which must exist before install. The chart creates no PersistentVolume, no
  claim and no pod hostPath, and has no storage class or size setting; a plain
  `helm install` operator brings the claims. The config claim holds one subdirectory
  per app instance, so a single claim covers backup.
- box creates them: a static PersistentVolume (reclaim `Retain`, bound to exactly one
  claim, `type: Directory`) and its claim, from the host paths in the grant, before the
  release. Capacity is nominal and never enforced; the disk is the limit, and there is
  no quota. `box configure` creates the paths. The data outlives the release: the claims are
  not release objects, so `helm uninstall` cannot delete them.
- `puid`/`pgid`: set once for the whole release. Per-app overrides are possible but need
  a value written out explicitly.
- The two trees themselves are the wiring Job's, not the installer's: before it contacts
  any application it creates `downloads/<category>` and `media/<category>` for every
  instance, as the release's `puid`/`pgid`. An Arr refuses a root folder whose directory
  does not exist, and qBittorrent's category save paths are the other half of the same
  contract, so both are made up front, under the one `/data` mount. `box configure` creates the
  volume roots and `config/<instance>`, and says the categories follow on the first run.
A category may be one qBittorrent subcategory level (`4K/Movies`), so a seedbox
migrating from another install keeps the names it already had; the Job creates the
intermediate directory (`4K`) too, with the leaf's owner.

### Chart

- Thin, self-owned templates. bjw-s app-template is not a dependency, because the chart
  exists to guarantee how volumes and security contexts are derived.
- One app = one `catalog.yaml` entry (what it calls, the ports it needs from outside, what
  a snapshot keeps, whether it is served under a path or at a name of its own) and one
  values entry (image variant, port, instances). One shared workload template ranges over
  them, and a per-app block is the exception.
- Several instances of one Arr (HD and 4K) are one entry with an `instances` list.
- Images are rootless and single-process, pinned by tag and digest in `variants.yaml`:
  `home-operations/containers` where it has the app, the project's own image where it is
  fit, and an image s5n builds in `swizzin/containers` where neither is (qBittorrent,
  rTorrent and ruTorrent, Deluge, jfa-go, Calibre-Web, the toolbox). Renovate bumps them; patch, minor
  and digest bumps release on their own and reach a box through `box update`. No keel,
  no `:latest`.
- Secrets (API keys, the qBittorrent password hash, the Plex claim) are generated or
  prompted at install, stored in a Kubernetes Secret, and never written into values.

### Wiring Job

This is swizzin's `install.sh`, made idempotent and run after every install or upgrade.
It is written in Go, so it shares code with `box`.

**Ownership is narrow.** Users live in the Arr and qBittorrent UIs, and an upgrade must
not undo their settings. The Job owns only the objects it created, and on those only the
fields the data contract depends on: host, port, credentials, category, save paths and
hardlink import. Everything else on those objects, and every object the user adds, belongs
to the user and is never written. An update writes the owned fields on top of the live
object; it never resends a schema template. When an owned field has drifted, the Job puts
it back and the receipt records the old and new value, because a changed category or save
path silently breaks hardlinks and the user should know their edit didn't stick. A
deleted owned object is recreated and reported. Owned objects are identified by the ids
recorded in the wiring ConfigMap, not by name and not by tag (see AGENTS.md invariant 11).

- Arr API keys are injected by env (`SONARR__AUTH__APIKEY`, …), so nothing has to be
  scraped from `config.xml`.
- The qBittorrent WebUI password is seeded as a PBKDF2 hash by an init container and
  handed to no app: qBittorrent skips its login for the pod network less the host's own
  address, behind the edge's login and the NetworkPolicy (docs/box.md, Logins). One category is created per
  Arr instance. Save path, temp path and category paths are set
  through the API and read back, because the image re-applies its own default at runtime.
- qBittorrent performance settings (send-buffer watermarks, async I/O threads, disk
  queue, disk cache, uTP, preallocation) come in three tiers. Compiled defaults are baked
  into the image and fixed at build, so they have to be right. Seeded preferences come from
  a runtime profile (`light`, `1g`, `10g`) and are written once, at first install, as a
  starting point. After that they are user-owned: nothing re-applies them on upgrade,
  `box update` or reset, and an edited watermark is not drift. Only the data-contract
  fields above are re-asserted.
- In every Arr: download client, category, root folder and `copyUsingHardlinks: true`.
  Auth is `External`, the no-op scheme: the UI trusts whoever got past the edge, so the
  login is checked in front of the release and not inside the app (`docs/box.md`,
  "Logins"). Every setting the Job owns is read back and asserted,
  and the Arr↔qBittorrent link is proven with the Arr's own connection test — Arr never
  returns the stored password, so a passing test is the only honest evidence.
- Prowlarr: Arr applications registered, so indexers sync out, and one download client per
  client the release runs, so its own search page can grab. Each registration is likewise
  proven with Prowlarr's test endpoint before it is written.
- Seerr: connected to the Arrs and the media server.
- Plex: claimed with the token prompted at install (it expires in 4 minutes, so `box configure`
  asks for it last). Jellyfin is the alternative media server.
- Tautulli: connected to Plex with the server token (`plex-token` in the release Secret,
  `secrets.plexToken`, the same token a claimed server hands out). The token is proven
  against Plex itself *before* Tautulli is touched: `GET /library/sections` with
  `X-Plex-Token` answers 200 only for a token that server accepts, and a 401 fails the
  run with no Tautulli write and no contact at all. `get_server_identity` alone cannot
  prove it — it reads Plex's unauthenticated `/identity`, so even a bogus token passes.
  Tautulli hides `pms_token` from `get_settings`, so the sha256 fingerprint of the token
  last written and proven is recorded in the wiring ConfigMap's `owned.json`; a changed
  fingerprint (a rotated Secret) rewrites the link although the live value is unreadable.
  Plex is never told to trust a network range: the public
  Gateway's Envoy reaches Plex from its own pod IP, inside the cluster pod CIDR, so
  `apps.plex.noAuthNetworks` defaults to empty — a trusted range there would expose the
  server unauthenticated through the Gateway. Without a token the row is `pending`. So is a
  server that is not claimed at all: Plex refuses every server token until it is, so a 401
  there is the claim's absence rather than a bad credential, and the row says which.
- Maintainerr: connected to Plex with the same server token, through its own settings API
  (`PATCH /api/settings` for the address, port, plain HTTP, manual mode and the media
  server type; `POST /api/settings/plex/token` for the token, which its API insists on
  before the address may move). The connection is proven with Maintainerr's own
  `/api/settings/test/plex`, manual mode keeps it from re-discovering a `plex.direct`
  name the pod cannot reach, and the token it holds is masked, so the fingerprint in
  `owned.json` is what makes a rotation visible. Without a token the row is `pending`.
- End-to-end hardlink proof, for every distinct download/library pair: write a file
  under the download folder, link it into the library folder, assert `nlink == 2` and the
  same device, then clean up. Every pair, because one claim is not one filesystem: a disk
  mounted inside the data directory breaks hardlinks for that one category only.
- The result goes into the `<release>-wiring` ConfigMap: what is connected to what and when it
  was verified.

### `box` CLI (Go, single binary)

The swizzin UX, backed by Helm instead of apt. Commands, scopes, values files, updates,
migrations and uninstall are specified in [`docs/box.md`](docs/box.md); this plan keeps
only the installer's cluster decision below.

### Installer and cluster detection

The installer is deliberately thin: `curl -fsSL get.<domain> | bash` checks OS and
architecture, downloads `box` with its sha256, and runs `box bootstrap`. Every decision
lives in Go, where it can be tested, and none in bash.

`box bootstrap` decides which cluster to use, in this order:

1. **An explicit cluster.** `--kubeconfig` or `KUBECONFIG`: use it or fail; never fall back.
   When a record already exists, the explicit path must name the same file the record
   does (compared after `filepath.Clean`): the same file is the recorded re-run and keeps
   the record's decisions, a `k0s-managed` lifecycle included. A different file stops
   before any probe or write and names both paths, the record's source and the record
   file, because moving a box to another cluster is the operator's decision: unset
   `KUBECONFIG`, drop `--kubeconfig`, or remove the record deliberately.
2. **A cluster on this host.** Look for a kubeconfig where distributions put one
   (`/etc/rancher/k3s/k3s.yaml`, `/etc/rancher/rke2/rke2.yaml`, k0s's
   `/var/lib/k0s/pki/admin.conf`, kubeadm's `/etc/kubernetes/admin.conf`,
   `~/.kube/config`). A candidate counts only if `/version` answers and a
   SelfSubjectAccessReview says this user can create namespaces, CRDs and cluster roles.
   The first four are distribution-owned (see step 4); `~/.kube/config` is not, because
   it is often a remote cluster, so an unusable one is only a skip.
3. **A single-node cluster, or nothing.** The distribution is identified only to choose
   presets and to refuse by name: the server version suffix (`+k3s`, `+k0s`, `-eks-`,
   `-gke.`), a `kubeadm-config` ConfigMap, the node's labels. A managed cluster (EKS,
   GKE) is refused, because there is no node `box` owns: the hostPath data path with
   hardlinks, the peers port with real source addresses and the one host `box` backs up
   all have nowhere to live. A cluster listing more than one node is refused for the
   same reason — the data contract is one filesystem, the peers port shares that node's
   address, and `box` backs up one host — and one listing no nodes is refused as a
   fault. `box` names which and stops. The chart is unaffected: it still installs
   anywhere, managed clusters included, through plain `helm install`.
4. **Something present but not usable.** A running kubelet; a
   `kubelet`/`k3s`/`k0s`/`rke2`/`microk8s` binary or unit; anything listening on 6443,
   10250 or 2379; or a kubeconfig at a distribution-owned path
   (`/etc/rancher/k3s/k3s.yaml`, `/etc/rancher/rke2/rke2.yaml`,
   `/var/lib/k0s/pki/admin.conf`, `/etc/kubernetes/admin.conf`) that exists but does not
   answer or cannot be administered — the distribution wrote it when it installed a
   cluster, so a dead one means that cluster is still there. Docker or
   containerd alone is not a cluster: it is reported as a note and the install goes
   ahead, and a runtime holding one of those ports is caught by the listener. `box`
   stops and explains; it never installs a second cluster over a broken first one. An
   unusable `~/.kube/config` and a dry run's remote-cluster skip stay skips: neither is
   evidence of a broken installation.
5. **A clean host.** Only now does it install k0s: pinned version and sha256,
   `k0s install controller --single`, then wait for the node to be Ready.

Candidates that were found but not used are always printed, on every path: a remote
cluster's `~/.kube/config` skipping silently would read as "there was nothing there".

The result is recorded in `/etc/s5n/cluster.yaml` (source: `k0s-managed` or
`external`, kubeconfig path, distribution, platform modes, node count). Re-running
reads that record before the candidate scan, then probes the cluster it names again:
version, privileges, node count and distribution, and the platform layer, with the
same refusals a freshly found cluster gets. The record supplies the decisions
(lifecycle owner, platform modes, GatewayClass); the cluster supplies the evidence. An
explicit `--kubeconfig`/`KUBECONFIG` that names the recorded path is that same
recorded re-run, with the record's decisions kept and nothing rewritten; one that names
a different path stops and names both, rather than silently replacing the record and
resetting its decisions. A recorded cluster that now fails a gate stops, and one whose
kubeconfig no longer answers stops naming that path rather than installing k0s over it.
A `k0s-managed`
box's start and upgrade still belong to `box update`; an `external` cluster's lifecycle
is never touched. `box` owns the lifecycle of exactly what it installed.

The rest of the bootstrap: the platform layer by mode, `/srv/s5n/{data,config}` owned by
puid:pgid, then `box configure`. Every step is safe to re-run.

### Default hardening

- Pod Security `restricted` on the namespace. Rootless images allow it.
- `readOnlyRootFilesystem`, all capabilities dropped, seccomp `RuntimeDefault`.
- Default-deny NetworkPolicy, with only the needed flows allowed: every edge the
  catalog declares in an app's `calls` (inverted into the callee's ingress), plus
  Gateway → app and the wiring Job.
- Only the Gateway and the node ports the catalog declares (a torrent client's peer port,
  Syncthing's sync port, Deluge's daemon port; each a NodePort Service with
  `externalTrafficPolicy: Local`, because hostPort is forbidden under `restricted`) are
  reachable from outside.
- The Gateway is the only address a user ever has to remember. The node ports are
  plumbing: `box configure` picks each free port at random from the NodePort range's lower
  band, which Kubernetes does not auto-assign from, records it in the grant, and the chart
  hands the same number to the app and its Service. Peers learn the peer port from the
  tracker announce, so nobody types it. `box migrate` re-randomizes rather than carrying an
  old port across; trackers accept the new one on the next announce.
- No credentials in values, in the repo, or in the wiring ConfigMap.

### Migration

`box migrate` adopts a seedbox s5n did not install, whatever the source:

- Source boxes are not empty. It imports catalog apps only and leaves everything else
  running untouched: other apps, an existing ingress controller, cert-manager,
  monitoring. It detects shared infrastructure instead of installing a second copy.
- Foreign clients of migrated apps (exporters, peer-ban tools, a Prometheus scraping the
  apps) are listed by the dry run and become explicit `networkPolicy` allow entries,
  because default-deny would otherwise cut them off silently on cut-over.
- Auto-updaters (keel, Watchtower) watching migrated workloads are reported; a digest-
  pinned release must not be fought by one.
- Done for a source means the e2e's migration scenarios carry a source install of that kind
  through `discover`, cutover and read-back without losing anything; there is no test VM,
  and a real box of that kind is still the maintainer's own check.

## Catalog

`charts/s5n/catalog.yaml` is the list; this section says why it has the shape it has.

- **On by default:** qBittorrent, Sonarr, Radarr, Prowlarr, Plex, Seerr, Tautulli.
- **Opt-in, in the catalog:** Transmission, rTorrent with ruTorrent, Deluge, Lidarr, Bazarr
  (one Sonarr and one Radarr each, so a 4K pair gets a Bazarr of its own), Jackett,
  NZBHydra2, SABnzbd, NZBGet, Jellyfin, Emby, Navidrome, qui, autobrr, Flood,
  PeerBanHelper, FileBrowser Quantum, Netronome, Maintainerr, Calibre-Web, jfa-go,
  Syncthing. Jackett and NZBHydra2 overlap Prowlarr and are there because a box migrated
  from swizzin has them. A box may run more than one download client, and every app that
  takes one is wired to each. rTorrent's RPC runs commands, so only the filtered method
  lists `internal/rpcfilter` carries are reachable, and never through the Gateway: `/RPC2`
  for the Arrs, autobrr and the toolbox, and an SCGI listener for a Flood whose client is
  rTorrent. The daemon's own socket is a unix socket and no pod opens it on the network.
  Flood drives one client, named by `apps.flood.client` (rtorrent when the release runs it,
  else qBittorrent), and its catalog entry names every client it can drive while the
  NetworkPolicy admits it to that one. jfa-go's invite page is the one page a box serves to
  someone without its login.
- **Coming:** The Lounge; librrary, from the autobrr team, once it ships.
- **Waiting on the platform:** hardware transcoding, a GPU handed to the pod by a device
  plugin, never a host path, so Pod Security `restricted` still holds. Plex shares it;
  Jellyfin and Emby transcode in software until then.
- **Excluded:** Readarr (archived June 2025); the original File Browser (archived
  September 2026; FileBrowser Quantum is its maintained fork); SickGear, SickChill and
  Medusa (the Arrs cover them); Ombi (Seerr covers Plex, Jellyfin and Emby); Airsonic
  (archived; Navidrome covers it); Calibre itself (a desktop app over VNC; Calibre-Web
  covers it); Organizr (box's own dashboard covers it); Quassel and ZNC (The Lounge's
  always-on mode is the bouncer, and autobrr watches announce channels); Resilio Sync
  (proprietary, amd64 only); Netdata (it watches a host, not an app); WireGuard and an
  FTP or SFTP server (the host's, not an app's); Nextcloud for now, which needs a
  database, Redis and cron of its own and can't skip a major version while a box updates
  on its own: when it comes it is managed apart from the apps that update unheld. Any of
  these still runs in a namespace of its own beside s5n.

## Repository layout

```
charts/s5n/              the chart: catalog.yaml, variants.yaml, platform.yaml, values and schema, ci/ values fixtures
cmd/s5n/                 in-cluster binary: the wiring Job and the apps' init containers; stdlib only
cmd/box/                 host CLI over the Helm SDK; never shipped in the cluster image
internal/apps/           per-app API clients, shared by the Job and box
internal/wiring/         the wiring reconciler and the receipt it publishes
internal/*conf/          one package per app's config file the init containers edit
internal/migrate/        box migrate: discover, plan, one rewriter per app, apply
internal/rpcfilter/      the rTorrent XML-RPC method filter
install/platform/        the platform layer box installs: Gateway, cert-manager, the login, admission
hack/e2e-kind.sh         the chart through helm, on kind
hack/e2e-box.sh          the chart through box: platform scenarios, app cells, wiring groups
hack/e2e/apps/           one file per catalog app: its values, source seed and read-back
hack/e2e/groups.yaml     the wiring groups: which apps share a cluster, one stack per group
hack/e2ecells/           prints the cell matrix, and the shards it packs the cells into
hack/e2egroups/          prints the group matrix from groups.yaml and catalog.yaml
hack/e2eapps/            the completeness check over hack/e2e/apps
hack/changes/            the e2e's selection: what a pull request's diff proves
hack/newapp/             the checks a new catalog app's files are kept in step with
hack/shell-files         every script CI's shellcheck job reads
hack/validate-chart.sh   helm lint and kubeconform over ci/ at one Kubernetes version
hack/release, release.sh the release's decisions and the steps it runs
docs/                    box.md, architecture.md, adding-an-app.md, the design of record
site/                    the documentation site
Dockerfile               the image the wiring Job and the init containers run
```

## CI and acceptance

- Every pull request and every push to main or a release branch: gofmt, `go vet`, `go test -race`, the
  `cmd/s5n` boundary (`go list -deps` names the standard library and this module, nothing
  else), `go mod tidy -diff`, golangci-lint on what the branch adds since its base, shellcheck
  over every script `hack/shell-files` names, `helm lint` with kubeconform against 1.30, 1.34
  and 1.37, and the release rehearsal (the release's own scripts on the tree). `hack/changes`
  scopes those five by the same paths it scopes the e2e by: `go.mod` and `go.sum` run the go
  and lint jobs, the chart's two release files run the chart job and the rehearsal, the docs
  site, a workflow pin and Renovate's config run none, and a file on no rule runs all five.
- The e2e is scoped by `hack/changes` on pull requests into main and on pushes to it. A
  change whose paths the allowlist maps to one app runs that app's cell and the groups that
  run it; a path off the allowlist, or a change outside the app entries of a chart file, runs
  everything; a change that is only documentation runs none. A change to one app in
  `templates/workloads.yaml` runs the cells whose rendered install differs. A change to
  `hack/e2e-kind.sh` alone runs only that job. The dashboard API's own paths —
  `internal/boxapi`, `cmd/s5n/api.go` and its test, one version of
  `contract/box-api-v*.schema.json`, the chart's dashboard template and the values the e2e
  installs it with — run e2e-box's `fresh` scenario and no app cell, because that is the one
  scenario that signs in and reads the API; a run narrowed that way leaves e2e-k0s off, and
  e2e-kind, the all-apps smoke, runs as it does for every e2e. A dependency update — `go.mod`
  and `go.sum`, the docs site, a workflow's pinned action or toolchain version, Renovate's
  config — runs none either, on its pull request and on the push that merges it, and a moved
  platform pin beside it runs the platform scenarios and no cell; the lines a workflow moved
  are read, so a new step is a workflow change. The cut is safe because a change to a release
  branch is scoped to an app only when it is an image bump. A push to main diffs against the
  newest commit on its history proven by a push to main or a pull request into it.
- A merge doesn't repeat its pull request's tests. On main and on release branches, the push
  runs no tests when the pull request's last run passed on the same files and the same parent
  commit, and that parent was tested too (`hack/proven`). It only refreshes the image cache.
  If anything differs or can't be checked, the tests run.
- A pull request into a release branch and the push that merges it choose their tests the same
  way, from everything that changed since the last `s5n-v*` tag. When that is only
  `variants.yaml` and `platform.yaml`, they run the apps a moved image names, the platform
  scenarios a moved pin names, and no app cell for a pin alone. Anything else runs the full
  e2e, unless it only changes files no e2e runs, such as docs. Whenever the e2e runs, so does
  the update from an old box. The release job decides after the push.
- The e2e layers, each on its own runner:
  - the all-defaults kind smoke (`hack/e2e-kind.sh`): the default apps plus Jellyfin and a 4K
    Radarr, through `helm`, with qBittorrent on its `lt1.2` variant. It asserts the wiring
    ConfigMap, the hardlink proof, a wiring re-run that writes nothing, and one
    Prowlarr → qBittorrent → import as a hardlink grab.
  - app cells (`hack/e2ecells`): one cell per catalog app, with the apps its
    `requires` bring, packed a few to a shard. A shard is one kind cluster, one image
    and box build and one platform install, with its cells run in turn on it; each cell
    seeds a source install, migrates it, then asserts every pod Ready, the route behind
    the login (or the app's own), its client paths without a session, and its state read
    back through its own API. A cell whose release runs an app another cell brings
    shares no shard with it, so no app is installed twice.
  - wiring groups (`hack/e2egroups` and `hack/e2e/groups.yaml`): one cluster per stack, every
    `calls` edge in it asserted on the wiring Job's receipt and through each caller's own
    test of each callee; the cross-app group's references are seeded in a source install and
    read back after the migration. A `calls` edge in no group fails the groups' own test.
  - platform scenarios (`hack/e2e-box.sh`): the same install through `box bootstrap` instead
    of Helm, on kind — fresh, jellyfin, preinstalled, foreign-gateway, update, upgrade,
    migrate, migrate-keep, migrate-home, migrate-swizzin and plain-helm (the Helm guide by hand).
  - a real box on k0s (`hack/e2e-k0s.sh`), amd64 and arm64: the pinned k0s installed with
    its checksum, the platform and three apps, the host guard's table and boot unit, a k0s
    hop with every app container left running, a hop whose bytes verify and never start
    leaving the box where it was, the release's own s5n image, a route behind the login, a
    clean `box status` and a `box update` no-op.
- Release: a push to a release branch whose net change since the last `s5n-v*` tag is only a patch,
  minor or digest bump of `variants.yaml` or `platform.yaml` (k0s and a 0.x pin's minor
  excepted) tags the next chart patch once the checks above are green, and publishes the
  image, the chart and `chart.sig`; any larger change there waits for a maintainer's
  `s5n-v*` tag, and a `box-v*` tag is the maintainer's alone. Nothing publishes from a push
  to `main` or from a pull request.
- Upgrade: the platform scenarios' `upgrade` installs a published release, mirrors its charts
  and fetches its box, then moves the box onto this tree's chart through the box's own update
  path.
- There is no scheduled fresh-VPS smoke test. `e2e-k0s` is the closest CI comes to a fresh
  host, and a released box on a real VPS is still the maintainer's own check.

## Constraints

What keeps a second seedbox, a second person, or a cluster shared with other workloads
from needing a different chart:

- One release = one namespace = one seedbox. Nothing assumes it is alone in the cluster;
  no hardcoded names, ports or paths.
- uid/gid, data root, host and node ports are all per-release values.
- The wiring Job is namespace-scoped and has no cluster-wide RBAC.

## Open decisions

- **Name:** decided — `s5n`.
- **Licence:** decided — GPL-3.0 (`LICENSE`), continuing swizzin's.
- **A private box:** reaching the box only over Tailscale or WireGuard. That belongs to
  root's platform layer, not a seedbox (WireGuard needs NET_ADMIN or a kernel module,
  which Pod Security `restricted` never allows), and Let's Encrypt's HTTP-01 challenge
  can't reach a box that isn't public, so it needs its own design for certificates.
- **libtorrent 2.x image:** decided — built by `swizzin/qbittorrent` as the `lt2.1`
  line, blessed in the chart as `lt2.1` and `lt2.1-10g`. qBittorrent 5.3 still compiles
  against either branch (`QBT_USES_LIBTORRENT2` guards in `sessionimpl.cpp`) and
  userdocs publishes `release-5.3.0_v1.2.20` and `release-5.3.0_v2.1.2` from the same
  app version, so it is an image tag axis (`lt2.1`), not a fork. 2.x removes the
  disk cache and deprecates the 1.2 cache settings, so 1.2-era cache advice does not
  carry over; the compiled-defaults patch ports by value.
