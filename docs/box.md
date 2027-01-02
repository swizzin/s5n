# box architecture

`box` is the host CLI for s5n: it installs the platform, runs seedboxes, keeps them
updated and removes them again. This document is how box is used and how it behaves.
`architecture.md` holds the architecture and the data contract; where the two disagree, this
document is newer for anything about box itself.

Each section marks its status:

- **Decided:** the maintainer's call.
- **Proposed:** a design that follows from the decisions, not yet agreed.
- **Open:** not answered yet.
- **Planned:** not built. The design may be decided, but box does not have the command or
  flag yet. The table under Commands says which are built.

## Principles (decided)

- **box is the whole interface.** Users never need to know Kubernetes is underneath. No
  Kubernetes words in output: "restarting", not `CrashLoopBackOff`.
- **Users range from novices to people who want to change everything.** Novices get
  guided terminal dialogs. Tweakers get one values file they edit by hand. Both are the
  same thing underneath.
- **One source of truth.** Guided mode only fills in the values file. Every question it
  asks is also a file key, so unattended installs work from day one.
- **The bar is the maintainer's own seedbox.** If box can't run it (multiple Arr
  instances, the catalog apps it uses, automatic updates), box isn't done.
- **No migration spaghetti.** Upgrade logic is bounded, versioned and deletable (see
  Migrations).
- **box can be removed** from a server, cleanly.
- **Personality stays.** Dialogs keep the voice: cancelling says "oh heck, nvm", not
  "Operation aborted by user". Not tied to whiptail.
- **Dialogs are huh (decided),** behind box's own prompt interface, with box's theme
  on top: its masthead, accent and step header. Where huh can't behave (no terminal,
  `TERM=dumb`), box falls back to plain line prompts. `NO_COLOR` drops the styling.
  The palette is a theme (`internal/theme`), chosen by the `theme` key in the values file:
  a pair name (`s5n`, the default, or `minimal`, `swizzin`, `catppuccin`, `solarized`,
  `gruvbox`, `nord`, `dracula`) follows the terminal's background, and a variant name
  (`s5n-light`, `catppuccin-mocha`) pins one. An unknown name stops box before it draws
  anything and lists the names. Every variant passes a contrast test. box asks the
  terminal for its background with OSC 11 followed by a device-attributes request every
  terminal answers, so a terminal with no colour to report (PuTTY, screen, mosh) costs one
  round trip, not a timeout; one that answers neither is given a second, and the answer is
  dark.
  Painting the terminal's own background is a separate opt-in, restored on every exit
  box can catch; `kill -9` or a dropped connection leaves it behind.
  Choosing another library later means rewriting one adapter, not the configure flow.
- **The whole run is box (decided).** Progress outside a dialog is not raw text either:
  cluster detection, the platform plan, installs and waits, file writes and the apply all
  go through one reporter (`internal/say`), so a bootstrap reads as one product. The
  plain reporter is the exact transcript a pipe, `--plain` or `TERM=dumb` has always
  printed; the reporter only decides how a phase, a step, a timed wait and a plan look.
  The policy packages keep their wording and their decisions.

## Scopes: root and users (decided, mechanism proposed)

What box acts on depends on who runs it.

| invoked as | acts on |
|---|---|
| root | the host: cluster, platform layer, users, every seedbox |
| a user | that user's seedbox only |

One user gets one seedbox: their own apps, their own downloads and their own config,
isolated from everyone else's. Multi-user stays barebones: no quotas, billing or
panels.

**A seedbox's namespace is `s5n-<login>` (decided).** Root's own too: login `alice`
lands in `s5n-alice`, beside box's own `s5n-system` and `s5n-gateway`, so a second
user is another `s5n-<login>`. `--namespace` on a first run still wins, and a re-run
keeps the grant's namespace, so a box installed before this rule keeps the
namespace it has. When box derives the namespace from the login (a first run with
no `--namespace`), a login that would collide with box's own namespaces (`system`,
`gateway`) or that does not make a DNS-1123 label after the prefix (length
included) is refused where the login is given. Anywhere else the login is only
the account and is held to the account's own shape, so an existing box's login
keeps working.

**Each user needs a domain (decided).** A bare IP can't be served, because routing and
certificates are per host name.

**Users get a shell (decided).** They need one to run box and to reach their own media.

**Root allows apps; users turn them on and off and run them (decided).** Users can read logs,
restart, update and back up their own apps; restart and backup are planned. Root decides
which apps they may have.

### Two files per seedbox (decided)

A user's values file can't be applied with root's power. One `storage.data.path`
pointing at someone else's downloads would end the isolation. So each seedbox is split
into what root grants and what the user tunes:

- **Grant**, `/etc/s5n/seedboxes/<user>.yaml`, root-owned: domain, namespace,
  puid/pgid, data and config paths, the apps the user may run, their node ports and
  instances. Root edits it with `box adduser` (planned), `box allow` and `box disallow`.
- **Values**, `~<user>/.config/s5n/values.yaml`, user-owned: everything else the
  schema allows (which allowed apps and instances run, app settings, tuning, image
  variants, schedules).

For an owner with no Linux account, box makes a home beside their data, `home-<user>`. Their
values file is in it, at the same `.config/s5n/values.yaml`.

Older installs keep these files at `/etc/s5n/seedboxes/root.yaml` and
`~/.config/box/values.yaml`. `box update` moves both, and `--grant` and `--values` still
accept the old paths. `box update --rollback-box` moves them back first if the previous box
needs them there.

Hand edits to either file are preserved: box reads, merges and diffs, and never
regenerates a file from scratch. box merges the two, and the grant always wins. A grant
key in the values file is an error that names the key, not something silently ignored.
Root's own seedbox works the same way, with root as the user.

`internal/seedbox` implements the split: it loads both files, merges them (a grant key in
values is an error naming the key and its line), checks the result against a chart
release's `values.schema.json`, and edits either file by splicing the bytes of the one
key that changed, so comments, key order, blank lines and indentation survive. `box` reads
and writes both files through it. The per-key decision of what the grant owns lives in
`internal/seedbox/grant.go`.

### The grant allows apps; values turns them on (decided)

The grant says which apps a user may run; whether they run them is the user's (decided). Root
can keep a user off the media servers and leave them every torrent client.

**The allowlist (decided).** `allow:` is a grant key: app names and catalog groups. `all`
allows every app.

```yaml
# /etc/s5n/seedboxes/alice.yaml
allow: [torrent, usenet, indexers, library, filebrowser]
```

Each catalog entry names one `group:`, named for the job rather than the app family, so a
replacement lands in the group of what it replaces. A new catalog app in an allowed group is
allowed with no root edit, and starts off. The catalog check refuses an app with no group and a
group named like an app. The groups may still be refined:

| group | apps |
|---|---|
| `torrent` | qbittorrent, transmission, rtorrent, deluge, qui, flood, autobrr, pbh |
| `usenet` | sabnzbd, nzbget |
| `library` | sonarr, radarr, lidarr, bazarr |
| `indexers` | prowlarr, jackett, nzbhydra2 |
| `media` | plex, jellyfin, emby, navidrome, tautulli, seerr, maintainerr, calibre-web, jfa-go |
| `tools` | filebrowser, netronome, syncthing |

A grant without `allow:` is an error naming the key; a missing key never means every app.
`box configure` writes `allow: [all]` for root's own box (decided).

**The app picker reads its order from the catalog (decided).** The catalog's `groups:` line
names the groups in the order `box configure` shows them, and each group's apps follow the
order the catalog has them in. The table above is that order: the torrent clients first,
then usenet, then the Arrs, the indexers, the media servers and their companions, the tools.
A chart that ships no `groups:` list is still shown a role at a time, the groups taking the
order their first app appears in, so the picker keeps no list of its own.

**On and off are the user's (decided).** `apps.<app>.enabled` is a values key. box refuses an
app the values turn on that the grant does not allow, naming the app, the values line and the
grant's `allow:` line. `requires` is checked against the apps turned on; allowing an app whose
requirement no allowed app can meet is refused at the allow.

**Node ports are assigned when root allows the app (decided).** A user cannot pick a port
shared with every other box, and a port assigned at allow needs nothing of root's in the user's
path. A port is held for an app never turned on; disallowing frees it. Reservations past the
lower band take ports from the rest of the range ("Root assigns the node ports apps declare").
The user opens and closes each granted port in values (decided); a closed port has no node
Service. Peer and sync ports start open, the Deluge thin client's daemon port closed. The
number and the Service's type stay the grant's: a user writes `apps.<app>.<block>.enabled`,
a closed port keeps its number and the app its own listener, and a path the release dials
inside the cluster — Deluge's daemon port — stays.

**Instances: root allows, the user runs (decided).** The grant's instance
list (suffix, host, category) stays whole: a suffix is a host name and a certificate, a category
a directory. The list holds no `enabled`. The user names the instances that run in values,
`apps.sonarr.run: [sonarr, sonarr-4k]`; an app turned on with no `run` runs its default
instance. box folds that into the list before rendering, and the chart does not change. The key is box's,
never read by the chart, and says so in its comment. An instance named there that the grant's
list does not hold is refused like a disallowed app.

**The cluster enforces the allowlist (decided).** A user's admission parameters
(`s5n-grant-<namespace>`) narrow to it: `blessedRepositories` holds the blessed repositories of
the allowed apps plus box's own image, which the wiring Job runs, and `nodePorts` the ports of
the allowed apps. Otherwise a user's kubeconfig runs a disallowed app's image past box. This
needs each repository to belong to one app, which the catalog check enforces. Root's box is
unbound, so `all` narrows nothing there.

**Commands (decided).**

| command | who | does |
|---|---|---|
| `box allow <app\|group>` | root | adds to the grant's `allow:`, assigns the node ports, rewrites the admission parameters; `--instance <name>` adds an instance to the grant's list |
| `box disallow <app\|group>` | root | removes from `allow:`, writes `enabled: false` into the user's values, applies and frees the ports; keeps the config; `--purge` deletes it |
| `box install <app>` | root, user | writes `enabled: true` into the user's values and applies; `--instance <name>` turns on one instance; refuses an app the grant does not allow |
| `box remove <app>` | root, user | writes `enabled: false` and applies; keeps the config; `--purge` deletes it |

Root runs `install` and `remove` on a user's box with `--user`, which arrives with `adduser`:
today every app command acts on root's own box. Editing values and `box apply` does the
same, and so will a dashboard's change requests, which never touch the grant.

`disallow` leaves grant, values and release agreeing (decided): a root action never leaves a
values file the user's next apply refuses, so the refusal fires only if the user turns the app
back on by hand. Config is deleted only by a typed `--purge` (decided). The config is the
user's, under their uid, so `remove --purge` is theirs too; turning an app off in values never
deletes.

**Migration (decided).** A grant written before the allowlist is refused by a box that reads
only the current shape, naming the key: `apps.<app>.enabled` is the user's values key, and the
grant has `allow:`. An install below the floor is moved by its stepping stone, whose box still
carries the grant migration: each grant `apps.<app>.enabled` and each instance's `enabled`
move to the user's values file, spliced with comments kept. A user's grant gets `allow:`
listing exactly the apps that were on, by name, never a group, so nothing widens. Root's own
grant gets `all`.

### Storage: host paths and claims box creates (decided)

A seedbox's data and config live on host paths. Mounting them (fstab, a pool, a union
filesystem) is the host's business; box never mounts anything. There is no CSI driver
and no provisioner: one that creates a directory or volume per claim splits `/data`
across filesystems, and hardlinks don't cross them. A disk mounted under the data path
after the apps started is seen by them: each app's `/data` is mounted with
`HostToContainer` propagation, so a later mount appears underneath and no restart is needed.

- **The chart takes a claim and nothing else.** `storage.data.existingClaim` and
  `storage.config.existingClaim` name claims that already exist. The chart creates no
  PersistentVolume or claim and has no hostPath, storage class or size setting. On a
  plain `helm install` the operator brings the claims, from any storage they like.
- **box creates them.** From the paths in the grant, box writes a static PersistentVolume
  (reclaim `Retain`, bound to exactly one claim) and its claim, before the release:
  for root at `configure`, for each user at `adduser` (planned). A host path never
  appears in a pod spec, so Pod Security `restricted` still admits every pod.
- **The namespace comes first, when it is missing.** box creates it with Pod Security
  `restricted` -- the labels root's `adduser` (planned) sets -- and only before the first
  volume: a claim written into a namespace that is not there fails after its
  cluster-scoped PV has been created. An existing namespace is never relabelled: root's
  or an admin's labels win, and one that does not enforce `restricted` is reported, not
  changed. A user's kubeconfig is namespace-scoped and cannot create a namespace, so root
  creates a user's at `adduser`; apply refuses and names that command instead of writing
  a volume it cannot finish.
- **Size is nominal.** A host path PV's capacity is not enforced; the disk is the
  limit. box writes a fixed size, and nothing a user edits can resize a static claim.
  box enforces no quota.
- **The data outlives the release.** The claims aren't release objects, so
  `helm uninstall` can't delete them; only box's `--purge` (planned) does.
- **`configure` creates the paths.** Guided configure reports back what it found: device, mount
  point, free space and owner. Unattended runs make the same check. Both
  refuse a data path the apps can't write.

**A grant can carry more than the data root.** A second disk, or an array someone will
not move, is `storage.mounts.<name>.path`: root grants one host directory per name, and
every app sees it at `/data/<name>`, so the data contract stays one tree. A name may not be
`downloads`, `media` or `sync`, and a path may not overlap the data or config root. box
creates its claim like the two roots (`<namespace>-s5n-mount-<name>`), and `configure`
makes the directory under the data root the mount lands on. `box configure --mount
<name>=<dir>` grants one and `--mount <name>=` drops it: the next apply deletes its claim
and volume and leaves the host directory alone. Configure checks the box's user can write
there and warns, without refusing, when the directory is on another filesystem than the
data root: a download moved into such a mount is a copy, not a hardlink.

**A path does not move once the box is installed.** The first `apply` binds each host path to
a static volume of box's own, and a volume's path never changes in place: `configure` shows
both paths as they are, and `--data-path` or `--config-path` naming another one on a box
that already has its release or its volumes is refused before anything is written. Moving
one is manual, and it is the same five steps for either path:

1. Stop the box's apps, and the wiring Job too: its finished pod still mounts the data
   claim, and a claim cannot go while a pod is on it.
   `$ sudo k0s kubectl -n s5n-alice scale --replicas=0 statefulset --all`
   `$ sudo k0s kubectl -n s5n-alice delete job s5n-wiring`
   (on a cluster box did not install, that cluster's `kubectl` instead of `k0s kubectl`).
2. Move the files, keeping hardlinks: `$ sudo mv /srv/s5n/data /var/data/library` while both
   are on one filesystem, otherwise `$ sudo rsync -aHAX /srv/s5n/data/ /var/data/library/`
   and then remove the old tree.
3. Point the grant at it: `$ sudoedit /etc/s5n/seedboxes/<login>.yaml`, its `storage.data.path`.
4. Remove the volume box made, the claim before its volume. The volume is `Retain`, so
   neither step touches the files, and step 2 already moved them:
   `$ sudo k0s kubectl -n s5n-alice delete pvc s5n-alice-s5n-data`
   `$ sudo k0s kubectl delete pv s5n-alice-s5n-data`
5. `$ sudo box apply` writes the volume from the grant on the new path and sets the apps
   back to their replicas; the wiring Job proves the hardlink again there.

### Homes, data paths and SSH (decided)

A user's seedbox files and their home directory are different places, because box hands
the grant's paths to kubelet as host paths, and mounting a host path follows symlinks on
the host. A user who owns a directory above their data path can swap the data directory
for a link to someone else's, and their next pod start mounts it.

- **Every directory above a grant path is root-owned and writable only by root.** box
  checks this at `configure`, `adduser` (planned) and `apply` and stops, naming the
  directory, when it doesn't hold. The leaf itself (`data/`, `config/`) belongs to the
  seedbox's puid:pgid.
  Root's own seedbox is exempt, since its user can already become root, which keeps
  existing installs with data under `/home/<user>` adoptable.
- **The default follows the homes.** box puts a seedbox at
  `<mount>/s5n/<user>/{data,config}` on the filesystem that holds the user's home,
  or at `/srv/s5n/<user>/{data,config}` when that is `/`. `<mount>/s5n/<user>` is
  owned by `root:<user>` with mode 0750, so other users can't list it. It is only
  the default: root can give any paths at `configure` or `adduser` (planned): a
  pool, a union filesystem, a dataset per user, config on a separate disk, as long
  as the rule above holds. Hardlinks only matter inside `data`, so data and config
  may sit on different filesystems.
- **A user's puid is their OS uid.** What they see over SSH is what the apps wrote, owned
  by them.
- **The home directory is an ordinary home:** dotfiles, `~/.ssh`, the values file and the
  user's kubeconfig. A first install and a migration put `~/data` and `~/config` symlinks
  in it, and `adduser` (planned) will too, so a login lands next to the files. box makes
  them with the user's own rights, never root's, because the user can swap anything in
  their home while box runs. It leaves alone whatever already has the name. box never reads
  through those links, and a user who breaks them breaks nothing but the shortcut.
- **box never follows a symlink when it walks a seedbox's files on the host** (configure's
  report of what a path holds, status, backup (planned)), so a link a user plants can't
  turn a root-run walk into a read of someone else's data.

SSH is the host's business, the way mounts are: box never edits sshd's configuration.

- **Password logins work (planned).** `adduser` asks for one password, or generates one
  and shows it once, and writes its hash to both the login (argon2id) and `/etc/shadow`.
  No copy is kept in plain text anywhere. Root's `box chpasswd <user>` sets both again. A
  user's own `box chpasswd` changes the web login only, since their box can't write
  `/etc/shadow`; `passwd` changes the SSH one, as on any Linux host.
- **Keys (planned):** `adduser --ssh-key <file|->` (repeatable) writes `authorized_keys`.
- **When the host's sshd refuses passwords,** `adduser` (planned) says so, names the
  setting (`PasswordAuthentication`), and points at `--ssh-key`. It doesn't change the
  setting.
- **Users join no group with power over the host** (no sudo, no docker, no k0s).
- **box never asks a user for their current password.** Logging in proved who they are,
  and their box acts through their namespace kubeconfig (mode 0600 in their home), not
  through a password.
- **SFTP-only accounts are not part of v1.** They need sshd configuration, which box
  doesn't own.

### How a user's box gets its power (proposed)

Without root, a user's box gets a kubeconfig scoped to that user's namespace. Everything
that would let the user reach past it is created by root at `box adduser` (planned), where the
user can't change it:

- **Storage.** Root creates the PersistentVolumes and claims (above), and the user's
  release uses them through `existingClaim`. PVs are cluster-scoped, so the user
  couldn't create one anyway.
- **Pod Security.** Root sets `restricted` on the namespace. Namespaces are
  cluster-scoped, so the user can't relabel their own.
- **Routing.** Root adds a Gateway listener for the user's domain that only accepts
  routes from the user's namespace. Without it, one user's HTTPRoute could claim
  another user's host name. The login is attached to that listener (see Logins).

**The cluster enforces the grant (decided).** box refuses a grant key in values, but a
user holds a kubeconfig for their namespace and can skip box (`kubectl set image`,
`helm upgrade` with their own values, a Service on any nodePort). So root installs a
ValidatingAdmissionPolicy at `bootstrap` and binds it to each user namespace at
`adduser` (planned), with that user's grant as its parameters: only the blessed image
repositories of the apps it allows, only the granted nodePorts and Service type, only the user and group its
pods run as, and no SecurityPolicies or Gateways of the user's own (see Logins). Pod
Security `restricted` still does the rest. This raises the chart's `kubeVersion` floor to
1.30, where the API is GA.

**Root assigns the node ports apps declare (decided).** A port on the node is shared by
every seedbox, so it lives in the grant with its Service type. The chart's catalog says
which apps expose one, and `box configure` settles each, in catalog order, for every app
it allows: a port the grant already holds is kept; otherwise box picks one at random
from the lower band of the NodePort range (30000-30085 for the default range), skipping
every nodePort a Service in the cluster holds and every port this run already picked.
Kubernetes assigns its own nodePorts (a LoadBalancer's, one per listener) from the rest
of the range and reaches into that band only when the rest is full, so a port there
isn't taken out from under the box; a fixed port outside it can be, and then every apply
fails. When the band has no free port, box picks from the rest of the range instead, and
only a range with no free port at all refuses, before any write; a port above the band
is never reassigned once its Service exists, so the exposure is only between the pick
and the first apply. A migrate install decides them too, though it installs with every
app off (the plan's apps are switched on afterwards): each port the source announced
(qBittorrent's peer port, Syncthing's sync port) is kept when it lies in this cluster's NodePort range and no Service holds it, because trackers
and any forward the operator set already point at it, and one is picked otherwise. The
line configure prints says which. The chart ships no default for qBittorrent's torrent
port: a fixed number is the collision this decision exists for, so a helm install must
set the key. A box installed while the chart did default it has no port in either file;
`box apply` and `box update` keep the number its release already renders (31111, the
chart's old default) and never pick a new one. A first install with no port in its grant
is refused and names `box configure`, which picks one.

## Logins (decided, mechanism proposed)

**One login per seedbox user, checked at the edge (decided).** A person signs in once,
with their account name, and reaches every app that has an admin UI: qBittorrent, the
Arrs, Prowlarr, qui, Tautulli. One auth provider checks the login at the Gateway. It is part of the
platform layer: root's `bootstrap` installs it, and `box adduser` (planned) adds the user
to it.
Each user's domain admits only that user. Behind it the apps have no login of their own
(the Arrs run with `External` authentication, Tautulli with its own switched off,
PeerBanHelper with its login switched off, qBittorrent with its password skipped for
the pods that reach it) and are reachable only through the Gateway.

**qBittorrent skips its password for the pods that reach it (decided).** qBittorrent
can't switch its login off, so it skips it for a list of subnets (`AuthSubnetWhitelist`)
and for loopback (`kubectl port-forward`). box writes the list on every apply
(`apps.qbittorrent.authBypass`, a key no file may set): the Nodes' pod networks with the
address this host dials a pod from carved out, because a host process reaches a pod from
inside the pod network (k0s's bridge, 10.244.0.1). A cluster whose Nodes name no pod
network, and a plain `helm install`, keep the private ranges (10.0.0.0/8, 172.16.0.0/12,
192.168.0.0/16, 100.64.0.0/10, fc00::/7), and apply says so. Everything that reaches it
is then one of two callers: Envoy, which forwards only requests the edge's login has
already admitted (qBittorrent's paths have no bypass at the edge, unlike an Arr's
`/api`), or an app the release's NetworkPolicy lets in. That is the same boundary the Arrs sit behind
with `External`. The apps that call it (the Arrs, qui, autobrr, PeerBanHelper, the
wiring Job) connect with an empty username and password, so no app's database holds
a copy of a qBittorrent credential. The init container still seals a generated
password into `qBittorrent.conf`, so qBittorrent never mints a temporary one and
prints it to its log, but nothing is given it. `box configure` no longer asks for a
qBittorrent login name; `apps.qbittorrent.webuiUsername` keeps its `admin` default only
so that existing values still validate.

**rTorrent's XML-RPC has one door per kind of client (decided).** The Arrs and autobrr
speak XML-RPC over HTTP and reach it through the chart's method filter,
which admits only the methods a client sends; a `box shell` uses the filter's second
listener. PeerBanHelper has no rTorrent module at the version box pins, so it is not
wired to the daemon. Flood's rTorrent client speaks the daemon's SCGI framing, which `/RPC2` is
not, so the filter answers that too, on a third listener its Flood profile owns: the
daemon's socket stays a unix socket no pod dials, and the NetworkPolicy names Flood's
pod alone for that port. A Flood that drives qBittorrent, Transmission or Deluge reaches
that client's ordinary API, and its own catalog entry names every client it can drive
while the chart admits it to just the one.

**Who the login is (proposed).** The web login and the account that owns the files are
different things, so `configure` offers one and shows the other. The default is the name of
the OS account behind puid, read from the host's own account database, and only then
the account of whoever ran the command; the answer is editable, and box couples
nothing else to it. Guided `configure` prints both in its record, `files  core  (uid 1000,
gid 1000)` and `login name  liara  (web login)`, so a box where the two differ says
so instead of looking like a box where they agree. Neither account is created by box.

**One auth mechanism, no fallback (decided).** Wiring a login into each app separately
would be a second auth system with its own reset path, tests and docs, so box doesn't
build one. That is why Envoy Gateway is the only Gateway implementation box supports.

**The password is never stored where it can be read back (decided).** The provider keeps
a hash and nothing else does. A forgotten password is reset, not recovered. `configure`
(and `adduser`, planned) asks for one; an empty answer means box generates a random one
and shows it once, at the end of the run, the way swizzin always has. Credentials
between apps (API keys, the qui and autobrr accounts the wiring Job signs in with) are
generated, kept in the release Secret, and never the person's password.

**The password has a length and a list, and nothing else (decided).** Setting the login's
password means at least twelve characters, counted as characters and not bytes, and nothing
on the ten thousand most common passwords (SecLists' `10-million-password-list-top-10000.txt`,
MIT, embedded in box and compared without case). There are no composition rules: no digit,
symbol or capital is required, and any combination is refused only by those two.
`configure` refuses and asks again with one line naming the rule it broke
(`too short: at least 12 characters`, `too common: pick another`); an unattended
`--password-file` stops before anything is written and names the same rule. A password box
generates is 32 characters and passes both. The rule applies only where a password is set,
a first run or a change: a stored login is a hash and is never read back or re-checked.

**Plex and Seerr sign in through Plex (decided).** Players talk to Plex
directly, and Seerr's users are the Plex server's friends, so these two stay outside
the provider. Skipping the Plex claim at `configure` stays allowed, with a warning that
until the server is claimed, whoever signs in to Seerr first becomes its owner. A
migrated server that is already claimed needs no warning. A Plex Seerr's first admin is
that one interactive sign-in and nothing in a release can create it, so the wiring Job's
receipt asks for it only where there is none: it reads Seerr's own `initialized`
flag, prints no row on a box whose Seerr already has its admin (a migrated one does,
from the settings its snapshot carried), and names `seerr.<domain>` — never a
`/seerr` path — as the address to sign in at.

**Seerr's Arrs are the wiring Job's (decided).** A request a person approves goes to
the Arr named in Seerr's own settings, so the Job registers every Sonarr and Radarr
this release runs there: the release's address and base, the Arr's key, and the root
folder and first quality profile the Arr reports behind Seerr's own connection test,
which is called before anything is saved. Each entry is `default` for its kind and
marked 4K from the instance's `4k` suffix, so a 4K pair serves 4K requests. The entry
is owned by its id, adopted by the address it dials on a migrated box, and on update
only those fields are overlaid: the name, tags and switches stay the person's. The Job
writes them on a Jellyfin-mode Seerr it set up itself, whose owner is the box login and
whose password is in the release Secret, and on later runs of one it recorded setting
up. On Plex it writes them once the person's sign-in has made the admin: Seerr's own API
key acts as that first administrator, the Job reads it from the instance's settings on
the config claim, and the rows wait for the sign-in until then. A Seerr set up for another
media server, or a Jellyfin one set up before box, is the person's: its rows are `pending`
and say so.

**Jellyfin keeps its own accounts, and box makes the one a person has to know
(decided).** Its players authenticate against the server with its own tokens, so it
is served at `jellyfin.<domain>` and that host bypasses the login, like Plex's. Its
users and its API keys are rows in `data/jellyfin.db`, its libraries are rows there plus
`root/default/<name>/` (the options the server serves and a `.mblink` naming the folder),
and its first-run wizard is an API, so nothing can be sealed into a file before it starts.
The chart closes that wizard inside the pod: an init container runs the app's own image
against the same `/config`, bound to localhost only, waits for the server it
started, names the person's account (the box login's name) with the generated
password, completes the wizard, stops that server with `SIGTERM` and waits for it so
the database and its WAL are flushed, then exits. A pod is not Ready while an init
container runs, so the Service has no endpoint and the Gateway has nowhere to send a
request: there is no moment a server answers the outside with the wizard open. The
wiring Job then keeps an automation account of its own for every later run, gives each
Arr instance's library directory a library named for a person -- TV, Movies and Music,
with an instance's suffix in front as a word (4K TV, Kids Movies) -- and points every
Bazarr instance at the server with the libraries that hold its own pair.

The pod's second init container owns `network.xml`'s bind address, and runs after the
wizard on *every* start. The wizard leaves `LocalNetworkAddresses=127.0.0.1` behind --
that is what keeps the server it starts off the pod network -- and a restore in the
wizard could not be trusted with it, because a trap does not run on `SIGKILL` (an OOM
kill, an eviction, a reboot, a pod deleted past its grace period), and the start after
that one never runs the wizard again: `system.xml` says the wizard is complete, so
nothing would put the file back and the app would bind loopback, unreachable and never
Ready, for good. So the second container writes that element empty (every interface,
the only value that leaves the app reachable from outside its pod; the NetworkPolicy is
the gate) and edits nothing else, on every start. It is also the container that clears
a proxy list the values no longer justify, and it runs whether or not the box names
proxies at all.

**A seedbox has two passwords (decided).** The login is kept only as a hash and never written
into an app. The app password is for the accounts box makes in Jellyfin, Emby, Calibre-Web,
Navidrome and Deluge's desktop client. It isn't the login because devices save it, and Deluge and
Navidrome store it readably. The chart generates it as the Secret's `app-password`, and box prints
it once.

Each app's own key in the Secret is the password box believes that app has. It starts as the app
password. An existing key is kept, so an update never changes a password.

**`box chpasswd --apps` changes it in every installed app (decided),** after asking, because it
replaces a password set in the app. Calibre-Web and Deluge take it at a restart. Emby and Navidrome
need the current one, so box can't change a password it didn't set. An interrupted run can be run
again: `app-password-next` holds the new password until every app has it.

A migrated Emby keeps the accounts it had: its wizard flag is `config/system.xml`'s
`IsStartupWizardCompleted`, and the chart's init
container finds it complete, so it names nobody and writes no password over an
account the source had. A person signs in to a migrated one with the account they
already used. A migration writes `.s5n-user-password` in the config of an app whose account
kept its own password, and box prints no password for that app. Calibre-Web has no first-run
wizard, so the migration sorts out its accounts: without one named after the box login, it
renames `admin` and keeps the password. An account still on Calibre-Web's default password
gets the one box generates, because `/calibre-web/opds` is served without the login. Its init
container then checks which accounts that password opens, and box prints it with those names
only. On an installed box whose chart is too old to do this, the default password stays and
the report says to change it. The migration prints the passwords box made at the end. A migrated server keeps the accounts it had -- the database rewriter
renames nothing -- and box's automation account is added beside them; when the
source's own administrator password is not one box holds, the receipt names the
accounts it found rather than renaming or resetting one. When box holds no password
that opens the server at all -- the normal state of a server it did not create -- the
receipt says so as one `pending` login line naming the account to give the Secret's
password to, the steps that need a session are `skipped` with the same sentence, and
the Job carries on to every other app: nothing about a Jellyfin password is a reason
to leave a box's Arrs unwired. A server that is unreachable or answers 5xx is still a
failed step.

jfa-go keeps no accounts of its own -- its admin page signs in to Jellyfin's -- so while
that login is `pending` after a migration, or the release has not run Jellyfin at all,
box leaves jfa-go out of the release rather than starting it to fail: `box status` shows
the wait with the receipt's own fix, and the first `apply` after that sign-in works
switches it on.

That same host has to be told whose forwarded address to trust (`KnownProxies`): with
the list empty Jellyfin ignores `X-Forwarded-For` and every request through the
Gateway counts as local, and a local caller reaches the endpoints Jellyfin answers
without a credential. `configure` reads the cluster's pod network from its Nodes'
`podCIDR`s and records it in the grant, and the chart writes it into `network.xml`
before every app start -- the app builds its forwarded-header handling once, at
startup, so a value written through the API afterwards would not take -- so the range
is a fact about the cluster rather than a guess in a file. It is the same container
that owns the bind address, and it writes the list even when the box names none: the
app saves the file whole, so an earlier values file's list would otherwise outlive it.

Seerr talks to one media server: it runs on Plex when Plex is on, and Jellyfin otherwise,
and a box with both can add a second instance against the other. For a Jellyfin Seerr, the
wiring Job signs in as the person's account, syncs the server's libraries, switches on the
ones box made, stores the address people reach Jellyfin at, and initializes it; a Seerr
that is already set up is left as it is.
Hardware transcoding is not here either; Jellyfin transcodes in software until a GPU
is a platform feature Plex and Jellyfin share (architecture.md, "Catalog").

Tautulli used to be the third, with its own Plex-based login on top of the app. That
login is switched off behind the box's, and box seals it off on every start: a
non-empty `http_password` is the switch that makes Tautulli ask for a password
(plexpy/webstart.py at v2.18.2), so the app's init container clears the pair and the
two flags that hash it, and `migrate` writes the same into a source's file and says
so in its confirm. 2.19 put two more switches in front of a password that is empty,
and box seals both: without `first_run_complete` the app mints itself a random
password on a start where the setup wizard never finished
(plexpy/__init__.py:3121-3145 at v2.19.1), and without
`allow_public_no_password` it refuses every client outside the local network and
every request a reverse proxy forwarded (webstart.py:406-441) — which is every
request the Gateway makes, because Envoy sends `X-Forwarded-For`. It is served under
`/tautulli`, and its own URL root is sealed to
that prefix: the redirects it builds are absolute (`/` to `/home`, a refused request
to `auth/logout`), so an app that does not know its prefix leaves it -- and lands on
the box's own `/auth`. Its HTTP proxy switch is sealed on for the same reason: with
it on CherryPy reads the Gateway's `X-Forwarded-Proto` and builds those absolute
URLs with `https` (webstart.py:191-193,229 at v2.18.2), and with it off it answers a
`303` to `http://…` behind the TLS edge.

**A plain `helm install` must say who checks the login (decided).** The chart requires an
explicit `auth.edge: true`, with no default, and refuses to render without it. box sets
it; an operator without box sets it to say they put a login in front themselves, the
way an ingress with basic auth does. The chart never wires per-app logins.

**The provider is Authelia (decided).** Users live in a file with argon2id hashes, and
Envoy's ext_authz asks Authelia about every request. Apps that speak OIDC (qui) use its
OIDC provider. box installs it from its own small manifests, not the upstream chart, so
that it runs as a non-root user under Pod Security `restricted`. Authelia requires a
storage backend (SQLite, with its encryption key), so the users file and the database sit
together on a claim box creates, never in a Secret, because Authelia can't watch a file
in a Secret volume. That means exactly one replica, with file watching on, so a password
change shows up without a restart. Its sign-in page is served at `/auth` on each
seedbox's own host name, so a seedbox needs one certificate and one cookie domain.
A request that is not a navigation is refused rather than redirected: ext-authz answers
401 when the request accepts JSON or marks itself as an XHR (`X-Requested-With`), and
the portal's 302 otherwise, so an app whose session has ended fails its own background
call instead of handing a page the login document. A request that accepts anything
(`Accept: */*`, which a `fetch` with no header of its own sends) is read as a
navigation and gets the 302, which is the one shape nothing at the edge can tell apart.

**Apps that speak OIDC sign in through the login (decided).** Authelia is also an OIDC
provider, with issuer `https://<host>/auth`; an app the chart's catalog marks `oidc: true`
(qui, autobrr and FileBrowser Quantum) has its own login switched to it, so a user still
signs in once.
autobrr's sign-in page sends the browser to the provider itself (its own automatic OIDC
login, new in 1.91); qui at v1.36.1 offers the provider as the one button its sign-in
page has and has no automatic redirect, so that first visit is one click. FileBrowser
Quantum is told its whole login in the `config.yaml` the chart writes -- its client id and
the issuer, with the secret in its environment because it has no file spelling for one --
and it refuses to start when the provider will not answer, so its pod waits up to 3 minutes
for the login before the app starts. Its Ready is still that proof;
qui and autobrr only discover the provider when a page or a request asks, so for
them only a sign-in does. Each seedbox has its own client per
app, `<namespace>-<app>`, and its own authorization policy that admits only that seedbox's
user. root's `configure` writes the client secret once into a Secret in the seedbox's
namespace and only its digest into the login, and so does root's `apply` when it enables
an OIDC app whose client doesn't exist yet: the plan counts a missing client as login
work. A user's `apply` can't write the login, so when the release would mount a client
Secret that isn't there it stops before the confirm and names `box configure` as root. The
login serves OIDC exactly when its configuration names a client: the same render decides
the provider block and the Deployment's mount of the signing material, because Authelia
exits on a provider with no clients. The provider's signing key is generated
once and kept beside the login's other key, outside its ConfigMap. The app reaches the
issuer from its own pod over the box's own HTTPS name: the chart aliases that name to the
Gateway's proxy Service (an address root's `configure` records in the grant whenever the
chart's schema declares the key -- not only when an app that uses it is on, because a
migrate install answers `configure` with the plan's apps off and switches them on afterwards),
opens egress to the proxy alone, and trusts the box's root where the certificate is
self-signed. Only the
Gateway's proxy may reach the login's pod at all. A plain `helm install`, or a grant from
before the provider, has no recorded address. qui and autobrr then keep their own login on,
because their API paths bypass the edge's. The account is `s5n`, with its password in the
release's Secret.

**The login gives an account no group, so no app can make it its admin (open).** An app
that grants its own admin by a group claim -- FileBrowser Quantum is the one in the
catalog -- gets nothing to match, because box writes each login's row with a name and a
digest and no `groups:`, and a client may not ask for the `groups` scope. Such an app is
served to the provider's one account as a full-permission user of `/data`, and its own
settings stay the chart's, which is the honest split while the chart owns its config file.
Making the owner an app's admin is a login change -- a group on the row, `groups` in the
client's scopes and a client's `adminGroup` -- and it raises `min-box`, because an older
box would write neither.

**An app that keeps its own user table has one account box owns (decided).** qui and autobrr hand out API keys only to a signed-in session, so the wiring Job
can't be given a key up front. The chart generates a password for each in the release's
Secret, beside the qBittorrent password and the Arr keys, and box owns the account
outright: the app's init container creates it if it is missing and sets that password on
every start, so a password changed inside the app is put back at the next restart, and
until then the wiring Job's report names the mismatch. The Job signs in with it on every
run; no API key is minted or kept. With that session it registers what the box holds: qui's
one qBittorrent instance and one Arr instance per Sonarr and Radarr, each adopted rather
than duplicated when the box already has a row for it, and each proved by the app's own
connection test. This account's password login is the one the Job uses,
so it stays routable: since autobrr 1.91 switching its built-in login off does not hide
the form, it makes `POST /api/auth/login` answer 403
(`internal/http/auth.go:122-126` at v1.91.1), and the Job then has no way in at all. For
autobrr the form is not offered because the app sends the login page to the provider
itself (its own automatic OIDC login), and the account is reachable only past the edge's
login or from the wiring Job, which the NetworkPolicy allows. The account is named `s5n`
in both apps; it is the wiring Job's, not another way in for the person, whose way in is
still the provider.
PeerBanHelper's token is that app's version of the same trade. It is generated once in
the release Secret and handed to the app through its environment, and it is load-bearing
twice over even though nobody signs in with it: PBH reads it as its own `pbh.apiToken`,
and a blank one sends the app into its first-run wizard instead of serving the API (and
while it is uninitialised, `/api/oobe/*` is open). It is not a check the app makes: with
`pbh.web.requireLogin=false` the switch is off before PBH reads a token at all, so a
request carrying no token -- or the wrong one -- is let through, and nothing would
notice the Secret and the app disagreeing. What keeps PBH's API from anyone but this
seedbox's user is the edge in front and the NetworkPolicy, not the token; the wiring
Job is the only client that carries it. Readiness depends on the same switch: the probe
asks the app's API, which answers without a credential only because the login is off.

A browser that was ever given PBH's token keeps it in `localStorage` (a `?token=` link,
or the form), along with the API endpoint it was pointed at: a stale or bogus endpoint
(a port on `127.0.0.1`, say) makes the page ask for one in a popup and answer
"unable to parse", which is the same stored state and the same cure -- neither is
something the box can fix from the server. And PBH counts every failed login against
the caller's network: three per
page load trip its 15-minute lockout, after which every request answers 429 and a
working box looks like a routing fault. The cure is the browser's own: clear the site's
data for the app's host (or open it in a private window). The token the form asks for is
the release Secret's `pbh-token`, which is not something a person should have to
re-enter.

**The login is on root's Gateway, and users can't take it off (decided).** The
SecurityPolicy that sends requests to Authelia targets the `s5n` Gateway itself and lives
beside it in `s5n-gateway`, so every listener is behind the login unless root says
otherwise: each host's HTTPS listener, the shared port-80 listener, and any listener added
later. Every route attached to them is covered, including any route the user adds later.
Envoy Gateway lets a policy on a route override the Gateway's, so the grant denies users
any write to SecurityPolicies, and to Gateways so a user can't open a listener of their
own. Users still create their own HTTPRoutes, so the chart is unaffected. Exemptions live
in Authelia's own rules, which root owns: paths that check their own key (the Arrs' `/api`,
and `/ping` for health checks), Plex and Seerr (each at a name of its own), and the
sign-in page itself.

**The sign-in path is root's (decided).** Authelia lets everything under `/auth` through
without a login, and Gateway API sends a request to the most specific route, so a user's
route under `/auth` on their own host would be served without one. The grant refuses a
user's HTTPRoute that matches `/auth` or anything under it. It also refuses regular
expression and percent-encoded path matches in a user's routes, because those can reach
`/auth` without spelling it. The chart uses neither.

One listener is left out on purpose: each host's own port-80 listener gets a root-owned
policy with no login, written with the listener before box asks for the certificate. Only
root's redirect to HTTPS and cert-manager's challenge route can attach there, so nothing
opens. It has to be this way: Authelia refuses any plain-HTTP request before it reads its
rules, so a challenge behind the login would never pass, and a plain `http://` link would
fail at the login instead of redirecting. Each user's domain admits only that user.

**Sessions live in Authelia's memory (decided).** Authelia keeps sessions in memory unless
it has Redis, and box doesn't run one. Adding a user changes Authelia's rules, which means
a restart, so `adduser` (planned) signs every user out. A login expires after an hour
idle; "remember me" keeps it for 30 days.

**The login's password changes only through `box chpasswd` (decided).** Browsers stay
signed in. `--sign-out` restarts Authelia, which ends every session. Users changing their own is
planned. The
provider offers no self-service change and no reset, because Authelia allows those only
after an emailed one-time code, and box asks for no mail server. A user who has
forgotten their password asks root. Authelia still needs a notifier configured to start,
so box gives it the filesystem one, which sends nothing.

Proposed:

- A user's `box chpasswd` (planned) can't reach the users file: their box holds a kubeconfig for
  their own namespace and nothing else. So the user's box hashes the password locally and
  leaves a request in the user's own namespace. A root-owned writer beside Authelia picks
  it up, maps the namespace to its login name from root's record, rewrites that one row
  and deletes the request. Root's `chpasswd` writes the file itself. With self-service off,
  Authelia never writes it, and the password never leaves the machine it was typed on.
- Unattended, a password comes from a file or stdin, never a flag (it would sit in shell
  history and `ps`), and none supplied means a generated one, printed once.

**The sign-in page carries the s5n mark, in root's theme (decided).** Authelia can be
themed only through its `theme:` and `server.asset_path`, so box draws `logo.png` from
root's `theme:` and `favicon.ico` from the brand's own picture, and puts them beside the
login's configuration. A theme pair (`s5n`, the default) gets Authelia's dark page and the
pair's dark palette, so the mark is drawn in that palette's ink; a pinned light variant
gets the light page. The favicon is one picture in every theme: it is drawn for a browser's
tab, which is not a page box paints. The page's own colours come through an Envoy Gateway
Lua filter on the login's route: the filter serves a stylesheet under `/auth` and adds one
`<link>` to the portal, and the sheet is the same palette as the mark. Lua is enabled only
on the Envoy Gateway box installs, so it stays off for a controller box did not install;
one whose configuration has it off leaves the page stock rather than a route that answers
500. Authelia's Content-Security-Policy is left as it ships, because `'self'` admits a
same-origin sheet. Root's `apply` re-renders the login whenever its configuration,
pictures or filter differ, so a theme change shows up at once.

## Commands

Status per command: **design** is **D** decided or **P** proposed; **state** is **built** or
**planned**.

| command | who | does | design | state |
|---|---|---|---|---|
| `box bootstrap` | root | prepares the host: finds or installs the cluster, the platform layer, directories; then runs `configure` for root | D | built |
| `box configure` | root, user | sets up a seedbox: domain, paths, apps, existing data, Plex claim | D | built |
| `box adduser <name>` | root | creates the OS user and shell, the grant, and the namespace pieces above; then runs `configure` as that user | D | planned |
| `box chpasswd` | root | changes the login; `--sign-out` signs out all browsers | D | built |
| `box chpasswd --apps` | root | changes the app password | D | built |
| `box chpasswd <name>` | root, user | root for any user, a user for their own | D | planned |
| `box deluser <name>` | root | removes that user's seedbox, with the same keep rules as `uninstall` | P | planned |
| `box allow <app\|group>` | root | lets a seedbox run an app or a catalog group; `--instance` adds an Arr's second instance | D | built |
| `box disallow <app\|group>` | root | takes an app back, turning it off; keeps its config, `--purge` deletes it | D | built |
| `box enable-ipv6` | root | enables IPv6 for a box installed without it, restarting every app | D | built |
| `box install <app>` | root, user | turns an allowed app or instance on | D | built |
| `box remove <app>` | root, user | turns an app off, keeping its config; `--purge` deletes it | D | built |
| `box apply` | root, user | makes the seedbox match the edited values: diff, confirm, apply | D | built |
| `box update` | root, user | moves to the next chart release | D | built |
| `box update <app>` | root, user | moves only that app to its next image | D | planned |
| `box rollback <app>` | root, user | puts an app back on the image it ran before the last update: held, or pinned in values with `--pin` | D | built |
| `box pin <app> <ref>` | root, user | follows one app's tag, or freezes it at a digest (`5.3`, `5.3-lt2.1`, `sha256:…`, `tag@digest`), then applies | D | built |
| `box unpin <app>` | root, user | lets one app follow the chart's pins again, then applies | D | built |
| `box preset qbittorrent <preset\|--undo>` | root | sets qBittorrent to a preset (`light`, `1g`, `10g+`), stopping it to write the settings; `--undo` puts the newest backup back | D | built |
| `box status` | root, user | the one-screen answer to "is my box okay?" | D | built |
| `box doctor` | root, user | the slow probes behind status | D | planned |
| `box logs <app>` | root, user | the app's last 100 lines; `--follow`, `--lines`, and `--previous` for the run before a restart. For an app the migration turned off, the lines box saved | D | built |
| `box shell [-- <cmd>]` | root, user | a shell, or one command, in a throwaway toolbox pod on the box's data | D | built |
| `box restart <app>` | root, user | restarts one app | P | planned |
| `box backup` / `restore` | root, user | app configs, qBittorrent state, Arr databases; nothing until configured | D | planned |
| `box migrate` | root | adopts an install box didn't make: `discover` reads and plans, `cutover` takes the final snapshot, `apply` installs or adopts from it | D | built |
| `box uninstall` | root | removes box from the server | D | planned |

`--user <name>` (planned) lets root run any user command against that user's seedbox.

One command that writes runs at a time. Another one waits up to 30 seconds, then refuses.
Root's lock is its own, in `/run/s5n-locks`, so a user's command never keeps root's out;
root then waits up to two minutes for the user's lock
and goes on without it. A timer wake that another command keeps out exits 0 and records
the skip, which `status` shows and the next completed check clears. `box update --check`
and `--dry-run` take no lock.

A killed `box apply` or `box update` can leave an app stopped, or a Helm revision
unfinished. The next one starts the app again, and marks that revision as failed so Helm
can install. After a killed `box update`, only `box update` can finish it.
Every other command that installs a release will refuse until then, because it could put an app back on its old version.
An app that already runs the new image is not copied again, because its
config is already the new version's. Once an update has finished the move, `box rollback`
will use the copy the killed run made. `box status` lists a still-marked stopped app
and an unfinished revision as problems, and shows the command that finishes them: `sudo box apply`, or `sudo box update`
after a killed update. That command installs the release again even if nothing else changed. While box updates an app, `box status`
shows it as `updating` until its new pod is ready or the update fails. That isn't a problem. An app you scaled to zero yourself stays
an informational row. Don't run Helm by hand while box runs: box would take its
unfinished revision for a killed one.

If box is killed during a rollback, the app's settings can be half restored (decided). The
next `box apply`, `box update`, `box rollback` or `box configure` will restore all of them
from the same snapshot, then start the app on its old image. Until then the app stays
stopped, and `box status` lists it as a problem. If the snapshot is damaged, the app will
stay stopped and box will say why.

### bootstrap and configure (decided)

They are different jobs. `bootstrap` sets up the machine once. `configure` sets up one
seedbox: once for root, once per user through `adduser` (planned). Every step of both is
safe to re-run. The cluster decision is in `architecture.md`.

**The cluster, when there isn't one (decided).** On a clean host, bootstrap is the
installer. It runs only as root, only after the decision found no usable cluster, and it
refuses if anything named k0s is already there — the binary, a k0s state directory with
something in it, its unit, or something listening on 6443 — because that k0s is not
box's to replace. The release and the sha256 of its asset for each architecture (amd64,
arm64) are pinned together in the chart's `platform.yaml`, never read from k0s's release:
a checksum served beside the archive proves only that both came from the same place, and
what box writes runs as root. Box can't carry them, because it can't know the sum of a
release newer than itself. The sums are written in the pull request that moves the pin:
`.github/workflows/k0s-sums.yaml` runs `go run ./hack/k0s-sums --write` on Renovate's
branch (it refuses when the asset and k0s's published sum disagree) and commits the two
lines as the sums bot — a GitHub App whose token, not `GITHUB_TOKEN`, pushes them, because
a `GITHUB_TOKEN` push starts no workflow and Renovate, which has no post-upgrade hook,
would wait on a head CI never saw. The bot's email is in `gitIgnoredAuthors`, so Renovate
still commits to its own branch. CI checks the sums against the published assets, and
`hack/e2e-k0s.sh` boots the pinned release and hops from the one before it, so a patch
merges on that green run; a k0s minor is the maintainer's.
The download goes to a temporary file beside `/usr/local/bin/k0s` and is hashed while it
is written; only a match is renamed into place, so an interrupted or tampered download
never lands where the unit would exec it. Then `k0s install controller --single
--config /etc/k0s/k0s.yaml --kubelet-extra-args=--node-ip=<uplink address>
--disable-components=metrics-server,autopilot,update-prober`, `k0s
start`, and box waits until the API answers `/readyz` *and* a node is Ready through
`/var/lib/k0s/pki/admin.conf`: readyz turns true a moment before the node registers, and
the decision that follows refuses a cluster that lists no nodes. Only then is the cluster
probed for its distribution and platform layer and recorded — a cluster box started but
cannot reach is never written down as one box manages. Any failure after the binary is in
place says exactly what is left on the host and the command that removes it
(`k0s stop; k0s reset`), then stops. box never runs that reset itself: it would also
destroy a k0s installation box did not make. With the cluster up, bootstrap goes on to the
platform layer and `configure` exactly as it does on a host that already had one.

**k0s runs without the components box never uses (decided).** metrics-server, autopilot
and update-prober are off, and the kube-router and kube-proxy metrics are not on the node's
address: box scrapes none of them. `box update` closes both on a box installed before this,
rewriting a config an earlier box wrote and leaving one it did not.

**The node's address is box's choice (decided).** kube-router's automatic MTU is the
MTU of the interface that holds the node's primary address, not the smallest on the
host. Left to itself, kubelet takes the address the node's name resolves to, and k0s
takes the first non-loopback IPv4 in interface order for the API, so a host already
running a tailnet or a VPN can register the node on that tunnel. Every pod then gets the
tunnel's MTU (1280 for Tailscale), and anything tunnelled from a pod fragments every
packet. So box pins the address when it installs k0s: the source address the kernel
would use on the default route, given to kubelet as `--node-ip` and written as
`spec.api.address` in a minimal `/etc/k0s/k0s.yaml`. box never sets an MTU; with the
node on the uplink, the automatic one is right for ethernet, PPPoE (which counts as an
uplink, not a tunnel) and whatever a cloud gives.
- **A default route through a tunnel stops the install,** naming the interface and the
  MTU every pod would inherit. There is no override.
- **A `/etc/k0s/k0s.yaml` box didn't write is never overwritten.** It is box's own
  file, and it carries what box cannot leave to k0s: the API address, the cluster's pod
  and service networks (the host's firewall rule reads those back out of it rather than
  holding a second copy), and the two metrics listeners closed.
- **Another tool's network configuration in `/etc/cni/net.d` stops the install,** naming
  each file: CNI hands a new pod the first config by name, and k0s writes its own only
  when it is absent, so the first pods would join that network instead of kube-router's
  and land outside the podCIDR the host guard covers. Moving it aside is the operator's,
  because another workload on the host may use it.
- **Once the API answers, the Node's address is checked against the pin;** a mismatch
  fails like any other step after the binary is in place, naming both addresses.
- **A server with a public IPv6 address gets a dual-stack cluster.** box adds that address
  to `--node-ip` and gives k0s an IPv6 pod network and service network. It doesn't use a
  private or temporary IPv6 address, or one on another network link. IPv4 keeps working if
  the server loses its IPv6 address later.
- **`sudo box enable-ipv6` enables IPv6 for a box installed without it (decided).** box backs up
  k0s, adds the IPv6 networks to the host guard, then restarts k0s and every app. If that fails or
  you press Ctrl-C, box restores the backup and stays on IPv4 only. After a power cut, `box status`
  says the setup was interrupted, and the same command finishes it. There is no command to go
  back to IPv4 only.
- **A server with only IPv6 stops the install.** GitHub and ghcr.io have no IPv6 addresses.
- **On a cluster box didn't install,** a node address on a tunnel this host holds is one
  warning line. box doesn't change that cluster.
- **Only a real host proves it:** kind never boots k0s, so `hack/e2e-k0s.sh` runs on the
  CI runner itself.

**Only a cluster box installed gets its host firewall opened (proposed).** A
Fedora-family host runs firewalld, and its default zone ends the FORWARD chain with a
reject. That is exactly enough for the traffic kube-proxy DNATs — pod to Service, and a
Service's traffic from outside — so the apps, the wiring Job and the lock proof all run;
what it refuses is the traffic kube-router routes pod to pod through the host, which is
Envoy dialling an app's own pod address, refused at once, and every request behind the
login answering 403. On a host where box installs k0s, box writes the cluster's pod and
service networks into the k0s config it installs with (`spec.network`) and adds them to
firewalld's trusted zone, permanently and in the running configuration, asking first so a
source that is already there is left alone; the plan says so before the confirm and the
run says so when it is done. It does not reload the host's firewall: a reload re-reads
every zone from the permanent configuration and would drop runtime-only changes another
tool made. On a cluster box did not install, box knows neither network and changes
nothing: the plan carries a warning, printed before the confirm, with the two commands
k0s's own documentation names (`firewall-cmd --permanent --zone=trusted
--add-source=<podCIDR>` and the same for `<serviceCIDR>`), and the operator runs them.
Nothing else is opened. The Gateway's address and the torrent Service are DNAT'd like any
other Service, so they pass; a single-node k0s box needs no port opened for its API, its
kubelet or its etcd, because box and the kubelet reach them over loopback, which
firewalld's trusted zone already admits. Only a real host proves any of this — kind has
no firewalld — so the unit tests pin the command sequence, and a VM rehearsal is the
proof.

**Every box keeps its host's own processes out of the pod network (decided).** The
policies above stop a pod; they cannot stop a process on the host. A pod's own node is
always admitted, and kubelet's probes come from the same address as a user's `curl`, so
any uid on the box can dial an app's pod address or its Service ClusterIP and skip the
login entirely. box closes that at the host: one nftables table of its own, `inet
s5n-host`, whose output chain refuses every new connection into the cluster's pod and
service networks unless the socket belongs to root or to the control plane's own uids
(kube-apiserver, kube-controller-manager, kube-scheduler, kine, etcd,
konnectivity-server), as run by the cluster's own system service. `box bootstrap`, `box
update` and `box enable-ipv6` each read those uids again. If box can't confirm the API
server's uid, it warns and leaves the guard as it is. The chain runs after conntrack and before NAT, so it reads the
address the socket dialled, not the pod kube-proxy rewrites it to: a connection to the
node's own address — the Gateway's LoadBalancer, a NodePort — is not refused, and host
users and `ssh -L` reach the login. The `kubernetes` Service and cluster DNS are accepted before the reject, for
a non-root hostNetwork pod on a cluster box didn't install. A packet with no socket has
no uid, fails the rule and is not rejected; that is deliberate.
The networks are the cluster's own answer on every cluster: the Nodes' `podCIDRs` and
the ServiceCIDR API (or the valid range in the API's refusal of a dry-run Service).
Every existing non-hostNetwork pod
address and every Service ClusterIP is checked against the sets first: one outside them
means no rule and a warning naming the address and its object, because a set that
misses it would not cover that cluster. **On a cluster box didn't install or with the
guard off, any process on the host can reach every app without the login, and
NetworkPolicy cannot prevent it.** The inputs live in `/etc/s5n/guard.conf` beside the
record, read strictly and by key; `box-host-guard.service` loads them `Before=network-pre.target`,
which is before k0s, because at boot the API is not up yet. `box.yaml`'s `guard.host` is
`on` or `off`; absent, bootstrap decides by who installed the cluster. A host box sets up
itself is not asked: the install is the acknowledgement, the plan carries the step as
`+ host guard: restricts host access to pod networking`, box turns it on and writes the
answer, and the run ends with a row saying it is on and one row saying how to turn it
off, `set guard.host: off in box.yaml, then`, with `sudo box bootstrap` under it as a
command. On a cluster box did not install, bootstrap shows the step with its networks
and uids and asks once, default yes, before the platform's own question (`--yes` answers
yes), and the answer is written either way. On a fresh host that one question installs the platform and the seedbox together, so
the guard's question, where there is one, comes first and the single question follows it; a
host with no answer that bootstrap cannot detect (no pod network, an address outside one)
gets the step's own warning instead of a question. An update also answers for a box that
never did:
on a box whose record says box installed the cluster, `box update` writes the same rule
and boot unit, proves it, and writes `guard.host: on` with a comment naming the release
and how to turn it off, ending with one row saying it is on and one row saying how to
turn it off; any failure there is one warning and one notice, never a failed update.
`box update --check` says the same row without turning anything on, from the file and the
record alone. A file that answers already, `on` or `off`, is never changed, and an update
never turns it on for a cluster box didn't install. `off` removes the table and disables
the unit. A write refused for lack of root is a warning naming `sudo box bootstrap` on a
cluster box didn't install, and a failed step on one box did. A host whose kernel can't
filter packets says `host guard off: this kernel can't filter packets` once and carries on;
`box status` shows `guard off · kernel can't filter`. Every run proves it after writing:
box as root must reach a live pod address and its Service, or the proof is "could not test"
(a warning, never a pass), and then box re-executes itself as uid 65534, which must be
refused quickly. It also reads the table's coverage there and not only at the top of the
plan: every live pod address and Service ClusterIP against the sets it wrote, one line per
address and the networks the table covers, failing the step where box installed the cluster
and warning elsewhere, because the pods that need the check are the ones that exist after
it. A host without systemd gets the rule now and one line saying it will not
survive a reboot and what to run at boot.

**Only a cluster that enforces NetworkPolicy gets apps (proposed).** The Arrs run
External auth and qBittorrent skips its login for the pod network, so the chart's
NetworkPolicies are the only thing between another pod on the cluster and an app; they
say nothing about the host's own processes, which the guard above covers. A
NetworkPolicy is enforced by the CNI, not the API server: k0s's kube-router and kind's
kindnet enforce one, and a cluster on plain flannel accepts every policy object and
ignores it. So box proves it, in the seedbox's namespace, before the first app exists:
two pods listen on a port, a client pod dials the one no policy selects and must reach
it, and a second client dials the one a deny-all ingress policy selects and must not.
The control comes first, because a network that cannot carry the traffic at all must not
be reported as a cluster that ignores policy — that is its own refusal, and it says the
pods could not reach each other. A client that gets through the deny-all policy stops
the run before any app is installed, naming the plugin box recognised and the ones that
do enforce policies (Calico, Cilium, kube-router). The probe pods run the release's own
image, pass Pod Security `restricted` like any app pod, and the pods and the policy are
removed on every path, a cancelled run included. The proof costs a few pods, so it is
made once per cluster: a cluster box installed itself (k0s, which brings kube-router)
never needs it, and a passed proof is recorded in `/etc/s5n/cluster.yaml`, so no apply
repeats it. A cluster with no record is proved by every apply, because apply doesn't
choose a cluster and so writes no record that would let the next run skip the proof.
A chart whose s5n image predates the proof's listener cannot be asked at all: its
`probe listen` prints the usage and exits, which box reads from the container's log and
reports as the chart being older than box, not as the cluster ignoring policy. That
apply stops with one ✗ row naming what was not proved and the apps it would leave
reachable, and `--trust-network-policy` is the operator's word that the cluster
enforces policy: the run goes on with a `!` row and records no proof, so the first
chart whose image has the listener proves the cluster.
This is the ingress half of the same check `migrate` makes for a rehearsal's egress
lock; kind enforces policies, so the e2e exercises the passing path and the refusals are
unit tests.

**A record is checked, not trusted (decided).** A re-run reads
`/etc/s5n/cluster.yaml` for what box decided — which cluster, who owns its
lifecycle, the platform modes, the GatewayClass — then probes that cluster again:
`/version`, the privilege checks, the node count and distribution, and the platform
layer. Those are the same probes and the same refusals a freshly found cluster gets,
so a recorded cluster that has since gone multi-node or lost its class stops before
anything is written. A record whose kubeconfig no longer answers stops with that path
named, and never falls through to installing k0s over it. An explicit `--kubeconfig`
or `KUBECONFIG` naming the recorded path is that same re-run, with the record's
decisions kept and nothing rewritten; naming a different path stops before any probe
and names both files, the record's source and the record file, because moving the host
to another cluster is the operator's decision (unset `KUBECONFIG`, drop
`--kubeconfig`, or remove the record deliberately). The recorded class is kept
while the cluster still serves it (Accepted, and publishing the feature the routes
need); what a re-run repairs instead is box's own missing implementation, which is
what a first run whose platform apply failed leaves behind. On a fresh host, a
kubeconfig at a distribution's own path that exists but does not answer blocks the
install as a broken cluster; an unusable `~/.kube/config` or a dry run's
remote-cluster skip is only a skip. So a second bootstrap
plans and installs whatever the probe says is missing — Envoy Gateway, the Gateway API
CRDs, MetalLB and its pool, the admission policy — instead of reporting components it
never looked at as unknown.

**box's host files are `/etc/s5n` (decided).** The record, root's config and
`seedboxes/` live beneath `/etc/s5n`, not `/etc/swizzin`: swizzin classic installs
itself as a git checkout there, so writing into it meant writing into another
program's repository, and `rm -rf /etc/swizzin` — how swizzin is retired — would have
taken box's records with it. Box wrote its files under `/etc/swizzin` before 0.5, and
no release upgrades from one that did: box reads only `/etc/s5n` and finds no record
there, so such a host configures anew.

**What bootstrap installs (decided).** It applies only the platform components the
decision says are missing: Envoy Gateway from its OCI chart (the chart ships the Gateway
API CRDs at the channel the controller is built against), MetalLB in L2 mode with a
pool of the node's own IPv4 address, and its IPv6 one on a dual-stack cluster, the `GatewayClass` and `Gateway` the
chart's HTTPRoutes attach to, and the admission policy that enforces the grant. Charts
are fetched at run time at the versions the chart release pins (see "The platform
layer"), so bootstrap pulls the release before it installs anything; the manifests box
owns are compiled in. The plan names every release, version and namespace and asks
before the first write (`--yes`, or no terminal, is unattended). A release already at its pinned
version is verified rather than upgraded, so a second bootstrap creates no Helm
revision; the objects box applies are server-side applies under field manager `box`, so
re-applying them changes nothing. An object or a host rule box finds as it would write it
is a `=` line on a re-run rather than a `+`: the plan names what this run installs, and
the same bytes again install nothing. The step still runs, because that re-application
is what repairs a policy or a zone an operator removed. cert-manager is installed the
same way, with the issuers box owns (see "Certificates").

**MetalLB is installed unless the Gateway gets an address without it (decided).** In
s5n, MetalLB has one job: giving the Gateway's Service the node address (the torrent port
is a NodePort and needs no LoadBalancer). So box asks the Gateway, not a generic
LoadBalancer Service. In auto mode the plan shows MetalLB as conditional. After the
confirm, box installs Envoy Gateway if needed, applies the Gateway and gives it 15
seconds to report an address. If by then it has none and says the address was not
assigned, box installs MetalLB and its pool and waits again, up to 60 seconds. Anything
else at 15 seconds (an address with Envoy's proxy still rolling out, another reason) is
still settling and gets the rest of a 60-second wait before box judges it; any reason
other than an unassigned address at that deadline stops bootstrap. External mode gets
the whole 60 seconds at once, since there is no MetalLB to fall back to. Either way, box then sends an HTTP request from the host to the Gateway's
address on port 80. Any HTTP answer passes; silence stops bootstrap with the address
named, and box never installs MetalLB over an address something else handed out. In
external mode MetalLB is never installed and the Gateway must pass the same checks.
Managed mode installs MetalLB without waiting to see, and so does auto mode on a cluster
box has just installed: k0s hands out no addresses, so the question could only answer no.
The record keeps auto, so later runs ask the Gateway as usual.

**The Gateway takes IPv6 on a dual-stack cluster (decided).** box does this when it installed both
MetalLB and Envoy Gateway. It adds the server's IPv6 address to the pool first, then tells
Envoy to listen on both. If the server's IPv6 address changes, `sudo box bootstrap` updates the pool.
Torrent peer ports take IPv6 peers too. You add the `AAAA` record yourself.

**Envoy Gateway is the only Gateway implementation (decided).** box checks logins at the
edge (see "Logins"), and Gateway API has no standard auth filter yet, so box supports one
implementation rather than one auth mechanism per implementation. A cluster with no
GatewayClass gets box's own Envoy Gateway. An existing Envoy Gateway (a GatewayClass
accepted by `gateway.envoyproxy.io/gatewayclass-controller`) is used: box creates its own
Gateway on that class, the chart's routes attach to it, and the Gateway checks above
(address, HTTP answer) apply unchanged. With several Envoy classes, guided bootstrap lets
the operator pick and unattended bootstrap stops naming `platform.gateway.className`. Any
other implementation stops bootstrap with the class and its controller named, and box
never installs Envoy Gateway beside it: both would want the same address and ports.
GatewayClasses that no controller has accepted stop bootstrap with each class's reason.
On k3s this means Traefik's Gateway provider is not used; bootstrap stops and names k3s's
`--disable=traefik`. If Gateway API's ExternalAuth filter (GEP-1494) reaches the standard
channel, this can widen to every implementation that supports it, still with one auth
mechanism. The NetworkPolicy lets in traffic from wherever the Envoy proxy runs, not from
a namespace box assumes.

**The edge's paths are pinned (decided).** A request path can mean different things to
Envoy, the login and the app, and an Arr's `/api` is exempt from the login while the rest
of its prefix is not: a path that one of them splits and another does not is a way past
the login. So box applies a `ClientTrafficPolicy` named `s5n-paths` on its Gateway with
every platform apply. Envoy normalises dot segments before any filter runs; adjacent slashes are
merged; and a path carrying `%2F` or `%5C` is refused with a 400 instead of being
forwarded for the app to decode. Refused rather than unescaped and redirected: no app box
serves has a path segment that holds a slash, so an escaped slash can only mean a path
split the login and the app would read differently, and a refusal leaves nothing for two
parties to agree on. The policy rides in the Gateway's own step, so the plan's one
Gateway row carries it and every platform run re-applies it like the Gateway itself.

What `configure` does (decided):

- **It asks, then writes the two files.** Domain, data and config paths, which apps,
  and each chosen app's setup questions from the catalog manifest. Answers are spliced
  into the grant and values files key by key, then `configure` hands over to `apply`, whose
  diff and confirm are the review. There is no separate "here is your file" step.
- **Re-running it edits.** On a seedbox that already has its files, `configure` asks the
  same questions with the current answers filled in and splices only the keys that
  changed. Hand edits elsewhere in either file survive.
- **Paths.** For each path `configure` reports the device, mount point, filesystem, free
  space and owner. A path that doesn't exist yet is the case to be careful with: a disk
  that didn't mount leaves an empty directory on `/`, and a seedbox would fill it.
  Guided `configure` asks before it creates a missing path and says which filesystem it
  would land on. Unattended `configure` refuses a missing path. A path that is, or passes
  through, a symbolic link is resolved when it is answered: box shows it as
  `/srv/data → /var/srv/data`, and the checks, the grant and the volume carry the
  directory it really names. A link to nothing, or one that resolves to a place box
  refuses anyway, stops the run there and names both. The directories s5n needs
  beneath an existing path are created without asking, and one that is already there with
  another owner is given to the seedbox's puid:pgid. Once the box is installed its two
  paths are fixed: `configure` shows them without asking, and a flag naming another one is
  refused, because a volume's path never changes in place (see "Storage").
- **The apps must be able to write the data path.** A run, guided or not, refuses a data
  path the box's user can't write, and prints the `chown` that fixes it. A read-only disk is
  refused with no `chown`. Where `downloads` or `media` exists, that directory is checked
  instead of the data path. `configure` refuses before it writes a file. An
  unattended `bootstrap` refuses before it installs anything when `--data-path` is given and
  there is no grant yet. An installed box and a migration get a note instead.
- **qBittorrent's preset is asked once (decided).** A box that runs qBittorrent picks `light`,
  `1g` or `10g+`: `1g` is preselected on a new box, and `none` on an existing one. The answer is
  the values file's `apps.qbittorrent.preset`, empty for `none`; once the key is there
  `configure` does not ask, and `box preset qbittorrent` changes it. `--yes` takes
  `--qbittorrent-preset`, or `1g` on a new box, and leaves an existing one alone. A migrated
  box gets no preset and no question.
- **Existing data is used as it is.** A path that already holds downloads or configs
  is reported ("2.1 TiB in 3 directories") and used without changes. Adopting a
  previous install properly (rewriting paths in the Arr databases, carrying
  qBittorrent's state) is `migrate`'s job, never `configure`'s.
- **Unattended.** Every question is a flag or a file key. With `--yes`, or when there's
  no terminal, `configure` asks nothing. A missing required answer is an error that names
  the flag or key to set.
- **Who owns the files (proposed).** Neither `bootstrap` nor `configure` creates an OS
  account: the files belong to an account that already exists, and `adduser` (planned) is the
  only command that makes one. puid:pgid are settled after the data path is known, in
  this order: `--puid`/`--pgid`; the grant's values on a re-run (an installed box keeps
  its owner, whatever a directory now says); the owner of the data path when it already
  holds files, because an install that changed the owner of an existing library would
  leave the apps unable to write it; `$SUDO_UID`/`$SUDO_GID`; the invoking user. Root is
  never the answer: a uid or gid of 0 stops the run, with the flags named when
  unattended and a question for the owner on a terminal. A data path that is itself a
  symlink is answered as the directory that link names before the owner is read, so the
  account is the one on the files this box will use. A path frozen at install is never
  read through a link (above, "Homes, data paths and SSH"): box says so and falls back.

### Certificates (decided)

PLAN settles the goal: cert-manager, HTTP-01 through the Gateway when the domain can be
validated, self-signed otherwise. This is how box would do it.

- **What bootstrap installs.** cert-manager from its OCI chart at a pinned version, with
  its CRDs and Gateway API support switched on (`config.gatewayAPI.enabled`), in
  `cert-manager`. An existing cert-manager is used when its webhook answers, its version
  has the Gateway HTTP-01 solver, and its controller runs with Gateway API enabled. box
  reads that from the controller's config and never changes another install's flags. One
  that is present but has it switched off stops bootstrap and names the setting.
- **Issuers are root's.** Two ClusterIssuers hosts use: `s5n-letsencrypt` (ACME, HTTP-01
  solver whose HTTPRoute names the `s5n` Gateway but no listener, so it attaches to
  every listener that admits `s5n-gateway`) and
  `s5n-selfsigned`. No ACME email: Let's Encrypt no longer sends expiry mail, so there is
  nothing to ask. `s5n-selfsigned` is a CA issuer, not a bare self-signed one: box keeps
  one long-lived root certificate, `s5n-root-ca` in `cert-manager` (ten years, renewed a
  year early, its key never rotated, ECDSA P-384), signed by a third issuer, `s5n-bootstrap`,
  that signs nothing else. Bootstrap waits for the root to be Ready before it writes
  `s5n-selfsigned`. A browser still warns, as for any self-signed certificate, but the
  root doesn't change when a host's certificate renews, so something inside the cluster
  can trust it once. A box below the install floor is moved by the 0.8.32 stone, which
  re-keys an older root. The 0.9 box re-issues each self-signed host from the new root and
  moves `s5n-host-ca` to it, because cert-manager re-issues nothing when only an issuer's
  spec changes. A browser or OS that trusted the old root needs the new one.
- **Apps that call the login themselves trust the box's root.** An app that signs in
  through the login's OIDC provider fetches the provider's documents from its own pod,
  over HTTPS to the box's own host name. With a Let's Encrypt certificate the image's
  public roots are enough. Otherwise root's `configure` copies the root into ConfigMap
  `s5n-host-ca` in the seedbox's namespace, and the chart adds it to those apps' trust
  store (`SSL_CERT_DIR`, which adds a directory and keeps the image's bundle). The copy
  follows the issuer the host's certificate is actually issued by, never the name's DNS
  answer, so a record added before the next `configure` leaves both where they are. When the
  host moves to Let's Encrypt the copy is removed. `apply` never touches it; `update`
  rewrites it when a root re-key moves the root.
- **Certificates live beside the Gateway.** A listener can only reference a Secret in
  its own namespace without a ReferenceGrant, so each host name gets a `Certificate` in
  `s5n-gateway`, plus an HTTPS listener on 443 and its own host-matched port-80 listener
  on the `s5n` Gateway, all written by root
  from the grant's host name. Users never write listeners or Certificates. That keeps
  issuance in root's hands, the way the grant keeps ports and images there.
- **HTTP stays open for the challenge only.** Before it asks for a host's certificate,
  box gives the host its own port-80 listener. It admits only `s5n-gateway`, so no app
  route can attach there, and Gateway API's listener isolation sends the host's port-80
  requests to it and no other. cert-manager's solver route attaches to it and answers the
  challenge. Once the certificate is Ready, box adds the HTTPS listener on 443 and a
  redirect route to HTTPS on the port-80 one; the solver's own route for
  `/.well-known/acme-challenge/` is an exact match and keeps winning, so renewals work.
  A host is never served over plain HTTP: until its certificate is Ready it serves only
  the challenge, and box says so.
- **Which issuer a host gets.** Each user has a domain, but not every domain is publicly
  resolvable (`box.lan`, a split-horizon name). configure resolves the name. A
  public address picks Let's Encrypt; a private address, or no answer, picks
  self-signed, and configure says which and why. It doesn't compare the address with the
  node's, because a box behind NAT has a private node address and a public name that
  still validates. `tls.issuer` in root's values forces either one. A name with no
  answer is usually a record that doesn't exist yet, so configure doesn't stop on it (a test
  box with a made-up name still installs), but its final card says the name has no DNS
  record, that the certificate is self-signed because of it, and that running `box configure`
  again once the record exists moves the host to Let's Encrypt. That works because configure
  resolves the name on every run and keeps no earlier answer; the e2e proves the move
  from a self-signed certificate to an issued one on the same host.
- **Apps with no base URL get a host of their own.** An app whose UI writes absolute
  asset paths (Seerr, Plex's web app, PeerBanHelper) breaks under a `/<name>` prefix, so it is served
  at `<app>.<domain>` instead, with its own listener and certificate the same way as the
  box's domain. The operator provides the names: one wildcard record (`*.<domain>`) or
  one record per app, whichever their DNS allows. box doesn't manage DNS and holds no
  DNS-provider credentials, so a wildcard *certificate*, which needs DNS-01, is not
  part of this. Before box writes anything for an app host, it checks that the name
  resolves to the same addresses as the box's domain, and stops naming the record to
  add when it doesn't, rather than leaving a certificate that can never issue. When
  neither the domain nor the app name answers (a test box), that counts as a match: the
  app host is self-signed like the domain, and the final card names its record too.
  Which apps get a host is the catalog's `exposure: host`, owned by the chart.
- **An app host is guarded the way its path was.** Each one has its own access-control
  rule carrying the posture the app had on its path. The one session cookie is set for
  the box's domain, and the browser sends it to every `<app>.<domain>`.
- **An app host is three objects: its login rule, its listener and its Certificate.**
  One per-host step writes all three, for `configure` and `apply` alike, and a host counts as
  served only when all three exist: without the rule the login's default deny answers
  403. The login's configuration is rendered whole from the same inputs `configure` uses and
  applied only when it differs, so a rule never depends on which command wrote it.
  Adding a rule rolls the login, and its sessions live in memory, so everyone signs in
  again.
- **A first install serves its hosts before the release (decided).** `configure` decides each
  host's issuer once, then, after the confirm and before the release moves, installs the
  login, writes the seedbox namespace's own objects and runs the per-host step for every
  host it decided, so an app that calls the box's own HTTPS name at startup (an OIDC
  client) finds it there. A host whose certificate is not the one this run decided (an
  issuer that moved once the name started answering, or a self-signed one not on the box
  root) counts as work like a missing one; a box where everything is right still says
  there is nothing to change.
- **No run leaves an app host unserved (decided).** When root's `apply` would serve an
  enabled app on a host that is missing any of the three, it runs the per-host step after
  the confirm and before the release moves, DNS check included; a mismatch stops with the
  record named and the release untouched. When that's the only work, no new release
  revision is made. A user's run that would need it stops and names root's command,
  because a user can't write a listener or the login. `update` will call the same step.
- **A hosted instance's name is a value (decided).** It is `<instance>.<domain>` unless the
  instance sets `host:` (a label, or a full name under the domain): `seerr` can be
  `requests.<domain>`. The chart and box refuse a name two instances share, the box's own
  name and a name outside the domain, which the login's session cookie does not cover.
- **A name no longer served is removed (decided).** After a release that succeeded, root's
  run drops the listener, redirect, policy and Certificate of every name box's own managers
  wrote and this run does not serve: a renamed or switched-off hosted app leaves nothing
  behind, and the old name answers 404 with no redirect. Before the release the old name
  is the one the running app is reached at, so a failed release removes nothing; a failed
  removal is a warning the next apply retries. A user's run removes nothing.
- **Removal with more than one seedbox (open).** The names are read off the one Gateway,
  and every box's managers share one prefix, so a second seedbox's names would look
  unserved to the first one's run. `adduser` (planned) has to scope them per seedbox before it ships.
- **Tested without the internet.** The e2e runs Pebble (Let's Encrypt's test ACME
  server) in the kind cluster and points a test issuer at it, so HTTP-01 through the
  Gateway is proven on every run. The self-signed path gets its own assertion: the
  served certificate verifies against `s5n-host-ca` alone, still does after a forced
  renewal, and a box with host certificates from before the root is re-issued from it.

- **A failed renewal doesn't block `apply`.** It shows in `doctor` (planned), which names
  the host and cert-manager's reason. `apply` changes the seedbox, not the certificate, so
  refusing it would only get in the way of the fix.

### install, remove and instances (decided)

The Arrs take multiple instances (an HD and a 4K Sonarr), Bazarr one per Arr pair and
Seerr one per media server (`mediaServer: plex|jellyfin`, at a name of its own). The chart
models each as `instances:` on the app's entry. Root creates an instance with
`box allow sonarr --instance 4k` and the user turns it on with
`box install sonarr --instance 4k` (see "The grant allows apps").

### apply and update (decided)

They change different things, so they stay separate commands:

- The **values file** holds what the user wants. `apply` keeps the current chart release
  and applies the edited file.
- The **chart release** holds the pins: image digests, platform versions, migrations.
  `update` moves to a newer release and keeps the values file as it is.

Both end in the same step: diff, confirm, apply. Using one never locks out the other.
The diff is one line per key, except for an app that is off in both files: the chart's
defaults for an app that does not run fold into one line naming the app and how many
changes are its. An app switched on or off in the run is listed in full, and the count
above the list still counts every change.

`apply` also makes the host side of an enabled app: one directory per instance under the
config path, named as the chart names the pod, which is the `subPath` the app's `/config`
mounts. A missing one is in the plan and made after the confirm, owned by the grant's
`global.puid`/`global.pgid`, before anything in the cluster is written: a kubelet
creating it itself makes it root-owned, and the app can then read its settings and never
write them. One that is already there with another owner — the kubelet's, on an install
box made before it did this — is in the plan as `give <dir> to <uid>:<gid>` and given to
those ids the same way, without the directory's mode changing and without going below it.
Both steps are resolved from a handle on the config path, so a symlink in the way is
refused rather than followed. `--paths-in-node` skips this, as it skips the check on the
two paths.

One credential neither file has to carry is the Plex server token: a claimed server keeps it
in its own settings file, and apply reads it into the release Secret when the Secret has none
(docs above, "A claimed server's token reaches the Secret through apply too").

**A failed release is fixed in the files, then by one command (decided).** A failed apply
leaves Helm's newest revision `failed` and keeps the apps it started running. `box apply`
never rolls back or uninstalls the release: it reads the files and tries the change again,
so the fix is the values file or the grant. The one state box refuses is a release with no
deployed revision at all — a first install that failed, or a `helm rollback` that failed
itself — and the row it prints names the command that clears it:

- **No revision ever succeeded.** `sudo box bootstrap` removes the failed release and
  installs it again. It is the one command that uninstalls a release, and only when Helm's
  history has no revision that succeeded. A first install whose apps run but whose wiring
  failed counts, so those apps stop while it installs again. The claims, the volumes and the
  data are box's, and the chart keeps its Secret, so the uninstall leaves them and the
  install reuses them. A pending revision under an hour old is refused, because another run
  may still be installing it.
- **A revision ran.** `helm rollback s5n <revision> -n <namespace> --server-side=false` returns the
  release to it, and `box apply` lands the files on top. The flag is not optional: box applies
  every chart object as field manager `box`, so Helm's server-side rollback applies as `helm`
  and conflicts with every field box owns, and a rollback that fails leaves the release with
  no deployed revision at all. `--server-side=false` is Helm's own three-way merge, which
  leaves box's ownership alone. It also restores the Secret's old app
  passwords. If you changed them since, run `sudo box chpasswd --apps` and enter the current one.
- **Never `--force-conflicts`.** It makes the rollback succeed by taking box's fields for
  `helm`; the next `box apply` then fails with the same conflict, against `helm` rather than
  `box`.

### box shell (decided)

`sudo box shell` opens a shell on the box; `sudo box shell -- <cmd>` runs one command and
hands back its exit code. Either way box creates one pod of the chart's toolbox image in
the release namespace, attaches to it through the API server, and deletes the pod when the
session ends — on a Ctrl-C, a dropped connection or a signal as well, so nothing of a
session outlives it.

What the shell has is the box's own files and the clients' APIs: the data claim at `/data`
read-write, every granted mount under it, an empty home and `/tmp`, and the seedbox's
`puid`/`pgid`, so what it writes belongs where the apps expect it. It has no config claim,
no service account token, no ingress, and a read-only root: a shell installs nothing that
outlives it. Its egress is the release's own — the internet, for rclone and aria2 — plus
the torrent clients' API ports, which is how `rtcontrol` and qBittorrent's API answer
without a login.

The image is the chart's, not a value: `box shell` reads the toolbox variant from the
chart the deployed release is on, so a shell always runs what `box update` last blessed.
A box with no release deployed is refused with one line. A pod an interrupted run left
behind is deleted by the next `box shell` once it is twelve hours old, and `box status`
lists any that are still there.

### How box versions against the chart (proposed)

box and the chart live in one repo but ship as separate artifacts. The image and the
chart release together: one tag, appVersion equal to the image tag. box has its own
version. What they share is a short list of interfaces, and the rule versions those
interfaces, not the code:

- the values schema and the grant key set (what box may write and merge);
- `status.json` in the wiring ConfigMap (what `status` and `doctor` (planned) read);
- the catalog manifest (what `configure` and `install` ask);
- the migration floor (which older releases a release can upgrade from).

**A minimum box version (decided).** The chart declares it in `Chart.yaml`, next to
its migration floor:

```yaml
annotations:
  box.s5n/min-box: "0.4.0"
  box.s5n/upgrade-from: "0.2.0"
```

`min-box` goes up only when one of those interfaces changes in a way an older box
would get wrong: a renamed grant key, a status field whose meaning changed, a new kind
of setup question. Adding an app, bumping a digest or adding an optional values key
leaves it alone. A box older than `min-box` refuses that release until it's updated.
In the other direction, box keeps reading every release back to the oldest
`upgrade-from` it knows, so a new box never strands an old install.

**No maximum box version (decided).** A chart can't know which future box will break
it, so it declares no ceiling; each side states only the floor it knows. The chart
states `min-box`. box states its own floor in code, the oldest release it still reads,
and raises it when it deletes support for something an old release relies on. The
platform pins are part of that promise: box's compiled-in manifests must work with the
platform version every release back to its floor pins. That isn't hypothetical:
`update` replaces box before it moves the chart, so a new box runs against root's old
release between those two steps, and for longer when the chart step fails. A release
older than box's floor is one box will only update.

**An install floor (decided).** box carries an install floor in code: the oldest installed
release it updates, applies or rolls back from, matching the chart's current
`upgrade-from`. Below the floor, `box update` steps the install over it with a
stepping-stone box: an older published box that still reads installs from the previous
floor, verified over its tag and checksums exactly as a self-update is, written by root
to a fresh 0700 directory under `/var/lib/s5n` (never `$TMPDIR`, which hardened hosts
may mount `noexec`) and run as `<stone> update --hold-box --chart-version <reach>` for
the newest chart it meets `min-box` for. The stone pass runs before box parses the rest
of the install's state and reads only two floor-stable values, the kubeconfig path in
the cluster record and the grant's `namespace`; raising the floor may never change the
shape of either. Each stone re-reads the installed release, so an install several
raises behind takes one stone per raise; a packaged box still runs stones, stones need
root, and `--check` lists them without running any. `box apply` and `box rollback`
below the floor refuse before writing anything and name `box update`.

box compiles the raises in oldest-first: each row gives the new floor and the newest box
that still reads the previous floor. The row lands first, naming a published box release,
and the compatibility code it retires is deleted in the same release, never before the row.
`hack/release floors` checks the table, keeps the floor at or below the chart's
`upgrade-from`, and requires each stone's box tag outside a cut.

**box only uses published charts (decided).** It pulls a released chart by version from
the OCI registry and reads the schema, manifest and annotations from that artifact. It
never loads `charts/` from its own tree, so a box built from main can't depend on
templates no user has. box's own tests run against the chart packaged from the same
commit, the same way: pushed to a local registry and pulled like any release.

**Where a release lives (decided).** The chart and box release separately, each from
its own tag family, so a new Sonarr never needs a new box and a box fix never
republishes the chart.

- An `s5n-v<version>` tag publishes the image at `ghcr.io/swizzin/s5n:<version>` and the
  chart at `oci://ghcr.io/swizzin/charts/s5n`, with `version` and `appVersion` both
  `<version>`. The chart is packaged after the image is pushed and names that image by
  digest, so a chart can never point at an image other than the one built from its
  commit. A release whose image inputs (the s5n command's own packages, `go.mod`'s go and
  toolchain lines, and the `Dockerfile`) did not change names the tag and digest the
  previous release published and builds nothing, so a Renovate bump does not restart every
  app that runs it. Its GitHub release lists the app images and platform pins that moved
  and is never marked latest.
- A `box-v<version>` tag publishes box's binaries with a `sha256sums.txt` as assets of a
  GitHub release, which is marked latest, so `releases/latest` always means box.

**The app pods' commands are a content-tagged image (decided).** `ghcr.io/swizzin/s5n-prep`
carries `seed`, `probe`, `wait-login`, `jfa-account` and `rpc-filter`, the commands an app
pod runs beside its own image. Its tag is `c-` followed by the first 16 hex digits of a
SHA-256 over what the Dockerfile builds from (the module source and embeds of
`cmd/s5n-prep`'s dependencies, the module path and `go` and `toolchain` directives in
`go.mod`, each other module's path, version and `go.sum` `h1:` lines, `Dockerfile.prep` and
its Go builder image), printed by `go run ./hack/release prep-tag`; CI refuses a chart whose
`s5n-prep` tag is not that value. A release pushes the tag only when the registry does not
already have it, and the image is neither signed nor attested, as the s5n image is not. The
wiring Job and the dashboard API keep `ghcr.io/swizzin/s5n`, tagged by the release version.

Because the platform pins ship in the chart (see "The platform layer"), a platform patch
is a chart release too, and a `box-v*` release only ever carries box's own code.

**A chart is signed like box (decided).** box applies a chart with cluster-admin, so a
chart release carries `chart.sig` as an asset of its GitHub release: the release key's
ed25519 signature, over a line naming the release (`s5n chart s5n-v<version>`) and then
the chart's manifest digest. Every command that pulls a chart resolves the tag to a
digest, checks that signature and pulls the digest it names, so a tag moved after the
release is not what box installs, and a chart nothing signed is refused by name. The
version is in the signed message, so neither another release's signature nor a box
release's verifies here. It is a release asset and not an OCI referrer: the registry that
serves the chart is the thing a signature exists to distrust.

**A release published before that signature is signed once, by hand (decided).** Such a
release has no `chart.sig` and box refuses it, so the maintainer dispatches the release
workflow with `sign` set to the version: it reads the digest the tag points at now, signs
it and uploads the asset, and cuts no release (with `sign` empty a dispatch does nothing).
Do them oldest first. box reads every release at or above the installed one, so an
unsigned release in that range stops an update there until it is signed.

**Branches (decided).** Work lands on `main`. A feature release gets its own branch,
`release/<major.minor>`, cut from `main`. The maintainer cuts its candidates, its stable
release and its patches by running `cut.yaml` on the branch, which makes the annotated
`s5n-v*` and `box-v*` tags for the version in the branch's `Chart.yaml`. It can also
release only the chart or only box. A chart released on its own can't be a candidate, and
the box version its `min-box` names must already be released. CI makes an
automatic chart release's tag, which is lightweight. A release branch is never merged
back into `main`.

- A fix lands on `main` first, then gets cherry-picked onto the release branch.
- Only the newest stable release line gets updates. Once the next one is out, the old
  branch is deleted. Its tags keep its commits.
- A maintainer's `s5n-v*` tag is refused when it has an app image or platform pin older
  than the last stable release's. Updating to it would downgrade that app.

**Automatic chart releases (decided).** Renovate bumps the app images in `variants.yaml`
and the platform pins in `platform.yaml` on the release branch and on `main`.

On a release branch, an app image's patch, minor or digest bump merges itself as soon as
the e2e its own diff needs is green: that app's cells, or a moved pin's platform
scenarios. A minor gets a pull request of its own. A major waits for the maintainer.
Platform pins follow the same rule, except that a k0s minor and a 0.x pin's minor wait for
the maintainer too. Patch and digest bumps that land in one window share a pull request.
There is no waiting period: the upstream projects stage their own releases, and holding a
build longer adds age, not testing.

On `main` the same bumps arrive at the same time and merge themselves under the same rule.
Nothing is released from `main`.

CI raises the chart's patch version and pushes a lightweight tag for it on a push to a
release branch when every change since the last `s5n-v*` tag is a bump of those two files.
The tag is pushed with the tagger app's token, because a `GITHUB_TOKEN` push starts no
workflow and the tag push is what starts `release.yaml`; the release workflow reads the tag
type from the remote, so a lightweight tag is automatic and an annotated one is the
maintainer's. A major the maintainer merged counts, since that merge is the call. Any
other change (an added or removed variant
or pin, a changed repository, a downgrade, any other file) waits for a maintainer's
release, and the job names it. Two kinds of change don't hold an automatic release, and
make none alone:

- Renovate's own config (`.github/renovate.json`). A push whose only change since the last
  tag is that file runs no e2e either, and the job says so.
- CI, the docs, the website and the tests (`hack/`, `.github/`, `docs/`, `site/`,
  `*_test.go`, `testdata/`). An automatic release packages the chart and reuses the
  previous s5n image, so nothing it publishes is built from them. A push that has one
  still runs the e2e it reaches. A website fix picked onto the release branch deploys from
  there.

There is no off switch in the repo: disabling `ci.yaml`, `cut.yaml` and `release.yaml` in
GitHub is the kill switch. Nothing is released without a previous `s5n-v*` tag to build on.

Renovate opens a release branch's bumps against that branch, not against `main`, so each
is tested on the tree it ships in. The run scopes itself by the bump's diff on the
branch's merge ref (a moved image runs that app's shard and groups, a moved pin the
platform scenarios). A bump that needs code only `main` has fails before it merges.

What makes this safe is the e2e first: a bump that breaks on a clean box never becomes
a release. What the e2e can't see is one box's own data meeting a new image, and that
is what the per-app rollback under Updates is for. The Arrs migrate their databases
forward when they start and don't support running an older version on a newer
database, so putting an app back on its old image is not enough. `update` snapshots an
app's config before it moves the app's image, and a rollback restores the snapshot
together with the image the app had.

**What update does with it:**

- **A chart is verified before it is installed (decided).** `update`, `configure`, `apply` and
  `migrate` resolve the release's tag to a manifest digest, check the signature its GitHub
  release publishes over it, and then pull that digest (docs above, "Where a release
  lives"). A missing, unreadable or wrong-version signature refuses by name before the
  archive is read, and there is no flag that skips the check; the digest a step installed
  is in `update.json` beside the cluster record.
- **box updates itself first, then re-runs as the new binary (decided).**
  `box update` checks for a newer box before it looks at charts, replaces itself, and
  execs the new binary with the same arguments, so the chart update always runs under
  the newest box. The timer does the same, which is why a release that raises
  `min-box` never leaves an unattended box stuck. A box that can't update itself (the
  release page is unreachable, the signature doesn't verify, a package owns the
  binary) says why in one line and runs the chart update itself, with the releases it
  meets `min-box` for. The one exception is a new binary that installed and then
  wouldn't start: that run stops, because carrying on would move the seedbox under the
  box it just replaced.
- Self-update rules (decided):
  - **Verified before it runs (decided).** The new binary is checked against the
    release's signed checksum before it replaces anything. It runs as root, so an
    unverified self-update would be remote code execution as root. The signature is
    ed25519 over a line naming the release's tag (`s5n box release box-v<version>`)
    followed by the exact bytes of `sha256sums.txt`, so an older release's signed files
    served under a newer tag don't verify. It is published beside them as
    `sha256sums.txt.sig`, and the public key is compiled into box. No keyserver, no
    transparency log, no new dependency: the standard library verifies it. A box built
    without a key refuses to update itself rather than skipping the check, and a
    release built without the signing secret, or with one whose public half isn't the
    key committed in the repository, fails instead of publishing.
  - **Atomic, with one step back.** Written beside the old binary and renamed over it.
    The previous binary is kept as `box.previous`, and `box update --rollback-box` puts
    it back.
  - **Root only.** The binary is root-owned. A user's `box update` that needs a newer
    box says so and stops: "box 0.4.0 is needed; root's next update brings it".
  - **Held like a pinned image.** `--hold-box` skips the self-update and says so on
    every run. `update.hold-box: true` in root's config does the same on every run,
    the timer's included (decided). A release whose `min-box` a held box doesn't meet
    is shown, not taken.
  - **Package-managed installs defer.** If box came from a distro package, it never
    overwrites itself. It names the package command instead.
- It picks the newest release this box meets `min-box` for. A newer release that needs
  a newer box is shown, not taken: "s5n 0.6.0 is out and needs a newer box".
- **A failed release is held, and `--retry` takes it once more (decided).** A step that
  fails records its release in `update.json` beside the cluster record, and selection
  passes over it until a newer release is out, so an unattended box is never moved onto
  the release that broke it every fifteen minutes. `box update --retry` names no version:
  it takes the newest held release -- the one `box update` would take if the hold were not
  there -- and asks and installs as any update does, with the hold lifted for that run
  only. A step that passes clears the hold as it always has; one that fails again
  records it again, with the same receipt. A box holding nothing is told so in one line,
  and the run exits 0. `--retry` refuses `--chart-version` (it names the release itself),
  `--check` and `--timer`, each in one line; `--hold-box` holds box's own replacement
  rather than a chart release, so it is not one of them.
- **A failed pin update is held too.** If box can't apply a pinned app's new image, the timer
  tries it once. The app keeps running on the image it has, and other apps still update. The
  timer will try again when the tag is rebuilt, and `sudo box update` tries at any time.
  `box status` lists the app as held. An app that may already run the new image isn't held, so
  an old version never starts on a newer version's config.
- **It reads the repository from the installed release up (decided).** An update only
  ever steps forward, so the listing starts at the release the box runs: a version
  below it is never read. A repository keeps every chart ever published, and an old
  release is not always one today's box can read -- a chart from before `platform.yaml`
  shipped has no platform pins at all -- so a listing that read all of them would stop
  on history before it chose a target, and it costs one pull per version ever
  published. A version at or above the installed one that can't be read is still a
  broken release and fails the run. A box on the newest release, or on one ahead of
  everything published, has nothing to do, and that is `... is current`, not an error.
- It never skips past `upgrade-from`. If the installed release is older than the
  target's floor, update steps through the intermediate releases, each with its own
  health and wiring gate. This is what lets old migrations be deleted safely.
- `apply` re-reads the annotations of the release already installed. A box that's too
  old for the installed release refuses to apply rather than writing values it can't
  check.

**Testing a build on a real machine (proposed).** The e2e runs on kind, which is not a
host: no k0s, no disks, nobody answering a question. So before a release is cut, a
maintainer takes `main` to a machine running a fresh OS and installs it there the way
a user does -- `box bootstrap`, then `box migrate apply` -- without tagging or
publishing anything. `hack/dev-box.sh` packs that build. Its three artifacts have to
agree on one version, so they are all `<next patch>-dev.<short sha>`:

- `box`, built with `-X main.version`. A build without one is `dev`, and skips the
  chart's `min-box` check instead of meeting it.
- the chart, packaged with `version` and `appVersion` both that version. That is also
  the s5n image's tag: `variants.yaml` leaves `s5n.default.tag` empty, so the chart
  names `appVersion`.
- the image, built from the repo's Dockerfile and carried to the test machine as a
  `docker save` tarball.

The next patch, not this one: `box.s5n/min-box` is the released version, and semver
puts `0.5.0-dev.x` *below* `0.5.0`, so a dev build of the released version would be
refused by the chart it had just built. `<next patch>-dev.<sha>` meets the floor and
still sorts below the release that follows it. The patch is counted from the newest of
`Chart.yaml` and every chart on the registry: an automatic release publishes a patch
`Chart.yaml` never records, and a box on that release would read a build counted from
`Chart.yaml` as a downgrade.

Nothing in a dev build is published, and box installs only published charts. So the
chart is served from a distribution container on the build machine's loopback -- the
one host box speaks plain HTTP to -- and reaches the test machine through `ssh -R`.
The image is not pulled at all: it is imported into the node's containerd
(`k0s ctr -n k8s.io images import`) and the chart's `IfNotPresent` policy uses it. There
is no containerd until box has installed k0s, so the build's `NEXT.txt` starts an
import loop in a second shell before the install: it retries until k0s's containerd
answers and imports the image ahead of the release that runs it.

A chart installs only after its manifest digest verifies against the key compiled into
box, and a dev build is not signed by the release key. So the build generates a
throwaway key (0600, in its output directory) and compiles its public half into that
box, and `serve` publishes the signature beside the chart on a second loopback port.
Nothing else trusts the key: a released box refuses the dev chart, and `box update` on a
released box cannot reach the dev binary. A machine already running a release therefore
replaces `/usr/local/bin/box` by hand -- keeping the old binary at `box.previous`, as an
update does -- and then runs `box update`, which moves the chart with the new binary.
box reads the chart it is already on as well, so `serve` publishes that release too,
signed with the dev key.

This is a rehearsal on real hardware, not a replacement for the e2e: the cluster
decision, the platform layer and a real disk are what CI cannot reach.

**What CI proves:** box at HEAD against the newest released chart and the oldest
release back to its floor, each on the platform that release pins; the chart at HEAD
against the newest released box and against the box release its `min-box` names. A
chart change (a platform bump included) that needs a newer box but forgets to raise
`min-box` fails there and not on a user's server. The self-update path gets
its own test: the previous box release updates itself to HEAD and finishes a chart
update.

### Image choice: blessed variants (decided in principle)

A user can't run an arbitrary image. A different image can move config files, mounts or
users, and the chart can't promise anything about an image it hasn't seen.

Instead, the chart lists **blessed variants** per app, such as a qBittorrent build on
libtorrent 1.2 or 2.x (see `architecture.md`, open decisions). Each variant is tested by the
e2e like the default. Proposed command: `box update qbittorrent --variant lt1.2` (planned), which
writes the choice into values.

A digest pinned by hand in values is held: `update` leaves that app where it is and
says so ("radarr: held at 6.1 by your values"). Removing the pin releases it.

**Digests are box's promise; the chart accepts a tag (decided).** The chart's own pins
are always a tag and a digest, so a release runs the bytes its e2e tested. A pin in
values may be a tag alone, the way any chart takes one: the chart renders `repo:tag`
and refuses nothing, because asking a Helm user for a sha to pin `6.1` is hostile, and a
plain `helm install` keeps that behaviour. box does not: a tag pin follows its
publisher, and what it follows is a digest box resolves and records in
`<config root>/.box/pins.json`, never in the values. Each `box update` resolves every
tag pin again, so a rebuilt tag arrives as an ordinary update with its snapshot; a
`box apply` renders the digest the box recorded and resolves only a tag it has never
seen; and every render is `repo:tag@digest`, so no node runs bytes no run chose.
`box pin <app> <ref>` writes one and `box unpin <app>` removes it. Every pin box writes
itself (`rollback --pin`, a hold) carries the tag and the digest together.

**The Arrs follow upstream (decided).** The chart ships the Sonarr, Radarr, Lidarr and
Prowlarr versions that `home-operations/containers` builds. Those are each app's `develop`
branch, so a version may be one its own project calls a prerelease. There is no image that
takes stable releases only, and the chart has no setting for it.

- **A major that becomes stable changes nothing.** This is the rule for Sonarr 5 and
  Radarr 7. The app keeps its version, and the chart goes on to upstream's next one,
  prerelease or not.
- **The next major waits for the maintainer.** Patch, minor and digest bumps merge
  themselves once the e2e passes. Sonarr 6 and Radarr 8 are merged by hand.
- **To stay on a version, pin it.** `box pin sonarr <version>` stays on that version and
  takes its rebuilds, a digest freezes one image, and `box unpin sonarr` follows the chart
  again.
- **A pin is not a way down.** An Arr upgrades its database when it starts, and an older
  version may not read it. Pin the version the app runs.

**The s5n image is the chart's one tag-only pin (proposed).** `variants.yaml` ships
`s5n` with an empty digest because the image and the chart share a tag and the digest
does not exist until the image is built. The release workflow should push the image
first and write its digest into the chart before packaging, so our own pipeline is held
to the rule above. Due with the next change to `release.yaml`, not on its own.

**A user can't name an image repository (decided).** Today `apps.*.image.*` is a values
key and the schema accepts any repository, so a user could patch in an arbitrary image.
The fix: the repository comes only from the chart's variant list. Values choose a
variant by name and may hold a pin inside that variant's repository, nothing else.
The admission policy under Scopes enforces it in the cluster, not only in box.

**Two jobs, one list (decided).** The variant list does two different jobs, and they
are enforced in different places:

- **Layout.** The chart only promises mounts, users and config paths for images it has
  tested. That holds on every seedbox, root's included, and the schema and box enforce
  it. Root can still `kubectl set image` on their own seedbox; it's their server, and
  the guardrail is there to stop a values file from breaking it, not to stop root.
- **Tenancy.** On a shared server, a user mustn't run images or take ports root didn't
  grant. Only the admission policy enforces that, and it's bound only to user
  namespaces, so a single-user box never meets it.

The policy's allowlist is generated from the variant list, never kept by hand. Adding
an app already means a values entry and its variants, so it reaches the allowlist with
no extra step. Anything outside the catalog stays outside a user's namespace, which is
the decided rule that root decides which apps a user has.

**qBittorrent's own builds (decided).** qBittorrent is the one app where the
libtorrent line is a real choice, so its default is the project's own image,
`ghcr.io/swizzin/qbittorrent` on libtorrent 2.1, and the list beside it is four
more of those builds — `lt1.2`, `lt1.2-10g`, `lt2.1` and `lt2.1-10g` — plus
`home-operations`, the image the default ran until the project built its own (a box
on `default` moves to the project's build; naming `home-operations` keeps that
builder, and a migrated source running it is planned onto it).
`lt1.2` is the static build on libtorrent 1.2 (musl, baseline x86-64-v2 and
armv8-a) with the default's layout — `HOME` and `XDG_CONFIG_HOME` at `/config`, the
conf at `/config/qBittorrent/qBittorrent.conf`, ports from `QBT_WEBUI_PORT` and
`QBT_TORRENTING_PORT` — so the chart's one pod spec runs it unchanged and a box can
switch variants in place. A variant name is the libtorrent line plus the build
profile, never a version. The tag carries only qBittorrent's version and that line
(`5.3.1-lt1.2`) — the version is what lets Renovate propose a qBittorrent release —
and libtorrent's own release is pinned by the digest alone, so a later 1.2.21 is a
new digest on the same tag and the variant keeps its name.

`lt2.1` is the same build on libtorrent 2.1, which is the other axis a user can
care about: 2.0 maps files instead of caching them, 2.1 reads and writes through
pread/pwrite with a cache of its own (`src/session.cpp:492` and
`src/pread_disk_io.cpp:329` at v2.1.3), and the same pod spec runs it. `lt1.2-10g` and
`lt2.1-10g` are those two builds with two larger compiled-in peer buffers for 10
Gbit links — `max_peer_recv_buffer_size` 4 MiB against the base build's 2 MiB, and
`send_not_sent_low_watermark` 1 MiB against 512 KiB — and nothing else differs: the
base builds already carry five tuned defaults of their own, so `-10g` is not stock
libtorrent plus two values. On the two `lt2.1-10g` builds the chart also seeds
`Session\DiskQueueSize` at 512 MiB, the size a 10 Gbit link was measured with — the
queue libtorrent 2.1's writer is sized from — and only where `qBittorrent.conf` has
no value yet: a value there is the user's (or an earlier seed's), box never replaces
or removes one, and it stays when the variant changes. Every 10G build links
mimalloc for its allocator and the base builds keep musl's own, which is what the two
profiles differ in besides the buffers. All four are built for both architectures, and
`hack/e2e-kind.sh` switches through each one the way it runs `lt1.2`: the pod's own
image and digest, and qBittorrent's `buildInfo` reporting the libtorrent line, which is
what a tag alone cannot say.

**A retired variant leaves the list (decided).** A variant the project stops building is
deleted from `variants.yaml` in the release that retires it, with no alias and no rename
in box: a values file that still names it fails the render, which lists the variants the
chart has, and its owner picks one. The Zen 3 builds (`lt1.2-10g-znver3`,
`lt2.1-10g-znver3` and the older `lt1.2-10g-znver3-mimalloc`) have been retired; `lt1.2-10g`
and `lt2.1-10g` are the same builds for every x86-64.

### uninstall (decided, planned)

- **Never deleted:** media and downloads, even when asked. The user removes those
  themselves.
- **Deleted only on opt-in:** app configs; k0s, and only if box installed it.
- **Always removed:** the seedbox releases, the platform layer box installed, box's own
  records and the box binary.

### migrate (decided in part, mechanism proposed)

`migrate` adopts an install box didn't make: its app configs, its torrent state and its
data. Everything it will change is written down before it changes anything.

- **Three verbs (decided).** `box migrate discover [--rehearsal]` reads a source and
  writes the plan, `box migrate cutover [--replace-cluster]` takes the final snapshot on
  the source host, and `box migrate apply [file]` installs or adopts from a snapshot
  file or an unpacked snapshot directory.
  Each of them takes `--values`, and applies exactly that file's values.
- **One place for snapshots (decided).** They live in `/var/lib/s5n/migrate/`; discover
  writes there, or where `--out` names a file, and `box migrate apply` with no file
  takes the newest snapshot there that is not a survey. A snapshot from another host is
  the file to pass. A snapshot's name says what it is and when it was taken:
  `migrate-<UTC yyyymmddThhmmssZ>-<mode>.tar.gz`, so a directory listing reads as the
  history of a cutover. The modes are `survey` (a read with no configs in it),
  `rehearsal` (the configs copied from a running source) and `final` (from a stopped
  one); apply runs a final snapshot, refuses a survey because there is nothing in it to
  rewrite, and runs a rehearsal under the lock below. A box that applied a rehearsal
  stays locked, so it refuses a final snapshot: the real run starts from a final one on a
  clean host. While a final or rehearsal snapshot is written, box shows each app as it is
  copied.
- **discover only reads, and the apps need not run (decided).** It reads each workload's
  pod template and the host's files, so it needs the cluster up, never the app: a
  stopped app is still there to read. Every workload kind with nothing owning it above
  it is read — Deployment, StatefulSet, DaemonSet, an ownerless ReplicaSet, a bare Pod
  (the goal is decided; the set of kinds is the mechanism).
- **swizzin classic is a second source.** `box migrate discover --source swizzin` reads one
  swizzin host under `--root`; with `--source auto` (the default) box detects every source
  it knows, uses the one it finds, and refuses when more than one is present, naming what
  it found and the flags that pick one. It migrates single-user boxes only: a box with
  more than one swizzin user is refused and names the users. The reader never reads
  `/root/*.info` or `/etc/htpasswd*`. Data trees under the owner's home are planned as
  `homeMoves` into the chosen `<root>/data`; data outside the home stays where it is as an
  extra root. `box migrate cutover` proves nginx and the app units are stopped before it
  writes the final snapshot. `box migrate apply` moves the trees by same-filesystem rename
  and creates the `~/data` link; it refuses a target that exists and a move across
  filesystems. `--replace-cluster` is for a Kubernetes source: a swizzin host has no cluster
  to replace, so cutover refuses the flag.
- **Nothing unsettled reaches the install (decided).** discover and cutover run every
  rewriter's check pass, which writes nothing, against the draft plan. An address or a
  path that cannot be settled becomes a plan entry with a default and a one-line reason
  rather than a refusal after install; a guided run asks those questions, an unattended
  one writes the defaults and says so. apply refuses only for drift: a snapshot entry
  edited or damaged since it was taken, or an adoption into a box that already runs
  something the plan names. A plan edited by hand is the exception: unpack the snapshot
  and apply the directory.
- **box never stops or resets a source (decided).** It prints the command for the
  platform it found — `kubectl scale`, `docker stop`, `systemctl stop`, the reset recipe
  for a cluster it didn't install — shown as one to double-check, and the operator runs
  it. The reset recipe is for the distribution the source's own nodes name (the marker in
  each kubelet's version: `+k0s`, `+k3s`); a cluster box cannot place gets a line saying
  so rather than a teardown that would remove nothing.
- **cutover is the window (decided).** It refuses while any planned app still runs: the
  workload at replicas 0 and no pod left. It writes its read before printing any stop
  command, so following box's advice is always safe. With no earlier discover it lists what
  it found and asks whether that is everything, unattended refusing unless
  `--no-prior-discover` and naming `box migrate discover` as the better first step; with
  one, it diffs, and an app the earlier read had and this one cannot find stops the
  cutover. The earlier read is the newest snapshot in the directory whose plan names the
  same source -- the host in its `source` block and the namespaces it was read for -- and
  the run says which one it compared against. An app this read has and the earlier one did
  not is new, listed and kept. A read the cutover stops on is kept as a survey either way.
  If the same app at the same path asks the same question, cutover reuses the earlier
  read's answer and lists the answers it reused. If the source changed, the question is
  asked again.
- **The source's cluster is kept by default (decided).** A kept cluster is self-managed:
  box installs onto it, manages none of its version, and the whole cutover runs in one
  go — platform, install, adoption — with the source's workloads left at 0. Before it
  installs, cutover checks three things and stops after the final snapshot naming the
  command that shows each one: bootstrap's own gates over the cluster (a managed control
  plane, more than one node, an API that does not answer), anything in any namespace
  already holding the node's 80/443 (a LoadBalancer Service, a node port, a hostPort, a
  pod on the node's own network), an auto-updater (keel's annotation on the source's
  workloads, or keel running anywhere), and a GitOps controller (Flux or Argo CD running
  anywhere, or their mark on the source's workloads), which would scale the stopped
  source back up beside box (decided). box changes nothing on a cluster it did
  not install: the operator clears them, or `--replace-cluster` asks for box's own k0s
  instead: cutover stops after the final snapshot with the reset recipe, and
  `box migrate apply` finishes on the clean host.
- **Rollback reverses the journaled moves (decided).** `box migrate apply --rollback
  <snapshot>` moves the data back before the new apps are switched on. It renames every
  done entry in reverse journal order, removes only the `~/data` link and empty
  directories the migration created, and prints the source restart suggestion with nginx
  last for swizzin. It refuses once any new-box app is switched on or values have been
  written, because new data may exist. The journal lives beside the plan's state
  record under the config root at `<config>/.box/migrate/<plan-id>/journal.json`,
  root-owned and 0600; a plan without `homeMoves` writes none. Rollback and
  recovery check every journal entry against the plan's moves and the config
  root's anchors before using a path. Source configs were never modified.
- **apply is the installer on a host with no box (decided).** It runs bootstrap and then
  configure's steps from the plan: the data root and the owner are the plan's, and the apps
  go in off -- the migration switches on what it moved, because an app started before
  its config is moved into place would run on an empty one. Only the domain, the login,
  the password and the config path are asked, or taken from the flags an unattended run
  gives, which names every one it is missing. A guided run asks only the ones it does
  not have: an answer a flag or the plan already holds is not a question, and the app
  picker never appears, because the plan decides every app. On a host that already has
  a box it adopts into it, which is how one source is migrated per user.
  The install ends the way bootstrap's does: once configure has installed the release, the
  run writes the update timer for the record, grant and values that run used, and says
  so -- a migrated box updates itself like any other. A box whose install never
  finished is never on a schedule, and a host that already had a box keeps the units
  its own bootstrap wrote, because that run adopts and writes none.
  The torrent port is decided for the box rather than for the app list this run writes,
  and each port the source announced is kept when this cluster can use it. A port decided
  for an app this run does not switch on is written to the grant without a line of its
  own: the row names only the apps the person chose to run.
  The install is what the run's one answer buys, so it comes after that answer: on a
  host with no box the run decides what it would install and what it would move first,
  asks, and only then installs. An answer of no leaves the host as it was -- no k0s, no
  platform, no firewall change, no grant and no values file, and nothing under the
  config root, because the pre-install pass stages into a directory it removes -- and
  a cluster record is written only once box actually owns the cluster, because a record
  is what makes a host "have a box".
- **One run, one confirm.** Everything a migration does is reviewed once, in one
  question: the platform the installer puts on a host with none (its plan first), then
  one row per app with what it carries and what changes, the data directories it
  renames, what needs the operator, the notes, and what is not coming. `--details`
  prints every rewrite column by column instead; the snapshot's `report.txt` holds it
  whole either way, and the wiring receipt keeps per-object detail behind the receipt
  itself.
  On a host with no box the question comes before anything is installed, so the
  platform plan is the plan this run would apply, decided from a read-only pass and
  shown first. Plex is the one app whose check runs its own image, and there is no box
  to run one in before the install: its row says its databases are checked once Plex's
  image runs, and after the install its check runs before any app is switched on. A
  blocker there stops the run with the box installed and nothing of the snapshot moved,
  saying so and what running it again does; a clean one carries on without asking
  again. The summary the adoption is held to is the one that was shown -- the same
  snapshot and plan read twice -- and a difference anywhere but Plex's filled-in row, or
  the app whose whole data the config root it lands on turns out not to hold (below), is
  refused rather than done.
- **One snapshot file, and it is the backup format (decided).** A snapshot is one tar +
  gzip archive with a manifest holding a sha256 per entry, so a truncated copy is
  refused rather than half-applied. `plan.yaml`, `source/`, `report.txt` and `config/`
  are inside it, and its mode says which of those apply may run. It holds secrets — API keys, the Plex token, qBittorrent's password
  hash — so it is root-only, 0600. `box backup` (planned) writes the same file from box
  itself, and `restore` (planned) is `migrate apply` of that snapshot: one format, one
  apply path. A snapshot may be unpacked with `tar xzf` and passed to `box migrate
  apply` as a directory; that is how a plan edited by hand is applied. Every entry but
  `plan.yaml` is checked against the manifest, and `plan.yaml` may be edited and is
  parsed as usual.
- **A config travels as what the app cannot rebuild (decided, hers).** Every app's config
  directory is copied whole — apply rewrites the copy and a file a rewriter never reads
  still has to come across — except the media servers whose config is mostly a library.
  Plex's `Metadata` and `Media` trees and Jellyfin's `metadata/` and `data/trickplay` are the
  artwork, thumbnails and metadata they built from the media; on a real library they are
  tens of gigabytes and hours of the machine's time at full load. A migration carries them
  too when there is room, and their state alone when there is not.
  What a snapshot carries of Plex is the whole of `Library/Application Support/Plex Media
  Server` — preferences, both library databases, `Metadata`, `Media`, the agents' data —
  less what Plex rebuilds or downloads again by itself: `Cache`, `Plug-in Support/Caches`,
  `Codecs`, `Logs`, `Crash Reports`, `Diagnostics` and `Updates`. Nothing beside Plex's
  home in the config mount travels.
  Jellyfin's config directory is its `JELLYFIN_DATA_DIR`, and its state is the directory
  less what the server writes again: `cache/`, `log/`, `metadata/`, `data/trickplay`,
  `data/subtitles`, `data/attachments`, `data/keyframes`, and the database backups under
  `data/`. That leaves `config/` (system.xml, network.xml, encoding.xml and the rest of
  the settings, `users/` and `ScheduledTasks/`), `data/jellyfin.db` with its `-wal` and
  `-shm`, `data/playlists`, `data/collections`, `data/ScheduledTasks`, `plugins/`,
  `root/default` (its library definitions) and any file nobody has classified — a minimal
  carry that loses user data is worse than a large one. Its users, playstate and API keys
  are rows in `jellyfin.db`, a library is rows there plus its `root/default/<name>/`
  options, and `config/system.xml` is the settings that say the server is set up: a
  snapshot missing either is refused, naming the path. A full
  carry adds `metadata/`, `data/trickplay`, the extracted subtitles and attachments and
  `data/keyframes`, and still leaves out the caches, logs and database backups.
  The room is checked before anything is written, in both places a full carry is written
  to: the snapshot's own directory, and — on a host that is both ends of a migration — the
  seedbox's config path beside it, counted twice when they are one filesystem. The number
  is a fast walk of the tree (no reads, one stat per entry) plus a tenth of it, never less
  than 256 MiB; the free space is what an unprivileged writer has. A run without the room
  carries the state instead, in one line with both numbers
  ("plex: its whole data needs 62.4 GiB and 12.0 GiB is free at /var/lib/s5n/migrate; …"),
  and apply's confirm says what the app will build again (`Plex builds its artwork,
  thumbnails and detection again`; `Jellyfin builds its artwork, trickplay and metadata
  again`). `--minimal` asks for that whatever the room, for every media server the plan
  names; `--plex-minimal` is its old name, kept for one release, and behaves the same. A
  final snapshot taken on the source's own host carries the state anyway and copies the
  rest from where it is, and `--export` is the flag that carries it instead (below). The
  choice is the plan's (`apps.<app>.carry: full|reference|minimal`), so cutover and apply
  agree; apply checks the config root again and, when the snapshot's tree does not fit
  there, carries the state and says so — the one difference between the pre-install
  summary and the run after it that is not a fault, because the config path is a question
  the install answers after the confirm.
  Plex's state alone is `Preferences.xml` and the two library databases with the `-wal` and
  `-shm` a writer leaves beside them. The two files are required (a snapshot without either
  is refused, naming the path); the companions are carried when they are there, because a
  database nobody has open has none. Jellyfin's state alone is the list above, with
  `data/jellyfin.db` and `config/system.xml` required for the same reason. The read says
  which of the two carries it took once, in its report and on the screen — "plex: carried
  its whole data -- metadata, artwork, thumbnails and its databases -- except the caches,
  codecs, logs and crash reports Plex rebuilds or downloads again", "plex: carried
  Preferences.xml and its databases; its whole data (48.0 GiB) stays at /var/data/plex on
  this host, and the run that applies this snapshot here copies it from there", "plex:
  carried Preferences.xml and its databases; Plex rebuilds its metadata, artwork and
  thumbnails (artwork uploaded by hand is not carried)", "jellyfin: carried its settings,
  users, libraries, plugins, playlists and collections; Jellyfin builds its artwork,
  trickplay and metadata again" — and apply's confirm repeats it for the copy it staged.
  The list is box's own, not the catalog's `snapshot:` key, which is what an upgrade may
  rewrite and which stays a media server's state: the per-update copy does not grow a
  library.
  The tree is written once. apply reads the snapshot for what its checks and its rewrites
  read — the plan, the report, the sources, every app's config, and a media server's state
  alone — and the rest of a full carry is written straight from the snapshot into the
  instance's config directory, at the staging step, after the box is installed. A carry by
  reference is the same step with the other source: the tree streams out of the directory
  the cutover recorded, on the host that recorded it. The snapshot is verified whole first,
  by a pass that writes nothing, so a copy that lost a byte stops the run before its first
  write rather than halfway through its last. The numbers the confirm prints are that
  pass's, or the record's, not a walk of a tree that is not on the host.
  A run's working directories are beside the snapshot it reads (`/var/lib/s5n/migrate` for
  one box names, the file's own directory otherwise), never in `$TMPDIR`: on a Fedora or an
  Arch host that is a tmpfs, and a snapshot's state is gigabytes — a real source's autobrr
  config alone was 8.5 GiB.
- **A cutover on the host it reads from leaves the tree where it is (decided, hers).** A
  final snapshot taken on the source's own host — the default, which continues into the
  install there, and `--replace-cluster`, whose next command is apply on that host — is
  not going to be read on another machine, so it carries the state and *records* the bulk:
  its path, its size, its file count and a fingerprint of it. The fingerprint is one digest
  per entry over its relative path, size and modification time, summed so the walk holds
  one number instead of a million paths; no file's content is read, because Plex's artwork
  is tens of gigabytes of bytes nobody needs to checksum. apply copies the tree only when
  the snapshot names this host (`/etc/machine-id`), the recorded path still holds the media
  server's home, and its fingerprint is the tree that was walked. Anything else — a
  directory that is gone, a tree that changed, a host with no machine-id, a path that is
  the same on another machine with a stale directory on it — carries the state alone, in
  one row that names the path and what was missing and says the server builds its artwork,
  thumbnails and detection again. The copy streams file by file into the config root,
  owned by the seedbox's user, and the kernel copies within a filesystem where it can; the
  source directory is only ever read, because it is the way back. The room it needs is
  checked against the recorded size at the config root before anything moves, and the
  confirm says how much is copied and from where. `--export` carries everything in the
  snapshot instead, for one that will be applied on another machine; naming it with
  `--minimal` is refused. A survey holds no configs and a rehearsal is applied on another
  host by design, so neither records a tree. A rehearsal carries each media server's state
  alone, as `--minimal` does: its box is thrown away, and the server builds its artwork
  again there.
- **A migrated app account becomes box's own.** autobrr and qui keep their own user
  table and allow exactly one account there, and box owns the account the init container
  creates, sets the release Secret's password on and signs in as (`s5n.wiringAccount`);
  the person's way in is the login at the edge, never this account. So a source's one
  account row is renamed to it during apply, keeping its id — autobrr's schema refers to
  a user row nowhere (`api_key` is keyed by its own key, `sessions` by its own token),
  and qui's settings tables carry that id — and the app's first start already has the
  account its init container looks for. The confirm says so once per app, with the name
  the source used. A database with two rows is refused naming the count: neither app can
  hold two, so which one a source meant is not something box can decide.
- **A config from an older app is taken as it is.** box's own init containers run
  before an app's first start and write into configs a source wrote, which are not the
  shape the chart's own install makes. A PeerBanHelper config that predates its
  `privacy` block gets the block, and the app's own config migration — which writes that
  key from the template inside its jar, where it says `true` — is given a copy of that
  same template with `false` in it, so the start that migrates the file keeps box's
  answer instead of running once with analytics on. The copy is made from the jar on
  every start and every other byte of it is the image's, so no migration is skipped and
  nothing in the file is box's own invention.
- **A rehearsal cannot reach the internet (decided goal, mechanism proposed).**
  `discover --rehearsal` copies the configs into a snapshot that applies locked: no
  internet egress, proven from inside the namespace before any app starts, and every
  torrent started stopped. The lock is a grant value (`rehearsal`), so it is in box's
  own record and every later `box apply` and `box update` renders it; nothing unlocks
  it, because a rehearsal box is disposable. The proof is a control pod without the
  release's label that must reach an in-cluster address outside the namespace, and a
  probe pod carrying the release's label that must not; a control that cannot run is a
  refusal saying the proof could not happen, and a probe that succeeds is a refusal
  naming the cluster's CNI, because a NetworkPolicy is only an instruction to it. Both
  dial the cluster DNS Service's metrics port, which the lock denies, and keep dialling
  until the answer holds: a CNI programs a new pod's policy a moment after the pod
  starts (on kindnet a pod's first connection gets through), so one dial at start-up
  proves nothing. The same moment is why every app pod of a rehearsal box first runs
  a gate, an init container in the app's own network that waits until that address
  stops answering; the app never starts if it does not. The address is in the grant
  beside the flag (`rehearsalGate`), and a rehearsal box whose chart cannot lock it,
  or whose grant has no gate, is refused rather than rendered open. The
  torrents start stopped because the copy has no data to seed and would otherwise
  recheck from zero. A rehearsal renames nothing, refuses to apply on the host that
  holds the source's data, and never applies a final snapshot afterwards. Nobody can claim
  Plex there, so the rows that wait for a claim, or for a Plex sign-in to Seerr, stay
  `pending` and say they wait for the real run.
- **Every source is detected, and one plan can hold several (decided).** discover runs
  each reader that finds evidence — a cluster at a known kubeconfig, a docker socket
  with catalog images running, swizzin's units — and shows what it found. Each app
  records the source kind it came from, so one plan carries the apps of every platform.
  One reader per platform: a new platform adds a reader and its e2e, never a new plan
  shape. Readers ship Kubernetes, then swizzin classic, then docker.
- **Images come from the blessed variants (decided).** A source image maps to a variant
  only when it already is one of the chart's blessed variants, same repository and same
  variant, and discovery writes that variant into the plan; anything else gets the chart
  default and a note naming `apps.<app>.image.variant` and the list. The list is the
  chart's, so a read loads the release it is writing a plan for (`--chart-repo`,
  `--chart-version`, the flags the install takes): a read that cannot load it is refused
  rather than planning every app onto the default image silently. The same Ingress read
  that resolves an address gives the plan's domain default: the one name the source's hosts
  all are — box serves the apps under paths on it, as the source did — or the domain
  several hosts share. The source's own image is never carried, and the admission policy
  stays the guard. A swizzin qBittorrent tag names its variant by its suffix: the
  version in front (`5.3.1-`) is qBittorrent's and not part of the name, libtorrent's
  patch release folds back to its line (`5.3.1-lt1.2.20-10g` is `5.3.1-lt1.2-10g`,
  because a later 1.2.21 is a new digest on that same variant), and the rest is the
  variant's name — so a source on an older qBittorrent of a build box ships maps onto
  it, with a note saying the chart's version runs. The mapping is that one repository's, and a
  tag no variant has is reported as exactly that, naming the tags box compared.
- **One snapshot per owner (proposed).** discover groups the apps by the user that owns
  their config directories, so a source with several users yields one snapshot each. The
  plan records the owner's uid:gid, and every other snapshot is applied into that user's
  seedbox with `--user` (planned).
- **Discovery comes first and writes a plan (decided).** migrate reads the source,
  running or stopped: each app's config directory, the paths the apps saw (container
  mounts, or the paths the configs themselves name), the categories, and how the apps
  reach each other. It writes this to a plan file and changes nothing. When the source
  has to be torn down before box can install, for example a cluster box will replace
  with its own, the operator does that between discovery and apply, and the plan
  carries across what box needs. box never removes a cluster it didn't install.
- **A download client names the data root, or the person does (decided).** Every
  client the catalog has can anchor it. A torrent client names the tree itself:
  qBittorrent's save path, Transmission's or rTorrent's download directory, Deluge's
  download location — or the directory it moves a completed torrent to, which is
  where the Arrs import from. A usenet client names a directory *inside* the tree:
  SABnzbd's `complete_dir` and NZBGet's `DestDir` are `complete` on the images' own
  configs and the tree itself on box's, so the mount the client was given is the
  tree. The library decides between the client's path and its mount when a source
  mounts one, and a source that mounts none takes its client's own answer. A
  source whose app mounts the data root itself — a plain Docker install, Plex and
  the client over `/data` — has nothing beside the downloads, so the root's own
  children name them: the one the contract calls `downloads` is the downloads, and
  the one other directory is the library, read through the handle discovery reads
  every config through and with each app's config directory left out. A source
  with no download client has nothing to anchor on, so `--data-path` names its data
  root; a guided run offers the parent the source's library mounts share, editable,
  and an unattended run without the flag refuses in one line naming it. That answer
  is checked against the mounts discovery read: a directory none of them is under is
  not this source's data.
- **Every stored path is adopted (decided).** Discovery reads every data path the apps
  stored, across every app and client in the plan, and translates each one to a host
  path through the app's own mounts. It groups the host paths by filesystem. The
  anchored root's filesystem widens to the deepest common directory of the anchored
  root and every stored path on that filesystem; `data.downloads` and `data.media` are
  relative to the wider root and may be nested (`data/torrents`). Each other filesystem
  gets its own root, at its paths' deepest common directory, adopted as an extra mount
  at `/data/<name>` (`storage.mounts.<name>.path`). The mount name comes from the
  root's base name, lowercased and reduced to the grant's allowed characters, with
  `-2`, `-3` when names clash. Hardlinks never crossed filesystems on the source, so
  the Arrs copy on import there. A root that would be `/` or a system tree (`/bin`,
  `/boot`, `/dev`, `/etc`, `/lib`, `/lib64`, `/proc`, `/root`, `/run`, `/sbin`,
  `/sys`, `/usr`, `/var`, or `/home` itself) is refused with the `mv` that moves one
  tree beside the other, then run discovery again. A host-backed mount that holds no
  stored path stays ignored, as before. The plan's `data` is a list of
  `{root, mount, downloads, media, folders}`; exactly one entry has no `mount`, and
  only that primary entry carries downloads, media and folders.
- **Downloads and media are each optional (decided).** A source can have no
  downloads directory (no client ran), no library (nothing mounted one), or neither;
  `data.downloads` and `data.media` are written only for the directory the source
  actually had, and a plan with neither adopts its root alone — the release makes the
  directories its apps need. "Moved by hand first" keeps its meaning where both
  exist: the two directories have to be siblings under one root, or there is nothing
  to rename. Two directories that could each be the library or the downloads are not
  guessed: discovery names none of them, and the plan says so, so the run stops at
  the path that named one instead of renaming the wrong tree.
- **Configs are copied, data is adopted (proposed).** Configs are copied into box's
  config root and rewritten there, so the source stays as the rollback. Data never
  moves, so hardlinks survive.
- **Existing download category names are kept (decided).** The chart accepts the names a
  source already uses (`Movies`, `4K/Movies`), and qBittorrent's download tree is never
  touched: its categories, its torrents, their save paths and the category directories
  under `downloads` stay exactly as the source had them (only the root's `Downloads` →
  `downloads` rename, as before). A migrated instance's `downloadCategory` value is the
  category its torrents are in, so wiring wires that one and creates no other.
- **The library ends up in box's layout (decided).** What a person sees is box's own names, on a
  fresh box and on a migrated one alike: the source's library directories are mapped onto
  the categories the release lays out (`Movies` → `movies`, `4K/TV` → `tv-4k`), apply
  renames them inside the library, and the Arrs' root folders and everything under them,
  Plex's section locations and every other app that stored one are rewritten to follow.
  Discovery reads each Arr's root folders to build the mapping; one root folder under the
  library per instance is the normal case, and more than one — or one outside it — is a
  default with a one-line reason rather than a guess. A source already in box's layout
  maps each directory onto itself and the run renames nothing.
- **Ports go to the chart's defaults (decided).** Port changes are what broke moving a
  swizzin box. Copied configs get the chart's ports, bind addresses and URL bases, and
  references between the apps are rewritten to match.
- **Only local addresses are rewritten (decided).** This covers the connections the apps
  hold to each other: an Arr's download clients, Prowlarr's applications, Seerr's Arr
  servers, and the Arr, qBittorrent and Plex connections in any other catalog app. A
  connection is rewritten when it points at localhost (`localhost`, `127.0.0.0/8`, `::1`),
  at a name that is plainly inside the source cluster (a Service discovery found, by its
  short name or as `<svc>.<ns>`, `<svc>.<ns>.svc` or `<svc>.<ns>.svc.cluster.local`), at a
  Service's cluster address, or at a public host and path an Ingress of the source routes
  to one of its Services: those three resolve to that Service's app outright (decided Nov
  17). A host that serves several apps resolves by path — box's own shape is one name with
  each app under a path — so the app is the one whose Ingress path is the longest prefix of
  the address, on a path boundary, and an address with no path on such a host is left for
  the operator rather than pointed at one of them. A pod's address is a hint and never an
  answer, because it does not survive the move
  and may be another pod's by the time the plan is applied: an address that matches a pod
  at discovery becomes a plan entry with a proposed default and a one-line reason saying
  what box will do and why it is not certain, and every default is called out in the
  report, in the guided question and in the end-of-run summary, never applied silently. On
  localhost, the port says which app it was, from the ports the source's own configs set.
  Anything else (a LAN or public address, a domain, another machine) is left as it is and
  listed in the plan, because box can't know what it points at; the plan can map one by
  hand. Matching discovered Services rather than app names keeps box naming no apps.
- **Migrated connections are adopted by ID (decided).** Wiring adopts the objects it
  finds by name on its first run, so a migrated download client under a different
  name would get a second one created beside it. migrate records the IDs of the
  connections it rewrote (download clients, Prowlarr's applications) in wiring's
  ownership record, and wiring takes them over by ID: the client the source already
  had becomes the one box manages. With nothing recorded — the first run after a
  migration — an Arr's client is adopted by the qBittorrent it points at before its
  name is tried, because a source's client is named by its operator (`qBT`) and the
  host is what makes it the release's own; two enabled qBittorrent clients at that
  host are refused, naming both, rather than one picked.
- **The migrated server's Plex token is seeded (decided).** A claimed Plex keeps
  the account's token in its own `Preferences.xml` (`PlexOnlineToken`), and the
  release Secret's `plex-token` is what every Plex-dependent app reads: Tautulli for
  its PMS link, Maintainerr for its connection. `migrate apply` reads it out of the
  Plex it is copying and writes it into the release Secret, so a migrated box is
  wired rather than pending on a token nobody was asked for. It is never written over
  a `plex-token` the Secret already holds — that is the person's own, or one an
  earlier run of the same plan wrote — and the token itself is never printed, only
  the key's name on the confirm's row. A server that is not claimed refuses every
  server token, so the rows that use it are `pending` with the claim as the next
  thing to do, never a failed release and never a link written with a token the
  server would reject.
- **A claimed server's token reaches the Secret through apply too (decided).** The
  token a Plex keeps in its own `Preferences.xml` is read by every `box apply` — `configure`'s
  re-run, `update`'s closing apply and a bare `apply` alike — and written into the release
  Secret's `plex-token` when the Secret holds none, so a box claimed after it was installed
  is wired by the next run rather than by a hand-patched Secret. That run installs the
  release again even when no value changed, because the wiring Job is a hook and re-reading
  the Secret is what turns the token into Tautulli's link. It reads and never writes Plex's
  file, and it keeps the person's answers: a token in the values (`secrets.plexToken`), a
  `secrets.existingSecret` box must not write into, and any key already in the Secret are
  left alone, and a first install has no Plex state to read. A file that does not parse is
  one line naming it and the apply goes on, and the token itself is never printed. The limit
  is rotation: a present token is never replaced, so a server that signs in again keeps the
  box on the old one until the key is deleted and `box apply` runs again.
- **Shown before it's done; unattended runs only what was shown (decided goal,
  mechanism proposed).** The plan holds the rules: the path rewrite table, the port
  map, every host reference marked rewritten or left alone, what is copied where, and
  what is not migrated (workloads outside the catalog). Guided, migrate prints the
  changes with counts per file and table and asks once. Unattended,
  `box migrate apply <snapshot> --yes` runs the plan and nothing else. The snapshot
  carries the configs apply will rewrite, so the checks discover and cutover ran are the
  checks apply repeats: what apply refuses for is drift — a config or other entry that
  changed since the snapshot was taken (except `plan.yaml` when the unpacked directory
  is applied) — and it refuses before its first write, naming the app, the file and the
  plan key that would settle it.
- **The path table is per app (proposed).** Each app saw its own paths: an Arr may see
  the library at `/library` while qBittorrent sees the same downloads at `/downloads`.
  So the plan maps paths per app, from the mounts discovery found:

  ```yaml
  version: 2
  source:                             # the install this plan was read from
    host: media-host                  # as discovery saw it, empty when it can't say
    taken: 2026-11-16T12:00:00Z       # when the source was read
    owner: {uid: 1000, gid: 1000}     # who owned the configs and the data
    kinds: [kubernetes, docker]       # every platform that contributed an app
  data:
    root: /srv/library                # becomes the seedbox's data path
    downloads: Downloads              # renamed to downloads
    media: media                      # already the contract's name
    folders:                          # the library's directories, and what each
      - from: Movies                  # becomes: one of the apps' categories
        to: movies
      - from: 4K/TV
        to: tv-4k
  apps:
    sonarr-4k:                        # box's instance name
      kind: kubernetes                # the platform it ran on
      source: sonarr4k                # the source's name for it
      image: lscr.io/linuxserver/sonarr:4.0.14  # what it ran, for the record
      config: /srv/apps/sonarr4k      # copied from, never written
      category: tv-4k                 # the directory box lays its library out in
      downloadCategory: 4K/TV         # the category its torrents are already in
      paths:
        - from: /library/Downloads
          to: /data/downloads
        - from: /library/media/4K/TV
          to: /data/media/tv-4k       # the folder rule, more specific than the
        - from: /library/media        # library's own
          to: /data/media
    qbittorrent:
      kind: docker
      source: qbittorrent
      image: ghcr.io/swizzin/qbittorrent:5.3.0-lt1.2  # what it ran, for the record
      variant: lt1.2                  # the chart's build of it, at its own version
      config: /srv/apps/qbittorrent
      paths:
        - from: /downloads
          to: /data/downloads
    seerr:
      kind: kubernetes
      source: jellyseerr
      config: /srv/apps/jellyseerr
      mediaServer: jellyfin           # the server its settings sign in to
      paths:
        - from: /app/config
          to: /config
  ```

  A Seerr's `mediaServer` is read from its settings (plex or jellyfin) and written on
  the instance it is switched on as, because the config it carries signs in to that
  server; a Seerr nobody set up has none and gets the release's default.

  A folder rule is a rename apply makes and a rule every app that stored the old
  directory follows, so the Arrs, Plex and Seerr all end up naming the one box lays
  out. `to` is a category one of the plan's apps has: two directories becoming one,
  one directory named twice, and a category no instance has are all refused.

  The longest `from` that matches whole path segments wins, so `/downloads2` is not
  under `/downloads`. A relative path follows its root and is left alone. An absolute
  path no rule covers stops apply and names the app, the file or table, and the path.
  Each app also records the namespace it ran in and the ports its own config set:
  a localhost address another app stored is resolved by its port, and a Service's
  short name by the namespace of the app that stored it. An app's `kind` is one of
  `kubernetes`, `swizzin` or `docker`, and one plan may hold apps from several.
- **A path key is the person's data or the image's own (proposed).** Every path an app's
  config holds is decided one key at a time. A directory the person's data lived in goes
  through the app's table, as its download and library paths do: a watch folder, a
  category's save path, a directory a torrent is finished in. A path the image's own
  install keeps — its plugin directory, a program a hook runs, a certificate store —
  takes the value the chart's image uses, in one row saying what changed: a source on
  another image keeps those elsewhere, and a migrated app pointing at one is an app whose
  hooks never run. A path that is neither is carried as the source wrote it only when
  nothing reads it (a list of directories a UI remembers); a line or key naming a program
  the chart's image does not have stops the run and names itself, as any other path no
  rule covers does.
- **Data is adopted by renaming, never by moving (decided).** The plan's `data` key
  names the directory that becomes the seedbox's data path and the two directories
  under it that held the downloads and the media. When their names differ from box's
  (`Downloads` for `downloads`), apply renames them, which keeps every hardlink. They
  must be single directories directly under the root; anything else is a move, and a
  move is the operator's to make before apply. The same holds one level down:
  `data.folders` names each library directory and the category it becomes, and apply
  renames those inside the library after the two above, removing a parent they emptied
  (`4K/`). A target that holds a file is refused before anything moves, naming both
  directories; a rename an earlier run made but did not record is taken as done; a
  rehearsal renames nothing.
- **Every other address is classified in the plan (proposed).** `hosts` lists the
  Services discovery found (`service: <name>.<namespace>`, matched in every form the
  cluster's DNS answers) and any other address the apps stored (`host:`), each either
  mapped to a box app (`app:`) or kept as it is (`leave: true`), optionally narrowed to
  one port. A rule discover wrote as a default says why, on one line, and marks itself
  (`why:`, `default: true`); a path rule written the same way carries the same two keys,
  so every defaulted decision reads as one.

  ```yaml
  data:
    root: /srv/library
    downloads: Downloads        # renamed to downloads
    media: media
  hosts:
    - service: sonarr.default
      app: sonarr
    - host: 10.244.0.56
      port: 32400
      app: plex
      why: a pod address that does not survive the move, and only plex answers on 32400
      default: true
    - host: 192.0.2.10
      leave: true
  ```
- **Every rewriter runs twice (proposed).** apply copies each app's config into a
  staging directory, then runs every app's check pass, which writes nothing and returns
  the changes and every gap. discover and cutover run that same check pass over the
  configs before they copy them, which is how a gap becomes a plan entry before the
  downtime. Only when no app has a gap does any app's write pass run, and it makes
  exactly the changes its check reported, in the staged copy. History (records of what
  happened, never read back to act on) is rewritten where a rule covers it and never
  stops apply.
- **A migrated config belongs to the seedbox's user, whatever box ran as (proposed).**
  apply stages each instance owned by `puid:pgid`, and every rewriter writes through an
  atomic rename — a new file beside the app's, renamed over it — so the files it
  replaced become the running user's, which on a real host is root's, often 0600. One
  pass after every rewriter and before anything is moved into place hands every path of
  every staged instance to `puid:pgid`, links chowned and never followed. It is a
  whole-tree rule rather than a list of the files today's rewriters write, so a rewriter
  that replaces or creates one cannot reintroduce it: an app that cannot read its own
  config either crash-loops (the Arrs' `config.xml`, qBittorrent's conf and its resume
  records, PeerBanHelper's, qui's and Tautulli's) or, like Seerr, starts anyway and
  writes its defaults over what the migration carried. A rewritten file keeps the mode
  its original had, which each rewriter reads before the write.
- **Every app's stored paths are rewritten, with no exceptions (decided).** Each app
  gets the `/data` contract and migrate rewrites what it holds: Arr databases and
  configs, qBittorrent's fastresume files and settings, and Plex's database through the
  `Plex SQLite` shipped in the pinned Plex image, never stock sqlite.

## Updates (decided goal, proposed mechanism)

Goal: everything stays current without anyone thinking about it, apps and k0s
included.

The chart pins every image by digest; there's no in-cluster image updater and no
`:latest` (`architecture.md`, Chart). Freshness comes from the repo side instead:

1. Renovate opens a digest bump when an app image publishes.
2. CI runs the e2e suite on it; a passing bump cuts a chart release automatically.
3. Each box runs `update` on a timer (on by default). A health check and a wiring check
   gate each update. An app that crashloops on its new image is rolled back by box; any
   other failure stops the update there, is recorded and is announced.

New images arrive hours after upstream instead of minutes, and a broken upstream image
fails in CI instead of on a user's box.

**The timer (decided).** box checks for a newer release once an hour by default, with
jitter so a fleet doesn't arrive at once. The interval is a key in root's config, and
the timer can be turned off there. It reads the tag list from ghcr anonymously; no
token is needed to learn that something moved.

- **Root's config is `/etc/s5n/box.yaml` (decided).** It sits beside the cluster
  record, so `--record` moves both, and it is root's alone, mode 0600, because the
  notice address can carry a token. bootstrap writes it once, on the host that has
  none, with these keys and comments:

  ```yaml
  # box's settings for this host. box never rewrites this file; edit it by hand.
  update:
    timer: on        # off: no update checks and no health notices
    interval: 1h     # how often the timer checks for a newer release; 15m at least
    hold-box: false  # true: take no new box, the same as --hold-box on every run
    playback-hold: 24h  # longest wait while someone is playing; off or 0s turns it off
  notices:
    url: ""          # box POSTs a JSON notice here after updates and on health changes
  ```

  An existing file is never rewritten. Every run parses it strictly: an unknown key, a
  malformed line or a bad value stops the command, naming the file, the line and the
  key, because a typo that is silently ignored is a box that quietly stopped updating.
  A missing file is the defaults. `update.timer: off` is read by the timer's own wake,
  so it takes effect on the next wake and systemd is never touched.
- **The unit wakes box every fifteen minutes; box decides whether to check (decided).**
  Two systemd units: `box-update.service` runs `box update --timer` as root with no
  timeout (an update can wait out an app's thirty-minute startup budget), for the
  record, grant and values that install used -- bootstrap's own, or the one a
  migration installs on a host with no box; `box-update.timer` wakes it 10 minutes
  after boot, every 15 minutes after that, with up to 10 minutes of jitter.
  `box update --timer` answers yes and asks nothing. The wake reads the clock
  `update.json` holds: a check is due when the last one is zero or a whole interval
  old, so most wakes read health and nothing else, and the check interval is one edit
  in `box.yaml`. A wake that is not due contacts no registry and replaces no binary.
  A wake that is due reads health after the check whatever it did, and once: a check
  that failed leaves the last one unwritten, so every wake would be due again and a
  registry outage would otherwise silence every health notice while it lasted.
- **Every unit runs the installed box (decided).** A run whose binary is not
  `/usr/local/bin/box` copies the binary that is running there before it writes its
  first unit, and both the timer's and the host guard's boot unit name it: a unit
  that execs a file in a home or download directory is refused by SELinux, and a
  root unit must not run a file another user can replace. The box it replaces is kept
  as `box.previous`, so `box update --rollback-box` still has one step back. An
  installed box of the same version or newer is left where it is and the units run
  it; either way it is one row, and `--unit-dir` installs nothing because those files
  are for another host. A box that cannot be installed is run from where it started
  only when that file and every directory above it are root's alone; otherwise no
  unit is written and one row says why.
- **Where box cannot schedule itself, it says so (decided).** The units are installed
  only when the run that installs a box -- bootstrap, or `box migrate apply` on a host
  with none -- is root on a host whose systemd is up. Anywhere else --
  a container, a non-root run -- that run prints one line: box will not check for
  updates by itself, and `box update --timer` from cron every 15 minutes is the same
  job. A seedbox that never updates on its own is the failure this exists to prevent,
  so it is said out loud rather than left to be noticed.

**When an app takes it (decided).** Each catalog app that can stream declares how box
asks whether anyone is playing. An update normally runs while apps are playing; the
hold is bounded by `update.playback-hold` in `/etc/s5n/box.yaml`, 24h by default, and
`off` or `0s` disables holding. box compares the rendered pod template of each enabled
app that declares playback before an update, and probes only the apps whose pod template
changes. A paused stream counts as playing, like any other.

- **Image-only hold (decided).** When only the playing app's image changes, box advances
  the chart and updates the other apps while keeping that app on its current image with
  a one-run image overlay. The overlay is not written to the values file. A pin in the
  app's values wins: box never overlays a pinned app, and holds the whole release
  instead. box records the hold in `update.json` with its first-held time, held image,
  target release, last stream count and deadline.
- **Whole-release hold (decided).** A change beyond the image — environment, probes,
  mounts, resources, pod labels or annotations, an init or prep image, or an image change
  with anything else — holds the whole chart move for that release until nobody is
  playing or the deadline passes. No step applies, and the row names the app and the reason
  (`pod changes beyond its image`).
- **Retries and deadline (decided).** A due timer check re-probes the held app and
  re-compares the target. While someone is playing and the deadline has not passed, the
  hold stays and keeps its first-held time; the check time is still recorded, so there
  is no hot retry loop. When nobody is playing, or at the deadline, box moves
  anyway: an image-only hold applies the normal image, a whole-release hold applies the
  target step, the hold clears, and a row says so. A stream that stays paused to the
  deadline therefore cannot block updates forever.
- **An apply ends the hold.** `box apply` runs while apps are playing. When it moves a held
  app to the installed release's image, that app's hold is removed from `update.json`. A
  hold on a newer release stays.
- **When box cannot ask (decided).** Plex needs `secrets.plexToken`, stored as the release
  Secret's `plex-token`; without it Plex cannot be asked, so Plex fails open and is never
  held. Emby signs in with `values.login` and the release Secret's `emby-user-password`;
  Jellyfin signs in with its automation account and `jellyfin-box-password`, and its
  probe runs through a Kubernetes port-forward to the pod so its own `Authorization`
  header reaches Jellyfin intact. A missing Secret key, a probe error, a timeout, a
  non-2xx answer or a wrong JSON type fails open with one warning naming the reason and
  no credential, and the update proceeds without a hold. If the pod templates cannot be
  compared, the update also fails open with one warning and still runs. Probe errors
  never consume the deadline.
- **Manual and `--check` (decided).** A manual `box update` that finds someone playing
  among the candidate apps prints who (app, stream count and user names where returned)
  and any beyond-image reason, then asks once (yes will update now, no will wait). Wait applies nothing,
  records the first-held time if none exists, says the timer retries until the streams
  end or the deadline, and exits 0. Update now applies the whole update including the
  playing app and clears its playback holds. `--yes` proceeds like Update now,
  `--timer` never asks and uses the hold and retry rules, and `--check` reports playing
  apps, reasons, hold and deadline without asking or writing anything but the check time.
Torrent activity is never a reason to wait: a client is always busy, and there's no
clean line between busy and idle.

**Snapshot and rollback (decided for 0.5, mechanism proposed).** An unattended update
runs over forward-only database migrations, so 0.5 carries a narrow rollback ahead of
`box backup` (planned). It covers one app over one image change box makes, in an `update`
step or an `apply`, not disaster recovery. A restart that pulls new bytes under a mutable
tag is not a change box made, and nothing snapshots it.

- **Only what moves is snapshotted.** A database migrates when its image changes, so a
  step snapshots the apps whose rendered image differs: the installed release under the
  installed values against what is about to be applied. That is the same comparison for
  `update` (the chart's pins move) and `apply` (a values pin moves, a tag or a digest;
  decided). A pin that is a tag alone moves when the tag does. A step that moves no image
  takes no snapshot. An `apply`'s copy is named like a step's, with the installed release
  on both sides (`<v>-<v>-<time>/`), so rollback finds the newest copy either way. An
  `apply` has no automatic rollback (decided): whoever runs it is there to run
  `box rollback`, and the apply ends by naming each copy it took and that command,
  whether it succeeded or not. Whether an app moves is read from what is deployed (its
  StatefulSet's image) against what this run renders, never from the values file. An
  app box can't name the exact bytes of (a tag whose pods report no digest, or
  instances that disagree) moves without a snapshot, and the plan says why before the
  confirm; an apply is never refused for it, because the apply that pins a digest is
  the way out (proposed).
- **What is copied is the chart's to say.** Each catalog entry may name a `snapshot:`
  list of globs relative to the app's config directory: the databases and the files
  that point at them (`*.db`, `*.db-wal`, `config.xml`), never caches, logs, media
  covers or Plex's metadata bundles. An app without the key has nothing to restore.
- **An app a hand pin holds doesn't move in an update.** Its image is the one values
  pin, whatever the chart's pin did, so an `update` step neither stops it nor copies it.
  An `apply` that changes the pin moves it like any other image change.
- **Snapshots can be turned off for an app (decided; where the switch lives is
  proposed).** A copy costs disk, and the app is down while it is made. With snapshots
  off for an app, a step that moves it takes no copy of it and the plan says so. That
  app can't be rolled back, by box or by hand: if its new image fails, it stays as it
  is and box says so.
- **Consistent, not live.** The moving apps are scaled to zero first, which the image
  change does anyway, so the copy is taken with no writer. It goes under the config
  root in `.box/snapshots/<from>-<to>-<time>/<app>/`, on the same filesystem as what it
  copies.
- **A snapshot records the image it was taken under (decided; the fields are
  proposed).** The copy and the image that wrote it belong together, and nothing else
  on the box remembers the image once the release has moved. Proposed: each snapshot's
  manifest names the image the app ran when it was copied and the image the step moved
  it to, both by digest. For an app pinned to a tag alone the chart names no digest, so
  box reads the one the pod ran from its `imageID` (proposed). A rollback reads the
  first to know what to hold the app at and the second to know what the hold avoids,
  whether box rolls back in the step or the user does a week later.
- **A rollback is per app: its snapshot and the image it had (decided).** Rolling an
  app back stops it, waits until its pods are gone, restores its snapshot (a file the
  globs match that the snapshot lacks, such as a new `-wal`, is removed) and holds the
  app at the image it ran before the step. The rest of the release stays where the
  step put it. An automatic chart release changes nothing but pins, so the app runs
  under the template it ran under before. After a maintainer's release the template
  may have changed, and the old image under it is a combination the e2e hasn't run.
- **There is no whole-release rollback in 0.5 (decided).** A failure that is the
  chart's own, in the wiring Job or a template, is the same on every box: the e2e's to
  catch and a new release's to fix.
- **An app that crashloops or cannot pull its new image is rolled back by box
  (decided).** The health gate tells four cases apart. Every app is ready: the step
  passed. A moved app's container keeps exiting: box rolls that app back, and only
  that app. A moved app's container waits on an image the kubelet cannot pull
  (`ErrImagePull`, `ImagePullBackOff`): the container never ran, so the step's copy is
  exact and box rolls the app back the same way once the pull has failed for five
  minutes in a row, long enough that a registry blip does not trigger it; a reference
  no registry can resolve (`InvalidImageName`) needs no wait and is rolled back at
  once. A moved app is running but not ready: box waits, because the Arrs open their
  web port only after their migration has finished; if the wait runs out, box stops,
  records it and announces it without touching the app. While it waits, the gate says
  which app it waits on and why, and the log gets a line when that reason changes.
  Only an update step rolls back: an app that fails later is announced and left alone,
  because a restore by then would cost everything it wrote since. Keeps exiting means
  the container has exited three times since the step.
- **Wiring runs once, after the gate (proposed).** The chart's wiring Job runs as a Helm
  hook and waits for every app, so it can't pass while a moved app keeps exiting, and
  Helm would wait on it until it failed. A step therefore installs the release with
  hooks off, the gate judges the moved apps, any that keep exiting are rolled back, and
  then one apply with hooks on runs the wiring against the images that stay. A wiring
  failure at that point is the chart's own, and stops the update.
- **Apps that migrate when they start get thirty minutes to start (decided).** The
  startup probe used to allow five minutes, after which the kubelet restarts the
  container, and a migration that outlasted it would count as a crashloop. Every app
  gets the thirty minutes, so neither box nor the chart keeps a list of which apps
  migrate: the probe only delays the liveness check, and a crash still shows at once.
- **A rollback holds the app until the chart moves past the image it left (decided).**
  The hold names the image the app was rolled back from. While the chart still pins that
  image, the app stays on the old one; when a release pins another, the hold lapses and
  the app moves with the release. Nothing is written into the values file. The hold
  lives with the seedbox, under `<config root>/.box/` beside the snapshots it refers to,
  so a user's own rollback can write it.
- **`box rollback <app>` does the same by hand (decided).** It is for a fault no gate
  sees. It uses the app's newest snapshot only and says how old that is before it
  changes anything, because everything the app wrote since is lost. By default it leaves
  the same hold, which lapses by itself. With `--pin` it writes an ordinary pin into
  values instead, which holds the app until the user removes it, like any hand pin. A
  pin is an override on whatever release is installed, so the release keeps updating
  around it.
- **A rollback is exact, and it never moves a user's pin forward (decided).** It puts the
  app on the tag and digest it ran, never a tag alone, so it can't drift. For an app the
  values pin, a hold can't apply (a pin outranks a hold), so `box rollback` refuses until
  the user passes `--pin`, which rewrites their pin to the exact image. It stays there
  until the user changes it: box doesn't
  know what "next" means for a version someone chose, and won't turn their choice into
  its own. `status` names the way out ("radarr: pinned to 6.1@sha256:… by a rollback; the
  chart ships 6.3, remove the pin to follow it"). Where the chart moved the app, the hold
  is what carries it past the failed version: the next release that pins another digest,
  a same-tag rebuild included, lapses it and the app tries again, once per release.
- **A failure box doesn't roll back stops the update (decided).** A failed apply or
  wiring gate, a failing app with snapshots off, a rollback that fails itself: box
  leaves things where they are, records the failed release and says where the box is.
  The timer won't take the failed release again; a newer release clears that. A step
  that fails before the release moves only starts the apps it stopped.
- **Two kept.** After a step passes, each app keeps its two newest snapshots.

**Notices (decided; what is posted is proposed).** A box that updates by itself has
to be able to tell someone who isn't looking. box can post to one address after every
update step (what moved, from what to what), when a step stops or an app is rolled
back, and when an app stops being healthy.

- **The address is root's, in `notices.url` (decided).** One URL, on the host: a user's
  own hook arrives with `adduser` (planned), and values hold none in 0.5. `configure` asks
  for it on root's first run -- optional, masked, last -- and writes it into that one line
  of root's file. No address means no notices, and no error.
- **What is posted is JSON (decided).** One body per event:
  `{"event", "box", "seedbox", "from", "to", "apps", "gate", "error", "command",
  "text", "content"}`. The optional fields are left out when they don't apply. `text`
  and `content` carry the same one sentence, so Slack and Mattermost (text) and Discord
  (content) each show box's words rather than a rendering of the fields, and a script
  reads the fields. An example: `box.example.com: s5n 0.5.1 → 0.5.2 (sonarr 4.0.14 →
  4.0.15)`. The events are `updated`, `rolled-back`, `stopped`, `unhealthy`, `healthy`.
- **Health is read on every wake, and only a change is posted (decided).** The first
  reading on a box that stores none is recorded silently; after that an app whose
  readiness flips, in either direction, is one notice. A changed reason is not a
  change. An unhealthy notice names `box rollback <app>` when the app moved in the last
  step and box has that step's copy of it, and the logs otherwise. The logs are
  `box logs <app>`. A host reboot is not an app restarting: until the app is ready again
  its reason is `starting`, unless it has exited since the boot or is in a crash loop.
- **Posting never fails an update (decided).** One attempt, ten seconds. A receiver that
  is down is one warning naming the host box posted to -- never the path or the query,
  which is the token -- and the update that already happened stays a success.
- **The same conditions are the dashboard's (decided).** box records each one in
  `<release>-attention` for as long as it needs a person, and removes it when it posts
  the matching all-clear, so the page's banner and the webhook always agree. The record
  is box's own ConfigMap, never a chart object, and posting to no address still records.

**What `status` shows (decided).** A header, a summary, and a block per thing it read,
all from cheap reads -- no registry, no app API, no chart pull. Two header lines:

1. box's own version from `main.version`, the box's own name from the grant's
   `gateway.host`, and the installed release: `box 0.7.0 · tv.example.com · s5n 0.7.0`,
   or `s5n ? (cluster not reachable)` when the cluster can't be read, `s5n ? (revision
   1, failed)` when Helm's newest revision is not deployed, or `s5n ? (no release is
   deployed)`. Everything below still prints when the cluster isn't reachable;
2. the summary, two spaces in and its segments three spaces apart: the problem count
   (`● ok`, `● 1 problem`, `● 3 problems`, or `● unknown` when the cluster can't be
   read), then the guard, the last update, the last check another command kept out,
   the next check and what's held: `guard on`, `guard off`, `guard not set (box
   bootstrap sets it)`; `last update 0.6.7 → 0.7.0 Nov 30 03:12 ok`, `... failed
   (health)`, `... ok, radarr rolled back`, or `last update none`; `last check skipped
   Nov 30 03:12: box preset was running`, left out when no check was skipped; `timer
   off` (root's config), `timer not installed` (no unit on this host), `next check
   within 15m` (due or overdue), or `next check ~04:12`; and `held: box, release 0.7.1
   (failed), radarr (rolled back from 6.3), plex, jellyfin`, left out when nothing is
   held. Playback-held apps add their names to the held segment.

The blocks are lowercase headings and rows: a mark, a name, and its facts.

- **apps** lists every instance, ready ones included, with the image it runs in its own
  column: `qbittorrent 5.3.1-lt2.1 ready 12d`, an image that names only a digest as
  `@sha256:abcd1234`, and an age measured from when the pod's Ready condition became
  true. A pinned app says so at the end of its row, `pinned (follows 5.3-lt2.1)` for a
  tag or `pinned` when it has a digest, and a held one says `held: rolled back from 6.3`
  instead; the values and the holds status already reads are the only sources. A
  playback-held app adds `held: update waiting for 1 stream` for an image-only hold or
  `held: update waiting (pod changes beyond its image)` for a whole-release hold, with
  its deadline when it has one. `box status` reads `update.json` and never probes an
  app for playback.
  Restarts on a ready pod are information, not a problem: `ready 12d, 2 restarts`. A
  pod that is not ready says why on the row (`not ready: restarting (3×, last 4m
  ago)`, `not ready: no pod`, `not ready: ImagePullBackOff`) and names `box logs
  <instance>`, the same command a health notice gives.
  An app whose pod is being replaced says `starting`, and it isn't a problem. If the pod
  crashes, can't start or isn't ready after 35 minutes, it is `not ready` again.
  A host reboot is not an app restarting: until it is ready again the row says
  `not ready: starting`, unless the app has exited since the boot or is in a crash loop.
  FileBrowser's pod waits for the login before the app starts: `not ready: waiting for the
  login`. If the login has not answered after 3 minutes the app starts anyway, and while it
  is not ready its row gives the reason. A
  scaled-to-zero instance is `scaled to zero`. A box with no apps prints the heading
  and `none`.
- **seedbox** holds the rows that are not apps: the release when it failed, with the
  command that clears it, then wiring and storage:
  - **wiring** is the last run's receipt: `ok Nov 30 03:14, nothing to change`, `ok ...,
    3 writes`, `3 checks waiting for you · ran Nov 30 03:14` while a check still
    needs its answer, or, when it failed, the check it stopped at: `failed Nov 30 03:12,
    sonarr/downloadclient`.
  - **storage** is one line for both host paths: `data /srv/s5n/data 18.2 TiB of 24.0 TiB
    (76%) · config /srv/s5n/config 41.0 GiB of 100.0 GiB (41%)`, in binary units with one
    decimal. Both give what is used of each volume's size.
  - **root CA** appears only when the box's root is on a key bootstrap replaces:
    `! root CA  P-256 key · bootstrap will replace it`, with
    `sudo box bootstrap`. It is not a problem and does not change the exit code.
**A problem is five things (proposed).** A failed release, an instance that is not Ready (no pod counts, an app that is starting doesn't),
the last wiring run failed, a storage path at 90% used or more, the last update failed.
Nothing else is: restarts on a ready pod, the guard not set, a hold and a pin are shown
and are not problems.

**The exit code is the answer (decided).** 0 healthy, 1 when the screen lists a problem,
2 when nothing could be read -- the cluster was unreachable, or a file box needs is
unreadable or malformed -- and a usage error is 2 as well. The screen is the same
whatever the code.

A block whose read fails prints `? (<one clause>)` -- `? (no wiring receipt)`, `? (not
allowed to read it)` -- and the rest of the screen still prints. That is not a problem
by itself: a cluster that answered the release and then refused one list is still a
cluster.

All of the cluster is one read with ten seconds on it: the release, the workloads and
the receipt together. An API server that does not answer in time is the same answer as
one that refused, so `status` cannot hang, and statfs is the only read the budget does
not cover.

`box status` takes `--record`, `--grant`, `--values` and `--kubeconfig`. The rest of
"status and doctor" stays proposed.

### The platform layer (decided)

Envoy Gateway, MetalLB, cert-manager, the login and k0s follow the same path as the
images. Their pins ship in the chart:

1. Renovate opens a pull request when an upstream release lands for a pinned component,
   on the release branch and on `main`.
2. CI runs the e2e the pin's own diff needs on it: the platform scenarios and no app
   cell. On a release branch, a patch or minor bump merges itself as soon as
   it is green, and the push cuts a chart patch release like any image bump. A major waits
   for the maintainer, and so do a k0s minor (a Kubernetes minor: `box update` moves one
   per hop) and a 0.x pin's minor (MetalLB: semver lets a 0.x minor break); once the
   maintainer merges one, its push releases like any other bump. A k0s patch or
   respin merges on a green `e2e-k0s` run, which boots k0s on the runner and hops it.
3. `box update` takes the pins from each release it moves through and brings the
   components box manages to them before that release's seedbox moves, k0s first, with
   doctor (planned) run before and after. A component box doesn't manage (`external`, or a
   capability the probe found behind someone else's release) is never upgraded; it is
   probed, and a failed probe stops the hop: the release is shown, not taken, and box
   names the component and what has to change first ("s5n 0.5.0 needs Gateway API v1.3
   CRDs; this cluster serves v1.2"). A hop whose release pins what is already deployed
   changes nothing. A version that passes the probes but differs from the pin is a
   warning in status and doctor (planned): it works, but it's not what CI tested. Only a
   run that read this host's cluster record (`--record`, root's `/etc/s5n/cluster.yaml`)
   touches the platform: a user's `update` has namespaced credentials and no record, so
   it never moves the platform and ignores the pins, and a seedbox still on an older
   release runs on the newer platform until it moves.

Every version box installs lives in one file, `charts/s5n/platform.yaml`: k0s and each
platform component, with the chart or release it comes from. box reads it from the
release it pulled, the same way it reads `variants.yaml`, so bootstrap pulls a release
before it installs anything. The e2e scripts read the same file instead of carrying
their own copies, and Renovate watches it. That way the e2e always tests the versions a
release ships, one pull request moves one pin, and a cert-manager patch never needs a
new box. What box compiles in are the manifests it writes for those components, which
is why a pin that needs a manifest change raises `min-box` (see "How box versions
against the chart"). Versions that exist only for tests (the foreign Gateway scenario,
the local registry, Pebble) stay in the scripts, pinned by digest and watched by
Renovate too.

### The cluster itself (decided)

The cluster has the same modes as the platform components in `architecture.md`:

- **managed:** box upgrades k0s on the same timer, pinned and tested like everything
  else, with doctor (planned) run before and after. `box update` hops one Kubernetes
  minor at a time. A hop reads what runs and refuses one that does not match the node's
  kubelet, verifies the release's download against the chart's sum, writes a `k0s backup`
  under `/var/lib/s5n/k0s-backups`, root's 0700 (the last two are kept, and no archive is
  no hop), stops k0s, keeps the old binary as `k0s.previous`, starts the new one and waits
  for `/readyz`, the node at the new version and its address. The unit `k0s install` wrote
  names the binary's path and not its version, so a hop never rewrites it. A hop that does
  not come up puts the old binary back, restores the archive when it crossed a minor, and
  stops that hop before its chart moves: one row names the version it is back on and the
  log, and the timer posts a notice. A k0s restart does not restart the apps' containers;
  the e2e asserts that instead of assuming it. `box update --check` prints the hop it would
  make and changes nothing. A k0s box installed starts here.
- **external:** box never touches the cluster's lifecycle; it only checks it. A cluster
  migrate finds starts here.

`migrate` offers to take over a k0s it finds. Accepting switches it to managed;
declining keeps it external and shows the support warning once:

> This cluster is self-managed. s5n is tested end to end only on the latest k0s and
> Kubernetes releases, and only tested versions are supported.

After that, status and doctor (planned) warn when an external cluster drifts outside the
tested range. They don't refuse.

Workloads outside box's namespaces are the admin's business and aren't touched.

## Migrations (decided in principle, rules proposed)

Images change their config layout now and then. The rules keep migrations from turning
into swizzin's upgrade scripts:

- **Mounts are the chart's job.** The chart fixes the paths inside the container
  (`/config`, `/data`). If an image moves its config directory, one template line
  changes and nothing migrates.
- **Migrations only edit what's inside config files.** Each one is an init step tied to
  a chart version, forward-only and safe to run twice.
- **They touch only what they own.** User-owned files such as the qBittorrent tuning
  seeded at install get one key changed, never regenerated. A change that can't be made
  that way is a breaking release, not a migration.
- **Old migrations get deleted.** Each release declares the oldest release it can
  upgrade from, so migrations older than that can be removed.
- **Every migration is proven** by the upgrade e2e: previous release → current, data
  intact, wiring green. `hack/e2e-box.sh upgrade` is that path from what the registry
  actually publishes: every published chart mirrored into the run's own registry, the
  published 0.8.32 box binary installed with chart 0.8.32, state put in (a setting in an
  Arr, a torrent in qBittorrent, the login), this tree's chart published above every
  published version, and `box update` from this tree's box. It takes exactly the steps the
  releases' `upgrade-from` floors require, and after them the release is this tree's
  chart, every app is ready, the wiring receipt is ok, and the setting, the torrent and
  the login are all still there.

## The catalog and box (decided)

Every seedbox-oriented app belongs in the catalog, and contributors are expected to
add most of them. Adding an app shouldn't need a box release.

box names no app today; wiring runs in the s5n image, which the chart pins. What's
still missing is the setup questions. The chart should ship a **catalog manifest**,
one entry per app:

- name and one-line description;
- whether it takes multiple instances;
- how a person gets into it: behind the box's one login (`login: portal`, the default),
  or signed in by the app itself (`login: own`), which exempts it from the login;
- what it needs to run (`requires`): a list of sets, one app of each having to be
  enabled. Tautulli cannot be chosen without Plex, and Maintainerr is on a box with
  Plex or Jellyfin. `configure`, `apply` and the chart all read it, and all three
  refuse a selection that leaves one unmet;
- its setup questions: prompt, type, default, and the values key each answer goes to.

box reads the manifest from the chart release it's installing and builds its dialogs
from it. Because every answer maps to a values key, the manifest also documents the
unattended install. A new app ships as one chart PR, plus a wiring step in the image if
it needs connecting to the others. box changes only when an app needs a new *kind* of
question.

The manifest lives in the chart beside `variants.yaml` and is read the same way: values
can't override it. A question may only name a key the user owns. Grant keys (domain,
paths, the app list) are box's own questions, never a manifest's.

Some answers can't live in a file. The Plex claim token expires about four minutes
after it's issued, so a question can be **transient**: box asks it last, after the
confirm, passes it to this one apply and never writes it to either file.

`s5n.instances` in `charts/s5n/templates/_helpers.tpl` builds the workload list from the
keys under `apps:`, so a new app is a values entry plus its entry in
`values.schema.json`, never a template edit.

## Ownership and kubectl (decided)

Admins keep full kubectl, but seedbox namespaces are managed by box. Proposed: box
labels what it owns. If a managed object is edited by hand, status reports it as
"changed outside box, `box apply` will undo it", and the next apply does. Nothing is
locked, and box never pretends a hand edit stuck.

## The dashboard (proposed)

A box has a front page: a launcher for the apps it runs, served at `/` behind the
box's one login. The page is bento (`github.com/swizzin/bento`); the data it shows comes
from the read-only API under `/api/box/v1/`, and the same pod serves both.

The API is fast because there is next to nothing to do: every answer is memory the
process already holds, and the page is files in the image.

- `apps` writes the app list as bytes serialised once, when the config file was read,
  with its gzip copy and an ETag: a viewer that has the bytes asks with
  `If-None-Match` and gets `304`. The Service whose endpoints decide each status is the
  API's own and is not in the answer.
- `me` copies the two headers the login forwards into the name and, when the edge
  sends one, a display name, plus where sign-out goes. No `Remote-User` is a `401`:
  that request the login did not answer for.
- `status` is Server-Sent Events: the snapshot from memory at once, then one `change`
  per transition, a comment every 25 seconds so no proxy closes an idle stream, and a
  reconnect hint. v1 sends `up` and `down` only.

The API dials no app, and nothing in the release reaches an app's web port for it to
read. The kubelet already runs every app's readiness probe, so the API reads that
verdict from Kubernetes: one list of the EndpointSlices behind the release's Services,
then a watch from the version the list reached. An app is up while any endpoint behind
its Service is ready; it reads down only after ten seconds of not ready, so a restart
does not flash red, and up again at once. `since` is when that state began, and an app
with no slice yet is left out of the snapshot rather than read as down. A `410`, a
watch that ends, and a config that names other Services are each a fresh list; an
error waits a second before the next attempt, doubling to thirty, and a connection that
lasted a minute resets it. The projected ServiceAccount token is read again before every
request, because it rotates. A viewer subscribes to what the watcher reported and never
causes a request: a hundred of them are one list and one watch. A viewer too slow to
keep up is dropped, and its reconnect gets a fresh snapshot.

The stream also carries what needs a person. Every condition box posts to the notify
webhook is recorded in a ConfigMap of its own, `<release>-attention` in the box's
namespace, as one JSON list of the open notices, oldest first: `id`, `event`, the
webhook's sentence without the box's name, `since`, and the command that deals with it
when there is one. The ids are `stopped`, `host-guard`, `unhealthy:<app>` and
`rolled-back:<app>`, an instance under its own name (`unhealthy:radarr-4k`). Each
clears with its all-clear: a ready app, a step that passes, the guard on. A put-back app
clears when its update hold is gone: a release moved past the image, or `box rollback`
replaced the hold. The API
mounts the ConfigMap read-only and optional -- box creates it with the first condition,
and the kubelet projects it when it appears -- re-reads it every five seconds, and puts
it in the snapshot as `notices` (absent when nothing is open) and in one `notices`
event carrying the whole list whenever it changes. The banner is the page's; a box with
no webhook configured still shows it, because the record and the webhook are the same
conditions.

The config is one file the chart renders into a ConfigMap, mounted read-only:
`host`, `s5n`, the theme the page starts in, `logout` and, for each app, its id, its
catalog entry, the title it is listed under, its group, where it opens (a path, or its
own host name), the image tag the release deploys (absent when the pin is a digest
alone) and the Service its status comes from. The list is the enabled apps whose route
is published. The API re-reads the file every five seconds, so a chart that changed
only the list restarts nothing; a file that does not parse keeps the last one that did
and is one line in the log.

`contract/box-api-v1.schema.json` is the contract: s5n owns it, and bento generates its
types from it. The API's ServiceAccount has a Role that grants `get`, `list` and
`watch` on EndpointSlices and nothing else, and the pod alone mounts the token. Its
egress is the API server's own addresses on 443 and 6443 -- no DNS, because Kubernetes
names the server to it by address, and no app's port.

The page's built files are part of the s5n image: the Dockerfile copies them from the
bento release it pins, so a bento release ships with the next s5n release and a box runs
one pod for its dashboard. `s5n api` serves every path outside `/api/box/` from them,
with the caching a hashed build needs: a file under `/_app/immutable/` is cached for a
year because its name is its hash, and a missing one is a `404`; everything else is
re-checked on every load, the manifest with its own type; and a path the build has no
file for falls back to the shell the client router renders from. No directory is ever
listed, and no path reaches outside the page's directory.

The block is `dashboard:` in the chart's values: `enabled` and `api.resources`. Nothing
names the page's image, because it is not its own workload.

## status and doctor (proposed; doctor planned)

What `status` shows is decided above. What it leaves out is proposed, block by block,
each when the read behind it is cheap enough for a shell prompt: certificates and how
long they last, whether a newer release is out, what each app is doing (seeding,
queued, streaming, transfer rates), whether the values were edited since the last apply,
whether a backup exists, and whether the torrent port answers from outside. A box with
several seedboxes would be one line per seedbox when root runs it, and the user's own
when a user does.

Two things a mark would make clearer, and neither is in 0.7: a managed object edited
outside box (`box apply` undoes it), and a pin that the release has moved past.

`doctor` is why, from the slow probes: does DNS for the domain point here from outside,
can certificates issue, is the torrent port reachable from outside, is the cluster in
the tested range, is the disk healthy. On swizzin most support pain came from distro
upgrades and an installer that wouldn't start. s5n avoids most of the first; doctor
should be what the installer runs when it can't continue, so a failed start ends in a
reason instead of a stack trace.

## Open questions

- Who assigns the torrent port with multiple users (see Scopes).
- **A rollback across a repository change.** A hold puts an app back on the tag and
  digest it ran, under the repository the release pins. A release that moves an app to
  a different repository therefore can't be rolled back that way: the old digest isn't
  in the new repository. Proposed: when the release still blesses the old repository
  as a variant, the hold selects that variant; when it doesn't, the plan says before
  the step that the app can't be rolled back.
- **A user's route under an Arr's `/api` or `/ping`.** Those paths skip the login because
  the Arr checks its own key, but a user's own HTTPRoute under one of them (a longer
  prefix, pointing at another app) is the more specific route and is served without a
  login. The chart's own routes use these paths, so refusing them the way `/auth` is
  refused would break it.
