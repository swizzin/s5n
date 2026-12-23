# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- scenario: migrate ------------------------------------------------------
# `box migrate` end to end on a source box did not make: its configs, data and
# connections, and the box that adopts them. The source and the flow are docs/box.md
# "migrate"; what this scenario adds is the shape the assertions need.
#
# The volumes are host directories bind-mounted into the node at one absolute path, so
# box on the host and the pods see one tree -- the only way discovery's read, apply's
# staging copy and the renames are one filesystem. Plex's database only its own binary
# may write, so the migration rewrites it through a one-shot Job in the seedbox's
# namespace. kind's kindnet enforces egress NetworkPolicy a moment after a pod starts,
# so the rehearsal's proof and every app's gate wait for that moment. Not covered: a
# library Plex made through a plex.tv account (a server token needs a claim), and
# indexers, which need TVDB/TMDB.

# The source's images: the versions the migration code was written against
# (internal/migrate/arr names Sonarr 4.0.14.2938 and Radarr 5.20.1.9773;
# internal/migrate/qbit names qBittorrent 5.3.0). Old on purpose, so the box's images
# run their real database migrations, and digest-pinned with no renovate comment: a
# bump would quietly stop the e2e exercising an upgrade.
MIGRATE_QBITTORRENT_IMAGE=ghcr.io/home-operations/qbittorrent:5.3.0@sha256:5a858e61f94cf2712391db32ed03556576c700858f3e62c4c6fcde262443ebd8
MIGRATE_SONARR_IMAGE=ghcr.io/home-operations/sonarr:4.0.14.2938@sha256:5126f7ae94745a8e58e6963e1f67e905766c096832eff08b0678355ad0cdecee
MIGRATE_RADARR_IMAGE=ghcr.io/home-operations/radarr:5.20.1.9773@sha256:407eb673a46134648c991bb7727b1b788897a181eb9234376105dd763c2b8406
# Plex's source image is the chart's own pin: the runner has to run what the release runs.
MIGRATE_PLEX_IMAGE=""
# The source namespace: not a seedbox, so Pod Security privileged.
MIGRATE_LEGACY_NS=legacy
# qBittorrent's WebUI port, in the source and in the chart's own qBittorrent.
MIGRATE_QBIT_PORT=8080
# The peer port the source announces: 6881 is outside the NodePort range, so the
# install picks from the band; the keep scenario's is in the band, so it keeps it.
# Both scenarios assert which happened.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
MIGRATE_SOURCE_TORRENT_PORT=30077
# The source's Radarr, as box will name it, and its category as the chart names it --
# and the library directory the migration renames onto it, because the source kept
# that instance's films under `Movies`.
MIGRATE_RADARR_INSTANCE=radarr
MIGRATE_RADARR_CATEGORY=movies
# The 4K instances: a second instance each, in 4K/ and its subcategory.
MIGRATE_SONARR_4K_INSTANCE=sonarr-4k
MIGRATE_RADARR_4K_INSTANCE=radarr-4k
MIGRATE_ARRS="sonarr radarr sonarr-4k radarr-4k"
# The category each instance downloads into, before and after: only the library is renamed.
MIGRATE_DOWNLOAD_CATEGORIES="TV Movies 4K/TV 4K/Movies"

# release_port <instance>: the chart's port for the app; every instance of it shares that.
release_port() {
  case "${1%%-*}" in
    sonarr) echo 8989 ;;
    radarr) echo 7878 ;;
    lidarr) echo 8686 ;;
    *) echo "release_port: ${1} is not an Arr" >&2; return 1 ;;
  esac
}

# arr_facts <instance>: ARR_PORT (the port the source answers on), ARR_DOWNLOAD (the
# qBittorrent category its torrents are in), ARR_FOLDER (the source's library
# directory) and ARR_CATEGORY (the box category it is renamed onto).
arr_facts() {
  case "$1" in
    sonarr)    ARR_PORT=8989; ARR_DOWNLOAD=TV;        ARR_FOLDER=/library/TV;        ARR_CATEGORY=tv ;;
    radarr)    ARR_PORT=7878; ARR_DOWNLOAD=Movies;    ARR_FOLDER=/library/Movies;    ARR_CATEGORY=movies ;;
    lidarr)    ARR_PORT=8686; ARR_DOWNLOAD=lidarr;    ARR_FOLDER=/library/Music;    ARR_CATEGORY=music ;;
    sonarr-4k) ARR_PORT=8990; ARR_DOWNLOAD=4K/TV;     ARR_FOLDER=/library/4K/TV;     ARR_CATEGORY=tv-4k ;;
    radarr-4k) ARR_PORT=7879; ARR_DOWNLOAD=4K/Movies; ARR_FOLDER=/library/4K/Movies; ARR_CATEGORY=movies-4k ;;
    *) echo "arr_facts: unknown instance ${1}" >&2; return 1 ;;
  esac
}
# Plex's library database, inside the image's /config/Library/Application Support.
MIGRATE_PLEX_DB="/config/Library/Application Support/Plex Media Server/Plug-in Support/Databases/com.plexapp.plugins.library.db"
# The source qui's instance, deliberately not the name wiring writes, so it must be adopted.
MIGRATE_QUI_INSTANCE="home-qbit"
# The source's account, deliberately not box's (s5n): the migration's job is to make it box's.
MIGRATE_SOURCE_ACCOUNT="source-login"
# The one app whose version this fixture varies: a config a v7.3.0 wrote is
# config-version 27 with no `privacy:` block (PBH removes it in migration 22, writes
# it back in 41), and the release's v9.5.4 has to start on it. No renovate comment: a
# bump would stop exercising that.
MIGRATE_PBH_IMAGE=ghostchu/peerbanhelper:v7.3.0@sha256:53b3daccaa9e1dfb929540a4ad5026963a054b8af51099fa84860a8a1989e58b
# The name a v7 config keys each downloader by; migration 32 re-keys it to a UUID and
# keeps the old key as `name:`. Deliberately not the name wiring's downloader has, so
# only the endpoint the migration pointed at box's qBittorrent still ties them.
MIGRATE_PBH_DOWNLOADER="source-qbit"
# The chart's own autobrr and qui, for the same reason: the account name varies, not the version.
MIGRATE_AUTOBRR_IMAGE=""
MIGRATE_QUI_IMAGE=""
# The chart's Tautulli: its config.ini, written by the app with every key lower case.
MIGRATE_TAUTULLI_IMAGE=""
# Tautulli's URL root in the source, as a path-routing proxy gives it: no leading
# slash in the file (the app normalises it, webstart.py:216). The chart serves the
# same prefix and seals its own http_root (internal/ttlconf, values.yaml's
# rewritePath), so the migration writes the chart's spelling.
MIGRATE_TAUTULLI_ROOT=tautulli
# Tautulli's own WebUI port, before and after.
MIGRATE_TAUTULLI_PORT=8181
# The token a claimed server keeps in its Preferences.xml -- the one thing on a
# source host that says which account every Plex app should use. Synthetic, and
# never signed in with: an unclaimed server answers any token.
MIGRATE_PLEX_TOKEN="token-0000000000000000-synthetic"
# A second filesystem for one torrent saved outside the data root: /dev/shm is a
# tmpfs on the host and in every kind node. The host directory is what box on the
# host reads; the node's directory is what the source and migrated pods mount.
MIGRATE_SECOND_MOUNT=movies
MIGRATE_TORRENT_NAME=s5n-e2e-sample.bin

# The image box runs in as root: the static binary on an empty base, from the one already built.
BOX_ROOT_IMAGE=s5n-e2e-box-root

# box_root <node> <box arguments...>: box as root, in a container, with $WORK at its
# own path and --network host for the local registry and the kind API. It is the one
# thing an unprivileged user cannot do, and migrate apply is where it matters: a
# rewriter's atomic rename makes the file root's, and only root's box can hand it to
# the seedbox's user. The cost is one docker build and one container start per apply.
box_root() { # box_root <node> <box arguments...>
  local node=$1
  shift
  # The image is empty: /tmp is a tmpfs for Helm's private home and chart tarballs;
  # HOME and DOCKER_CONFIG because Helm reads $DOCKER_CONFIG/config.json when its
  # registry client is built; the host's CA bundle (as the file the path resolves
  # to, since some hosts symlink it into a directory the container lacks); and the
  # host's passwd database, which the home guard reads and the scratch image lacks.
  local bundle="" candidate
  for candidate in /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/cert.pem; do
    if [ -e "$candidate" ]; then bundle=$(readlink -f "$candidate"); break; fi
  done
  [ -n "$bundle" ] || { echo "box_root: this host has no CA bundle to give box"; return 1; }
  # TMPDIR is a tmpfs sized by the calling scenario, so a run that kept a snapshot
  # there fails instead of passing on a small fixture. The run log goes where every
  # other box run's goes: a container's own /var/log/box would take the transcript
  # with it on exit, and the screen's folded lines are read back from there.
  local log_args=()
  [ -z "${BOX_LOG_DIR:-}" ] || log_args=(-e "BOX_LOG_DIR=${BOX_LOG_DIR}")
  # A scenario whose plan names a host directory outside $WORK mounts it here too,
  # at the same path: box's container must see every tree the plan names.
  local extra_mount=()
  [ -z "${BOX_ROOT_EXTRA_MOUNT:-}" ] || extra_mount=(-v "${BOX_ROOT_EXTRA_MOUNT}:${BOX_ROOT_EXTRA_MOUNT}")
  # A fixture host root mounts its directories at their real paths inside this
  # container, so a live-mount chooser sees /home as its own filesystem. The
  # fixture's own passwd database replaces the host's, and a scenario with a
  # cluster of its own gives box its kubeconfig through the environment: a
  # swizzin cutover refuses --kubeconfig as a source flag, while its install
  # still needs the target cluster.
  local fixture_mounts=()
  local spec
  for spec in ${BOX_ROOT_MOUNTS[@]+"${BOX_ROOT_MOUNTS[@]}"}; do
    fixture_mounts+=(-v "$spec")
  done
  local passwd=/etc/passwd
  [ -z "${BOX_ROOT_PASSWD:-}" ] || passwd=$BOX_ROOT_PASSWD
  local kube_env=()
  [ -z "${BOX_ROOT_KUBECONFIG:-}" ] || kube_env=(-e "KUBECONFIG=${BOX_ROOT_KUBECONFIG}")
  # A cutover records this host's machine-id beside the tree it leaves here, and a
  # run only copies that tree on the host that names itself the same: the container
  # is not another machine, so it reads the host's identity.
  local id_args=()
  for candidate in /etc/machine-id /var/lib/dbus/machine-id; do
    [ -f "$candidate" ] && id_args=(-v "${candidate}:${candidate}:ro") && break
  done
  docker run --rm -u 0 --network host -w "$WORK" \
    -v "${WORK}:${WORK}" ${extra_mount[@]+"${extra_mount[@]}"} \
    ${fixture_mounts[@]+"${fixture_mounts[@]}"} --tmpfs /tmp:rw,size=1g \
    --tmpfs /tmp/box-tmp:rw,size="${BOX_ROOT_TMPFS:-1g}" \
    -v "${bundle}:/etc/ssl/certs/ca-certificates.crt:ro" \
    -v "${passwd}:/etc/passwd:ro" \
    ${id_args[@]+"${id_args[@]}"} \
    ${log_args[@]+"${log_args[@]}"} \
    ${kube_env[@]+"${kube_env[@]}"} \
    -e HOME=/tmp -e DOCKER_CONFIG=/tmp/.docker -e TMPDIR=/tmp/box-tmp \
    "$BOX_ROOT_IMAGE" /box "$@"
}

# box_root_image: the image box runs in as root, built from this run's box. The
# migrate scenarios build it for their own applies; a scenario that only writes
# the guard builds it here.
box_root_image() {
  docker image inspect "$BOX_ROOT_IMAGE" >/dev/null 2>&1 && return 0
  local dir="$WORK/boxroot"
  mkdir -p "$dir" || return 1
  cp "$WORK/box" "$dir/box" || return 1
  printf 'FROM scratch\nCOPY box /box\n' >"$dir/Dockerfile"
  docker build -q -t "$BOX_ROOT_IMAGE" "$dir" >/dev/null
}

# box_node_run <uid> <net-admin: 0|1> <node> <box arguments...>: box in the node's
# own network and pid namespaces, so a real guard write lands on the cluster's
# "host" and TrustedUIDs reads the node's process table. box_root runs in this
# host's namespaces instead: a real write there would filter the machine running
# the e2e, which is why every other call passes --host-guard-plan-only.
box_node_run() { # box_node_run <uid> <net-admin: 0|1> <node> <box arguments...>
  local uid=$1 net_admin=$2 node=$3
  shift 3
  # The netns is the only thing between box and this machine: it may only be the
  # node of the scenario that asked, and only while that node is up.
  [ "$node" = "${CLUSTER}-control-plane" ] ||
    { echo "box_node_run: ${node} is not this scenario's node (${CLUSTER}-control-plane)"; return 1; }
  [ "$(docker inspect -f '{{.State.Running}}' "$node" 2>/dev/null || true)" = true ] ||
    { echo "box_node_run: ${node} is not running"; return 1; }
  box_root_image || { echo "box_node_run: could not build the image box runs in as root"; return 1; }
  # As box_root: the host's CA bundle, the one tmpfs for Helm, and the log dir.
  local bundle="" candidate
  for candidate in /etc/ssl/certs/ca-certificates.crt /etc/pki/tls/certs/ca-bundle.crt /etc/ssl/cert.pem; do
    if [ -e "$candidate" ]; then bundle=$(readlink -f "$candidate"); break; fi
  done
  [ -n "$bundle" ] || { echo "box_node_run: this host has no CA bundle to give box"; return 1; }
  local log_args=()
  [ -z "${BOX_LOG_DIR:-}" ] || log_args=(-e "BOX_LOG_DIR=${BOX_LOG_DIR}")
  local caps=()
  [ "$net_admin" = 1 ] && caps=(--cap-add NET_ADMIN)
  # $WORK is this run's user's, 0700: a probe as another uid needs none of it, and
  # docker cannot even enter it as that uid.
  local work_args=(-w /tmp)
  [ "$uid" = 0 ] && work_args=(-w "$WORK" -v "${WORK}:${WORK}")
  local code=0
  docker run --rm -u "$uid" --network "container:${node}" --pid "container:${node}" \
    ${caps[@]+"${caps[@]}"} \
    ${work_args[@]+"${work_args[@]}"} \
    --tmpfs /tmp:rw,size=1g --tmpfs /tmp/box-tmp:rw,size="${BOX_ROOT_TMPFS:-1g}" \
    -v "${bundle}:/etc/ssl/certs/ca-certificates.crt:ro" \
    ${log_args[@]+"${log_args[@]}"} \
    -e HOME=/tmp -e DOCKER_CONFIG=/tmp/.docker -e TMPDIR=/tmp/box-tmp \
    "$BOX_ROOT_IMAGE" /box "$@" || code=$?
  # box as root wrote inside $WORK: hand every file back to this run's user, or the
  # scenario's next write is another user's file.
  docker run --rm -u 0 --network none -v "${WORK}:${WORK}" --entrypoint /bin/chown \
    "$REGISTRY_IMAGE" -R "$(id -u):$(id -g)" "$WORK" >/dev/null ||
    { echo "box_node_run: could not hand ${WORK} back to $(id -u):$(id -g)"; return 1; }
  return "$code"
}

# box_node_root is box as root in the node's namespaces with NET_ADMIN: the one
# way to write the guard for real without filtering this machine.
box_node_root() { box_node_run 0 1 "$@"; }
# box_node_root_nocap is the same without CAP_NET_ADMIN: a container's root.
# shellcheck disable=SC2317,SC2329 # node_bootstrap runs what it is handed as its third argument
box_node_root_nocap() { box_node_run 0 0 "$@"; }
# box_node_nobody is the uid the guard keeps out, inside the same namespaces.
box_node_nobody() { box_node_run 65534 0 "$@"; }

# node_chart_serving: this run's chart and release page where a box inside the
# node reaches them. box speaks plain HTTP only to a loopback registry
# (internal/release/oci.go, plainHTTPFor), so the registry runs in the node's own
# namespace on 127.0.0.1 and this host's helm pushes into it from a container that
# shares it. The chart's page is plain HTTP anywhere, so it stays on this host.
node_chart_serving() {
  local gateway node="${CLUSTER}-control-plane" i
  # The kind network may be dual-stack: take its IPv4 gateway, which the node and
  # this host both route.
  gateway=$(docker network inspect kind -f '{{range .IPAM.Config}}{{.Gateway}} {{end}}' |
    tr ' ' '\n' | grep -v ':' | head -1) || true
  [ -n "$gateway" ] || { echo "the kind network reports no IPv4 gateway address"; return 1; }
  NODE_REGISTRY=s5n-e2e-registry-node-${SCENARIO}-${E2E_ID}
  docker rm -fv "$NODE_REGISTRY" >/dev/null 2>&1 || true
  docker run -d --rm --name "$NODE_REGISTRY" --network "container:${node}" "$REGISTRY_IMAGE" >/dev/null ||
    { echo "could not start the registry inside the node"; return 1; }
  for i in $(seq 1 50); do
    [ "$(docker inspect -f '{{.State.Running}}' "$NODE_REGISTRY" 2>/dev/null || true)" = true ] && break
    [ "$i" = 50 ] &&
      { docker logs "$NODE_REGISTRY" 2>&1 | tail -5; echo "the registry inside the node is not running"; return 1; }
    sleep 0.2
  done
  # This host's helm, in the node's namespace: 127.0.0.1 there is the registry.
  # The tarball is mounted by a fixed path, since its own may have no parent in
  # the image, and the push is the readiness test (the image has no shell tool to
  # ask with).
  local pushed=0
  for i in $(seq 1 60); do
    # shellcheck disable=SC2154 # set by hack/e2e-box.sh before this file runs
    if docker run --rm --network "container:${node}" -e HOME=/tmp \
      -v "$(readlink -f "$(command -v helm)"):/helm:ro" -v "${chart_tgz}:/chart.tgz:ro" \
      --entrypoint /helm "$REGISTRY_IMAGE" push /chart.tgz "oci://127.0.0.1:5000/charts" --plain-http \
      >"$WORK/node-push.err" 2>&1; then
      pushed=1
      break
    fi
    sleep 0.5
  done
  [ "$pushed" = 1 ] ||
    { cat "$WORK/node-push.err"; docker logs "$NODE_REGISTRY" 2>&1 | tail -5; echo "could not push the chart into the node's registry"; return 1; }
  NODE_RELEASES_PORT=$(python3 -c 'import socket
s = socket.socket(); s.bind(("0.0.0.0", 0)); print(s.getsockname()[1]); s.close()')
  python3 -m http.server "$NODE_RELEASES_PORT" --bind "$gateway" --directory "$RELEASES" >"$WORK/node-releases.log" 2>&1 &
  NODE_RELEASES_PID=$!
  for i in $(seq 1 50); do
    curl -fsS -o /dev/null "http://${gateway}:${NODE_RELEASES_PORT}/" 2>/dev/null && break
    [ "$i" = 50 ] && { echo "the release page the node reaches never answered"; return 1; }
    sleep 0.1
  done
  NODE_CHART_REPO="oci://127.0.0.1:5000/charts/s5n"
  NODE_CHART_RELEASES="http://${gateway}:${NODE_RELEASES_PORT}"
}

# node_bootstrap <node> <runner> <transcript>: the scenario's bootstrap arguments
# minus the plan-only switch, pointed at the chart serving a box in the node reaches.
node_bootstrap() { # node_bootstrap <node> <runner> <transcript>
  local node=$1 runner=$2 transcript=$3 arg
  box_bootstrap_args --chart-repo "$NODE_CHART_REPO" --chart-releases "$NODE_CHART_RELEASES"
  local args=()
  for arg in "${BOX_ARGS[@]}"; do
    [ "$arg" = "--host-guard-plan-only" ] || args+=("$arg")
  done
  "$runner" "$node" bootstrap --yes "${args[@]}" >"$transcript" 2>&1
}

# box_node_stop: the two servers node_chart_serving started, gone.
box_node_stop() {
  if [ -n "${NODE_REGISTRY:-}" ]; then docker rm -fv "$NODE_REGISTRY" >/dev/null 2>&1 || true; fi
  if [ -n "${NODE_RELEASES_PID:-}" ]; then kill "$NODE_RELEASES_PID" >/dev/null 2>&1 || true; fi
  NODE_REGISTRY=""
  NODE_RELEASES_PID=""
}


# a directory of this scenario's own, empty again afterwards. box-no-tmp is that
# directory without a write bit: a run that refuses before it reads a chart must
# still work, because nothing it does belongs in a temporary directory.
box_migrate() {
  TMPDIR="$BOX_TMP" "$WORK/box" "$@"
}

# node_root <node> <shell command>: one command as root inside the node, the only
# user that can read a tree owned by the seedbox's user, and the only one that can
# chown it. migrate_seed_script: an executable script in a source's config dir.
MIGRATE_SCRIPT=scripts/on-complete.sh
migrate_seed_script() {
  mkdir -p "$1/${MIGRATE_SCRIPT%/*}"
  printf '#!/bin/sh\necho s5n e2e: an operator script\n' >"$1/${MIGRATE_SCRIPT}"
  chmod 0755 "$1/${MIGRATE_SCRIPT}"
}

# migrate_check_script <config dir>: the script came across with its mode.
migrate_check_script() {
  local script="$1/${MIGRATE_SCRIPT}" mode
  mode=$(stat -c '%a' "$script" 2>/dev/null || echo none)
  if [ "$mode" != 755 ]; then
    echo "${script} is mode ${mode}, want the source's 755: a script in a config directory has to stay one"
    return 1
  fi
  echo "  ${script#"$1"/}: carried with its execute bit (${mode})"
}

node_root() { # node_root <node> <command>
  docker exec "${1}-control-plane" bash -c "$2"
}

# config_read <node> <path>: one file under a config root, read as the node's root (0600 in places).
config_read() { # config_read <node> <path>
  node_root "$1" "cat '$2'"
}

# box_files_back <node> <config root>: hand back what root's box wrote outside the
# seedbox's tree, which a run without --keep deletes. The config tree is deliberately
# not in the list: whose it is, is what the assertion before this one is about.
box_files_back() { # box_files_back <node> <config root>
  node_root "$1" "chown $(id -u):$(id -g) '$WORK'/*.yaml '$WORK'/box.yaml 2>/dev/null || true
    chown -R $(id -u):$(id -g) '$WORK'/logs 2>/dev/null || true
    chown -R $(id -u):$(id -g) '$2/.box' 2>/dev/null || true"
}

# rows_of <file>: a report's or a screen's rows joined back up, one row per line.
# Rows wrap at 80 columns with the continuation hung deeper: a heading is flush left,
# a row starts two columns in, and a continuation deeper still.
rows_of() { # rows_of <file>
  awk '
    /^  [^ ]/ { if (row != "") print row; row = $0; next }
    /^ +[^ ]/ { sub(/^ +/, " "); row = row $0; next }
    { if (row != "") print row; row = "" }
    END { if (row != "") print row }
  ' "$1"
}

# migrate_assert_ownership <node> <config root> <puid> <pgid>: every path under the
# config root but box's own .box belongs to the seedbox's user, because a rewriter's
# atomic rename makes the file root's. An app that cannot read it crash-loops, or
# (Seerr) starts on defaults and writes them over the migrated settings.
migrate_assert_ownership() { # migrate_assert_ownership <node> <root> <puid> <pgid>
  local node=$1 root=$2 uid=$3 gid=$4 bad
  bad=$(node_root "$node" "find '$root' -mindepth 1 -not -path '$root/.box*' \( ! -uid $uid -o ! -gid $gid \) -print") || {
    echo "could not read the owner of every path under ${root}"; return 1; }
  if [ -n "$bad" ]; then
    echo "these paths under ${root} are not ${uid}:${gid}, the seedbox's user:"
    printf '%s\n' "$bad" | head -20 | sed 's/^/    /'
    return 1
  fi
  echo "  every path under ${root} but box's own .box belongs to ${uid}:${gid}"
}

# migrate_assert_ready <context> <app>...: every app pod of a migrated seedbox is
# Ready, which a pod handed root-owned config cannot be. Plex is left out, as it is
# from the migration's own readiness assertion: its first start rebuilds a library.
migrate_assert_ready() { # migrate_assert_ready <context> <app>...
  local ctx=$1 list
  shift
  list=$(printf '%s,' "$@")
  kubectl --context "$ctx" -n "$NS" wait --for=condition=Ready \
    pod -l "app.kubernetes.io/instance=s5n,s5n.io/app in (${list%,})" --timeout=600s || return 1
  echo "  every app pod ($*) is Ready"
}

# migrate_forward <namespace> <target> <port>: port_forward for another namespace.
# A tunnel is the only way to ask either side anything: the ingress policy admits the
# Gateway and the wiring Job alone, and kubelet's connection is not a pod's.
migrate_forward() { # migrate_forward <namespace> <svc/name|pod/name> <port>
  local ns=$1 target=$2 port=$3 i log
  log="$WORK/pf-$(printf '%s' "${ns}-${target}" | tr '/' '-').log"
  MIGRATE_PF_PORT=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  # kubectl port-forward exits on the first connection the pod refuses, and an app still
  # settling behind a Ready pod refuses some: a tunnel opened once dies mid-seed and every
  # retry after it meets a closed local port. So the tunnel is a loop that opens it again
  # until migrate_forward_stop, which the TERM trap turns into stopping the kubectl too.
  (
    trap 'kill "$pf" 2>/dev/null; exit 0' TERM
    while :; do
      $K -n "$ns" port-forward "$target" "${MIGRATE_PF_PORT}:${port}" >>"$log" 2>&1 &
      pf=$!
      wait "$pf" || true
      sleep 1
    done
  ) &
  MIGRATE_PF_PID=$!
  for i in $(seq 1 60); do
    if curl -sS -o /dev/null --max-time 2 "http://127.0.0.1:${MIGRATE_PF_PORT}/" 2>/dev/null; then
      return 0
    fi
    sleep 1
  done
  echo "port-forward to ${ns}/${target}:${port} never answered"
  sed 's/^/    /' "$log" 2>/dev/null || true
  migrate_forward_stop
  return 1
}

migrate_forward_stop() {
  kill "$MIGRATE_PF_PID" 2>/dev/null || true
  wait "$MIGRATE_PF_PID" 2>/dev/null || true
}

# migrate_source_manifests <file> <src> <uid> <gid> [with-accounts]: the source install
# this script did not install -- one Deployment and Service per app, on the host
# directories the plan will name, running as the uid and gid the box will. with-accounts
# adds autobrr, qui, pbh and tautulli, the four whose first start box's own init
# containers write into; the keep scenario runs without them.
migrate_source_manifests() { # migrate_source_manifests <file> <src> <uid> <gid> [with-accounts]
  local file=$1 src=$2 uid=$3 gid=$4 more=${5:-}
  local second_mount="" second_volume=""
  if [ -n "${MIGRATE_SECOND_DIR:-}" ]; then
    second_mount="            - name: second
              mountPath: /second"
    second_volume="        - name: second
          hostPath:
            path: ${MIGRATE_SECOND_DIR}
            type: Directory"
  fi
  cat >"$file" <<EOF
# The source install: what box finds, not what box makes, thrown away with the cluster.
apiVersion: v1
kind: Namespace
metadata:
  name: ${MIGRATE_LEGACY_NS}
  labels:
    # An install box has never seen. Nothing here is held to a seedbox's rules.
    pod-security.kubernetes.io/enforce: privileged
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: qbittorrent
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: qbittorrent
  template:
    metadata:
      labels:
        app: qbittorrent
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: qbittorrent
          image: ${MIGRATE_QBITTORRENT_IMAGE}
          env:
            - name: TZ
              value: UTC
          ports:
            - name: http
              containerPort: ${MIGRATE_QBIT_PORT}
          # Ready means listening, so the seeding never meets an app that has not opened its port.
          readinessProbe:
            tcpSocket:
              port: http
            periodSeconds: 2
            failureThreshold: 150
          volumeMounts:
            - name: config
              mountPath: /config
            - name: downloads
              mountPath: /downloads
${second_mount}
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/qbittorrent
            type: Directory
        - name: downloads
          hostPath:
            path: ${src}/var/data/Downloads
            type: Directory
${second_volume}
---
apiVersion: v1
kind: Service
metadata:
  name: qbittorrent
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: qbittorrent
  ports:
    - name: http
      port: ${MIGRATE_QBIT_PORT}
      targetPort: ${MIGRATE_QBIT_PORT}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: sonarr
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: sonarr
  template:
    metadata:
      labels:
        app: sonarr
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: sonarr
          image: ${MIGRATE_SONARR_IMAGE}
          env:
            - name: TZ
              value: UTC
          ports:
            - name: http
              containerPort: 8989
          # Ready means listening, so the seeding never meets an app that has not opened its port.
          readinessProbe:
            tcpSocket:
              port: http
            periodSeconds: 2
            failureThreshold: 150
          volumeMounts:
            - name: config
              mountPath: /config
            - name: library
              mountPath: /library
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/sonarr
            type: Directory
        - name: library
          hostPath:
            path: ${src}/var/data/library
            type: Directory
---
apiVersion: v1
kind: Service
metadata:
  name: sonarr
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: sonarr
  ports:
    - name: http
      port: 8989
      targetPort: 8989
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${MIGRATE_RADARR_INSTANCE}
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: ${MIGRATE_RADARR_INSTANCE}
  template:
    metadata:
      labels:
        app: ${MIGRATE_RADARR_INSTANCE}
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: radarr
          image: ${MIGRATE_RADARR_IMAGE}
          env:
            - name: TZ
              value: UTC
          ports:
            - name: http
              containerPort: 7878
          # Ready means listening, so the seeding never meets an app that has not opened its port.
          readinessProbe:
            tcpSocket:
              port: http
            periodSeconds: 2
            failureThreshold: 150
          volumeMounts:
            - name: config
              mountPath: /config
            - name: library
              mountPath: /library
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/${MIGRATE_RADARR_INSTANCE}
            type: Directory
        - name: library
          hostPath:
            path: ${src}/var/data/library
            type: Directory
---
apiVersion: v1
kind: Service
metadata:
  name: ${MIGRATE_RADARR_INSTANCE}
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: ${MIGRATE_RADARR_INSTANCE}
  ports:
    - name: http
      port: 7878
      targetPort: 7878
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${MIGRATE_SONARR_4K_INSTANCE}
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: ${MIGRATE_SONARR_4K_INSTANCE}
  template:
    metadata:
      labels:
        app: ${MIGRATE_SONARR_4K_INSTANCE}
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: sonarr
          image: ${MIGRATE_SONARR_IMAGE}
          env:
            - name: TZ
              value: UTC
            # The second instance listens on a port of its own: two Arrs of one
            # app in one namespace are two pods, and the migration reads each
            # one's port from the environment it was given.
            - name: SONARR__SERVER__PORT
              value: "8990"
          ports:
            - name: http
              containerPort: 8990
          readinessProbe:
            tcpSocket:
              port: http
            periodSeconds: 2
            failureThreshold: 150
          volumeMounts:
            - name: config
              mountPath: /config
            - name: library
              mountPath: /library
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/${MIGRATE_SONARR_4K_INSTANCE}
            type: Directory
        - name: library
          hostPath:
            path: ${src}/var/data/library
            type: Directory
---
apiVersion: v1
kind: Service
metadata:
  name: ${MIGRATE_SONARR_4K_INSTANCE}
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: ${MIGRATE_SONARR_4K_INSTANCE}
  ports:
    - name: http
      port: 8990
      targetPort: 8990
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${MIGRATE_RADARR_4K_INSTANCE}
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: ${MIGRATE_RADARR_4K_INSTANCE}
  template:
    metadata:
      labels:
        app: ${MIGRATE_RADARR_4K_INSTANCE}
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: radarr
          image: ${MIGRATE_RADARR_IMAGE}
          env:
            - name: TZ
              value: UTC
            - name: RADARR__SERVER__PORT
              value: "7879"
          ports:
            - name: http
              containerPort: 7879
          readinessProbe:
            tcpSocket:
              port: http
            periodSeconds: 2
            failureThreshold: 150
          volumeMounts:
            - name: config
              mountPath: /config
            - name: library
              mountPath: /library
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/${MIGRATE_RADARR_4K_INSTANCE}
            type: Directory
        - name: library
          hostPath:
            path: ${src}/var/data/library
            type: Directory
---
apiVersion: v1
kind: Service
metadata:
  name: ${MIGRATE_RADARR_4K_INSTANCE}
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: ${MIGRATE_RADARR_4K_INSTANCE}
  ports:
    - name: http
      port: 7879
      targetPort: 7879
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: plex
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  # Plex has to run once, which is the one thing this fixture cannot fake: an
  # empty config makes it build its own library database, and Plex refuses a
  # database it did not write ("no such table: schema_migrations"). It starts
  # unclaimed -- no plex.tv account is involved -- and stops with the others
  # before the script seeds the rows the migration rewrites.
  replicas: 1
  selector:
    matchLabels:
      app: plex
  template:
    metadata:
      labels:
        app: plex
    spec:
      # Longer than the others': Plex closes its database on SIGTERM, and the migration reads it.
      terminationGracePeriodSeconds: 30
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: plex
          image: ${MIGRATE_PLEX_IMAGE}
          env:
            - name: TZ
              value: UTC
          ports:
            - name: http
              containerPort: 32400
          # /identity answers without a server token. It is what says this start
          # finished building the database the migration is about: a database
          # Plex cannot open kills it before it listens at all.
          readinessProbe:
            httpGet:
              path: /identity
              port: http
            periodSeconds: 2
            failureThreshold: 150
          volumeMounts:
            - name: config
              mountPath: /config
            - name: data
              mountPath: /data
            - name: transcode
              mountPath: /transcode
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/plex
            type: Directory
        # The data root itself, which is how a real install mounts it: the
        # migration's path rules come from this mount, so the library database's
        # /data/library paths are the source's own.
        - name: data
          hostPath:
            path: ${src}/var/data
            type: Directory
        - name: transcode
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: plex
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: plex
  ports:
    - name: http
      port: 32400
      targetPort: 32400
EOF
  [ "$more" = with-accounts ] || return 0
  # The four apps box's own init containers write into, each with its state under
  # /config and no readiness probe: the script asks the app's own CLI and files.
  # Tautulli's init writes its API key into the config.ini the app wrote.
  cat >>"$file" <<EOF
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: autobrr
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: autobrr
  template:
    metadata:
      labels:
        app: autobrr
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: autobrr
          image: ${MIGRATE_AUTOBRR_IMAGE}
          env:
            - name: TZ
              value: UTC
          ports:
            - name: http
              containerPort: 7474
          volumeMounts:
            - name: config
              mountPath: /config
            - name: tmp
              mountPath: /tmp
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/autobrr
            type: Directory
        - name: tmp
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: autobrr
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: autobrr
  ports:
    - name: http
      port: 7474
      targetPort: 7474
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: qui
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: qui
  template:
    metadata:
      labels:
        app: qui
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: qui
          image: ${MIGRATE_QUI_IMAGE}
          env:
            - name: TZ
              value: UTC
          ports:
            - name: http
              containerPort: 7476
          volumeMounts:
            - name: config
              mountPath: /config
            - name: tmp
              mountPath: /tmp
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/qui
            type: Directory
        - name: tmp
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: qui
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: qui
  ports:
    - name: http
      port: 7476
      targetPort: 7476
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: pbh
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: pbh
  template:
    metadata:
      labels:
        app: pbh
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: pbh
          image: ${MIGRATE_PBH_IMAGE}
          env:
            - name: TZ
              value: UTC
            # The same switch the chart gives it: the app's state root is a Java
            # system property, and its image's entrypoint is a plain java
            # command that forwards nothing but JAVA_TOOL_OPTIONS.
            - name: JAVA_TOOL_OPTIONS
              value: -Dpbh.datadir=/config
          ports:
            - name: http
              containerPort: 9898
          # Its own template, on the 512Mi the chart gives it: the image's JVM
          # takes 85% of whatever memory limit it finds, and without one that is
          # the whole node.
          resources:
            limits:
              memory: 512Mi
          volumeMounts:
            - name: config
              mountPath: /config
            - name: tmp
              mountPath: /tmp
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/pbh
            type: Directory
        - name: tmp
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: pbh
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: pbh
  ports:
    - name: http
      port: 9898
      targetPort: 9898
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: tautulli
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: tautulli
  template:
    metadata:
      labels:
        app: tautulli
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${uid}
        runAsGroup: ${gid}
        fsGroup: ${gid}
      containers:
        - name: tautulli
          image: ${MIGRATE_TAUTULLI_IMAGE}
          env:
            - name: TZ
              value: UTC
          ports:
            - name: http
              containerPort: ${MIGRATE_TAUTULLI_PORT}
          # No readiness probe, like the three above: its URL root moves during
          # the fixture (migrate_source_tautulli sets it, and the app then
          # serves everything under it), so a probe on one path would be wrong
          # for half the run. The script asks the app's own API at the root it
          # is configured with, which is what says the app and its file agree.
          volumeMounts:
            - name: config
              mountPath: /config
            - name: tmp
              mountPath: /tmp
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/tautulli
            type: Directory
        - name: tmp
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: tautulli
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: tautulli
  ports:
    - name: http
      port: ${MIGRATE_TAUTULLI_PORT}
      targetPort: ${MIGRATE_TAUTULLI_PORT}
EOF
}

# migrate_legacy_conf <file> <password> [peer port]: qBittorrent's settings before its
# first start, when the image generates nothing. Only the WebUI section is written --
# a login the Arrs can use from their pods -- and the app writes every path after
# that through its own API, as a migrated config has it. The peer port is 6881 unless
# the caller names a band port, which proves the install keeping the source's number.
migrate_legacy_conf() { # migrate_legacy_conf <file> <password> [peer port]
  local file=$1 password=$2 torrent_port=${3:-6881} hash
  hash=$(MIGRATE_PASSWORD="$password" python3 - <<'PY'
# qBittorrent 5's WebUI password: PBKDF2-HMAC-SHA512(password, salt 16 B, 100 000
# iterations, 64 B), Qt QByteArray (internal/qbtconf/conf.go).
import base64, hashlib, os
salt = os.urandom(16)
key = hashlib.pbkdf2_hmac("sha512", os.environ["MIGRATE_PASSWORD"].encode(), salt, 100000, 64)
print(base64.b64encode(salt).decode() + ":" + base64.b64encode(key).decode())
PY
  ) || return 1
  mkdir -p "$(dirname "$file")"
  cat >"$file" <<EOF
[BitTorrent]
Session\\Port=${torrent_port}

[LegalNotice]
Accepted=true

[WebUI]
Address=*
Port=${MIGRATE_QBIT_PORT}
ServerDomains=*
HostHeaderValidation=false
LocalHostAuth=false
# The private ranges, the way a seedbox behind a proxy whitelists its own LAN:
# the source's Arrs call this WebUI from their pods, and the release's own
# qBittorrent admits the same ranges (internal/qbtconf seals them), which is
# what lets a migrated download client carry no credential at all.
AuthSubnetWhitelistEnabled=true
AuthSubnetWhitelist=10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16
CSRFProtection=false
Username=admin
Password_PBKDF2="@ByteArray(${hash})"
EOF
}

# migrate_source_qbittorrent <password file>: its state through its own API: paths under
# /downloads, and the categories the Arrs use.
migrate_source_qbittorrent() { # migrate_source_qbittorrent <password file>
  local pwfile=$1 base jar code i category
  migrate_forward "$MIGRATE_LEGACY_NS" svc/qbittorrent "$MIGRATE_QBIT_PORT" || return 1
  base="http://127.0.0.1:${MIGRATE_PF_PORT}"
  jar="$WORK/source/qbittorrent.jar"
  : >"$jar"
  code=""
  for i in $(seq 1 90); do
    code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 -c "$jar" \
      --data-urlencode "username=admin" --data-urlencode "password@${pwfile}" \
      "$base/api/v2/auth/login" 2>/dev/null || true)
    # Any 2xx is a sign-in: qBittorrent 5 answers 204 with no body.
    case "$code" in 2??) break ;; esac
    sleep 2
  done
  case "$code" in
    2??) ;;
    *)
      echo "the source qBittorrent answered ${code:-nothing} to its own login"
      migrate_forward_stop
      return 1
      ;;
  esac
  curl -sS -o /dev/null -b "$jar" --max-time 15 \
    --data-urlencode 'json={"save_path": "/downloads", "temp_path": "/downloads"}' \
    "$base/api/v2/app/setPreferences" || true
  # A category with no save path downloads into the client's save path plus its name,
  # and a migrated box must leave that alone.
  for category in $MIGRATE_DOWNLOAD_CATEGORIES; do
    curl -sS -o /dev/null -b "$jar" --max-time 15 \
      --data "category=${category}" --data-urlencode "savePath=" \
      "$base/api/v2/torrents/createCategory" || true
  done
  curl -sS -b "$jar" --max-time 15 "$base/api/v2/app/preferences" >"$WORK/source/qbittorrent-preferences.json" 2>/dev/null || true
  curl -sS -b "$jar" --max-time 15 "$base/api/v2/torrents/categories" >"$WORK/source/qbittorrent-categories.json" 2>/dev/null || true
  migrate_forward_stop
  # shellcheck disable=SC2086 # the categories are a list, one argument each
  python3 - "$WORK/source/qbittorrent-preferences.json" "$WORK/source/qbittorrent-categories.json" \
    $MIGRATE_DOWNLOAD_CATEGORIES <<'PY'
import json, sys
prefs = json.load(open(sys.argv[1]))
cats = json.load(open(sys.argv[2]))
if prefs.get("save_path") != "/downloads" or prefs.get("temp_path") != "/downloads":
    sys.exit(f"the source qBittorrent saves under {prefs.get('save_path')!r}/{prefs.get('temp_path')!r}, want /downloads")
for name in sys.argv[3:]:
    if name not in cats:
        sys.exit(f"the source qBittorrent has no category {name}: {sorted(cats)}")
    if (cats.get(name) or {}).get("savePath"):
        sys.exit(f"the source qBittorrent category {name} saves under {(cats[name] or {}).get('savePath')!r}, want none of its own")
print(f"  source qBittorrent: saves under /downloads, categories {', '.join(sys.argv[3:])} with no save path of their own")
PY
}

# migrate_source_torrent <password file>: one torrent in the source, so the rehearsal
# has something that has to start stopped. Added through the source's API from a
# synthetic single-file torrent, then the client is restarted so qBittorrent writes
# its resume data on shutdown.
migrate_source_torrent() { # migrate_source_torrent <password file>
  local pwfile=$1 base jar code i state
  local name=s5n-e2e-sample.bin savepath=/downloads/Movies
  printf 's5n e2e: a synthetic payload for the one torrent\n' >"$WORK/source/$name"
  python3 hack/make-torrent.py --file "$WORK/source/$name" --name "$name" \
    --announce http://tracker.example.invalid/announce \
    --out "$WORK/source/s5n-e2e-sample.torrent" --meta "$WORK/source/s5n-e2e-sample.json" \
    >/dev/null || { echo "could not build the source's test torrent"; return 1; }
  if [ -n "${MIGRATE_SECOND_DIR:-}" ]; then
    savepath="/second/Movies"
    mkdir -p "$MIGRATE_SECOND_DIR/Movies"
    cp "$WORK/source/$name" "$MIGRATE_SECOND_DIR/Movies/$name"
    chmod -R a+rX "$MIGRATE_SECOND_DIR"
    node_root "$CLUSTER" "mkdir -p '$MIGRATE_SECOND_DIR/Movies' && cp '$WORK/source/$name' '$MIGRATE_SECOND_DIR/Movies/$name' && chown -R '$(id -u):$(id -g)' '$MIGRATE_SECOND_DIR' && chmod -R a+rX '$MIGRATE_SECOND_DIR'" || {
      echo "could not seed the second-filesystem torrent in the node"; return 1; }
  else
    mkdir -p "$WORK/hostfs/legacy/var/data/Downloads/Movies"
    cp "$WORK/source/$name" "$WORK/hostfs/legacy/var/data/Downloads/Movies/$name"
  fi

  migrate_forward "$MIGRATE_LEGACY_NS" svc/qbittorrent "$MIGRATE_QBIT_PORT" || return 1
  # The port is chosen inside migrate_forward, so the base is built after it.
  base="http://127.0.0.1:${MIGRATE_PF_PORT}"
  jar="$WORK/source/qbittorrent.jar"
  code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$jar" --max-time 30 \
    -F "torrents=@$WORK/source/s5n-e2e-sample.torrent" \
    -F "savepath=${savepath}" -F "category=Movies" -F "paused=false" -F "stopped=false" \
    "$base/api/v2/torrents/add" 2>/dev/null || true)
  migrate_forward_stop
  case "$code" in
    2??) ;;
    *) echo "the source qBittorrent answered ${code:-nothing} when the test torrent was added"; return 1 ;;
  esac

  # The snapshot is of the config directory, so only a restart makes the torrent part of it.
  $K -n "$MIGRATE_LEGACY_NS" rollout restart deployment/qbittorrent >/dev/null || return 1
  $K -n "$MIGRATE_LEGACY_NS" rollout status deployment/qbittorrent --timeout=180s >/dev/null || return 1

  # The restart dropped the API session.
  migrate_forward "$MIGRATE_LEGACY_NS" svc/qbittorrent "$MIGRATE_QBIT_PORT" || return 1
  base="http://127.0.0.1:${MIGRATE_PF_PORT}"
  code=""
  for i in $(seq 1 60); do
    code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 -c "$jar" \
      --data-urlencode "username=admin" --data-urlencode "password@${pwfile}" \
      "$base/api/v2/auth/login" 2>/dev/null || true)
    case "$code" in 2??) break ;; esac
    sleep 2
  done
  case "$code" in
    2??) ;;
    *) echo "the source qBittorrent answered ${code:-nothing} to its own login after the restart"; migrate_forward_stop; return 1 ;;
  esac
  for i in $(seq 1 30); do
    curl -sS -b "$jar" --max-time 15 "$base/api/v2/torrents/info" \
      >"$WORK/source/qbittorrent-torrents.json" 2>/dev/null || true
    state=$(MIGRATE_NAME="$name" python3 - "$WORK/source/qbittorrent-torrents.json" <<'PY' || true
import json, os, sys
try:
    torrents = json.load(open(sys.argv[1]))
except Exception:
    raise SystemExit(1)
mine = [t for t in torrents if t.get("name") == os.environ["MIGRATE_NAME"]]
if len(mine) != 1:
    raise SystemExit(1)
print(mine[0].get("state", ""))
PY
)
    case "$state" in
      "" | stopped* | paused*) sleep 2 ;;
      *) migrate_forward_stop; echo "  the source has one torrent, ${name}: ${state}"
         # The snapshot copies a live SQLite store: let the client finish writing.
         sleep 5
         return 0 ;;
    esac
  done
  migrate_forward_stop
  echo "the source never showed its test torrent running (state ${state:-unknown})"
  return 1
}

# migrate_source_arr <app> <port> <category> <folder> <config xml> <key file> <password
# file>: one source Arr's state through its own API -- a root folder on the source's
# mount and a qBittorrent client pointing at the source's Service. Its API key and the
# client's id are kept, because adopting both is what the migration promises. A save
# runs the client's own /test, so the client carries a real credential; ?forceSave=true
# is the UI's "Save Anyway", so this pinned version's warnings cannot block the fixture.
# An empty password file seeds the root folder alone, which is a cell's Arr: its
# download client is the groups lane's.
migrate_source_arr() { # migrate_source_arr <app> <port> <category> <folder> <config> <key out> <pw file>
  local app=$1 port=$2 category=$3 folder=$4 config=$5 keyout=$6 pwfile=${7:-} out key id
  migrate_forward "$MIGRATE_LEGACY_NS" "svc/${app}" "$port" || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$category" "$folder" \
    "qbittorrent.${MIGRATE_LEGACY_NS}" "$MIGRATE_QBIT_PORT" "$config" "$pwfile" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, category, folder, qbit_host, qbit_port, config, pwfile = sys.argv[1:8]

def config_key(path):
    try:
        with open(path) as fh:
            raw = fh.read()
    except FileNotFoundError:
        return ""
    if "<ApiKey>" not in raw:
        return ""
    return raw.split("<ApiKey>", 1)[1].split("</ApiKey>", 1)[0].strip()

key = ""
for _ in range(180):
    key = config_key(config)
    if key:
        break
    time.sleep(1)
if not key:
    sys.exit(f"{config} holds no <ApiKey>: the app never wrote its config")
password = ""
if pwfile:
    with open(pwfile) as fh:
        password = fh.read().strip()

def api(path, body=None, method="GET"):
    headers = {"Content-Type": "application/json", "X-Api-Key": key}
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=30) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        detail = err.read().decode("utf-8", "replace")[:600]
        sys.exit(f"{method} {path} answered {err.code}: {detail}")
    return json.loads(raw) if raw.strip() else None

for _ in range(180):
    try:
        api("/api/v3/system/status")
        break
    except (urllib.error.URLError, urllib.error.HTTPError, ConnectionError, TimeoutError):
        time.sleep(2)
else:
    sys.exit("the app's API never answered")

if not [f for f in api("/api/v3/rootfolder") if f.get("path") == folder]:
    api("/api/v3/rootfolder", {"path": folder}, "POST")
if not pwfile:
    # No source download client: one Arr's root folder is all a cell's seed reads.
    print(key)
    raise SystemExit(0)

schema = api("/api/v3/downloadclient/schema")
impl = next((e for e in schema if (e.get("implementation") or "").lower() == "qbittorrent"), None)
if impl is None:
    sys.exit("the app's download client schema has no qBittorrent")
fields, category_field = [], ""
for field in impl.get("fields") or []:
    item = {"name": field["name"], "value": field.get("value")}
    name = field["name"].lower()
    if name == "host":
        item["value"] = qbit_host
    elif name == "port":
        item["value"] = int(qbit_port)
    elif name == "usessl":
        item["value"] = False
    elif name == "urlbase":
        item["value"] = ""
    elif name == "username" or name == "password":
        # No credential, as the release's own qBittorrent is used: it admits the
        # private ranges without a login, so a source that matches it adopts as it is.
        item["value"] = ""
    elif name in ("tvcategory", "moviecategory"):
        item["value"] = category
        category_field = field["name"]
    fields.append(item)
if not category_field:
    sys.exit("the app's qBittorrent settings have no category field")
body = {k: impl.get(k) for k in ("implementation", "implementationName", "configContract", "protocol", "priority", "enable")}
body["enable"] = True
# Deliberately not box's name: the operator's own name is why the Job adopts by endpoint.
body.update({"name": "qBT", "fields": fields, "tags": []})
created = api("/api/v3/downloadclient?forceSave=true", body, "POST")
if not created or not created.get("id"):
    sys.exit(f"the app did not return the download client it created: {created!r}")
print(f"{key} {created['id']}")
PY
  ) || { migrate_forward_stop; return 1; }
  migrate_forward_stop
  read -r key id <<<"$out"
  printf '%s\n' "$key" >"$keyout"
  if [ -n "${id:-}" ]; then
    printf '%s\n' "$id" >"$WORK/source/${app}.client-id"
  fi
}

# migrate_source_account <app> <name> <password file>: the one account the source's
# app keeps, made by its own CLI inside its pod. autobrr and qui allow exactly one,
# and this name is deliberately not box's -- the migration has to make it box's.
migrate_source_account() { # migrate_source_account <app> <name> <password-file>
  local app=$1 name=$2 pwfile=$3 out="" i
  for i in $(seq 1 90); do
    case "$app" in
      autobrr)
        out=$(printf '%s\n' "$(cat "$pwfile")" | $K -n "$MIGRATE_LEGACY_NS" exec -i deployment/autobrr -- \
          /usr/local/bin/autobrrctl --config /config create-user "$name" 2>&1) &&
          { echo "  ${app}: the source's own CLI made the account ${name}"; return 0; }
        ;;
      qui)
        out=$(printf '%s\n' "$(cat "$pwfile")" | $K -n "$MIGRATE_LEGACY_NS" exec -i deployment/qui -- \
          /usr/local/bin/qui create-user --config-dir /config --username "$name" 2>&1) &&
          { echo "  ${app}: the source's own CLI made the account ${name}"; return 0; }
        ;;
      *) echo "migrate_source_account: ${app} has no account to make"; return 1 ;;
    esac
    sleep 2
  done
  echo "could not make the source ${app}'s account: ${out:-no output}"
  return 1
}

# migrate_source_qui_instance <name> <host>: the source qui's qBittorrent instance,
# made through its API. Its id goes to $WORK/source/qui-instance-id, so the run after
# the migration can prove this exact row was adopted.
migrate_source_qui_instance() { # migrate_source_qui_instance <name> <host>
  local name=$1 host=$2 password code cookie body id
  password=$(cat "$WORK/source/source-account-password") || return 1
  migrate_forward "$MIGRATE_LEGACY_NS" svc/qui 7476 || return 1
  : >"$WORK/source-qui-headers"
  code=$(curl -sS -o "$WORK/source-qui-login.json" -D "$WORK/source-qui-headers" -w '%{http_code}' \
    -X POST -H 'Content-Type: application/json' \
    --data "$(python3 -c 'import json,sys; print(json.dumps({"username": sys.argv[1], "password": sys.argv[2]}))' \
      "$MIGRATE_SOURCE_ACCOUNT" "$password")" \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/api/auth/login" 2>/dev/null || true)
  cookie=$(sed -n 's/^[Ss]et-[Cc]ookie: *\([^;]*\);.*/\1/p' "$WORK/source-qui-headers" | head -1 || true)
  if [ "$code" != 200 ] || [ -z "$cookie" ]; then
    echo "the source qui refused ${MIGRATE_SOURCE_ACCOUNT} (${code:-no answer})"
    migrate_forward_stop
    return 1
  fi
  body=$(python3 -c 'import json,sys
print(json.dumps({"name": sys.argv[1], "host": sys.argv[2], "username": "", "password": "",
                  "hasLocalFilesystemAccess": True}))' "$name" "$host")
  code=$(curl -sS -o "$WORK/source-qui-instance.json" -w '%{http_code}' \
    -X POST -H "Cookie: ${cookie}" -H 'X-Requested-With: XMLHttpRequest' \
    -H 'Content-Type: application/json' --data "$body" \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/api/instances/" 2>/dev/null || true)
  migrate_forward_stop
  id=$(python3 -c 'import json,sys
print(json.load(open(sys.argv[1])).get("id", ""))' "$WORK/source-qui-instance.json" 2>/dev/null || true)
  if [ "$code" != 201 ] || [ -z "$id" ]; then
    echo "the source qui did not accept the instance ${name} (${code:-no answer})"
    head -c 300 "$WORK/source-qui-instance.json" 2>/dev/null || true
    return 1
  fi
  printf '%s\n' "$id" >"$WORK/source/qui-instance-id"
  echo "  qui: one qBittorrent instance, ${name} -> ${host} (id ${id})"
}

# migrate_source_qui_arr_instances <instance>...: one row per Arr, at the source's own
# addresses, under names of the operator's own. qui's UNIQUE(type, base_url) refuses
# a create at an address it already has, so the Job has to adopt these rows -- and the
# names are what proves it did not rename them.
migrate_source_qui_arr_instances() { # migrate_source_qui_arr_instances <instance>...
  local args=() instance name kind out
  for instance in "$@"; do
    arr_facts "$instance" || return 1
    case "$instance" in
      sonarr)    name=Sonarr;    kind=sonarr ;;
      radarr)    name=Radarr;    kind=radarr ;;
      sonarr-4k) name=Sonarr4k;  kind=sonarr ;;
      radarr-4k) name=Radarr4k;  kind=radarr ;;
      *) echo "migrate_source_qui_arr_instances: ${instance} is not an Arr"; return 1 ;;
    esac
    args+=("${instance}|${name}|${kind}|http://${instance}:${ARR_PORT}")
  done
  migrate_forward "$MIGRATE_LEGACY_NS" svc/qui 7476 || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$MIGRATE_SOURCE_ACCOUNT" \
    "$WORK/source/source-account-password" "$WORK/source" "${args[@]}" <<'PY'
import http.cookiejar, json, os, sys, urllib.error, urllib.request

base, user, pwfile, work = sys.argv[1:5]
specs = sys.argv[5:]

with open(pwfile) as fh:
    password = fh.read().strip()

opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def send(path, body):
    request = urllib.request.Request(
        base + path, data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json", "X-Requested-With": "XMLHttpRequest"},
        method="POST")
    try:
        with opener.open(request, timeout=30) as resp:
            raw = resp.read()
            status = resp.status
    except urllib.error.HTTPError as err:
        sys.exit(f"POST {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:300]}")
    return status, (json.loads(raw) if raw.strip() else None)

status, _ = send("/api/auth/login", {"username": user, "password": password})
if status not in (200, 204):
    sys.exit(f"the source qui refused {user} ({status})")

for spec in specs:
    instance, name, kind, url = spec.split("|", 3)
    status, row = send("/api/arr/instances", {
        "type": kind, "name": name, "base_url": url, "api_key": "%s-source-key" % kind,
        "enabled": True, "priority": 0, "timeout_seconds": 15})
    if status != 201 or not (row or {}).get("id"):
        sys.exit(f"the source qui did not accept the {kind} instance {name} ({status})")
    with open(os.path.join(work, "qui-arr-%s.id" % instance), "w") as fh:
        fh.write(str(row["id"]) + "\n")
    with open(os.path.join(work, "qui-arr-%s.name" % instance), "w") as fh:
        fh.write(name + "\n")
    print("  qui: one %s instance, %s -> %s (id %s)" % (kind, name, url, row["id"]))
PY
  ) || { echo "$out"; migrate_forward_stop; return 1; }
  migrate_forward_stop
  printf '%s\n' "$out"
}

# migrate_source_autobrr_clients <instance>...: the source autobrr's own clients, named
# by the operator ("qbit", "Sonarr4k"). A Job that names its own after the instance
# and finds an existing row by nothing else makes a second client per 4K Arr; each id
# is kept so the assertion can prove which rows were adopted.
migrate_source_autobrr_clients() { # migrate_source_autobrr_clients <instance>...
  local args=() instance name kind out
  for instance in "$@"; do
    arr_facts "$instance" || return 1
    case "$instance" in
      sonarr)    name=Sonarr;    kind=SONARR ;;
      radarr)    name=Radarr;    kind=RADARR ;;
      sonarr-4k) name=Sonarr4k;  kind=SONARR ;;
      radarr-4k) name=Radarr4k;  kind=RADARR ;;
    esac
    args+=("${instance}|${name}|${kind}|http://${instance}:${ARR_PORT}|0|$WORK/source/${instance}.key")
  done
  # A bare host with the port beside it, which is how autobrr stores one.
  args+=("qbittorrent|qbit|QBITTORRENT|qbittorrent|${MIGRATE_QBIT_PORT}|")
  migrate_forward "$MIGRATE_LEGACY_NS" svc/autobrr 7474 || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$MIGRATE_SOURCE_ACCOUNT" \
    "$WORK/source/source-account-password" "${args[@]}" <<'PY'
import http.cookiejar, json, sys, urllib.error, urllib.request

base, user, pwfile = sys.argv[1:4]
specs = sys.argv[4:]

with open(pwfile) as fh:
    password = fh.read().strip()

opener = urllib.request.build_opener(
    urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

def send(path, body):
    request = urllib.request.Request(
        base + path, data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json"}, method="POST")
    try:
        with opener.open(request, timeout=30) as resp:
            raw = resp.read()
            status = resp.status
    except urllib.error.HTTPError as err:
        sys.exit(f"POST {path} answered {err.code}: "
                 f"{err.read().decode('utf-8', 'replace')[:300]}")
    return status, (json.loads(raw) if raw.strip() else None)

status, _ = send("/api/auth/login", {"username": user, "password": password})
if status not in (200, 204):
    sys.exit(f"the source autobrr refused {user} ({status})")

for spec in specs:
    instance, name, kind, host, port, keyfile = spec.split("|")
    settings = {"rules": {"enabled": False}}
    if keyfile:
        with open(keyfile) as fh:
            settings["apikey"] = fh.read().strip()
    _, created = send("/api/downloaders", {
        "name": name, "type": kind, "enabled": True, "host": host,
        "port": int(port), "username": "", "password": "", "settings": settings,
    })
    if not created or created.get("id") is None:
        sys.exit(f"the source autobrr returned no id for {name}: {created!r}")
    print(f"{instance}={created['id']}")
PY
  ) || { migrate_forward_stop; return 1; }
  migrate_forward_stop
  while IFS='=' read -r instance id; do
    [ -n "$instance" ] || continue
    printf '%s\n' "$id" >"$WORK/source/autobrr-${instance}.client-id"
    echo "  autobrr: ${instance} client id ${id}"
  done <<<"$out"
}

# migrate_source_pbh_config <src>: the source's PeerBanHelper writes its own config on
# a first start, and that is what a migration carries. This is a v7.3.0: config-version
# 27, older than the migration that writes the privacy block back (41), so the file has
# none -- and the migration only means anything if the fixture really is that shape.
# Its one downloader is a `client:` section keyed by name (the v7 template has none).
migrate_source_pbh_config() { # migrate_source_pbh_config <src>
  local file="$1/var/data/pbh/config/config.yml" i password
  for i in $(seq 1 150); do
    [ -f "$file" ] && break
    sleep 2
  done
  [ -f "$file" ] || { echo "the source PeerBanHelper wrote no config.yml"; return 1; }
  grep -qx 'config-version: 27' "$file" ||
    { echo "the source PeerBanHelper wrote '$(sed -n '1p' "$file")', want config-version: 27"; return 1; }
  if grep -q '^privacy:' "$file"; then
    echo "the source PeerBanHelper's config has a privacy block, and the v7 config this fixture runs has none"
    return 1
  fi
  if grep -q '^client:' "$file"; then
    echo "the source PeerBanHelper's config already has a client block, and the v7 template writes none"
    return 1
  fi
  password=$(cat "$WORK/source/qbittorrent-password") ||
    { echo "could not read the source qBittorrent's password"; return 1; }
  # The app wrote this file, so it is the seedbox user's; the one key added here is
  # written through the node's root, and the migration then reads the app's own shape.
  [ -w "$file" ] || node_root "$CLUSTER" "chmod a+rw '$file'" || return 1
  cat >>"$file" <<EOF

client:
  ${MIGRATE_PBH_DOWNLOADER}:
    type: qbittorrent
    name: ${MIGRATE_PBH_DOWNLOADER}
    endpoint: http://qbittorrent:${MIGRATE_QBIT_PORT}
    username: admin
    password: "${password}"
EOF
  grep -qx "  ${MIGRATE_PBH_DOWNLOADER}:" "$file" ||
    { echo "the source PeerBanHelper's config has no ${MIGRATE_PBH_DOWNLOADER} downloader after writing one"; return 1; }
  echo "  pbh: the source's config.yml is config-version 27 with no privacy block and a downloader keyed ${MIGRATE_PBH_DOWNLOADER}, as a v7 wrote it"
}

# migrate_source_tautulli <src> <key out>: the source's Tautulli writes its own
# config.ini and that file is all a migration reads of it -- every key lower case,
# as the app stores them (plexpy/config.py:473, `ini_key = name.lower()`). The
# fixture is a seedbox behind a path-routing proxy: a URL root and pms_url entered
# by hand. Settings are changed the way the app's own page leaves them, and what is
# asserted is the app answering under the root, not the file.
migrate_source_tautulli() { # migrate_source_tautulli <src> <key out>
  local file="$1/var/data/tautulli/config.ini" keyfile=$2
  local key i code rootcode api setting
  for i in $(seq 1 150); do
    [ -s "$file" ] && break
    sleep 2
  done
  [ -s "$file" ] || { echo "the source Tautulli wrote no config.ini"; return 1; }
  # A key with a capital in it would be one Tautulli never reads (ConfigObj keys are
  # case-sensitive), so the migration would count a setting that never was one.
  if grep -q '[A-Z]' < <(sed -n 's/^\([^ ]*\) = .*/\1/p' "$file"); then
    echo "the source Tautulli's config.ini has keys with capitals in them, and the app writes and reads lower-case ones only:"
    sed -n 's/^\([^ ]*\) = .*/\1/p' "$file" | grep '[A-Z]' | head -3 | sed 's/^/    /'
    return 1
  fi
  for setting in http_root http_host http_port pms_ip pms_port pms_ssl pms_url; do
    grep -qE "^${setting} = " "$file" ||
      { echo "the source Tautulli's config.ini has no ${setting}"; return 1; }
  done
  key=$(sed -n 's/^api_key = *//p' "$file" | head -1) || true
  [ -n "${key:-}" ] || { echo "the source Tautulli's config.ini holds no api_key"; return 1; }
  printf '%s' "$key" >"$keyfile"
  chmod 600 "$keyfile"
  # The key is read again on every try: a first start can write config.ini before
  # the app settles on the key it serves, and an early read is answered 401.
  code=""
  for i in $(seq 1 60); do
    key=$(sed -n 's/^api_key = *//p' "$file" | head -1) || true
    if [ -n "${key:-}" ] && migrate_forward "$MIGRATE_LEGACY_NS" svc/tautulli "$MIGRATE_TAUTULLI_PORT"; then
      code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 \
        "http://127.0.0.1:${MIGRATE_PF_PORT}/api/v2?apikey=${key}&cmd=status" 2>/dev/null || true)
      migrate_forward_stop
      case "$code" in 2??) break ;; esac
    fi
    sleep 2
  done
  case "$code" in
    2??) printf '%s' "$key" >"$keyfile" ;;
    *) echo "the source Tautulli answered ${code:-nothing} to its own API key at the root"; return 1 ;;
  esac
  # Tautulli writes config.ini back out of memory on shutdown (plexpy/__init__.py:2940),
  # so a setting is changed with the app stopped -- also the only state a final
  # snapshot may be taken in. The pod goes, the file is edited in its spelling, the
  # app starts again on it.
  $K -n "$MIGRATE_LEGACY_NS" scale deployment/tautulli --replicas=0 >"$WORK/tautulli-scale.txt" 2>&1 || {
    echo "could not stop the source Tautulli to write its own settings:"
    sed 's/^/    /' "$WORK/tautulli-scale.txt"
    return 1
  }
  $K -n "$MIGRATE_LEGACY_NS" wait --for=delete pod -l app=tautulli --timeout=180s >/dev/null 2>&1 || true
  # The file is the seedbox user's; this script changes it through the node's root.
  [ -w "$file" ] || node_root "$CLUSTER" "chmod a+rw '$file'" || return 1
  # What a person behind a proxy does: http_root without a leading slash as the app
  # stores it, pms_url a whole URL entered by hand.
  MIGRATE_TAUTULLI_ROOT="$MIGRATE_TAUTULLI_ROOT" python3 - "$file" <<'PY' || return 1
import os, re, sys
path = sys.argv[1]
with open(path, encoding="utf-8") as fp:
    raw = fp.read()
values = {
    "http_root": os.environ["MIGRATE_TAUTULLI_ROOT"],
    "pms_ip": "plex",
    "pms_port": "32400",
    "pms_ssl": "1",
    "pms_url": "https://plex:32400",
}
for name, value in values.items():
    pattern = re.compile(r"(?m)^" + name + r"[ \t]*=.*$")
    if not pattern.search(raw):
        sys.exit(f"the source Tautulli's config.ini has no {name}")
    raw = pattern.sub(lambda _m, n=name, v=value: f"{n} = {v}", raw, count=1)
with open(path, "w", encoding="utf-8") as fp:
    fp.write(raw)
PY
  $K -n "$MIGRATE_LEGACY_NS" scale deployment/tautulli --replicas=1 >"$WORK/tautulli-scale.txt" 2>&1 || {
    echo "could not start the source Tautulli on the file it wrote:"
    sed 's/^/    /' "$WORK/tautulli-scale.txt"
    return 1
  }
  code=""
  rootcode=""
  for i in $(seq 1 90); do
    if migrate_forward "$MIGRATE_LEGACY_NS" svc/tautulli "$MIGRATE_TAUTULLI_PORT"; then
      # The tunnel's port was chosen a moment ago, so it is read here.
      api="http://127.0.0.1:${MIGRATE_PF_PORT}"
      code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 \
        "${api}/${MIGRATE_TAUTULLI_ROOT}/api/v2?apikey=${key}&cmd=status" 2>/dev/null || true)
      rootcode=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 \
        "${api}/api/v2?apikey=${key}&cmd=status" 2>/dev/null || true)
      migrate_forward_stop
      case "$code" in 2??) break ;; esac
    fi
    sleep 2
  done
  case "$code" in
    2??) ;;
    *)
      echo "the source Tautulli did not come back at /${MIGRATE_TAUTULLI_ROOT}/api/v2 (answered ${code:-nothing}, /api/v2 answered ${rootcode:-nothing}, and $(sed -n '/^http_root/p' "$file" | head -1) is what its file says): the URL root is not one the app serves"
      return 1
      ;;
  esac
  case "$rootcode" in
    2??)
      echo "the source Tautulli still answers /api/v2 at the root: the fixture's URL root did not take, so nothing is being migrated"
      return 1
      ;;
  esac
  echo "  tautulli: config.ini written by the app (lower case), serving /${MIGRATE_TAUTULLI_ROOT}/api/v2 and no longer /api/v2"
}

# migrate_check_arr <app> <port> <category> <client id> <key file>: the root folder
# under box's library and exactly one qBittorrent client, the source's by id.
migrate_check_arr() { # migrate_check_arr <app> <port> <category> <download category> <client id> <key file>
  local app=$1 port=$2 category=$3 download=$4 client=$5 keyfile=$6 rc
  migrate_forward "$NS" "svc/${app}" "$port" || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/${app}" "$(cat "$keyfile")" \
    "$category" "$download" "$client" "$app" <<'PY'
import json, sys, urllib.request

base, key, category, download, want_id, app = sys.argv[1:7]

def api(path):
    request = urllib.request.Request(base + path, headers={"X-Api-Key": key})
    with urllib.request.urlopen(request, timeout=30) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

folders = [f.get("path") for f in api("/api/v3/rootfolder")]
want_root = "/data/media/" + category
if folders != [want_root]:
    sys.exit(f"{app}'s root folders are {folders}, want [{want_root}]")

want_path = want_root + "/" + app + ".mkv"
if not folders:
    sys.exit(f"{app} lists no root folder")
clients = api("/api/v3/downloadclient")
if len(clients) != 1:
    sys.exit(f"{app} has {len(clients)} download clients ({[c.get('name') for c in clients]}), want exactly the one it was migrated with")
client = clients[0]
if int(client.get("id") or 0) != int(want_id):
    sys.exit(f"{app}'s download client is id {client.get('id')}, and the source's was {want_id}: wiring created a second one instead of adopting the one the migration rewrote")
if client.get("name") != "qBT":
    sys.exit(f"{app}'s download client is named {client.get('name')!r}, want the operator's own qBT: the name is theirs and is never rewritten")
fields = {f["name"]: f.get("value") for f in client.get("fields") or []}
if fields.get("host") != "qbittorrent":
    sys.exit(f"{app}'s download client points at {fields.get('host')!r}, want the release's qbittorrent Service")
if str(fields.get("port")) != "8080":
    sys.exit(f"{app}'s download client points at port {fields.get('port')!r}, want 8080")
if (fields.get("tvCategory") or fields.get("movieCategory")) != download:
    sys.exit(f"{app}'s download client downloads into {fields!r}, want the category its torrents are in ({download!r}), not the library's ({category!r})")
if fields.get("useSsl") not in (False, None):
    sys.exit(f"{app}'s download client still asks for TLS: {fields.get('useSsl')!r}")
print(f"  {app}: root folder {want_root} (its file {want_path}), one download client named qBT (id {client.get('id')}) at qbittorrent:8080, download category {download}")
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_check_qbittorrent <password>: the save path under /data and the migrated
# categories saving under /data/downloads. The password is the release Secret's,
# because the chart's init container seals the WebUI section on every start.
migrate_check_qbittorrent() { # migrate_check_qbittorrent <password>
  local password=$1 base jar code
  base="http://127.0.0.1:${MIGRATE_PF_PORT}"
  jar="$WORK/qbittorrent.jar"
  : >"$jar"
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 -c "$jar" \
    --data-urlencode "username=admin" --data-urlencode "password=${password}" \
    "$base/api/v2/auth/login" 2>/dev/null || true)
  # Any 2xx is a sign-in: qBittorrent 5 answers 204 with no body.
  case "$code" in
    2??) ;;
    *)
      echo "the migrated qBittorrent answered ${code:-nothing} to the release Secret's password"
      return 1
      ;;
  esac
  curl -sS -b "$jar" --max-time 15 "$base/api/v2/app/preferences" >"$WORK/qbittorrent-preferences.json" 2>/dev/null || true
  curl -sS -b "$jar" --max-time 15 "$base/api/v2/torrents/categories" >"$WORK/qbittorrent-categories.json" 2>/dev/null || true
  curl -sS -b "$jar" --max-time 15 "$base/api/v2/torrents/info" >"$WORK/qbittorrent-torrents.json" 2>/dev/null || true
  # shellcheck disable=SC2086 # the categories are a list, one argument each
  MIGRATE_TORRENT_SAVE_PATH="${MIGRATE_TORRENT_SAVE_PATH:-/data/downloads/Movies}" \
  python3 - "$WORK/qbittorrent-preferences.json" "$WORK/qbittorrent-categories.json" \
    "$WORK/qbittorrent-torrents.json" $MIGRATE_DOWNLOAD_CATEGORIES <<'PY'
import json, os, sys
prefs = json.load(open(sys.argv[1]))
cats = json.load(open(sys.argv[2]))
torrents_file = sys.argv[3]
torrents = json.load(open(torrents_file))
wanted = sys.argv[4:]
if prefs.get("save_path") != "/data/downloads":
    sys.exit(f"the migrated qBittorrent saves under {prefs.get('save_path')!r}, want /data/downloads")
if not str(prefs.get("temp_path") or "").startswith("/data/downloads"):
    sys.exit(f"the migrated qBittorrent keeps partial files under {prefs.get('temp_path')!r}, want a directory under /data/downloads")
# The download tree is untouched: the source's categories, none with a save path.
source = json.load(open(torrents_file.replace("qbittorrent-torrents", "source/qbittorrent-categories")))
if sorted(cats) != sorted(source):
    sys.exit(f"the migrated qBittorrent's categories are {sorted(cats)}, want exactly the source's {sorted(source)}")
for name in wanted:
    save = (cats.get(name) or {}).get("savePath")
    if save:
        sys.exit(f"the migrated qBittorrent category {name} gained a save path ({save!r}): it had none, and its torrents are in /data/downloads/{name}")
# A torrent, when the source seeded one: the keep path seeds none.
note = "the source seeded no torrent here"
if os.path.exists(torrents_file.replace("qbittorrent-torrents", "source/qbittorrent-torrents")):
    mine = [t for t in torrents if t.get("name") == "s5n-e2e-sample.bin"]
    if len(mine) != 1:
        sys.exit(f"the migrated qBittorrent holds {len(mine)} of the source's torrent, want 1")
    if mine[0].get("category") != "Movies":
        sys.exit(f"the migrated torrent is in category {mine[0].get('category')!r}, want the one it was in (Movies)")
    want_save = os.environ.get("MIGRATE_TORRENT_SAVE_PATH", "/data/downloads/Movies")
    if mine[0].get("save_path") != want_save:
        sys.exit(f"the migrated torrent saves under {mine[0].get('save_path')!r}, want {want_save}")
    if mine[0].get("state") == "missingFiles":
        sys.exit(f"the migrated torrent reports missingFiles: its files are not under {want_save}")
    note = f"the torrent found its files under {want_save} ({mine[0].get('state')})"
print(f"  qbittorrent: saves under {prefs.get('save_path')}, categories {', '.join(sorted(cats))} with no save path of their own, {note}")
PY
}

# migrate_plex_sqlite <config dir> <arguments...>: `Plex SQLite` from the release's
# own image. The host's sqlite3 cannot: Plex's FTS tables carry tokenizers compiled
# into its libsqlite3, so a stock shell fails every write that fires a metadata
# trigger (internal/migrate/plex).
migrate_plex_sqlite() { # migrate_plex_sqlite <config dir> <arguments...>
  local dir=$1
  shift
  if [ -z "$MIGRATE_PLEX_IMAGE" ]; then
    echo "no Plex image: migrate_box reads the chart's pin before it seeds anything"
    return 1
  fi
  # The user the shell runs as: the seedbox's user, or root when the scenario runs
  # box as root (MIGRATE_PLEX_USER).
  docker run --rm -i --user "${MIGRATE_PLEX_USER:-$(id -u):$(id -g)}" \
    -v "${dir}:/config" --network none \
    --entrypoint "/usr/lib/plexmediaserver/Plex SQLite" \
    "$MIGRATE_PLEX_IMAGE" "$@"
}

# migrate_plex_rows <config dir>: the four columns a migration rewrites, the one
# it must not, and the two GUIDs whose kind decides that -- one labelled line per
# value, so the seed and the check cannot disagree.
migrate_plex_rows() { # migrate_plex_rows <config dir>
  local dir=$1
  printf '%s\n' \
    "SELECT 'root:' || root_path FROM section_locations ORDER BY id;" \
    "SELECT 'part:' || file FROM media_parts ORDER BY id;" \
    "SELECT 'stream:' || url FROM media_streams ORDER BY id;" \
    "SELECT 'guid:' || guid FROM metadata_items ORDER BY id;" \
    "SELECT 'dir:' || path FROM directories ORDER BY id;" |
    migrate_plex_sqlite "$dir" "$MIGRATE_PLEX_DB"
}

# migrate_seed_plex_token <config dir>: the account token a claimed Plex keeps in
# its Preferences.xml -- on a real cutover it is the only record of which account
# every Plex-dependent app should use. The fixture's server starts unclaimed.
migrate_seed_plex_token() { # migrate_seed_plex_token <config dir>
  local dir=$1 prefs
  prefs="$dir/Library/Application Support/Plex Media Server/Preferences.xml"
  [ -f "$prefs" ] ||
    { echo "the source Plex wrote no Preferences.xml (${prefs}), so it has no token to seed"; return 1; }
  python3 - "$prefs" "$MIGRATE_PLEX_TOKEN" <<'PY' || return 1
import re, sys

path, token = sys.argv[1:3]
text = open(path, encoding="utf-8").read()
if "PlexOnlineToken" in text:
    sys.exit(f"{path} already names a token")
text, n = re.subn(r"<Preferences\b", '<Preferences PlexOnlineToken="%s"' % token, text, count=1)
if n != 1:
    sys.exit(f"{path} has no <Preferences> element")
with open(path, "w", encoding="utf-8") as f:
    f.write(text)
print("  source plex: its Preferences.xml carries the account token a claimed server has")
PY
}

# migrate_source_plex_covers <config dir>: the parts of a Plex config a migration
# carries and the Cache it leaves out. Written once the source has stopped, so
# nothing Plex does at shutdown can prune the fixture.
migrate_source_plex_covers() { # migrate_source_plex_covers <config dir>
  local dir=$1 home
  home="${dir}/Library/Application Support/Plex Media Server"
  mkdir -p "${home}/Metadata/Posters" "${home}/Media/localhost/bif" "${home}/Cache/PhotoTranscoder" ||
    { echo "could not write the trees Plex keeps under ${home}"; return 1; }
  # 24 MiB, bigger than the 16 MiB $TMPDIR the root applies run with, so a run that
  # extracted this tree into a temporary directory fails instead of passing.
  # Random bytes: a poster that gzipped to nothing would say less about the disk.
  head -c 25165824 /dev/urandom >"${home}/Metadata/Posters/poster.jpg" &&
    printf 's5n e2e: a preview thumbnail Plex built from the library\n' >"${home}/Media/localhost/bif/index.bif" &&
    printf 's5n e2e: a cache Plex rebuilds by itself\n' >"${home}/Cache/PhotoTranscoder/thumb.jpg"
}

# The files a carried Plex tree puts on the box, and the one it leaves behind.
PLEX_CARRIED_POSTER="Metadata/Posters/poster.jpg"
PLEX_CARRIED_BIF="Media/localhost/bif/index.bif"
PLEX_LEFT_CACHE="Cache/PhotoTranscoder/thumb.jpg"

# migrate_seed_plex <config dir>: the rows a library holds, added to the database
# Plex built for itself while the source ran -- the schema is Plex's own, and a
# database this script created would be one Plex refuses to open. The values name
# the source's own media mount, so the migration has something to rewrite.
migrate_seed_plex() { # migrate_seed_plex <config dir>
  local dir=$1 got want
  printf '%s\n' \
    "INSERT INTO section_locations (id, library_section_id, root_path) VALUES (1, 101, '/data/library/TV');" \
    "INSERT INTO section_locations (id, library_section_id, root_path) VALUES (2, 102, '/data/library/Movies');" \
    "INSERT INTO media_parts (id, media_item_id, file, size) VALUES (10, 100, '/data/library/Movies/radarr.mkv', 47);" \
    "INSERT INTO media_streams (id, media_part_id, url, stream_type_id) VALUES (20, 10, 'file:///data/library/Movies/radarr.en.srt', 2);" \
    "INSERT INTO metadata_items (id, guid, title, metadata_type) VALUES (30, 'file:///data/library/Movies/12345', 'Film (2020)', 1);" \
    "INSERT INTO metadata_items (id, guid, title, metadata_type) VALUES (31, 'plex://movie/5d776b9c8b7c2b001f5f8b3a', 'Matched Film', 1);" \
    "INSERT INTO directories (id, path, parent_directory_id) VALUES (1, '', NULL);" \
    "INSERT INTO directories (id, path, parent_directory_id) VALUES (2, 'TV', 1);" |
    migrate_plex_sqlite "$dir" "$MIGRATE_PLEX_DB" -bail >/dev/null || {
    echo "the source Plex's database would not take the rows a library holds: it has no schema Plex wrote (it builds one on its first start)"
    return 1
  }
  got=$(migrate_plex_rows "$dir") || {
    echo "the source Plex's database does not read back"
    return 1
  }
  want=$(cat <<'EOF'
root:/data/library/TV
root:/data/library/Movies
part:/data/library/Movies/radarr.mkv
stream:file:///data/library/Movies/radarr.en.srt
guid:file:///data/library/Movies/12345
guid:plex://movie/5d776b9c8b7c2b001f5f8b3a
dir:
dir:TV
EOF
  )
  if [ "$got" != "$want" ]; then
    echo "the source Plex's library database does not hold what the migration is supposed to rewrite:"
    diff <(printf '%s\n' "$want") <(printf '%s\n' "$got") | sed 's/^/    /' || true
    return 1
  fi
  echo "  source plex: its own schema, with two section roots, a media part, a file:// stream and two GUIDs"
}

# migrate_check_runner <instance>: the one-shot Job that rewrote an app's database,
# from the events Kubernetes keeps after box deleted it (apply deletes it in its own
# defer). A refused pod leaves FailedCreate on the Job instead, which is why that
# reason is a failure here in its own right.
migrate_check_runner() { # migrate_check_runner <instance>
  local app=$1 i left
  $K -n "$NS" get events -o json >"$WORK/runner-events.json" 2>/dev/null || {
    echo "could not read the events of ${NS}: the runner Job left no record"
    return 1
  }
  python3 - "$app" "$WORK/runner-events.json" <<'PY' || return 1
import json, sys

app, path = sys.argv[1:3]
events = json.load(open(path)).get("items", [])

def kind(e):
    return e.get("involvedObject", {}).get("kind", "")

def name(e):
    return e.get("involvedObject", {}).get("name", "")

def reason(e):
    return e.get("reason", "")

def say(e):
    return f"{kind(e)}/{name(e)} {reason(e)}: {e.get('message', '')}".strip()

jobs = [e for e in events if kind(e) == "Job" and name(e).startswith("s5n-migrate-")]
pods = [e for e in events if kind(e) == "Pod" and name(e).startswith("s5n-migrate-")]
refused = [e for e in events if reason(e) == "FailedCreate"]
if refused:
    sys.exit("a pod was refused when it was created, so the runner never ran:\n  "
             + "\n  ".join(say(e) for e in refused))
if not any(reason(e) == "SuccessfulCreate" for e in jobs):
    sys.exit(f"no runner Job was created for {app}: no Job event in {path} says SuccessfulCreate")
created = [reason(e) for e in pods]
if not any(r in ("Scheduled", "Created", "Pulled", "Started", "Completed") for r in created):
    sys.exit(f"the runner Job for {app} created no pod: Pod events are {created or 'none'}")
print(f"  runner: {len(jobs)} Job events ({', '.join(sorted({reason(e) for e in jobs}))}), "
      f"pod events {', '.join(sorted(set(created)))}, no FailedCreate -- admitted and completed")
PY
  # The delete lands a moment later; a poll says nothing is left behind.
  for i in $(seq 1 30); do
    left=$($K -n "$NS" get jobs,pods -l s5n.io/migrate="$app" -o name 2>/dev/null || true)
    [ -z "$left" ] && break
    sleep 2
  done
  if [ -n "$left" ]; then
    echo "the runner left something behind: $(printf '%s' "$left" | tr '\n' ' ')"
    return 1
  fi
}

# migrate_check_plex_db <config dir>: the migrated library database, read with
# Plex's own shell. integrity_check is Plex's answer: "ok" or its FTS4 inverted-
# index sentence, which the shell does not implement validating.
migrate_check_plex_db() { # migrate_check_plex_db <config dir>
  local dir=$1 got want check
  got=$(migrate_plex_rows "$dir") || {
    echo "the migrated library database cannot be read with Plex's shell"
    return 1
  }
  want=$(cat <<'EOF'
root:/data/media/tv
root:/data/media/movies
part:/data/media/movies/radarr.mkv
stream:file:///data/media/movies/radarr.en.srt
guid:file:///data/media/movies/12345
guid:plex://movie/5d776b9c8b7c2b001f5f8b3a
dir:
dir:TV
EOF
  )
  if [ "$got" != "$want" ]; then
    echo "the migrated database does not read back the paths the plan promised:"
    diff <(printf '%s\n' "$want") <(printf '%s\n' "$got") | sed 's/^/    /' || true
    return 1
  fi
  # The source's Movies section is box's movies directory.
  if ! grep -qx 'root:/data/media/movies' <<<"$got"; then
    echo "Plex's section on the source's Movies is not /data/media/movies after the migration:"
    printf '%s\n' "$got" | sed 's/^/    /'
    return 1
  fi
  # The rows, so a green log carries the evidence and not only the promise.
  printf '%s\n' "$got" | sed 's/^/  plex database: /'
  check=$(printf '%s\n' "PRAGMA integrity_check;" | migrate_plex_sqlite "$dir" "$MIGRATE_PLEX_DB") || {
    echo "the migrated library database failed its integrity check"
    return 1
  }
  case "$check" in
    ok)
      echo "  plex: section roots, media parts, the file:// stream and the file:// GUID under /data/media; the plex:// GUID and directories.path untouched; integrity ok"
      ;;
    "unable to validate the inverted index for FTS4 table main.fts4_metadata_titles_icu: SQL logic error")
      echo "  plex: section roots, media parts, the file:// stream and the file:// GUID under /data/media; the plex:// GUID and directories.path untouched; integrity sound (Plex's own FTS4 note)"
      ;;
    *)
      echo "the migrated library database is not sound: $(printf '%s' "$check" | head -3 | tr '\n' ' ')"
      return 1
      ;;
  esac
}

# migrate_check_plex_identity: Plex answering on the database the runner rewrote.
# /identity is served without a plex.tv token, so an unclaimed server answers it.
migrate_check_plex_identity() { # migrate_check_plex_identity
  local code version
  migrate_forward "$NS" svc/plex 32400 || return 1
  code=$(curl -sS -o "$WORK/plex-identity.xml" -w '%{http_code}' --max-time 20 \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/identity" 2>/dev/null || true)
  migrate_forward_stop
  if [ "$code" != 200 ] || ! grep -q 'machineIdentifier="' "$WORK/plex-identity.xml"; then
    echo "Plex answered ${code:-nothing} on /identity after the migration: it is not serving on the database the runner rewrote"
    head -c 200 "$WORK/plex-identity.xml" 2>/dev/null | sed 's/^/    /' || true
    return 1
  fi
  # The version is on MediaContainer; the XML declaration's is the document's.
  version=$(sed -n '/<MediaContainer/ s/.* version="\([^"]*\)".*/\1/p' "$WORK/plex-identity.xml" | head -1)
  echo "  plex: /identity answers on the release's Service (${version:-no version in its document})"
}

# migrate_check_login_bypass <instance> <key file>: the login's per-app rules, asked
# through the Gateway. /<urlbase>/api must reach the app without a portal session and
# the app must refuse a keyless request -- that is what proves the API reached the
# app rather than being served open. The rules are generated from the app set.
migrate_check_login_bypass() { # migrate_check_login_bypass <instance> <key file> [api version]
  local instance=$1 keyfile=$2 version=${3:-v3} key addr code location no_key ui_code ui_location
  key=$(cat "$keyfile")
  addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}' 2>/dev/null || true)
  if [ -z "$addr" ]; then
    echo "the Gateway reports no address: ${instance}'s API was asked through no edge"
    return 1
  fi
  # -k: a box with no DNS record gets the self-signed certificate, and TLS is
  # asserted in the fresh scenario. Here it is the route and the login's rule.
  code=$(curl -sS -o "$WORK/${instance}-api.json" -D "$WORK/${instance}-api.headers" \
    -w '%{http_code}' --max-time 20 -k --resolve "${DOMAIN}:443:${addr}" \
    -H "X-Api-Key: ${key}" \
    "https://${DOMAIN}/${instance}/api/${version}/system/status" 2>/dev/null || true)
  location=$(grep -i '^location:' "$WORK/${instance}-api.headers" 2>/dev/null | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
  if [ "$code" != 200 ] || [ -n "$location" ]; then
    echo "${instance}'s API answered ${code:-nothing} through the Gateway with its own key${location:+ (-> ${location})}: the login is not letting the app's API through"
    return 1
  fi
  if ! grep -q '"version"' "$WORK/${instance}-api.json"; then
    echo "${instance}'s API answered 200 through the Gateway without its own status document: $(head -c 120 "$WORK/${instance}-api.json")"
    return 1
  fi
  no_key=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 -k \
    --resolve "${DOMAIN}:443:${addr}" \
    "https://${DOMAIN}/${instance}/api/${version}/system/status" 2>/dev/null || true)
  # The app's own refusal, not the portal's redirect and not an open API.
  case "$no_key" in
    401 | 403) ;;
    *)
      echo "${instance}'s API answered ${no_key:-nothing} with no API key: want the app's own refusal, and a 302 would mean the login is still in front of its API"
      return 1
      ;;
  esac
  ui_code=$(curl -sS -o /dev/null -D "$WORK/${instance}-ui.headers" -w '%{http_code}' \
    --max-time 20 -k --resolve "${DOMAIN}:443:${addr}" \
    "https://${DOMAIN}/${instance}/" 2>/dev/null || true)
  ui_location=$(grep -i '^location:' "$WORK/${instance}-ui.headers" 2>/dev/null | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
  if [ "$ui_code" != 302 ]; then
    echo "${instance}'s UI answered ${ui_code} with no session, not a redirect to the login: the app is served open"
    return 1
  fi
  case "$ui_location" in
    "https://${DOMAIN}/auth/"*) ;;
    *)
      echo "${instance}'s UI redirect does not point at the portal: ${ui_location}"
      return 1
      ;;
  esac
  echo "  ${instance}: /${instance}/api answers its own key through the Gateway (200, and ${no_key} without it), the UI still asks the portal"
}

# rehearsal_cleanup <src>: put the source's tree back and remove the rehearsal
# cluster, whatever the run did; the install that follows adopts that data.
rehearsal_cleanup() { # rehearsal_cleanup <src>
  local src=$1
  # shellcheck disable=SC2153 # set by hack/e2e-box.sh before this file runs
  "$KIND" delete cluster --name "${CLUSTER}-rehearsal" >/dev/null 2>&1 || true
  rm -f "$WORK/rehearsal-grant.yaml" "$WORK/rehearsal-values.yaml" \
        "$WORK/rehearsal-cluster.yaml" "$WORK/rehearsal-kubeconfig" \
        "$WORK/rehearsal-conf.txt"
  if [ -d "$WORK/source-data" ]; then
    rm -rf "$src/var/data"
    mv "$WORK/source-data" "$src/var/data"
  fi
}

# rehearsal_probe <context> <name> <instance: yes|no> <want> <address>: one pod
# under Pod Security restricted, and the exit code `s5n probe` gave it.
rehearsal_probe() { # rehearsal_probe <context> <name> <yes|no> <open|closed> <address>
  local ctx=$1 name=$2 instance=$3 want=$4 address=$5 labels code i
  labels='s5n.io/probe: e2e'
  [ "$instance" = yes ] && labels='app.kubernetes.io/instance: s5n
    s5n.io/probe: e2e'
  cat >"$WORK/$name.yaml" <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $name
  namespace: $NS
  labels:
    $labels
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  securityContext:
    runAsNonRoot: true
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: probe
      image: $IMAGE
      imagePullPolicy: Never
      command: ["/usr/local/bin/s5n", "probe", "tcp", "--address", "$address", "--want", "$want", "--timeout", "2s", "--settle", "20s"]
      securityContext:
        runAsNonRoot: true
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: {drop: ["ALL"]}
        seccompProfile: {type: RuntimeDefault}
EOF
  kubectl --context "$ctx" -n "$NS" delete pod "$name" --ignore-not-found >/dev/null 2>&1 || true
  kubectl --context "$ctx" apply -f "$WORK/$name.yaml" >/dev/null || return 1
  code=""
  for i in $(seq 1 60); do
    code=$(kubectl --context "$ctx" -n "$NS" get pod "$name" \
      -o jsonpath='{.status.containerStatuses[0].state.terminated.exitCode}' 2>/dev/null || true)
    [ -n "$code" ] && break
    sleep 2
  done
  if [ "$code" != 0 ]; then
    echo "the ${name} probe exited ${code:-never} (want ${want} ${address}):"
    kubectl --context "$ctx" -n "$NS" logs "$name" 2>/dev/null || true
    kubectl --context "$ctx" -n "$NS" delete pod "$name" --ignore-not-found >/dev/null 2>&1 || true
    return 1
  fi
  kubectl --context "$ctx" -n "$NS" delete pod "$name" --ignore-not-found >/dev/null 2>&1 || true
  echo "  ${name}: ${address} ${want}, as asked"
  return 0
}

# rehearsal_box: apply the rehearsal snapshot on a cluster of its own, then
# question the result. It owns nothing outside that cluster and its host files.
rehearsal_box() {
  local rcluster="${CLUSTER}-rehearsal" rconfig="$WORK/hostfs/rehearsal-config" ctx
  local conf secret code torrents state i dns
  ctx="kind-${rcluster}"
  cp "$WORK/values.yaml" "$WORK/rehearsal-values.yaml" || return 1
  mkdir -p "$rconfig" || return 1
  $KIND create cluster --name "$rcluster" --config "$KIND_CONFIG" --wait 120s >/dev/null 2>&1 || {
    echo "could not create the rehearsal cluster"; return 1; }
  $KIND load docker-image --name "$rcluster" "$IMAGE" "$PREP_IMAGE" >/dev/null 2>&1 || {
    echo "could not load the s5n and s5n-prep images into the rehearsal cluster"; return 1; }
  $KIND get kubeconfig --name "$rcluster" >"$WORK/rehearsal-kubeconfig" || return 1
  # What `box configure` leaves behind: the config root owned by the seedbox's user.
  node_root "$rcluster" "chown '$puid:$pgid' '$rconfig'" || {
    echo "could not give the rehearsal's config root to ${puid}:${pgid}"; return 1; }
  docker exec -i "${rcluster}-control-plane" bash -c '
    mkdir -p /var/lib/s5n/authelia
    cat >/var/lib/s5n/authelia/users_database.yml
    chown -R 65532:65532 /var/lib/s5n/authelia
    chmod 700 /var/lib/s5n/authelia
    chmod 600 /var/lib/s5n/authelia/users_database.yml
  ' <"$WORK/users_database.yml" || {
    echo "could not seed the rehearsal cluster's login state"; return 1; }

  if [ -n "${MIGRATE_SECOND_DIR:-}" ]; then
    node_root "$rcluster" "mkdir -p '$MIGRATE_SECOND_DIR/Movies' && chown -R '${puid}:${pgid}' '$MIGRATE_SECOND_DIR'" || {
      echo "could not make the second-filesystem mount point in the rehearsal node"; return 1; }
  fi
  # As root, in a container: a migration is a copy whose rewriters replace files,
  # and run as this script's user it would pass while box wrote files nobody else
  # could read -- which the ownership assertions below exist to catch.
  if ! box_root "$rcluster" migrate apply "$rehearsal" --yes --details --host-guard-plan-only \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/rehearsal-grant.yaml" --values "$WORK/rehearsal-values.yaml" \
    --kubeconfig "$WORK/rehearsal-kubeconfig" --record "$WORK/rehearsal-cluster.yaml" \
    --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
    --config-path "$rconfig" --box-namespace "$NS" --paths-in-node \
    >"$WORK/apply-rehearsal.txt" 2>&1; then
    cat "$WORK/apply-rehearsal.txt"; return 1
  fi
  migrate_assert_ownership "$rcluster" "$rconfig" "$puid" "$pgid" || return 1
  # shellcheck disable=SC2086 # MIGRATE_ARRS is a list of app names, one argument each
  migrate_assert_ready "$ctx" qbittorrent $MIGRATE_ARRS autobrr qui pbh tautulli ||
    return 1
  box_files_back "$rcluster" "$rconfig"
  cat "$WORK/apply-rehearsal.txt"
  # The page is 0600 and belongs to the root that applied, so it is read the way
  # the other files a root run wrote are.
  rehearsal_report="${rehearsal%.tar.gz}-apply-report.txt"
  [ -f "$rehearsal_report" ] ||
    { echo "the rehearsal wrote no report beside its snapshot"; return 1; }
  config_read "$rcluster" "$rehearsal_report" >"$WORK/rehearsal-page.txt" 2>/dev/null ||
    { echo "could not read the rehearsal's report"; return 1; }
  rows_of "$WORK/rehearsal-page.txt" >"$WORK/rehearsal-report-rows.txt" 2>/dev/null || true
  grep -qE '^  data +the real run renames ' "$WORK/rehearsal-report-rows.txt" ||
    { echo "the rehearsal's page does not say what the real run renames:";
      sed -n '/^library$/,/^$/p' "$WORK/rehearsal-page.txt"; return 1; }
  for want in "rehearsal: nothing leaves this box" "network lock: proven"; do
    grep -qF -- "$want" "$WORK/apply-rehearsal.txt" ||
      { echo "the rehearsal apply has no ${want}"; return 1; }
  done
  # Which file the run read is the log's line, not the screen's (rule 5).
  rehearsal_logs=$(box_logs migrate-apply)
  [ -n "$rehearsal_logs" ] ||
    { echo "the rehearsal apply wrote no run log under ${BOX_LOG_DIR}"; return 1; }
  # shellcheck disable=SC2086 # the logs are a list of files
  grep -qhF "snapshot: ${rehearsal} (rehearsal)" $rehearsal_logs ||
    { echo "the rehearsal's log does not name the snapshot it read"; return 1; }
  # --details makes the count the per-column list's line.
  grep -qE "^ *1 torrents written stopped$" "$WORK/apply-rehearsal.txt" ||
    { echo "the rehearsal apply did not count the one torrent it stopped:";
      grep -n "torrent" "$WORK/apply-rehearsal.txt" || true; return 1; }
  # The conf's two settings (what is added later lands stopped, RSS grabs nothing),
  # and every app pod's first init container, which exited 0 once its own egress
  # was closed at the address the grant records.
  grep -q '^rehearsalGate: ' "$WORK/rehearsal-grant.yaml" ||
    { echo "the rehearsal grant records no rehearsalGate"; return 1; }
  gates=$(kubectl --context "$ctx" -n "$NS" get pods -l app.kubernetes.io/instance=s5n -o json | python3 -c '
import json, sys
pods = [p for p in json.load(sys.stdin)["items"] if p["metadata"].get("labels", {}).get("s5n.io/app")]
bad = []
for p in pods:
    inits = p.get("status", {}).get("initContainerStatuses") or []
    first = inits[0] if inits else {}
    done = (first.get("state", {}).get("terminated") or {}).get("exitCode")
    if first.get("name") != "rehearsal-gate" or done != 0:
        bad.append(p["metadata"]["name"])
print(len(pods), " ".join(bad))
' 2>/dev/null || true)
  case "$gates" in
    ""|"0 "*|0) echo "the rehearsal runs no app pods to check the gate on"; return 1 ;;
    *" "?*) echo "app pods that did not pass the rehearsal gate first: ${gates#* }"; return 1 ;;
  esac
  echo "  every app pod (${gates% *}) passed its rehearsal gate before the app started"
  conf=$(config_read "$rcluster" "$rconfig/qbittorrent/qBittorrent/qBittorrent.conf") || return 1
  for want in 'Session\AddTorrentStopped=true' 'AutoDownloader\EnableProcessing=false'; do
    grep -qF -- "$want" <<<"$conf" || { echo "the rehearsal conf has no ${want}"; return 1; }
  done
  # Nothing was renamed: the tree put aside still holds the hardlinked pair.
  [ ! -e "$DATA_PATH/Downloads" ] ||
    { echo "the rehearsal made the source's Downloads name"; return 1; }
  [ ! -e "$DATA_PATH/library" ] ||
    { echo "the rehearsal made the source's library name"; return 1; }
  state=$(stat -c '%h' "$WORK/source-data/Downloads/Movies/${MIGRATE_RADARR_INSTANCE}.mkv" 2>/dev/null || true)
  [ "${state:-0}" = 2 ] ||
    { echo "the rehearsal changed the source's data: link count ${state:-none}, want 2"; return 1; }

  # Every torrent stopped, through the rehearsal qBittorrent's own API.
  secret=$(kubectl --context "$ctx" -n "$NS" get secret s5n-keys \
    -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)
  [ -n "$secret" ] || { echo "the rehearsal release Secret holds no qBittorrent password"; return 1; }
  # migrate_forward talks to whatever $K points at; the rehearsal is its own cluster.
  K="kubectl --context ${ctx}"
  if ! migrate_forward "$NS" svc/qbittorrent "$MIGRATE_QBIT_PORT"; then
    K="kubectl --context ${CTX}"; return 1
  fi
  code=""
  for i in $(seq 1 60); do
    code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 -c "$WORK/rehearsal-cookies" \
      --data-urlencode "username=admin" --data-urlencode "password=${secret}" \
      "http://127.0.0.1:${MIGRATE_PF_PORT}/api/v2/auth/login" 2>/dev/null || true)
    case "$code" in 2??) break ;; esac
    sleep 2
  done
  case "$code" in
    2??) ;;
    *) migrate_forward_stop; K="kubectl --context ${CTX}"
       echo "the rehearsal qBittorrent answered ${code:-nothing} to its own login"; return 1 ;;
  esac
  torrents=$(curl -sS -b "$WORK/rehearsal-cookies" --max-time 15 \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/api/v2/torrents/info" 2>/dev/null || true)
  migrate_forward_stop
  K="kubectl --context ${CTX}"
  MIGRATE_TORRENTS="$torrents" python3 - <<'PY' || { echo "the rehearsal's torrents are not all stopped"; return 1; }
import json, os, sys
torrents = json.loads(os.environ["MIGRATE_TORRENTS"] or "[]")
if len(torrents) != 1:
    sys.exit(f"the rehearsal has {len(torrents)} torrents, want the source's one")
# A rehearsal has no data, so a stopped torrent may report missingFiles; anything
# active is a failure.
ok = lambda st: st.startswith(("stopped", "paused")) or st == "missingFiles"
bad = [t for t in torrents if not ok(str(t.get("state", "")))]
if bad:
    sys.exit("torrents not stopped: " + ", ".join(f"{t.get('name')}={t.get('state')}" for t in bad))
print(f"  the rehearsal's torrent {torrents[0].get('name')} reports {torrents[0].get('state')}")
PY
  # The record itself says stopped (box wrote paused=1 and auto_managed=0 into
  # every resume file), read out as the node's root because the seedbox's user owns it.
  rm -rf "$WORK/rehearsal-resume"
  mkdir -p "$WORK/rehearsal-resume"
  node_root "$rcluster" "tar -C '$rconfig/qbittorrent/qBittorrent' -cf - BT_backup" \
    | tar -C "$WORK/rehearsal-resume" -xf - || {
    echo "could not read the rehearsal's resume records"; return 1; }
  python3 - "$WORK/rehearsal-resume/BT_backup" <<'PY' || { echo "the rehearsal's resume records are not written stopped"; return 1; }
import os, sys
d = sys.argv[1]
files = [f for f in os.listdir(d) if f.endswith(".fastresume")]
if not files:
    sys.exit(f"no resume files in {d}")
for f in files:
    raw = open(os.path.join(d, f), "rb").read()
    if b"6:pausedi1e" not in raw or b"12:auto_managedi0e" not in raw:
        sys.exit(f"{f} is not paused=1 auto_managed=0")
print(f"  {len(files)} resume record(s) written paused=1 auto_managed=0")
PY

  # A pod with the release's label cannot reach a DNS pod's metrics port and one
  # without it can; the public address is closed either way.
  dns=$(kubectl --context "$ctx" -n kube-system get pods -l k8s-app=kube-dns \
    -o jsonpath='{.items[0].status.podIP}' 2>/dev/null || true)
  [ -n "$dns" ] ||
    { echo "the rehearsal cluster runs no CoreDNS pod to prove the lock against"; return 1; }
  rehearsal_probe "$ctx" s5n-e2e-lock-control no open "${dns}:9153" || return 1
  rehearsal_probe "$ctx" s5n-e2e-lock-probe yes closed "${dns}:9153" || return 1
  rehearsal_probe "$ctx" s5n-e2e-lock-public yes closed "1.1.1.1:443" || return 1

  # The lock is in the grant, so an apply that changes nothing renders it again.
  if ! "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/rehearsal-grant.yaml" --values "$WORK/rehearsal-values.yaml" \
    --kubeconfig "$WORK/rehearsal-kubeconfig" --paths-in-node \
    >"$WORK/apply-rehearsal-again.txt" 2>&1; then
    cat "$WORK/apply-rehearsal-again.txt"; return 1
  fi
  grep -qF "nothing to change" "$WORK/apply-rehearsal-again.txt" ||
    { echo "a second box apply on the rehearsal box changed the release:"; cat "$WORK/apply-rehearsal-again.txt"; return 1; }
  local np_yaml
  if np_yaml=$(kubectl --context "$ctx" -n "$NS" get networkpolicy s5n-egress -o yaml 2>/dev/null) &&
    grep -q '0.0.0.0/0' <<<"$np_yaml"; then
    echo "a second box apply unlocked the rehearsal box: its egress policy has the internet rule again"
    return 1
  fi
  echo "  a second box apply kept the lock: the release changed nothing and the egress policy has no internet rule"
  return 0
}

# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
migrate_box() {
  local src="$WORK/hostfs/legacy" puid pgid report app instance folder port category
  local key secret code pin expected revision after plex_repo plex_tag plex_digest
  local i left
  local tautulli_conf tautulli_key tautulli_ready tautulli_plex tautulli_detail answer
  # The seedbox's user is this run's user, so the source's configs stay readable to
  # discover and cutover. box itself runs as root, as on any real host, so a file the
  # migration fails to hand over stays root's and the assertions catch it. It must
  # never be root, or that check proves nothing.
  puid=$(id -u)
  pgid=$(id -g)
  if [ "$puid" = 0 ] || [ "$pgid" = 0 ]; then
    echo "the migration's seedbox user ${puid}:${pgid} must not be root: box runs as root here"; fail=1; return 0
  fi
  # A second filesystem on /dev/shm, a tmpfs on the host and in every node. The
  # host directory is what box reads; the node's is what the source and migrated
  # pods mount.
  MIGRATE_SECOND_DIR="/dev/shm/s5n-e2e-migrate-second-${E2E_ID:-$$}"
  MIGRATE_TORRENT_SAVE_PATH="/data/${MIGRATE_SECOND_MOUNT}"
  rm -rf "$MIGRATE_SECOND_DIR"
  mkdir -p "$MIGRATE_SECOND_DIR"
  chmod 0777 "$MIGRATE_SECOND_DIR"
  # box as root, in a container (see box_root): a static binary, so no base image.
  mkdir -p "$WORK/boxroot"
  cp "$WORK/box" "$WORK/boxroot/box" || { echo "could not stage box for the root runs"; fail=1; return 0; }
  printf 'FROM scratch\nCOPY box /box\n' >"$WORK/boxroot/Dockerfile"
  docker build -q -t "$BOX_ROOT_IMAGE" "$WORK/boxroot" >/dev/null || {
    echo "could not build the image box runs in as root"; fail=1; return 0; }
  DATA_PATH="$src/var/data"
  CONFIG_PATH="$WORK/hostfs/config"
  mkdir -p "$WORK/source"

  # The temporary directories box gets: 16 MiB holds Helm's home and one chart and
  # cannot hold a full Plex carry (24 MiB), so a run that kept the data there fails.
  BOX_TMP="$WORK/box-tmp"
  BOX_NO_TMP="$WORK/box-no-tmp"
  rm -rf "$BOX_TMP" "$BOX_NO_TMP"
  mkdir -p "$BOX_TMP" "$BOX_NO_TMP"
  chmod 700 "$BOX_TMP"
  chmod 500 "$BOX_NO_TMP"
  BOX_ROOT_TMPFS=16m

  # Read from the chart: the database the migration rewrites must be the one the
  # release's Plex binary writes and reads.
  pin=$(variant_pin plex) ||
    { echo "could not read the chart's plex pin from charts/s5n/variants.yaml"; fail=1; return 0; }
  read -r plex_repo plex_tag plex_digest <<<"$pin"
  MIGRATE_PLEX_IMAGE="${plex_repo}:${plex_tag}${plex_digest:+@${plex_digest}}"
  # The chart's own images: a version bump is not what the account rewrite is about.
  pin=$(variant_pin autobrr) ||
    { echo "could not read the chart's autobrr pin from charts/s5n/variants.yaml"; fail=1; return 0; }
  read -r app_repo app_tag app_digest <<<"$pin"
  MIGRATE_AUTOBRR_IMAGE="${app_repo}:${app_tag}${app_digest:+@${app_digest}}"
  pin=$(variant_pin qui) ||
    { echo "could not read the chart's qui pin from charts/s5n/variants.yaml"; fail=1; return 0; }
  read -r app_repo app_tag app_digest <<<"$pin"
  MIGRATE_QUI_IMAGE="${app_repo}:${app_tag}${app_digest:+@${app_digest}}"
  # The chart's Tautulli: this is the version whose spelling the migration targets.
  pin=$(variant_pin tautulli) ||
    { echo "could not read the chart's tautulli pin from charts/s5n/variants.yaml"; fail=1; return 0; }
  read -r app_repo app_tag app_digest <<<"$pin"
  MIGRATE_TAUTULLI_IMAGE="${app_repo}:${app_tag}${app_digest:+@${app_digest}}"

  # The source's tree as an older install kept it: configs under the data path,
  # `Downloads` with a capital, the library at /library.
  log "the source install's host tree under ${src}"
  # The preamble's roots go: they landed on the shared tree as the node's uid 1000,
  # which is not who box runs as here, and the config root must start as empty as
  # `box configure` makes one.
  docker exec "${CLUSTER}-control-plane" bash -c "
    rm -rf '$CONFIG_PATH' '$WORK/hostfs/data'
    mkdir -p '$CONFIG_PATH'
    chown -R '${puid}:${pgid}' '$WORK/hostfs'"
  mkdir -p "$src/var/data/qbittorrent" "$src/var/data/sonarr" "$src/var/data/${MIGRATE_RADARR_INSTANCE}" \
    "$src/var/data/${MIGRATE_SONARR_4K_INSTANCE}" "$src/var/data/${MIGRATE_RADARR_4K_INSTANCE}" \
    "$src/var/data/plex" "$src/var/data/autobrr" "$src/var/data/qui" "$src/var/data/pbh" \
    "$src/var/data/tautulli"
  # Neither tree is box's layout -- the library is renamed, the downloads are left
  # exactly where they are.
  for instance in $MIGRATE_ARRS; do
    arr_facts "$instance" || { fail=1; return 0; }
    folder=${ARR_FOLDER#/library/}
    mkdir -p "$src/var/data/Downloads/${ARR_DOWNLOAD}" "$src/var/data/library/${folder}"
    # One hardlinked pair per instance, as an import leaves them: a rename keeps one
    # inode, a move across filesystems or a copy does not, and the link count proves
    # the data was adopted in place.
    printf 's5n e2e: a downloaded file, and the import that is the same inode\n' \
      >"$src/var/data/Downloads/${ARR_DOWNLOAD}/${instance}.mkv"
    ln -f "$src/var/data/Downloads/${ARR_DOWNLOAD}/${instance}.mkv" \
      "$src/var/data/library/${folder}/${instance}.mkv"
  done
  # The subtitle sidecar one of the library database's rows points at.
  printf 's5n e2e: a subtitle the library database points at\n' \
    >"$src/var/data/library/Movies/${MIGRATE_RADARR_INSTANCE}.en.srt"
  # A marker per config tree the migration carries whole. Plex's is the exception:
  # a Plex snapshot is its home, so the marker stays behind.
  for app in qbittorrent $MIGRATE_ARRS autobrr qui pbh tautulli; do
    printf 's5n e2e: this config directory was the source install\n' >"$src/var/data/${app}/.s5n-e2e-source"
  done
  printf 's5n e2e: this config directory was the source install\n' >"$src/var/data/plex/.s5n-e2e-source"
  # An operator's script is one that runs: its execute bit travels.
  migrate_seed_script "$src/var/data/qbittorrent"
  MIGRATE_QBIT_PASSWORD=$(openssl rand -hex 16)
  printf '%s' "$MIGRATE_QBIT_PASSWORD" >"$WORK/source/qbittorrent-password"
  chmod 600 "$WORK/source/qbittorrent-password"
  migrate_legacy_conf "$src/var/data/qbittorrent/qBittorrent/qBittorrent.conf" "$MIGRATE_QBIT_PASSWORD" ||
    { echo "could not write the source qBittorrent's config"; fail=1; return 0; }

  # The source cluster is the one this run made, and its volumes are this host's
  # tree: the only way a migration can read what a pod wrote.
  grep -qF "containerPath: ${WORK}" "$KIND_CONFIG" ||
    { echo "the kind config has no mount for ${WORK}: the source's files would be inside the node only"; fail=1; return 0; }

  # From here the apps own the tree, as on a host where the source created it;
  # directories stay writable because this script still writes into it as neither
  # the owner nor the node's root.
  node_root "$CLUSTER" "chown -R '$puid:$pgid' '$WORK/hostfs/legacy'
    find '$WORK/hostfs/legacy' -type d -exec chmod a+rwx {} +
    find '$WORK/hostfs/legacy' -type f -exec chmod a+r {} +" || {
    echo "could not give the source tree to ${puid}:${pgid}"; fail=1; return 0; }
  # The source pod's second volume is on the node's tmpfs; the directory has to be
  # there before the pod starts, and the host has its own copy for discovery.
  node_root "$CLUSTER" "mkdir -p '$MIGRATE_SECOND_DIR' && chown '${puid}:${pgid}' '$MIGRATE_SECOND_DIR'" || {
    echo "could not make the second filesystem directory in the source node"; fail=1; return 0; }

  log "the source install: eight apps over host directories, in namespace ${MIGRATE_LEGACY_NS}"
  migrate_source_manifests "$WORK/source-manifests.yaml" "$src" "$puid" "$pgid" with-accounts
  if ! $K apply -f "$WORK/source-manifests.yaml" >"$WORK/source-apply.txt" 2>&1; then
    cat "$WORK/source-apply.txt"; fail=1; return 0
  fi
  # Plex builds its library database on this first start and its readiness is
  # /identity; the others have no readiness probe here -- the steps that follow ask
  # each through its own CLI and files.
  for app in qbittorrent $MIGRATE_ARRS plex autobrr qui pbh tautulli; do
    if ! $K -n "$MIGRATE_LEGACY_NS" rollout status "deployment/${app}" --timeout=300s; then
      echo "${app} never became ready in the source install"
      $K -n "$MIGRATE_LEGACY_NS" get pods
      fail=1; return 0
    fi
  done

  # The apps box's own init containers write into start from what the source's
  # versions wrote: an account with the source's name, a v7 config.yml with no
  # privacy block, Tautulli's config.ini behind a URL root.
  log "the source's own account names, and the configs its apps wrote for themselves"
  printf '%s' "$(openssl rand -hex 16)" >"$WORK/source/source-account-password"
  chmod 600 "$WORK/source/source-account-password"
  for app in autobrr qui; do
    if ! migrate_source_account "$app" "$MIGRATE_SOURCE_ACCOUNT" "$WORK/source/source-account-password"; then
      fail=1; return 0
    fi
  done
  # The source's qui instance, under the operator's own name: adopt, do not duplicate.
  if ! migrate_source_qui_instance "$MIGRATE_QUI_INSTANCE" "http://qbittorrent:${MIGRATE_QBIT_PORT}"; then
    fail=1; return 0
  fi
  # And one Arr row per Arr, at the source's own addresses.
  # shellcheck disable=SC2086 # MIGRATE_ARRS is a list of app names, one argument each
  if ! migrate_source_qui_arr_instances $MIGRATE_ARRS; then
    fail=1; return 0
  fi
  if ! migrate_source_pbh_config "$src"; then
    fail=1; return 0
  fi
  if ! migrate_source_tautulli "$src" "$WORK/source/tautulli.key"; then
    fail=1; return 0
  fi

  log "seeding the source through its own APIs: four Arrs, their root folders and one download client each"
  if ! migrate_source_qbittorrent "$WORK/source/qbittorrent-password"; then
    fail=1; return 0
  fi
  for instance in $MIGRATE_ARRS; do
    arr_facts "$instance" || { fail=1; return 0; }
    if ! migrate_source_arr "$instance" "$ARR_PORT" "$ARR_DOWNLOAD" "$ARR_FOLDER" \
      "$src/var/data/${instance}/config.xml" "$WORK/source/${instance}.key" \
      "$WORK/source/qbittorrent-password"; then
      echo "could not seed the source ${instance}"
      fail=1; return 0
    fi
    echo "  ${instance}: root folder ${ARR_FOLDER}, download category ${ARR_DOWNLOAD}, download client $(cat "$WORK/source/${instance}.client-id")"
  done
  [ "$fail" = 0 ] || return 0

  # The source's autobrr clients, under names of its own.
  # shellcheck disable=SC2086 # MIGRATE_ARRS is a list of app names, one argument each
  if ! migrate_source_autobrr_clients $MIGRATE_ARRS; then
    echo "could not seed the source autobrr's download clients"
    fail=1; return 0
  fi

  if ! migrate_source_torrent "$WORK/source/qbittorrent-password"; then
    fail=1; return 0
  fi
  # The apps write their databases as they run, and the rehearsal copies them live.
  sleep 10

  # ---- a rehearsal snapshot, and the refusal on the source's own host ------
  # A rehearsal copies a running source's configs and cannot be applied here: a
  # locked copy that adopted it would write the live library. A cutover refuses
  # while any planned app runs, keeps its read as a survey first, and prints the
  # command that stops each kind -- box never stops a source, so this script does.
  snapshot="$WORK/final.tar.gz"
  rehearsal="$WORK/rehearsal.tar.gz"
  log "box migrate discover --rehearsal, and apply's refusal on the source's host"
  if ! box_migrate migrate discover --rehearsal --out "$rehearsal" \
    --kubeconfig "$WORK/kubeconfig" --namespace "$MIGRATE_LEGACY_NS" --root / \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    >"$WORK/migrate-rehearsal.txt" 2>&1; then
    cat "$WORK/migrate-rehearsal.txt"; fail=1; return 0
  fi
  # With $TMPDIR a directory box cannot write: the refusal comes before any chart is
  # read, so nothing may need one, and the extraction is the whole of the snapshot.
  if TMPDIR="$BOX_NO_TMP" "$WORK/box" migrate apply "$rehearsal" --yes \
    --values "$WORK/values.yaml" --grant "$WORK/grant.yaml" --record "$WORK/cluster.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-rehearsal.txt" 2>&1; then
    echo "apply accepted a rehearsal snapshot on the host that holds the source's data"
    fail=1
  else
    grep -q "this host holds the source's data" "$WORK/apply-rehearsal.txt" ||
      { echo "apply refused the rehearsal snapshot for another reason:"; cat "$WORK/apply-rehearsal.txt"; fail=1; }
    grep -q "rehearse on another host or VM" "$WORK/apply-rehearsal.txt" ||
      { echo "the refusal does not name the way forward:"; cat "$WORK/apply-rehearsal.txt"; fail=1; }
  fi
  # A refusal writes nothing, so no record of a box on this host.
  [ ! -e "$WORK/cluster.yaml" ] ||
    { echo "the refused rehearsal wrote a cluster record"; fail=1; }

  log "box migrate cutover while the source runs: refused, with a survey kept and the stop commands printed"
  if box_migrate migrate cutover --replace-cluster --yes --out "$snapshot" \
    --kubeconfig "$WORK/kubeconfig" --namespace "$MIGRATE_LEGACY_NS" --root / \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --values "$WORK/values.yaml" --grant "$WORK/grant.yaml" \
    --record "$WORK/cluster.yaml" >"$WORK/cutover-refused.txt" 2>&1; then
    echo "cutover took the final snapshot with the source still running"
    fail=1; return 0
  fi
  cat "$WORK/cutover-refused.txt"
  # Many similar stops become one command (docs/output.md, rule 3).
  grep -qE '^! [0-9]+ apps running · stop them, then run this again$' "$WORK/cutover-refused.txt" ||
    { echo "the refusal does not say how many apps are running and to stop them:"; cat "$WORK/cutover-refused.txt"; fail=1; }
  rows_of "$WORK/cutover-refused.txt" >"$WORK/cutover-rows.txt"
  stop_command=$(grep -E '^  \$ kubectl -n ' "$WORK/cutover-rows.txt" | head -1) || true
  case "$stop_command" in
    *"scale deployment --replicas=0"*) ;;
    *) echo "the refusal prints no command that scales the source's deployments to zero: ${stop_command:-none}"; fail=1 ;;
  esac
  for instance in qbittorrent $MIGRATE_ARRS plex autobrr qui pbh tautulli; do
    case "$stop_command" in
      *" ${instance}"*|*" ${instance} "*) ;;
      *) echo "the one stop command does not name ${instance}: ${stop_command:-none}"; fail=1 ;;
    esac
  done
  # The screen is the state and the command; the read it kept is in the log.
  if grep -q "survey: " "$WORK/cutover-refused.txt"; then
    echo "the refusal puts the survey's path on the screen, and plumbing belongs in the log"; fail=1
  fi
  if [ -e "$snapshot" ]; then
    echo "a refused cutover wrote the final snapshot ${snapshot}"; fail=1
  fi
  survey=$(find "$WORK" -maxdepth 1 -name 'migrate-*-survey.tar.gz' | head -1) || true
  if [ -z "${survey:-}" ] || [ ! -f "$survey" ]; then
    echo "a refused cutover kept no survey: the next cutover would carry nothing"; fail=1
  fi
  [ "$fail" = 0 ] || return 0

  # The categories must be on disk before the source stops: migrate rewrites
  # categories.json, and a source still holding them in the pre-5 map is a refusal.
  log "stopping the source, the way an operator cuts over"
  $K -n "$MIGRATE_LEGACY_NS" scale deployment --all --replicas=0 >/dev/null
  for app in qbittorrent $MIGRATE_ARRS plex autobrr qui pbh tautulli; do
    $K -n "$MIGRATE_LEGACY_NS" wait --for=delete pod -l "app=${app}" --timeout=180s >/dev/null 2>&1 || true
  done
  [ -f "$src/var/data/qbittorrent/qBittorrent/categories.json" ] ||
    { echo "the source qBittorrent wrote no categories.json: migrate would have no category paths to rewrite"; fail=1; }
  [ "$fail" = 0 ] || return 0
  echo "  the source is stopped, and qBittorrent's categories are on disk"

  # A source that ran a newer Sonarr than the chart ships is what the migration
  # refuses: an older app on a newer config. The source is at 9.9.9 here, at zero
  # replicas, so migrate reads only the tag the version column compares.
  MIGRATE_NEWER_SONARR_IMAGE=ghcr.io/home-operations/sonarr:9.9.9.9999
  $K -n "$MIGRATE_LEGACY_NS" set image deployment/sonarr "sonarr=$MIGRATE_NEWER_SONARR_IMAGE" >/dev/null ||
    { echo "could not pin the source's Sonarr newer than the chart"; fail=1; return 0; }
  got_image=$($K -n "$MIGRATE_LEGACY_NS" get deployment sonarr -o jsonpath='{.spec.template.spec.containers[0].image}')
  [ "$got_image" = "$MIGRATE_NEWER_SONARR_IMAGE" ] ||
    { echo "the source's Sonarr is pinned at ${got_image}, want ${MIGRATE_NEWER_SONARR_IMAGE}"; fail=1; return 0; }
  echo "  the source's Sonarr says it ran ${MIGRATE_NEWER_SONARR_IMAGE}, newer than the chart's"

  # The library database is closed now, the only state a migration may see it in:
  # Plex keeps a connection pool and a -wal beside it. The rows go in with Plex's
  # own shell, out of the same pinned image the runner Job will run.
  log "seeding the source Plex's library database: Plex's own schema, and the rows a library holds"
  migrate_seed_plex "$src/var/data/plex" || { fail=1; return 0; }
  migrate_seed_plex_token "$src/var/data/plex" || { fail=1; return 0; }
  migrate_source_plex_covers "$src/var/data/plex" || { fail=1; return 0; }

  # ---- the final snapshot --------------------------------------------------
  cutover() { # cutover <out>
    local out=$1; shift
    box_migrate migrate cutover --replace-cluster --yes --out "$out" \
      --kubeconfig "$WORK/kubeconfig" --namespace "$MIGRATE_LEGACY_NS" --root / \
      --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
      --values "$WORK/values.yaml" --grant "$WORK/grant.yaml" \
      --record "$WORK/cluster.yaml" "$@"
  }

  log "box migrate cutover --replace-cluster: the final snapshot, the reset recipe, the next command"
  if ! cutover "$snapshot" >"$WORK/cutover.txt" 2>&1; then
    cat "$WORK/cutover.txt"; fail=1; return 0
  fi
  cat "$WORK/cutover.txt"
  # kind's kubelet reports a plain upstream version with no +k0s/+k3s marker, so
  # box cannot tell how this cluster was installed and says so rather than print a
  # k0s reset for a cluster nobody proved is k0s.
  grep -q "remove this cluster the way it was installed" "$WORK/cutover.txt" ||
    { echo "the replace path printed no teardown the operator can check"; fail=1; }
  # The next command, as one a person copies.
  grep -qE '^  \$ box migrate apply( | \\)' "$WORK/cutover.txt" ||
    { echo "the replace path did not name the command that finishes the job:"; tail -6 "$WORK/cutover.txt"; fail=1; }
  grep -qF "$(basename "$snapshot")" "$WORK/cutover.txt" ||
    { echo "the command the replace path prints names no snapshot"; fail=1; }
  [ -f "$snapshot" ] ||
    { echo "cutover took no final snapshot at ${snapshot}"; fail=1; return 0; }
  # One file, root-only: it holds the source's API keys and Plex's token.
  [ "$(stat -c '%a' "$snapshot")" = 600 ] ||
    { echo "the snapshot is $(stat -c '%a' "$snapshot"), want 600"; fail=1; }
  # The plan, the report, the manifests and every config are inside it.
  tar -xzOf "$snapshot" plan.yaml >"$WORK/plan.yaml" 2>/dev/null ||
    { echo "the snapshot holds no plan.yaml"; fail=1; return 0; }
  tar -xzOf "$snapshot" report.txt >"$WORK/report.txt" 2>/dev/null ||
    { echo "the snapshot holds no report.txt"; fail=1; return 0; }
  report="$WORK/report.txt"
  rows_of "$report" >"$WORK/report-rows.txt"
  for instance in qbittorrent $MIGRATE_ARRS plex autobrr qui pbh tautulli; do
    source=$instance
    grep -qE "^  ${instance} +from ${source} .*config " "$WORK/report-rows.txt" ||
      { echo "the report does not name ${instance}, and the source runs it:"; grep -E "^  ${instance} " "$WORK/report-rows.txt" || true; fail=1; }
    tar -tzf "$snapshot" "config/${instance}/" >/dev/null 2>&1 ||
      { echo "the snapshot carries no config tree for ${instance}"; fail=1; }
  done
  # The data root and the two directories the run renames into box's layout.
  grep -qE '^  root +/.*' "$WORK/report-rows.txt" ||
    { echo "the report does not name the data root:"; sed -n '/^data$/,/^$/p' "$report"; fail=1; }
  grep -qE "^  mount ${MIGRATE_SECOND_MOUNT} +${MIGRATE_SECOND_DIR}/Movies · → /data/${MIGRATE_SECOND_MOUNT} · copies on import" "$WORK/report-rows.txt" ||
    { echo "the report does not name the second-filesystem mount:"; sed -n '/^data$/,/^$/p' "$report"; fail=1; }
  grep -qE '^  renames +Downloads → downloads · library → media$' "$WORK/report-rows.txt" ||
    { echo "the report does not name the two directories the run renames:"; sed -n '/^data$/,/^$/p' "$report"; fail=1; }
  # The page beside the snapshot is the one inside it, from one builder.
  report_file="${snapshot%.tar.gz}-report.txt"
  [ -f "$report_file" ] ||
    { echo "cutover wrote no report beside the snapshot"; fail=1; }
  [ "$(stat -c '%a' "$report_file" 2>/dev/null || echo none)" = 600 ] ||
    { echo "the report beside the snapshot is mode $(stat -c '%a' "$report_file" 2>/dev/null || echo none), want 600"; fail=1; }
  cmp -s "$report_file" "$report" ||
    { echo "the report beside the snapshot is not the one inside it"; fail=1; }
  # Plex's snapshot is its state, and on a host that can name itself its bulk stays
  # where the cutover read it: apply copies the Metadata/Media trees from there, on
  # this machine, so they are never written into the archive. A host with no
  # machine-id cannot be told from another one, so the tree travels instead. The
  # Cache and the marker beside Plex's home stay out either way -- a Plex snapshot
  # is Plex's home, not the config mount.
  plex_source="${src}/var/data/plex"
  plex_config="config/plex/Library/Application Support/Plex Media Server"
  host_id=$(cat /etc/machine-id 2>/dev/null || true)
  tar -tzf "$snapshot" >"$WORK/snapshot-entries.txt" 2>/dev/null ||
    { echo "the snapshot's entries cannot be listed"; fail=1; return 0; }
  for carried in "${plex_config}/Preferences.xml" \
                 "${plex_config}/Plug-in Support/Databases/com.plexapp.plugins.library.db"; do
    grep -qxF "$carried" "$WORK/snapshot-entries.txt" ||
      { echo "the snapshot carries no ${carried}: Plex starts on its state"; fail=1; }
  done
  for left in "${plex_config}/${PLEX_LEFT_CACHE}" "config/plex/.s5n-e2e-source"; do
    if grep -qxF "$left" "$WORK/snapshot-entries.txt"; then
      echo "the snapshot carries ${left}, and a Plex snapshot is its home and nothing it rebuilds"; fail=1
    fi
  done
  if [ -n "$host_id" ]; then
    grep -qE "^ +carry: reference$" "$WORK/plan.yaml" ||
      { echo "the plan does not say Plex's whole data stays on this host:"; sed -n '/plex:/,/paths:/p' "$WORK/plan.yaml"; fail=1; }
    grep -qF " path: ${plex_source}" "$WORK/plan.yaml" ||
      { echo "the plan does not record the directory Plex's data is in:"; sed -n '/plex:/,/paths:/p' "$WORK/plan.yaml"; fail=1; }
    grep -qE "^ +fingerprint: [0-9a-f]{64}$" "$WORK/plan.yaml" ||
      { echo "the plan records no fingerprint of the tree apply copies:"; sed -n '/plex:/,/paths:/p' "$WORK/plan.yaml"; fail=1; }
    grep -qF "machineID: ${host_id}" "$WORK/plan.yaml" ||
      { echo "the plan does not record this host's machine-id"; grep -n "machineID" "$WORK/plan.yaml" || true; fail=1; }
    for left in "${plex_config}/${PLEX_CARRIED_POSTER}" "${plex_config}/${PLEX_CARRIED_BIF}"; do
      if grep -qxF "$left" "$WORK/snapshot-entries.txt"; then
        echo "the snapshot carries ${left}, and a same-host cutover leaves Plex's tree where it is"; fail=1
      fi
    done
    # Said once, in the report the snapshot holds: a decision the operator reads in
    # full is a page line, not a screen row (rule 7).
    [ "$(grep -cF -- "stays at ${plex_source} on this host, and the run that applies this snapshot here copies it from there" "$WORK/report-rows.txt")" = 1 ] ||
      { echo "the snapshot's report does not say once where Plex's data stays ($(grep -cF "stays at" "$WORK/report-rows.txt" || true) times):"; grep -F "stays at" "$WORK/report-rows.txt" || true; fail=1; }
    # The state alone is what it carries, with the tree's size and where it is; the
    # apps row counts the whole of it.
    grep -qF -- "carried Preferences.xml and its databases; its whole data (" "$WORK/report-rows.txt" ||
      { echo "the report does not say what Plex's snapshot carries:"; grep -E "^  plex " "$WORK/report-rows.txt" || true; fail=1; }
    grep -qE "^  plex +.*carries its whole data · [0-9.]+ (bytes|KiB|MiB|GiB) stays at ${plex_source} on this host$" "$WORK/report-rows.txt" ||
      { echo "the apps row does not say how much of Plex stays where:"; grep -E "^  plex " "$WORK/report-rows.txt" || true; fail=1; }
    if grep -qF "stays at ${plex_source} on this host" "$WORK/cutover.txt"; then
      echo "the cutover put the note about Plex's data on the screen, and the report is the page that holds it"; fail=1
    fi
    echo "  plex: $(du -sb "$plex_source" | cut -f1) bytes of config tree stayed on this host, the snapshot is $(stat -c %s "$snapshot") bytes"
  else
    echo "  this host has no /etc/machine-id, so Plex's tree travels in the snapshot"
    grep -qE "^ +carry: full$" "$WORK/plan.yaml" ||
      { echo "a host that cannot name itself did not carry Plex's data:"; sed -n '/plex:/,/paths:/p' "$WORK/plan.yaml"; fail=1; }
    for carried in "${plex_config}/${PLEX_CARRIED_POSTER}" "${plex_config}/${PLEX_CARRIED_BIF}"; do
      grep -qxF "$carried" "$WORK/snapshot-entries.txt" ||
        { echo "the snapshot carries no ${carried}, and this host cannot leave it behind"; fail=1; }
    done
    [ "$(rows_of "$report" | grep -cF -- "carried its whole data -- metadata, artwork, thumbnails and its databases")" = 1 ] ||
      { echo "the snapshot's report does not say once what Plex's snapshot carries"; fail=1; }
  fi
  grep -q 'service: qbittorrent\.legacy' "$WORK/plan.yaml" ||
    { echo "the plan has no host rule for the source's qbittorrent Service"; fail=1; }
  # Nothing unsettled reaches the install silently: the report names every decision
  # box made without asking, and the unattended run lists them on its last screen.
  grep -q "^checks$" "$report" ||
    { echo "the snapshot's report carries no checks section"; fail=1; }
  grep -qE "^  plex +checked at apply · its database is only readable through its own image" "$WORK/report-rows.txt" ||
    { echo "the report does not name Plex's database as checked at apply:"; sed -n '/^checks$/,/^$/p' "$report"; fail=1; }
  # The screen is the count of defaults taken; the report names each one.
  grep -qE '^! defaults +[0-9]+ defaults? taken · the report names each one$' "$WORK/cutover.txt" ||
    { echo "the unattended cutover did not say how many defaults it took:"; tail -20 "$WORK/cutover.txt"; fail=1; }
  # Plex's entrypoint writes /transcode into Preferences.xml, which no mount of the
  # source gives a rule; discovery maps it onto itself and the plan applies.
  grep -qF 'from: /transcode' "$WORK/plan.yaml" ||
    { echo "the plan has no rule for Plex's /transcode, and apply refuses a stored path no rule covers"; fail=1; }
  [ "$fail" = 0 ] || return 0
  # Nothing of the snapshot was made in the system's temporary directory: the
  # extraction, the checks' copies and the databases all live beside the snapshot.
  left=$(find "$BOX_TMP" -mindepth 1 -print 2>/dev/null | head -5) || true
  if [ -n "$left" ]; then
    echo "box left these in \$TMPDIR, and a migrate run keeps nothing there:"
    printf '%s\n' "$left" | sed 's/^/    /'
    fail=1
  else
    echo "  \$TMPDIR (${BOX_TMP}) held nothing of the snapshot"
  fi
  [ "$fail" = 0 ] || return 0

  # ---- the rehearsal box: a cluster of its own, the lock, and its proof ----
  # A rehearsal never adopts data, so the source's tree goes aside and the data root
  # stays empty (the PV's hostPath has to exist in the node). It runs on a second
  # cluster -- the same host, another node name -- which is disposable: the real
  # install runs on a fresh cluster after it, and the source's tree goes back first.
  log "the rehearsal box: the source's data aside, its own cluster, the locked apply"
  mv "$src/var/data" "$WORK/source-data" ||
    { echo "could not move the source's data aside for the rehearsal"; fail=1; return 0; }
  mkdir -p "$src/var/data"
  # The host's tmpfs copy is source data too; the node keeps its own copy for the
  # migrated pod, and the rehearsal has no data on either filesystem.
  rm -rf "$MIGRATE_SECOND_DIR/Movies"
  if ! rehearsal_box; then fail=1; fi
  rehearsal_cleanup "$src"
  [ "$fail" = 0 ] || return 0

  # ---- a fresh cluster, with box's roots bound in --------------------------
  # box never removes a cluster it did not install: the operator's cut-over does.
  log "deleting the source cluster (the host directories stay) and creating a fresh one"
  $KIND delete cluster --name "$CLUSTER" >/dev/null
  $KIND create cluster --name "$CLUSTER" --config "$KIND_CONFIG" --wait 120s
  $KIND load docker-image --name "$CLUSTER" "$IMAGE" "$PREP_IMAGE" >/dev/null
  $KIND get kubeconfig --name "$CLUSTER" >"$WORK/kubeconfig"
  # The login's state directory lives on this node's filesystem, new a minute ago:
  # the same seeding the scenario preamble does.
  docker exec -i "${CLUSTER}-control-plane" bash -c '
    mkdir -p /var/lib/s5n/authelia
    cat >/var/lib/s5n/authelia/users_database.yml
    chown -R 65532:65532 /var/lib/s5n/authelia
    chmod 700 /var/lib/s5n/authelia
    chmod 600 /var/lib/s5n/authelia/users_database.yml
  ' <"$WORK/users_database.yml"
  # What `box configure` creates: the config root, owned by the seedbox's user. With no
  # app on it creates no app directory -- migrate moves those in.
  node_root "$CLUSTER" "chown '$puid:$pgid' '$CONFIG_PATH'" || {
    echo "could not give the config root to ${puid}:${pgid}"; fail=1; return 0; }
  # The second filesystem's directory in the new node: the migrated torrent's file is
  # there, so qBittorrent reads it at /data/${MIGRATE_SECOND_MOUNT}.
  node_root "$CLUSTER" "mkdir -p '$MIGRATE_SECOND_DIR/Movies' '$DATA_PATH/${MIGRATE_SECOND_MOUNT}' && cp '$WORK/source/$MIGRATE_TORRENT_NAME' '$MIGRATE_SECOND_DIR/Movies/' && chown -R '${puid}:${pgid}' '$MIGRATE_SECOND_DIR' '$DATA_PATH/${MIGRATE_SECOND_MOUNT}' && chmod -R a+rX '$MIGRATE_SECOND_DIR'" || {
    echo "could not seed the second filesystem in the new node"; fail=1; return 0; }

  # Nothing may have prepared the data categories: an existing `downloads` or
  # `media` would hide a rename that never ran.
  for d in "$DATA_PATH/downloads" "$DATA_PATH/media"; do
    if [ -e "$d" ]; then
      echo "${d} exists before the install: the source is not in the layout migrate expects"; fail=1
    fi
  done
  [ "$fail" = 0 ] || return 0

  # ---- the installer: one command on a host with no box -------------------
  # No record and no platform: migrate apply runs bootstrap's decision and platform
  # apply, then configure's flow answered from the plan (apps off, data root and owner
  # from the plan) asking only for the four a plan cannot know, then adopts.
  log "box migrate apply: the installer on a host with no box, then the adoption"
  # As root, in a container: a real host runs it as root, and that is what the
  # assertions after it are about. --unit-dir keeps the timer's files off systemd.
  MIGRATE_UNITS="$WORK/migrate-units"
  apply_migrate() { # apply_migrate <transcript> [extra flags...]
    local transcript=$1; shift
    box_root "$CLUSTER" migrate apply "$snapshot" --yes --host-guard-plan-only --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
      --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
      --kubeconfig "$WORK/kubeconfig" --record "$WORK/cluster.yaml" \
      --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
      --config-path "$CONFIG_PATH" --box-namespace "$NS" --paths-in-node --unit-dir "$MIGRATE_UNITS" \
      "$@" >"$transcript" 2>&1
  }
  # The version column's one refusal: an older app would read a newer database, so
  # the run stops before anything moves, says both versions, and names --yolo.
  log "box migrate apply: a downgrade refuses, before anything moves"
  refuse_started=$SECONDS
  if apply_migrate "$WORK/apply-downgrade.txt"; then
    echo "migrate apply ran a release older than the source's config without --yolo"; fail=1; return 0
  fi
  # The refusal is read from the snapshot and the chart alone, so it takes seconds;
  # the platform's two minutes of Helm releases come after it.
  refuse_took=$((SECONDS - refuse_started))
  echo "  the refusal took ${refuse_took}s"
  [ "$refuse_took" -lt 90 ] ||
    { echo "a refused downgrade took ${refuse_took}s, and the platform layer alone is two minutes: something before the refusal is doing the install's work"; fail=1; }
  cat "$WORK/apply-downgrade.txt"
  grep -qE '^✗ sonarr +9\.9\.9 → 5\.0$' "$WORK/apply-downgrade.txt" ||
    { echo "the refusal does not name the app and both versions:"; tail -12 "$WORK/apply-downgrade.txt"; fail=1; }
  grep -qE "^ +s5n's version is older, so it may not start$" "$WORK/apply-downgrade.txt" ||
    { echo "the refusal does not say what is wrong"; tail -12 "$WORK/apply-downgrade.txt"; fail=1; }
  grep -qE '^  \$ box migrate apply ' "$WORK/apply-downgrade.txt" ||
    { echo "the refusal does not print the command that runs it anyway:"; tail -12 "$WORK/apply-downgrade.txt"; fail=1; }
  grep -qF -- '--yolo' "$WORK/apply-downgrade.txt" ||
    { echo "the command the refusal prints does not carry --yolo"; fail=1; }
  grep -qE '^· nothing has moved$' "$WORK/apply-downgrade.txt" ||
    { echo "the refusal does not say that nothing has moved:"; tail -12 "$WORK/apply-downgrade.txt"; fail=1; }
  for left in "$WORK/cluster.yaml" "$WORK/grant.yaml"; do
    [ ! -e "$left" ] || { echo "a refused downgrade wrote ${left}"; fail=1; }
  done
  # Nothing of the platform was installed to reach the refusal: a refusal that
  # installed cert-manager or Envoy first spent two minutes on a host it said no to.
  for ns in cert-manager envoy-gateway-system metallb-system; do
    if $K get namespace "$ns" >/dev/null 2>&1; then
      echo "a refused downgrade left the platform's ${ns} namespace on the cluster"; fail=1
    fi
  done
  if $K -n s5n-gateway get gateway s5n >/dev/null 2>&1; then
    echo "a refused downgrade wrote box's Gateway"; fail=1
  fi
  if grep -qE '^apps +carries' "$WORK/apply-downgrade.txt"; then
    echo "a refused run showed the plan as if it were to be applied"; fail=1
  fi
  # --yolo accepts that word, and the downgrade then goes ahead as a row that needs
  # the operator.
  if ! apply_migrate "$WORK/apply-migrate.txt" --yolo; then
    cat "$WORK/apply-migrate.txt"
    # A wiring step that failed on an app's answer is not diagnosable from box's line.
    $K -n "$NS" get pods >&2 || true
    $K -n "$NS" logs statefulset/plex --tail=60 >&2 2>/dev/null || true
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.summary\.txt}' >&2 2>/dev/null || true
    fail=1; return 0
  fi
  cat "$WORK/apply-migrate.txt"
  # The run's own page, beside the snapshot: every row in full, 0600 like its
  # neighbours, and no secret in it.
  apply_report="${snapshot%.tar.gz}-apply-report.txt"
  [ -f "$apply_report" ] ||
    { echo "migrate apply wrote no report beside the snapshot"; fail=1; }
  [ "$(stat -c '%a' "$apply_report" 2>/dev/null || echo none)" = 600 ] ||
    { echo "the run's report is mode $(stat -c '%a' "$apply_report" 2>/dev/null || echo none), want 600"; fail=1; }
  # The page is the root run's 0600 file, read through the node's root.
  config_read "$CLUSTER" "$apply_report" >"$WORK/apply-page.txt" 2>/dev/null ||
    { echo "could not read the run's report"; fail=1; }
  rows_of "$WORK/apply-page.txt" >"$WORK/apply-report-rows.txt" 2>/dev/null || true
  # Neither page holds a password or an API key: paths and addresses only.
  for secret in "$(cat "$WORK/authelia-password" 2>/dev/null || true)" \
                "$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)" \
                "$(cat "$WORK/source/${MIGRATE_RADARR_INSTANCE}.key" 2>/dev/null || true)"; do
    [ -n "$secret" ] || continue
    if grep -qF -- "$secret" "$WORK/apply-page.txt" "$report_file"; then
      echo "a migration report holds a secret: a password or an API key is in $(grep -lF -- "$secret" "$WORK/apply-page.txt" "$report_file" | head -1)"
      fail=1
    fi
  done
  rows_of "$WORK/apply-migrate.txt" >"$WORK/apply-migrate-rows.txt" 2>/dev/null || true
  # The one confirm comes before anything is installed, because an answer of no
  # must leave the host with no cluster, no platform and no grant.
  confirm_at=$(grep -n '^nothing is installed yet: this run installs' "$WORK/apply-migrate.txt" | head -1 | cut -d: -f1) || true
  install_at=$(grep -nE '^(decision|chart): |^✓ chart ' "$WORK/apply-migrate.txt" | head -1 | cut -d: -f1) || true
  if [ -z "$confirm_at" ]; then
    echo "the confirm does not say the run has installed nothing yet"; fail=1
  elif [ -z "$install_at" ]; then
    echo "the run recorded no install at all, so its order cannot be read"; fail=1
  elif [ "$confirm_at" -ge "$install_at" ]; then
    echo "the confirm is not before the install (confirm line ${confirm_at}, first install line ${install_at})"; fail=1
  fi
  # Plex's check runs its own image, so its row says so above the install and the
  # count is filled in below it.
  if [ -n "$host_id" ]; then
    grep -qE "^  plex +[0-9.]+ (KiB|MiB|GiB) +[0-9.]+ +its whole data, [0-9.]+ (bytes|KiB|MiB|GiB) copied from ${plex_source} on this host · its databases are checked once Plex's image runs · keeps its Plex token$" \
      "$WORK/apply-migrate-rows.txt" ||
      { echo "the confirm does not say where Plex's data is copied from and when its databases are checked";
        grep -E "plex" "$WORK/apply-migrate-rows.txt" | head -5; fail=1; }
  else
    grep -qE "^  plex +[0-9.]+ (KiB|MiB|GiB) +[0-9.]+ +its whole data: metadata, artwork and thumbnails · its databases are checked once Plex's image runs · keeps its Plex token$" \
      "$WORK/apply-migrate-rows.txt" ||
      { echo "the confirm does not say what Plex's snapshot carries and when its databases are checked";
        grep -E "plex" "$WORK/apply-migrate-rows.txt" | head -5; fail=1; }
  fi
  # The version column: what the source ran against what the release runs. sonarr is
  # past the confirm's fold, so its downgrade pair is read on the page.
  grep -qE '^  sonarr +.*9\.9\.9 → [0-9][0-9.]* +↓' "$WORK/apply-report-rows.txt" ||
    { echo "the page does not carry the downgrade's two versions:";
      grep -E "^  sonarr" "$WORK/apply-report-rows.txt" | head -3; fail=1; }
  grep -qE '^  radarr +[0-9.]+ (KiB|MiB|GiB) +5\.20\.1 → [0-9][0-9.]*  ↑' "$WORK/apply-migrate-rows.txt" ||
    { echo "the confirm does not show the upgrade's two versions:";
      grep -E "^  radarr" "$WORK/apply-migrate-rows.txt" | head -3; fail=1; }
  grep -qE '^  pbh +[0-9.]+ (KiB|MiB|GiB) +7\.3 → [0-9][0-9.]*  ↑' "$WORK/apply-migrate-rows.txt" ||
    { echo "the confirm does not show PeerBanHelper's upgrade:";
      grep -E "^  pbh" "$WORK/apply-migrate-rows.txt" | head -3; fail=1; }
  # The source's qBittorrent is pinned to the schema the migration reads; the chart's
  # follows releases, so the row is one version or an upgrade, never a downgrade.
  grep -qE '^  qbittorrent +[0-9.]+ (KiB|MiB|GiB) +5\.3( {2,}|$| → [0-9][0-9.]*  ↑)' "$WORK/apply-migrate-rows.txt" ||
    { echo "the confirm does not show qBittorrent's version, or its move up:";
      grep -E "^  qbittorrent" "$WORK/apply-migrate-rows.txt" | head -3; fail=1; }
  grep -qE "^  ! sonarr +9\.9\.9 → [0-9][0-9.]* · s5n's version is older, so it may not start$" "$WORK/apply-migrate-rows.txt" ||
    { echo "--yolo did not carry the downgrade as a row that needs the operator:";
      grep -E "^  ! " "$WORK/apply-migrate-rows.txt" | head -5; fail=1; }
  # The page carries the same column the confirm showed.
  grep -qE '9\.9\.9 → [0-9][0-9.]* +↓' "$WORK/apply-report-rows.txt" ||
    { echo "the run's report does not carry the versions the confirm showed:";
      grep -iE "^  (sonarr|radarr|pbh|qbittorrent) " "$WORK/apply-page.txt" | head -5; fail=1; }
  grep -qE "^checked after the install$" "$WORK/apply-migrate.txt" ||
    { echo "the run does not report the check the confirm deferred"; fail=1; }
  # The confirm folds the tail of the app list into one row naming it.
  grep -qE '^  \+ [0-9]+ more  .*sonarr-4k' "$WORK/apply-migrate-rows.txt" ||
    { echo "the confirm folds the tail of the app list into no row naming it:";
      grep -E "^  (\+|sonarr)" "$WORK/apply-migrate-rows.txt" | head -5; fail=1; }
  # Every path the migration left in the config root belongs to the seedbox's user.
  migrate_assert_ownership "$CLUSTER" "$CONFIG_PATH" "$puid" "$pgid" || { fail=1; return 0; }
  # shellcheck disable=SC2086 # MIGRATE_ARRS is a list of app names, one argument each
  migrate_assert_ready "$CTX" qbittorrent $MIGRATE_ARRS autobrr qui pbh tautulli ||
    { fail=1; return 0; }
  box_files_back "$CLUSTER" "$CONFIG_PATH"
  # ---- the timer, which a real migrated box was missing --------------------
  # The install ends as bootstrap's does: once the release is in, the run schedules
  # the update timer for the record, grant and values it used.
  for unit in box-update.service box-update.timer; do
    [ -f "$MIGRATE_UNITS/$unit" ] ||
      { echo "migrate apply wrote no ${unit}: the box it installed would never update itself"; fail=1; continue; }
    unit_mode=$(stat -c '%a' "$MIGRATE_UNITS/$unit" 2>/dev/null || true)
    [ "$unit_mode" = 644 ] ||
      { echo "migrate apply's ${unit} is mode ${unit_mode}, want 644: systemd reads it, not root alone"; fail=1; }
  done
  exec_start=$(sed -n 's/^ExecStart=//p' "$MIGRATE_UNITS/box-update.service" 2>/dev/null | sed 's/[[:space:]]*$//' || true)
  echo "  ExecStart: ${exec_start}"
  want_exec="box update --timer --record ${WORK}/cluster.yaml --grant ${WORK}/grant.yaml --values ${WORK}/values.yaml"
  case "$exec_start" in
    */"$want_exec") : ;;
    *) echo "migrate apply's box-update.service runs '${exec_start}', want box update --timer for this run's record, grant and values"; fail=1 ;;
  esac
  grep -qE "^✓ updates +on · checked every 1h$" "$WORK/apply-migrate.txt" ||
    { echo "migrate apply did not say what it scheduled"; fail=1; }
  # The same unit bytes bootstrap writes, from the same code.
  for line in TimeoutStartSec=0 OnBootSec=10min OnUnitActiveSec=15min RandomizedDelaySec=10min WantedBy=timers.target; do
    grep -qxF "$line" "$MIGRATE_UNITS"/box-update.* 2>/dev/null ||
      { echo "migrate apply's units have no ${line}:"; cat "$MIGRATE_UNITS"/box-update.* 2>/dev/null | head -12; fail=1; }
  done
  # --unit-dir writes the files and starts nothing, as it does for bootstrap.
  if grep -q "systemctl" "$WORK/apply-migrate.txt"; then
    echo "--unit-dir ran systemctl: $(grep -m1 "systemctl" "$WORK/apply-migrate.txt")"; fail=1
  fi
  # The second apply below adopts into the box the install made, so both files stay.
  migrate_unit_state() {
    for unit in box-update.service box-update.timer; do
      printf '%s %s\n' "$unit" "$(stat -c '%y' "$MIGRATE_UNITS/$unit")"
    done
  }
  units_before=$(migrate_unit_state)
  # The install decided the port, and qBittorrent's own preferences must report it
  # even though the migrated config says 6881: the image reads
  # QBT_TORRENTING_PORT at every start.
  log "the torrent port: the install picked one for the band, and qBittorrent announces it"
  grep -qE '^· qbittorrent torrent port +picked +[0-9]+$' "$WORK/apply-migrate.txt" ||
    { echo "the migrate install did not say it picked a torrent port:";
      grep -i 'torrent port' "$WORK/apply-migrate.txt" || true; fail=1; }
  assert_torrent_port "the migrate install"
  # The snapshot it read, and the chart it installed, are both in the run log.
  migrate_logs=$(box_logs migrate-apply)
  [ -n "$migrate_logs" ] ||
    { echo "box migrate apply wrote no run log under ${BOX_LOG_DIR}"; find "${BOX_LOG_DIR}" -maxdepth 1 -name '*.log' 2>/dev/null | head; fail=1; }
  # shellcheck disable=SC2086 # the logs are a list of files
  grep -qhF "snapshot: ${snapshot} (final)" $migrate_logs ||
    { echo "the run's log does not name the snapshot it read"; fail=1; }
  if grep -qF "snapshot: ${snapshot} (final)" "$WORK/apply-migrate.txt"; then
    echo "the run put the snapshot's path on the screen, and it is the log's line"; fail=1
  fi
  # The screen names the release; the log carries the repository it came from, and
  # a run that pulled another release cannot print this version.
  grep -qE "^✓ chart +s5n ${CHART_VERSION}$" "$WORK/apply-migrate.txt" || {
    # shellcheck disable=SC2086 # the logs are a list of files
    grep -qhF "chart s5n ${CHART_VERSION} (${CHART_REPO}:${CHART_VERSION})" $migrate_logs ||
      { echo "box did not pull ${CHART_REPO}:${CHART_VERSION}"; fail=1; }
  }
  # The report says once what Plex's snapshot carried, and -- on the host that took
  # the cutover -- that the artwork came from the directory it left it in.
  if [ -n "$host_id" ]; then
    grep -qE "^  plex +carried Preferences\.xml and its databases; its whole data \([0-9.]+ (bytes|KiB|MiB|GiB)\) was copied from ${plex_source} on this host$" \
      "$WORK/apply-report-rows.txt" ||
      { echo "apply's report does not say what Plex's snapshot carried and where the rest was copied from";
        grep -E "plex" "$WORK/apply-report-rows.txt" | head -5; fail=1; }
  else
    grep -qE "^  plex +carried its whole data -- metadata, artwork, thumbnails and its databases -- except the caches, codecs, logs and crash reports Plex rebuilds or downloads again$" \
      "$WORK/apply-report-rows.txt" ||
      { echo "apply's report does not say what Plex's snapshot carried"; fail=1; }
  fi
  # The box went in with every app off, and the adoption is what switches them on;
  # the receipt for that empty release is ok.
  has_receipt "$WORK/apply-migrate.txt" ||
    { echo "box did not report a healthy receipt for the box the migration adopts into"; fail=1; }
  # The owner came from the plan (`source.owner`), not from whoever ran box.
  grep -qE "^  puid: ${puid}$" "$WORK/grant.yaml" ||
    { echo "the grant's puid is not the source's ${puid}:"; grep -n "puid" "$WORK/grant.yaml"; fail=1; }
  grep -qE "^  pgid: ${pgid}$" "$WORK/grant.yaml" ||
    { echo "the grant's pgid is not the source's ${pgid}:"; grep -n "pgid" "$WORK/grant.yaml"; fail=1; }
  # No klog line: box sets rest.NoWarnings on every config it hands out.
  if grep -qE '^[IWEF][0-9]{4} ' "$WORK/apply-migrate.txt"; then
    echo "box printed a klog line:"; grep -E '^[IWEF][0-9]{4} ' "$WORK/apply-migrate.txt" | head -3; fail=1
  fi
  # What the run said it would do before it did it: the renames, the kept keys, the
  # adoptions by id.
  grep -qE "^  ✓ data +Downloads → downloads · library → media$" "$WORK/apply-migrate-rows.txt" ||
    { echo "the plan does not say it renames the source's two data directories:";
      grep -E "^  ✓ data" "$WORK/apply-migrate-rows.txt" || true; fail=1; }
  grep -qE "^  ✓ library +4K/Movies → movies-4k · 4K/TV → tv-4k · Movies → movies · TV → tv$" \
    "$WORK/apply-migrate-rows.txt" ||
    { echo "the plan does not say it renames the library's own directories onto box's categories:";
      grep -E "^  ✓ library" "$WORK/apply-migrate-rows.txt" || true; fail=1; }
  # The rows a person checks are the page's too: the screen folds a long app list.
  for instance in $MIGRATE_ARRS; do
    grep -qE "^  ${instance} +.*keeps its API key$" "$WORK/apply-report-rows.txt" ||
      { echo "the plan did not say it keeps ${instance}'s API key"; fail=1; }
    grep -qE "^  ${instance} +.*keeps download client \"" "$WORK/apply-report-rows.txt" ||
      { echo "the plan did not say it adopts ${instance}'s download client by id"; fail=1; }
  done
  # Plex's token is the one credential that is not an app's own key.
  grep -qE "^  plex +.*keeps its Plex token$" "$WORK/apply-report-rows.txt" ||
    { echo "the plan did not say it keeps Plex's server token";
      grep -E "^  plex" "$WORK/apply-report-rows.txt" || true; fail=1; }
  # The pbh rewriter files the downloader under the source's key, and wiring has to
  # reconcile that id.
  grep -qE "^  pbh +.*keeps downloader \"${MIGRATE_PBH_DOWNLOADER}\"" \
    "$WORK/apply-report-rows.txt" ||
    { echo "the plan did not say it adopts PeerBanHelper's downloader ${MIGRATE_PBH_DOWNLOADER} by id"; fail=1; }
  has_receipt "$WORK/apply-migrate.txt" ||
    { echo "the apply the migration handed over to did not report a healthy receipt"; fail=1; }
  # Plex's rows are the ones only the runner Job can have rewritten; a count that is
  # off is a Job that read a different database.
  plex_row="its whole data, [0-9.]+ (bytes|KiB|MiB|GiB) copied from ${plex_source} on this host"
  [ -n "$host_id" ] || plex_row="its whole data: metadata, artwork and thumbnails"
  grep -qE "^  ✓ plex +[0-9.]+ (KiB|MiB|GiB) · [0-9.]+ · ${plex_row} · [1-9][0-9,]* paths · keeps its Plex token$" "$WORK/apply-migrate-rows.txt" ||
    { echo "the plan's Plex row does not say what it carries and count the paths the runner rewrote:"; grep -E "plex" "$WORK/apply-migrate-rows.txt" | head -5; fail=1; }
  # autobrr and qui allow exactly one account and box owns it, so the source's
  # becomes box's, under the name the operator used.
  for instance in autobrr qui; do
    grep -qE "^  ${instance} +.*account \"${MIGRATE_SOURCE_ACCOUNT}\" becomes s5n" \
      "$WORK/apply-report-rows.txt" ||
      { echo "the plan did not say ${instance}'s account ${MIGRATE_SOURCE_ACCOUNT} becomes box's own"; fail=1; }
  done
  # Tautulli's config.ini is rewritten where the app wrote it: the URL root, its own
  # login off, the Plex it was entered by hand as. A migration that read none of it
  # listed "copy 6 files" and nothing else.
  for want in "tautulli: config.ini General/http_root url base 1" \
              "tautulli: config.ini General/http_hash_password own login 1" \
              "tautulli: config.ini General/http_hashed_password own login 1" \
              "tautulli: config.ini PMS/pms_ssl tls 1" \
              "tautulli: config.ini PMS/pms_url url 1"; do
    grep -qF "$want" "$WORK/apply-rehearsal.txt" ||
      { echo "the plan does not say \"${want}\":"; grep -F "tautulli:" "$WORK/apply-rehearsal.txt" || true; fail=1; }
  done
  # The note is the app's, said once in the page; the key is a fact on its row.
  grep -qE "^  tautulli +its own login is switched off; you sign in through the box$" \
    "$WORK/apply-report-rows.txt" ||
    { echo "the plan does not say tautulli's own login is switched off:";
      grep -F "tautulli" "$WORK/apply-report-rows.txt" || true; fail=1; }
  grep -qE "^  tautulli +.*keeps its API key$" "$WORK/apply-report-rows.txt" ||
    { echo "the plan does not say tautulli keeps its API key"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- assertion 1b: qui's one qBittorrent instance, adopted ----------------
  # wiring must adopt the source's row, not create a second one: qui has no
  # uniqueness on name or host, so it would happily accept the duplicate.
  log "qui: the source's one qBittorrent instance, adopted and left as it was"
  qui_result=$(status_field "[s['result'] for s in d['steps'] if s['name']=='qui/instance'][0]" 2>/dev/null || echo missing)
  qui_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='qui/instance'][0]" 2>/dev/null || echo missing)
  echo "  qui/instance: ${qui_result} ${qui_detail}"
  [ "$qui_result" = ok ] ||
    { echo "the wiring Job did not settle qui's instance (${qui_result} ${qui_detail})"; fail=1; }
  case "$qui_detail" in
    updated | unchanged) ;;
    *) echo "qui/instance was ${qui_result} ${qui_detail}, want the source's instance adopted, not created"; fail=1 ;;
  esac
  qui_source_id=$(cat "$WORK/source/qui-instance-id") || true
  qui_owned=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.owned\.json}' 2>/dev/null |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["qui"]["instance"])' 2>/dev/null || true)
  if [ -z "$qui_source_id" ] || [ "$qui_owned" != "$qui_source_id" ]; then
    echo "owned.json records qui instance ${qui_owned:-nothing}, want the source's ${qui_source_id:-unknown}"; fail=1
  fi
  # The app's own list is the other half: one row, the release's qBittorrent,
  # still under the name the operator chose.
  QUI_BASE=/qui QUI_USER=s5n QBIT_URL=""
  read -r QUI_BASE QUI_USER QBIT_URL <<<"$(
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' |
      python3 -c 'import json, sys
cfg = json.load(sys.stdin)
print(cfg["qui"]["urlBase"], cfg["qui"]["username"], cfg["qbittorrent"]["url"])' 2>/dev/null || true)" || true
  QUI_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qui-password}' 2>/dev/null | base64 -d || true)
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  curl -sS -H "Cookie: ${QUI_COOKIE}" "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/" >"$WORK/qui-instances-migrate.json" 2>/dev/null || true
  port_forward_stop
  echo "  qui: POST ${QUI_BASE}/api/auth/login with the Secret's password: ${QUI_LOGIN_CODE}"
  [ "$QUI_LOGIN_CODE" = 200 ] ||
    { echo "qui refused the account box owns: $(head -c 200 "$WORK/qui-login.json" 2>/dev/null || true)"; fail=1; }
  python3 - "$WORK/qui-instances-migrate.json" "${QBIT_URL%/}" "$MIGRATE_QUI_INSTANCE" <<'PY' || fail=1
import json, sys
rows = json.load(open(sys.argv[1]))
want_host, want_name = sys.argv[2], sys.argv[3]
print("  qui holds %d instances, want exactly 1" % len(rows))
if len(rows) != 1:
    sys.exit(1)
row = rows[0]
print("  qui instance %s: %r -> %s (local filesystem access %s)"
      % (row.get("id"), row.get("name"), row.get("host"), row.get("hasLocalFilesystemAccess")))
if row.get("host") != want_host:
    sys.exit("  its host is %r, want the release's qBittorrent %r" % (row.get("host"), want_host))
if row.get("name") != want_name:
    sys.exit("  its name is %r, want the source's %r" % (row.get("name"), want_name))
PY

  # ---- assertion 1c: qui's Arr instances, the source's rows adopted ---------
  # The Job adopts the source's rows by address: qui's UNIQUE(type, base_url)
  # refuses a create at the release's address, so a Job that did not look would fail
  # the run. It records the source's ids, leaves the names, writes only the key.
  log "qui: the source's Arr rows, adopted and pointed at the release"
  QUI_BASE=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' |
    python3 -c 'import json, sys
cfg = json.load(sys.stdin)
print(cfg["qui"]["urlBase"])' 2>/dev/null || true)
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  curl -sS -H "Cookie: ${QUI_COOKIE}" "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/arr/instances" >"$WORK/qui-arr-migrate.json" 2>/dev/null || true
  QUI_ARR_SOURCE=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.owned\.json}' 2>/dev/null |
    python3 -c 'import json,sys
rec = json.load(sys.stdin)
print(" ".join("%s=%s" % (k, v) for k, v in sorted(((rec.get("qui") or {}).get("arrInstances") or {}).items())))' 2>/dev/null || true)
  QUI_ARR_PORTS=()
  for instance in $MIGRATE_ARRS; do
    QUI_ARR_PORTS+=("${instance}=$(release_port "$instance")")
  done
  echo "  owned.json Arr rows: ${QUI_ARR_SOURCE:-none}"
  [ "$QUI_LOGIN_CODE" = 200 ] ||
    { echo "qui refused the account box owns: $(head -c 200 "$WORK/qui-login.json" 2>/dev/null || true)"; fail=1; }
  python3 - "$WORK/qui-arr-migrate.json" "$WORK/source" "http://127.0.0.1:${PF_PORT}${QUI_BASE}" "$QUI_COOKIE" \
    "$QUI_ARR_SOURCE" "${QUI_ARR_PORTS[@]}" <<'PY' || fail=1
import json, os, sys, urllib.error, urllib.request

path, work, base, cookie, owned, *specs = sys.argv[1:]
ports = dict(spec.split("=", 1) for spec in specs)
recorded = dict(pair.split("=", 1) for pair in owned.split()) if owned else {}
rows = json.load(open(path, encoding="utf-8"))
problems = []
if len(rows) != len(ports):
    problems.append("qui holds %d Arr instances for %d Arrs on the box: %s"
                    % (len(rows), len(ports), [r.get("base_url") for r in rows]))
for instance, port in sorted(ports.items()):
    want = "http://%s:%s/%s" % (instance, port, instance)
    match = [r for r in rows if r.get("base_url") == want]
    if not match:
        problems.append("%s: no row at %s, so the source's row was not the one adopted"
                        % (instance, want))
        continue
    row = match[0]
    try:
        with open(os.path.join(work, "qui-arr-%s.id" % instance)) as fh:
            source_id = fh.read().strip()
        with open(os.path.join(work, "qui-arr-%s.name" % instance)) as fh:
            source_name = fh.read().strip()
    except OSError:
        source_id, source_name = "", ""
    if source_id and recorded.get(instance) != source_id:
        problems.append("%s: owned.json records %r, want the source's row %s"
                        % (instance, recorded.get(instance), source_id))
    if source_name and row.get("name") != source_name:
        problems.append("%s: the row is named %r, want the source's %r"
                        % (instance, row.get("name"), source_name))
    if source_id and recorded.get(instance) != source_id:
        problems.append("%s: owned.json records %r, want the source's row %s"
                        % (instance, recorded.get(instance), source_id))
    request = urllib.request.Request(
        "%s/api/arr/instances/%d/test" % (base, row["id"]), data=b"", method="POST",
        headers={"Cookie": cookie, "X-Requested-With": "XMLHttpRequest"})
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            tested = json.loads(response.read() or b"{}")
    except urllib.error.HTTPError as err:
        problems.append("%s: qui's test answered %d: %s" % (instance, err.code, err.read()[:200]))
        continue
    print("  qui Arr %s: %r -> %s (id %s), test: %s"
          % (instance, row.get("name"), row.get("base_url"), row.get("id"), tested))
    if not tested.get("success"):
        problems.append("%s: qui cannot reach the release's Arr: %s" % (instance, tested.get("error")))
    if not row.get("enabled"):
        problems.append("%s: the row the source had enabled is disabled" % instance)
if problems:
    print("\n".join("  " + problem for problem in problems))
    sys.exit(1)
PY
  port_forward_stop

  # ---- assertion 1: healthy, on the chart's own images ---------------------
  log "the migrated apps are ready on the chart's images"
  for instance in qbittorrent $MIGRATE_ARRS autobrr qui pbh tautulli; do
    app=${instance%%-*}
    expected=$(chart_image "$app") || { echo "could not read the chart's ${app} pin"; fail=1; return 0; }
    wait_image_ready "${instance}-0" "$expected" ||
      { echo "${instance}-0 is not ready on the chart's ${expected} (it runs $(pod_image "${instance}-0" || true))"; fail=1; }
  done
  [ "$fail" = 0 ] || return 0

  # ---- assertion 1b-bis: autobrr's one client per Arr instance -------------
  # A Job that found a client by name alone made a second set beside the source's,
  # every one enabled, while the operator's filters kept pointing at the untouched
  # rows. The source's ids are what proves which rows are here now.
  log "autobrr: one client per Arr instance, on the source's own rows"
  read -r AUTOBRR_BASE AUTOBRR_USER <<<"$(
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' |
      python3 -c 'import json, sys
cfg = json.load(sys.stdin)
print(cfg["autobrr"]["urlBase"], cfg["autobrr"]["username"])' 2>/dev/null || true)" || true
  AUTOBRR_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.autobrr-password}' 2>/dev/null | base64 -d || true)
  port_forward autobrr-0 7474 || fail=1
  autobrr_session "$AUTOBRR_BASE" "$WORK/autobrr-migrate.jar"
  curl -sS -b "$WORK/autobrr-migrate.jar" "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/downloaders" >"$WORK/autobrr-migrate.json" 2>/dev/null || true
  port_forward_stop
  echo "  autobrr: POST ${AUTOBRR_BASE}/api/auth/login with the Secret's password: ${AUTOBRR_LOGIN_CODE}"
  [ "$AUTOBRR_LOGIN_CODE" = 204 ] ||
    { echo "autobrr refused the account box owns (${AUTOBRR_LOGIN_CODE})"; fail=1; }
  AUTOBRR_PORTS=()
  for instance in $MIGRATE_ARRS; do
    AUTOBRR_PORTS+=("${instance}=$(release_port "$instance")")
  done
  python3 - "$WORK/autobrr-migrate.json" "$WORK/source" "$MIGRATE_ARRS" "${QBIT_URL%/}" \
    "${AUTOBRR_PORTS[@]}" <<'PY' || fail=1
import json, os, sys

path, work, arrs, qbit_url = sys.argv[1:5]
ports = dict(arg.split("=", 1) for arg in sys.argv[5:])
kinds = {"sonarr": "SONARR", "radarr": "RADARR"}

def source_id(instance):
    try:
        with open(os.path.join(work, "autobrr-%s.client-id" % instance)) as fh:
            return fh.read().strip()
    except FileNotFoundError:
        return ""

with open(path) as fh:
    rows = json.load(fh)

print("  autobrr holds: %s"
      % ", ".join("%s(%s)" % (r.get("name"), r.get("type")) for r in rows))
problems = []
want = len(arrs.split()) + 1
if len(rows) != want:
    problems.append("autobrr holds %d clients, want %d (qBittorrent + one per Arr)"
                    % (len(rows), want))

by_id = {str(row.get("id")): row for row in rows}
for instance in arrs.split():
    kind = kinds[instance.split("-")[0]]
    host = "http://%s:%s/%s" % (instance, ports[instance], instance)
    want_id = source_id(instance)
    row = by_id.get(want_id)
    if row is None:
        problems.append("the source's %s client (id %s) is not here"
                        % (instance, want_id or "unknown"))
        continue
    if row.get("type") != kind:
        problems.append("the client at id %s is a %s, want %s"
                        % (want_id, row.get("type"), kind))
    if (row.get("host") or "").rstrip("/") != host:
        problems.append("the %s client dials %r, want %r" % (instance, row.get("host"), host))
    if not row.get("enabled"):
        problems.append("the %s client is switched off" % row.get("name"))
    print("  %s: id %s %r -> %s" % (instance, want_id, row.get("name"), row.get("host")))

qbit_id = source_id("qbittorrent")
qbit = by_id.get(qbit_id)
if qbit is None:
    problems.append("the source's qBittorrent client (id %s) is not here" % (qbit_id or "unknown"))
elif qbit.get("type") != "QBITTORRENT":
    problems.append("the client at id %s is a %s, want QBITTORRENT" % (qbit_id, qbit.get("type")))
elif (qbit.get("host") or "").rstrip("/") != qbit_url:
    problems.append("the qBittorrent client dials %r, want the release's %r"
                    % (qbit.get("host"), qbit_url))
else:
    print("  qBittorrent: id %s %r -> %s" % (qbit_id, qbit.get("name"), qbit.get("host")))

# Two enabled clients at one address are the duplicate this migration must not leave.
seen = {}
for row in rows:
    key = (row.get("type"), (row.get("host") or "").rstrip("/"))
    seen.setdefault(key, []).append(row.get("id"))
for (kind, host), ids in seen.items():
    if len(ids) > 1:
        problems.append("%d %s clients dial %s (ids %s)"
                        % (len(ids), kind, host, ", ".join(str(i) for i in ids)))

if problems:
    sys.exit("\n  ".join(["autobrr:"] + problems))
PY
  # The ids the Job now owns are the source's, so the next run finds them unasked.
  for instance in $MIGRATE_ARRS; do
    want=$(cat "$WORK/source/autobrr-${instance}.client-id") || true
    got=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.owned\.json}' 2>/dev/null |
      python3 -c 'import json, sys
rec = json.load(sys.stdin)
print(((rec.get("autobrr") or {}).get("clients") or {}).get(sys.argv[1], ""))' "$instance" 2>/dev/null || true)
    if [ -z "$want" ] || [ "$got" != "$want" ]; then
      echo "owned.json records autobrr's ${instance} client as ${got:-nothing}, want the source's ${want:-unknown}"; fail=1
    fi
  done

  # ---- assertion 1c: the apps box's own init containers write into ---------
  # Migrated autobrr and qui had an account of their own name, and migrated pbh a
  # config older than its privacy setting: the init containers took those shapes as
  # they were, and all three pods being Ready is what says so.
  log "the migrated accounts signed in, and pbh's analytics switch"
  for step in autobrr/login qui/login; do
    result=$(status_field "[s['result'] for s in d['steps'] if s['name'] == '${step}']") || true
    [ "$result" = "['ok']" ] ||
      { echo "the wiring Job did not sign in to ${step%%/*}: the receipt says ${result:-nothing}"; fail=1; }
  done
  # The file is the seedbox's user's, so it is read through the node's root.
  pbh_conf=$(config_read "$CLUSTER" "$CONFIG_PATH/pbh/config/config.yml") || {
    echo "could not read the migrated PeerBanHelper config"; fail=1; }
  grep -qx '  analytics: false' <<<"$pbh_conf" ||
    { echo "the migrated PeerBanHelper's config does not say analytics: false:"; sed -n '/^privacy:/,+4p' <<<"$pbh_conf"; fail=1; }
  # The app ran its own config migrations on the first start, rather than being
  # told the file is newer than it is.
  pbh_version=$(sed -n 's/^config-version: *//p' <<<"$pbh_conf") || true
  [ "${pbh_version:-0}" -ge 41 ] ||
    { echo "the migrated PeerBanHelper's config is at version ${pbh_version:-none}, and its own migrations did not run"; fail=1; }
  echo "  pbh's config is at version ${pbh_version} and still says analytics: false"

  # ---- assertion 1d: Tautulli, on the config its own app wrote --------------
  # Tautulli's code folds every config.ini key to lower case, so a rewriter looking
  # for HTTP_ROOT matches nothing on a real install. What is asserted is the app's
  # own answer under the chart's prefix, the file it answers from, and the steps.
  log "Tautulli: the config.ini the box holds, the API under its prefix, and the receipt's two steps"
  tautulli_conf=$(config_read "$CLUSTER" "$CONFIG_PATH/tautulli/config.ini") || true
  [ -n "$tautulli_conf" ] || { echo "the box holds no ${CONFIG_PATH}/tautulli/config.ini"; fail=1; }
  if [ -n "$tautulli_conf" ]; then
    # The chart's prefix, whatever the source's file said.
    grep -qE '^http_root = *"?/?tautulli"?$' <<<"$tautulli_conf" ||
      { echo "the box's Tautulli config.ini does not carry the chart's URL root: $(sed -n '/^http_root/p' <<<"$tautulli_conf")"; fail=1; }
    # Its own login is off. 2.19 also decides that from two switches: without
    # first_run_complete it mints itself a password, without allow_public_no_password
    # it refuses the Gateway's forwarded request -- so both must be in the file, or
    # the first restart puts the password back.
    for want in "^http_username = *(\"\"|'')?$" "^http_password = *(\"\"|'')?$" \
                "^http_hash_password = *0$" "^http_hashed_password = *0$" "^http_basic_auth = *0$" \
                "^first_run_complete = *1$" "^allow_public_no_password = *1$"; do
      grep -qE "$want" <<<"$tautulli_conf" ||
        { echo "the box's Tautulli config.ini has not switched its own login off: $(grep -E '^http_|^first_run|^allow_public' <<<"$tautulli_conf" | tr '\n' ' ')"; fail=1; }
    done
    for want in "pms_ssl = 0" "pms_url = http://plex:32400"; do
      grep -qx "$want" <<<"$tautulli_conf" ||
        { echo "the box's Tautulli config.ini has no \"${want}\""; fail=1; }
    done
    # The app's spelling, kept: the rewriter edits values, never key names.
    if grep -q '[A-Z]' < <(sed -n 's/^\([^ ]*\) = .*/\1/p' <<<"$tautulli_conf"); then
      echo "the box's Tautulli config.ini gained a key with a capital in it, and the app writes and reads lower-case ones only:"
      sed -n 's/^\([^ ]*\) = .*/\1/p' <<<"$tautulli_conf" | grep '[A-Z]' | head -3 | sed 's/^/    /'
      fail=1
    fi
  fi
  # The source's key, held by the release and answered under the chart's prefix.
  tautulli_key=$(cat "$WORK/source/tautulli.key")
  secret=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.tautulli-apikey}' 2>/dev/null | base64 -d || true)
  [ "$secret" = "$tautulli_key" ] ||
    { echo "the release Secret's tautulli-apikey is not the key the source had"; fail=1; }
  if migrate_forward "$NS" svc/tautulli "$MIGRATE_TAUTULLI_PORT"; then
    answer=$(curl -sS --max-time 15 \
      "http://127.0.0.1:${MIGRATE_PF_PORT}/tautulli/api/v2?apikey=${tautulli_key}&cmd=status" 2>/dev/null || true)
    migrate_forward_stop
    MIGRATE_TAUTULLI_ANSWER="$answer" python3 - <<'PY' || { echo "the migrated Tautulli did not answer its own key under the prefix of the release"; fail=1; }
import json, os, sys
raw = os.environ["MIGRATE_TAUTULLI_ANSWER"]
try:
    body = json.loads(raw)["response"]
except Exception:
    sys.exit(f"the app answered {raw[:200]!r}, which is not the API's JSON")
if body.get("result") != "success":
    sys.exit(f"the app answered result {body.get('result')!r}")
print("  tautulli: /tautulli/api/v2 answers the source's key on the box")
PY
  else
    fail=1
  fi
  # The receipt's Plex row stays pending for the one reason this fixture cannot
  # remove: its Plex has no plex.tv account, so it is unclaimed and refuses every
  # server token. So the token is asserted on the Secret, and the row must name the
  # claim rather than a missing token.
  plex_secret=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.plex-token}' 2>/dev/null | base64 -d || true)
  echo "  the release Secret's plex-token is the source's: ${plex_secret:+yes}"
  [ "$plex_secret" = "$MIGRATE_PLEX_TOKEN" ] ||
    { echo "the release Secret's plex-token is not the token the source's Plex was signed in with"; fail=1; }
  tautulli_ready=$(status_field "[s['result'] for s in d['steps'] if s['name']=='tautulli/ready'][0]" 2>/dev/null || true)
  tautulli_plex=$(status_field "[s['result'] for s in d['steps'] if s['name']=='tautulli/plex'][0]" 2>/dev/null || true)
  tautulli_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='tautulli/plex'][0]" 2>/dev/null || true)
  echo "  receipt: tautulli/ready ${tautulli_ready:-missing}, tautulli/plex ${tautulli_plex:-missing} (${tautulli_detail:-no detail})"
  [ "$tautulli_ready" = ok ] ||
    { echo "the receipt's tautulli/ready is ${tautulli_ready:-missing}: the wiring Job did not reach the app where it serves"; fail=1; }
  [ "$tautulli_plex" = pending ] ||
    { echo "the receipt's tautulli/plex is ${tautulli_plex:-missing}, want pending on the claim: this fixture's Plex has no plex.tv account"; fail=1; }
  case "$tautulli_detail" in
    "Plex is not claimed yet, so it refuses every server token"*) ;;
    "no Plex token"*) echo "the receipt's tautulli/plex still asks for a token the migration seeded: ${tautulli_detail}"; fail=1 ;;
    *) echo "the receipt's tautulli/plex says ${tautulli_detail:-nothing}, want the row about the claim"; fail=1 ;;
  esac

  # ---- assertion 1e: the front door a browser meets --------------------------
  # Tautulli's UI under its prefix, behind the box's login (assert_front_door).
  log "the front door of the migrated box: signed in, /tautulli under its prefix"
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}' 2>/dev/null || true)
  if [ -z "$gw_addr" ]; then
    echo "the Gateway reports no address, so the front door was never browsed"
    fail=1
  else
    assert_front_door "$gw_addr" -
  fi

  # ---- the downloader the source's v7 pbh held -----------------------------
  # The app's own migration renamed the source's key to a UUID, so the adoption had
  # to find the downloader by the endpoint that points at the release's qBittorrent
  # and record the id the app really has. A second downloader for one qBittorrent is
  # what PBH refuses at the create.
  log "PeerBanHelper's downloader: adopted by endpoint, not created again"
  pbh_result=$(status_field "[s['result'] for s in d['steps'] if s['name']=='pbh/downloader/qbittorrent'][0]" 2>/dev/null || true)
  pbh_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='pbh/downloader/qbittorrent'][0]" 2>/dev/null || true)
  echo "  receipt: pbh/downloader/qbittorrent ${pbh_result:-missing} (${pbh_detail:-no detail})"
  [ "$pbh_result" = ok ] ||
    { echo "the wiring Job did not take over the source's PeerBanHelper downloader: ${pbh_result:-missing} (${pbh_detail:-no detail})"; fail=1; }
  case "$pbh_detail" in
    created | recreated*)
      echo "wiring created the pbh downloader instead of adopting the one the migration carried: ${pbh_detail}"
      fail=1
      ;;
  esac
  if migrate_forward "$NS" svc/pbh 9898; then
    pbh_token=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.pbh-token}' 2>/dev/null | base64 -d || true)
    if [ -z "$pbh_token" ]; then
      echo "the release Secret holds no PeerBanHelper token"; fail=1
    else
      curl -sS --max-time 20 -H "Authorization: Bearer ${pbh_token}" \
        "http://127.0.0.1:${MIGRATE_PF_PORT}/api/downloaders" \
        >"$WORK/pbh-downloaders-migrate.json" 2>/dev/null || true
      # The id the Job recorded, the ids PBH lists, and the endpoint it dials.
      pbh_row=$(python3 - "$WORK/pbh-downloaders-migrate.json" <<'PY' 2>/dev/null || true
import json, sys
rows = (json.load(open(sys.argv[1])).get("data") or [])
print(len(rows), rows[0]["id"] if len(rows) == 1 else "-", rows[0]["endpoint"] if len(rows) == 1 else "-")
PY
      )
      pbh_owned=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.owned\.json}' 2>/dev/null |
        python3 -c 'import json,sys; print((json.load(sys.stdin).get("pbh") or {}).get("downloader", ""))' 2>/dev/null || true)
      read -r pbh_count pbh_id pbh_endpoint <<<"$pbh_row"
      echo "  PBH holds ${pbh_count:-?} downloader(s): ${pbh_id:-none} -> ${pbh_endpoint:-none} (owned.json: ${pbh_owned:-none})"
      [ "${pbh_count:-0}" = 1 ] ||
        { echo "PeerBanHelper holds ${pbh_count:-no} downloaders, want exactly the one the migration carried"; fail=1; }
      if [ -z "$pbh_id" ] || [ "$pbh_id" != "$pbh_owned" ]; then
        echo "the Job recorded ${pbh_owned:-no} downloader id, and PeerBanHelper's one downloader is ${pbh_id:-none}"; fail=1
      fi
      [ "$pbh_id" != "$MIGRATE_PBH_DOWNLOADER" ] ||
        { echo "the downloader is still under the source's key ${MIGRATE_PBH_DOWNLOADER}: the app's own re-key did not run"; fail=1; }
      case "$pbh_endpoint" in
        "http://qbittorrent:${MIGRATE_QBIT_PORT}/api/v2") ;;
        *) echo "the downloader dials ${pbh_endpoint:-nothing}, want the release's qBittorrent"; fail=1 ;;
      esac
    fi
    migrate_forward_stop
  else
    fail=1
  fi
  [ "$fail" = 0 ] || return 0

  # ---- assertion 1b: Plex, through the runner Job --------------------------
  # Plex is the one app whose database only its own binary may write, so the read is
  # taken with Plex stopped (the state the migration itself needs) and its readiness
  # after that is the server opening the rewritten file.
  log "Plex: the runner Job, the database it rewrote, and the server that reads it"
  migrate_check_runner plex || fail=1
  $K -n "$NS" scale statefulset plex --replicas=0 >/dev/null ||
    { echo "could not stop Plex to read the database it was migrated with"; fail=1; return 0; }
  left=""
  for i in $(seq 1 90); do
    left=$($K -n "$NS" get pods -l app.kubernetes.io/name=plex -o name 2>/dev/null || true)
    if [ -z "$left" ]; then break; fi
    sleep 2
  done
  if [ -n "$left" ]; then
    echo "Plex is still running (${left}): the database is open and cannot be read"
    fail=1
  else
    migrate_check_plex_db "$CONFIG_PATH/plex" || fail=1
    # The database names a file now; the rename is what makes it exist.
    if [ ! -f "$DATA_PATH/media/${MIGRATE_RADARR_CATEGORY}/${MIGRATE_RADARR_INSTANCE}.mkv" ]; then
      echo "the database's media_parts.file is /data/media/${MIGRATE_RADARR_CATEGORY}/${MIGRATE_RADARR_INSTANCE}.mkv, and ${DATA_PATH}/media/${MIGRATE_RADARR_CATEGORY}/${MIGRATE_RADARR_INSTANCE}.mkv is not there: the rewrite points at nothing"
      fail=1
    fi
    expected=$(chart_image plex) || { echo "could not read the chart's plex pin"; fail=1; return 0; }
    $K -n "$NS" scale statefulset plex --replicas=1 >/dev/null ||
      { echo "could not start the migrated Plex"; fail=1; return 0; }
    wait_image_ready plex-0 "$expected" ||
      { echo "Plex is not ready on the chart's ${expected} after the migration (it runs $(pod_image plex-0 || true))"; fail=1; }
    migrate_check_plex_identity || fail=1
  fi
  [ "$fail" = 0 ] || return 0

  # ---- assertion 2: paths --------------------------------------------------
  log "paths: the Arrs' root folders, qBittorrent's categories, the renames on disk"
  for instance in $MIGRATE_ARRS; do
    arr_facts "$instance" || { fail=1; return 0; }
    migrate_check_arr "$instance" "$(release_port "$instance")" "$ARR_CATEGORY" "$ARR_DOWNLOAD" \
      "$(cat "$WORK/source/${instance}.client-id")" "$WORK/source/${instance}.key" || fail=1
  done
  if migrate_forward "$NS" svc/qbittorrent "$MIGRATE_QBIT_PORT"; then
    secret=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)
    if [ -z "$secret" ]; then
      echo "the release Secret holds no qBittorrent password"; fail=1
    else
      migrate_check_qbittorrent "$secret" || fail=1
    fi
    migrate_forward_stop
  else
    fail=1
  fi
  for pair in "Downloads downloads" "library media"; do
    read -r from to <<<"$pair"
    if [ ! -d "$DATA_PATH/${to}" ]; then
      echo "the data root has no ${to} directory: the rename of ${from} did not happen"; fail=1
    fi
    if [ -e "$DATA_PATH/${from}" ]; then
      echo "${DATA_PATH}/${from} is still there: the rename left the source's directory behind"; fail=1
    fi
  done
  for instance in $MIGRATE_ARRS; do
    arr_facts "$instance" || { fail=1; return 0; }
    links=$(stat -c '%h' "$DATA_PATH/downloads/${ARR_DOWNLOAD}/${instance}.mkv" 2>/dev/null | head -1) || true
    [ "${links:-0}" -eq 2 ] ||
      { echo "${DATA_PATH}/downloads/${ARR_DOWNLOAD}/${instance}.mkv: link count is ${links:-none}, want 2 -- the download and the import it was hardlinked to are not one file any more"; fail=1; }
    # The library's own directory was renamed onto the instance's category,
    # with what was in it; the download category kept its name and its
    # directory, which is where the torrents are.
    if [ ! -f "$DATA_PATH/media/${ARR_CATEGORY}/${instance}.mkv" ]; then
      echo "${DATA_PATH}/media/${ARR_CATEGORY}/${instance}.mkv is not there: the library directory ${ARR_FOLDER#/library/} was not renamed onto the instance's category"
      fail=1
    fi
    if [ ! -f "$DATA_PATH/downloads/${ARR_DOWNLOAD}/${instance}.mkv" ]; then
      echo "${DATA_PATH}/downloads/${ARR_DOWNLOAD}/${instance}.mkv is not there: the download tree was touched"
      fail=1
    fi
  done
  for instance in $MIGRATE_ARRS; do
    arr_facts "$instance" || { fail=1; return 0; }
    source=${ARR_FOLDER#/library/}
    if [ "$source" != "$ARR_CATEGORY" ] && [ -e "$DATA_PATH/media/${source}" ]; then
      echo "${DATA_PATH}/media/${source} is still there, and the migration was supposed to rename it onto ${ARR_CATEGORY}"
      fail=1
    fi
  done
  # The 4K parent the nested directories left: emptied, so removed.
  if [ -e "$DATA_PATH/media/4K" ]; then
    echo "${DATA_PATH}/media/4K is still there: the renames left an empty parent behind"
    fail=1
  fi
  for instance in qbittorrent $MIGRATE_ARRS autobrr qui pbh tautulli; do
    [ -f "$CONFIG_PATH/${instance}/.s5n-e2e-source" ] ||
      { echo "${CONFIG_PATH}/${instance}/ holds no marker: migrate did not copy the whole config directory"; fail=1; }
  done
  migrate_check_script "$CONFIG_PATH/qbittorrent" || fail=1
  # Plex's config is its whole data -- preferences, databases, artwork and thumbnails,
  # copied from the source's directory the snapshot recorded -- but neither the Cache
  # it rebuilds nor the file beside its home. Plex serving on those files is asserted
  # below.
  plex_home="$CONFIG_PATH/plex/Library/Application Support/Plex Media Server"
  for carried in "$plex_home/Preferences.xml" \
                 "$plex_home/Plug-in Support/Databases/com.plexapp.plugins.library.db" \
                 "$plex_home/${PLEX_CARRIED_POSTER}" \
                 "$plex_home/${PLEX_CARRIED_BIF}"; do
    [ -f "$carried" ] ||
      { echo "${CONFIG_PATH}/plex/ holds none of what a Plex snapshot carries (${carried} is not there)"; fail=1; }
  done
  for left in ".s5n-e2e-source" "${PLEX_LEFT_CACHE}"; do
    if [ -e "$CONFIG_PATH/plex/${left}" ]; then
      echo "${CONFIG_PATH}/plex/${left} is on the box, and a Plex snapshot carries neither its caches nor its whole config mount"; fail=1
    fi
  done

  # ---- assertion 3: the keys the source had --------------------------------
  log "keys: each Arr answers with the API key it had before the migration"
  for instance in $MIGRATE_ARRS; do
    key=$(cat "$WORK/source/${instance}.key")
    secret=$($K -n "$NS" get secret s5n-keys -o jsonpath="{.data.${instance}-apikey}" 2>/dev/null | base64 -d || true)
    [ "$secret" = "$key" ] ||
      { echo "the release Secret's ${instance}-apikey is not the key the source had"; fail=1; }
    if migrate_forward "$NS" "svc/${instance}" "$(release_port "$instance")"; then
      code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 -H "X-Api-Key: ${key}" \
        "http://127.0.0.1:${MIGRATE_PF_PORT}/${instance}/api/v3/system/status" 2>/dev/null || true)
      migrate_forward_stop
      [ "$code" = 200 ] ||
        { echo "${instance} answered ${code:-nothing} to the API key it had before the migration"; fail=1; continue; }
      echo "  ${instance}: the key from the source is the one in the release Secret, and the app answers it"
    else
      fail=1
    fi
  done

  # ---- assertion 4: the login's rules follow the app set --------------------
  # The rules are derived from the app list, and the migration switched apps on after
  # they were written.
  log "the login: each migrated Arr's API is bypassed through the Gateway, and its UI is not"
  for instance in $MIGRATE_ARRS; do
    migrate_check_login_bypass "$instance" "$WORK/source/${instance}.key" || fail=1
  done

  # ---- assertion 5: the adopted client, and the receipt --------------------
  log "ownership: the wiring record names the source's download client, and the receipt is ok"
  $K -n "$NS" get configmap s5n-wiring -o jsonpath='{.data.owned\.json}' >"$WORK/owned.json" 2>/dev/null || true
  for instance in $MIGRATE_ARRS; do
    python3 - "$WORK/owned.json" "$instance" "$(cat "$WORK/source/${instance}.client-id")" <<'PY' || fail=1
import json, sys
path, app, want = sys.argv[1:4]
try:
    rec = json.load(open(path))
except (FileNotFoundError, json.JSONDecodeError):
    sys.exit(f"{path} is not a wiring record: owned.json was not written")
got = ((rec.get("arr") or {}).get(app) or {}).get("downloadClient")
if str(got) != str(want):
    sys.exit(f"owned.json records {app}'s download client as {got}, and the source's was {want}")
print(f"  owned.json: {app} {got} -- the source's id")
PY
  done
  [ "$(status_field 'd["status"]')" = ok ] ||
    { echo "the wiring receipt is not ok: $(status_field 'd.get("error")')"; fail=1; }

  # ---- assertion 6: a second apply of the finished plan does nothing -------
  # The state record says every step is done, and the release already renders what
  # the apply would apply.
  log "a second box migrate apply of the finished plan: one apply, nothing else"
  revision=$(helm_revision "$NS") || true
  # Root again: the state record it reads is root's, as on a real host.
  if ! box_root "$CLUSTER" migrate apply "$snapshot" --yes --host-guard-plan-only --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --kubeconfig "$WORK/kubeconfig" --record "$WORK/cluster.yaml" \
    --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
    --config-path "$CONFIG_PATH" --box-namespace "$NS" --paths-in-node \
    >"$WORK/apply-migrate-again.txt" 2>&1; then
    cat "$WORK/apply-migrate-again.txt"; fail=1; return 0
  fi
  box_files_back "$CLUSTER" "$CONFIG_PATH"
  cat "$WORK/apply-migrate-again.txt"
  grep -qF "s5n in ${NS}: the plan is already applied" "$WORK/apply-migrate-again.txt" ||
    { echo "a second run did not say the plan was already applied:"; grep -v '^$' "$WORK/apply-migrate-again.txt" | head -8; fail=1; }
  grep -qF "nothing to change" "$WORK/apply-migrate-again.txt" ||
    { echo "a second run wrote the release again: the apps it moved already render what it applied"; fail=1; }
  after=$(helm_revision "$NS") || true
  [ "$after" = "$revision" ] ||
    { echo "a second run of the same plan added Helm revision ${after} (was ${revision})"; fail=1; }
  echo "  the release stayed at revision ${after}"
  # This host had a box, so the run adopts into it and writes no units.
  [ "$(migrate_unit_state)" = "$units_before" ] ||
    { echo "a second apply of a finished plan rewrote the update timer"; fail=1; }
  # And the port did not move: the grant is where the decision lives, so a run
  # that installs nothing new must not re-pick one peers are already announcing.
  # shellcheck disable=SC2153 # set by hack/e2e-box.sh before this file runs
  assert_torrent_port "after a second migrate apply" "$TORRENT_PORT"

  # ---- an app the plan did not bring: Maintainerr, and the token it cannot use
  # Maintainerr is opt-in and was not in this source, so it is switched on here by
  # hand -- a one-key edit to the user's values and an apply, the way a person adds
  # an app. This fixture's Plex is unclaimed and refuses every server token, so the
  # receipt must say that rather than ask for a token the migration already seeded.
  log "Maintainerr: switched on by hand, waiting for the Plex token this fixture cannot use"
  # `box configure` creates <config>/<instance> for an app it switches on, because a
  # kubelet making a missing subPath makes it root-owned; adding one by hand is
  # the same two steps.
  docker exec "${CLUSTER}-control-plane" bash -c "
    mkdir -p '$CONFIG_PATH/maintainerr'
    chown '${puid}:${pgid}' '$CONFIG_PATH/maintainerr'" ||
    { echo "could not make the config directory box configure makes for a new app"; fail=1; }
  python3 - "$WORK/values.yaml" <<'PY' || { echo "could not turn Maintainerr on in the values"; fail=1; }
import re, sys
path = sys.argv[1]
text = open(path).read()
updated, count = re.subn(r"(?m)^(  maintainerr:\n    enabled: )false$", r"\1true", text)
if count != 1:
    sys.exit("the values do not say apps.maintainerr.enabled: false (%d matches)" % count)
open(path, "w").write(updated)
PY
  if apply "$WORK/apply-maintainerr.txt"; then
    cat "$WORK/apply-maintainerr.txt"
  else
    cat "$WORK/apply-maintainerr.txt"; fail=1
  fi
  has_receipt "$WORK/apply-maintainerr.txt" ||
    { echo "the apply that switched Maintainerr on reported no healthy receipt"; fail=1; }
  maintainerr_ready=$(status_field "[s['result'] for s in d['steps'] if s['name']=='maintainerr/ready'][0]" 2>/dev/null || true)
  maintainerr_plex=$(status_field "[s['result'] for s in d['steps'] if s['name']=='maintainerr/plex'][0]" 2>/dev/null || true)
  maintainerr_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='maintainerr/plex'][0]" 2>/dev/null || true)
  echo "  receipt: maintainerr/ready ${maintainerr_ready:-missing}, maintainerr/plex ${maintainerr_plex:-missing} (${maintainerr_detail:-no detail})"
  [ "$maintainerr_ready" = ok ] ||
    { echo "the receipt's maintainerr/ready is ${maintainerr_ready:-missing}: the wiring Job never reached the app"; fail=1; }
  [ "$maintainerr_plex" = pending ] ||
    { echo "the receipt's maintainerr/plex is ${maintainerr_plex:-missing}, want pending on the claim"; fail=1; }
  case "$maintainerr_detail" in
    "Plex is not claimed yet, so it refuses every server token"*) ;;
    "no Plex token"*) echo "the receipt's maintainerr/plex asks for a token the migration seeded: ${maintainerr_detail}"; fail=1 ;;
    *) echo "the receipt's maintainerr/plex says ${maintainerr_detail:-nothing}, want the row about the claim"; fail=1 ;;
  esac
  # The app was left alone: no Plex connection, no token, and it answers at all.
  port_forward maintainerr-0 6246 || fail=1
  curl -sS "http://127.0.0.1:${PF_PORT}/maintainerr/api/settings" >"$WORK/maintainerr-settings.json" 2>/dev/null || true
  port_forward_stop
  python3 - "$WORK/maintainerr-settings.json" "$MIGRATE_PLEX_TOKEN" <<'PY' || fail=1
import json, sys
path, token = sys.argv[1:3]
try:
    s = json.load(open(path, encoding="utf-8"))
except Exception:
    sys.exit(f"{path} is not a settings row: the app did not answer")
if s.get("plex_hostname") or s.get("plex_auth_token") or s.get("media_server_type"):
    sys.exit("the app was given a Plex connection anyway: %r" % {
        k: s.get(k) for k in ("media_server_type", "plex_hostname", "plex_auth_token")})
if token in json.dumps(s):
    sys.exit("the app's settings answer carries the token itself")
print("  maintainerr: no Plex connection written, and no token of the source's in it")
PY
}

# box is the whole interface, so a client-go/klog line must never reach the operator.
