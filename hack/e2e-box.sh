#!/usr/bin/env bash
# The box-driven install path, on kind.
#
# hack/e2e-kind.sh installs the chart with `helm upgrade --install` and asserts the
# result; this script installs the same release the other way: `box bootstrap`
# decides the cluster, installs the platform layer (Envoy Gateway's Gateway API
# CRDs, MetalLB, the GatewayClass and Gateway, the admission policy), then runs configure
# for root, which writes root's grant and values file and hands over to `box apply`.
#
# The chart arrives the way a user's does: `helm package` from this tree, `helm push`
# to a registry container on 127.0.0.1, and box pulls it with --chart-repo. box never
# reads `charts/` from its own tree and the kind cluster never pulls the chart. box
# installs only a chart whose digest a signature covers, so this run signs what it
# pushes into a release page of its own on 127.0.0.1 (--chart-releases) with a key
# generated for the run (THE KEY A CHART IS CHECKED AGAINST); `fresh` also pushes one
# version nothing signed and proves box refuses it.
#
# Eleven scenarios, eleven clusters (`all` runs each once, with its own work directory,
# cluster name and exit code). `group` is not in `all`: it needs one group named in the
# environment, so the e2e's group job runs one per group.
#   fresh         nothing installed: box installs MetalLB, the address answers from
#                 the host, a second bootstrap changes nothing and the claims outlive
#                 `helm uninstall`.
#   jellyfin      a box with no Plex: the request page is set up against Jellyfin by
#                 the wiring Job, and the person's own Jellyfin account signs in to it
#                 and sees the libraries the release made. A real Jellyfin playback
#                 session holds its image-only chart move while prowlarr updates, a
#                 retry keeps the hold, the session stopping moves it, and the
#                 deadline, manual --yes and a failed probe fail open.
#   preinstalled  MetalLB and its pool installed as a user would: box installs
#                 neither, and the Gateway is Programmed on the existing pool.
#   foreign-gateway  NGINX Gateway Fabric, the one implementation box refuses:
#                 naming the class and controller, and writing nothing.
#   update        `box update` where one app's new image cannot start: sonarr is put
#                 back on its image with a hold, prowlarr stays moved, the release
#                 stays; then a re-apply keeps the hold, a release pinning another
#                 image lapses it, and `box rollback --pin` restores a copy as an
#                 ordinary values pin. One of the four scenarios whose volume roots
#                 are host directories mounted into the node (see VOLUME ROOTS), where
#                 `box shell` runs its commands and writes a file the host then reads.
#   upgrade       a box a *published* release installed, moved to this tree's chart:
#                 every published chart mirrored, box 0.8.32 fetched and verified, and
#                 the update path its upgrade-from floors require. The only scenario
#                 that needs the internet.
#   migrate-keep  the same source cut over with its cluster kept: box installs onto
#                 it and adopts, the source's workloads left at 0 replicas.
#   migrate       an install box did not make, taken over by `box migrate discover`
#                 and `box migrate apply` after its cluster is thrown away; Plex's
#                 database is rewritten by a one-shot Job in its own image.
#   migrate-home  a Syncthing whose folders live in its home on another filesystem:
#                 apply refuses, the operator's printed mv moves them, and the run
#                 after it finishes.
#   migrate-swizzin  a classic single-user swizzin host read from a fixture host root:
#                 discover, the stopped cutover, a rollback of the journaled home
#                 moves, and the apply that finishes and switches the apps on.
#   plain-helm    no box: the Helm guide followed by hand, with Authelia and the guide's own
#                 rules in front of every app that has a path open without the login.
#   cell          one catalog app alone in its release, chosen by E2E_CELL_*: its
#                 source seeded, stopped and migrated, every pod Ready, the route
#                 behind the login (or the app's own), its client paths answering
#                 without one, and its own state read back. hack/e2ecells prints the
#                 matrix.
#   shard         several cells in turn on one cluster, chosen by E2E_SHARD_CELLS: one
#                 registry, chart package, kind cluster, image and box build and, for the
#                 first cell, one platform install; then each cell's own flow, with a
#                 PASS or FAIL line each. hack/e2ecells -shard packs the cells.
#   group         one wiring group from hack/e2e/groups.yaml, chosen by E2E_GROUP_*:
#                 its apps switched on, every catalog edge inside it asserted on the
#                 wiring Job's receipt, and each caller's own test of each callee
#                 asked through the app that holds the reference. The cross-app group
#                 seeds a source install and migrates it instead. hack/e2egroups prints
#                 the matrix.
#
# The login is part of every install: one Authelia in s5n-system, one SecurityPolicy
# on the Gateway, and an account root's configure creates; the app paths redirect to the
# portal and the Arrs' own API keys still answer. OIDC clients are proved by signing
# in, and the fresh scenario runs Pebble so HTTP-01 through the Gateway is proven on
# every run -- including a renewal; preinstalled proves the self-signed half.
#
# `all` runs `E2E_SLOTS` scenarios at once (default 3), each into its own log, and
# every host-side name carries this checkout's id (see THE RUN'S IDENTITY), so two
# worktrees never meet. A scenario that waited for a slot counts from when it got one.
#
# Usage: hack/e2e-box.sh [--keep] [fresh|jellyfin|preinstalled|foreign-gateway|update|upgrade|migrate|migrate-keep|migrate-home|migrate-swizzin|plain-helm|cell|shard|group|all]   (default: all)
#
# `cell` is one catalog app alone in its release, named by the environment
# (E2E_CELL_APP, with the apps its requirements bring, how the chart serves it and the
# paths it leaves out of the login): hack/e2ecells prints those for the job's matrix.
# Its source is seeded through the app's own API and migrated onto the same cluster,
# so a cell proves the app's migration as well as the chart's install.
#
# `shard` is several of those cells in turn on one cluster, named by the environment
# (E2E_SHARD_CELLS, the cells hack/e2ecells -shard packed into this job): the setup
# every cell pays -- the registry, the chart package, the kind cluster, the image and
# box build -- and the platform install are paid once, and each cell then runs its whole
# flow. A cell is a shard of one; a shard prints a PASS or FAIL line per cell and fails
# the job if any cell failed.
#
# `group` is one wiring group, named by the environment (E2E_GROUP_NAME, with its apps,
# the wiring Job's receipt rows its edges write, and whether it is the migrated one):
# hack/e2egroups prints those for the job's matrix.
#
# Every `==> ` line ends with the seconds since the script started (`==> PASS
# (fresh)  [+412s]`), so a grep for `^==> PASS` still matches; both come from bash's
# own $SECONDS, costing no clock read.
set -euo pipefail
cd "$(dirname "$0")/.."

# ---- the run's identity ------------------------------------------------------
# Every host-side name carries an id derived from this checkout, so two worktrees, or
# two scenarios of one worktree, never name the same thing and can run at once.
E2E_ID=${E2E_ID:-$(printf '%s' "$PWD" | sha256sum | cut -c1-6)}
export E2E_ID

KIND=${KIND:-kind}
NS=seedbox
# The one account the login admits, a generic name; the second exists to be refused.
LOGIN=alice
SECOND_LOGIN=bob
# The local build's tag under the chart's repository; the id is there because the docker
# store is the machine's.
IMAGE_TAG="e2e-${E2E_ID}"
IMAGE="ghcr.io/swizzin/s5n:${IMAGE_TAG}"
# The app pods' image, tagged by its content: the chart's variants.yaml names this tag, so
# the local build is loaded under the same reference without a values override.
PREP_TAG=$(go run ./hack/release prep-tag)
PREP_IMAGE="ghcr.io/swizzin/s5n-prep:${PREP_TAG}"
# The platform versions come from charts/s5n/platform.yaml, printed by hack/versions
# through the parser box uses, so the plan box prints is asserted against the pin of
# the release it pulled. MetalLB's manifest tag has a leading "v" and its chart pin
# has none, so the tag is derived from the one pin.
pins=$(go run ./hack/versions)
pin() { printf '%s\n' "$pins" | sed -n "s/^$1=//p"; }
v_tag() { case "$1" in v*) printf '%s' "$1" ;; *) printf 'v%s' "$1" ;; esac; }
for pin_key in authelia k0s envoyGateway metallb certManager; do
  [ -n "$(pin "$pin_key")" ] || {
    echo "charts/s5n/platform.yaml has no ${pin_key} pin"
    exit 1
  }
done
ENVOY_GATEWAY_VERSION=$(pin envoyGateway)
AUTHELIA_IMAGE=$(pin authelia)
METALLB_CHART_VERSION=$(pin metallb)
CERT_MANAGER_VERSION=$(pin certManager)
METALLB_VERSION=${METALLB_VERSION:-$(v_tag "$(pin metallb)")}
# NGINX Gateway Fabric: one Deployment plus a data-plane pod per Gateway, its class
# created by its own chart. It is here because box does not support it: the scenario
# proves the refusal. Pinned, like every other platform version here.
GATEWAY_API_VERSION=${GATEWAY_API_VERSION:-v1.6.3}
NGF_VERSION=${NGF_VERSION:-2.8.1}
# Pebble 2.10.3, the ACME test server the fresh scenario proves HTTP-01 against.
PEBBLE_IMAGE=${PEBBLE_IMAGE:-ghcr.io/letsencrypt/pebble:2.10.3@sha256:0c81f05db371f436c97fb894bd6d2ab8fc9c8e2ce40f8bef8a8e15941bcd75ef}  # renovate: datasource=docker
# curl, for the NetworkPolicy probes: it asks the login directly, which must time out.
CURL_IMAGE=${CURL_IMAGE:-docker.io/curlimages/curl:8.24.0@sha256:7e4453d5b75226300a567e6b7b865d8c0da503d1550bbf5cd57849d69c8d9d4c}  # renovate: datasource=docker

KEEP=""
SCENARIO=all
for arg in "$@"; do
  case "$arg" in
    --keep) KEEP=--keep ;;
    fresh | jellyfin | preinstalled | foreign-gateway | update | upgrade | migrate | migrate-keep | migrate-home | migrate-swizzin | plain-helm | cell | shard | group | all) SCENARIO=$arg ;;
    -h | --help)
      sed -n '2,/^set -euo pipefail/p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "unknown argument: $arg (want fresh, jellyfin, preinstalled, foreign-gateway, update, upgrade, migrate, migrate-keep, migrate-home, migrate-swizzin, plain-helm, cell, shard, group or all)" >&2
      exit 2
      ;;
  esac
done

# Every line says how far into the run it is, so a slow step is visible in the transcript.
log() { printf '\n==> %s  [+%ss]\n' "$*" "$SECONDS"; }

# ---- the machine's slots -----------------------------------------------------
# A scenario holds one for its whole life. Three is what this machine's memory measured
# well (three kind clusters and the boots they run at once); E2E_SLOTS overrides it, and
# the files live in the user's cache so every checkout shares them. `flock
# .scratch/e2e.lock hack/e2e-box.sh fresh` still works: the id in the names is what
# keeps runs apart, not the lock.
E2E_SLOTS=${E2E_SLOTS:-3}
case "$E2E_SLOTS" in
  '' | *[!0-9]* | 0)
    echo "E2E_SLOTS=${E2E_SLOTS} is not a number of slots" >&2
    exit 2
    ;;
esac
SLOT_DIR=${S5N_E2E_SLOT_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/s5n-e2e/slots}

# take_slot, called once: locks the first free slot file and keeps the descriptor open,
# which holds the slot until this process exits. A wait does not count in the scenario's
# own seconds; `all`'s total is the number that includes the queue.
take_slot() {
  local i fd started=$SECONDS waited=""
  mkdir -p "$SLOT_DIR"
  while :; do
    for i in $(seq 1 "$E2E_SLOTS"); do
      exec {fd}>"$SLOT_DIR/slot-${i}.lock"
      if flock -n "$fd"; then
        [ -z "$waited" ] || SECONDS=$started
        return 0
      fi
      exec {fd}>&-
    done
    if [ -z "$waited" ]; then
      log "all ${E2E_SLOTS} e2e slots are taken: waiting (${SLOT_DIR})"
      waited=1
    fi
    sleep 5
  done
}

ALL_SCENARIOS=(fresh jellyfin preinstalled foreign-gateway update upgrade migrate migrate-keep migrate-home migrate-swizzin plain-helm)

# ---- the key a chart is checked against --------------------------------------
# box verifies a chart's manifest digest with the key compiled into it, and this run
# cannot have the release's. So box is built with -overlay: the committed signing.pub
# resolves to a key generated here. Nothing in the tree is written -- a test key left in
# a tracked file is one interrupted run away from being committed.
#
# hack/sign refuses a seed whose public half is not the key it reads at run time, from
# internal/selfupdate/signing.pub under its working directory. So the signer is built
# once and run from this directory, where that file is the run's own key.
SIGN_DIR=${S5N_E2E_SIGNING_DIR:-}
SIGN_OVERLAY=""
OCIMIRROR=""

# signing_setup <dir>: the throwaway seed and a signer that reads it, or nothing when
# `all` built them and exported the directory every scenario signs from.
signing_setup() { # signing_setup <dir>
  [ -n "$SIGN_DIR" ] || SIGN_DIR=$1
  SIGN_OVERLAY="$SIGN_DIR/overlay.json"
  OCIMIRROR="$SIGN_DIR/ocimirror"
  if [ ! -x "$SIGN_DIR/sign" ]; then
    mkdir -p "$SIGN_DIR/internal/selfupdate"
    go run ./hack/sign keygen "$SIGN_DIR/box-signing.key" >/dev/null
    go run ./hack/sign public "$SIGN_DIR/box-signing.key" >"$SIGN_DIR/internal/selfupdate/signing.pub"
    python3 - "$PWD/internal/selfupdate/signing.pub" "$SIGN_DIR/internal/selfupdate/signing.pub" \
      "$SIGN_OVERLAY" <<'PY'
import json, sys
json.dump({"Replace": {sys.argv[1]: sys.argv[2]}}, open(sys.argv[3], "w"))
PY
    go build -o "$SIGN_DIR/sign" ./hack/sign
  fi
  [ -x "$OCIMIRROR" ] || go build -o "$OCIMIRROR" ./hack/e2e/ocimirror
}

# ---- all: build once, then the scenarios at once ------------------------------
# The scenarios are separate processes, each with its own work directory, cluster,
# kubeconfig and exit code, run as many at a time as the slots allow. What all of them
# need -- image, box binary, chart package -- is built here once and named in
# S5N_E2E_PREBUILT; a scenario given that directory builds nothing and publishes,
# loads and copies from it. A scenario run directly builds its own, as CI does.
all_run() {
  local scenario i prebuilt log_dir wall status=0
  local names=() pids=() logs=() results=()

  prebuilt=$(mktemp -d)
  if [ "$KEEP" = --keep ]; then
    trap 'printf "\n==> kept prebuilt dir: %s\n" "$prebuilt"' EXIT
  else
    trap 'rm -rf "$prebuilt"' EXIT
  fi
  # The version `helm package` writes, which box must report too.
  chart_version=$(helm show chart charts/s5n | awk '$1 == "version:" {print $2}')
  [ -n "$chart_version" ] || {
    echo "charts/s5n/Chart.yaml declares no version"
    exit 1
  }
  log "building the s5n and s5n-prep images, box ${chart_version} and the chart package once for all ${#ALL_SCENARIOS[@]} scenarios"
  # No -q: --quiet hides a failed RUN's own error under the final exit code.
  docker build -t "$IMAGE" .
  docker build -f Dockerfile.prep -t "$PREP_IMAGE" .
  # The key every scenario's chart is signed with, compiled into the one box they run.
  signing_setup "$prebuilt/signing"
  export S5N_E2E_SIGNING_DIR=$SIGN_DIR
  CGO_ENABLED=0 go build -overlay "$SIGN_OVERLAY" -ldflags "-X main.version=${chart_version}" -o "$prebuilt/box" ./cmd/box
  helm package charts/s5n --destination "$prebuilt" >/dev/null
  [ -f "$prebuilt/s5n-${chart_version}.tgz" ] || {
    echo "helm package wrote no s5n-${chart_version}.tgz into ${prebuilt}"
    exit 1
  }
  # The images are in docker's store, so the directory names their tags.
  printf '%s\n' "$IMAGE" >"$prebuilt/image"
  printf '%s\n' "$PREP_IMAGE" >"$prebuilt/prep-image"
  export S5N_E2E_PREBUILT=$prebuilt

  # One log per scenario, kept: a failure's reason is in its own log.
  log_dir=${S5N_E2E_LOG_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/s5n-e2e/logs}/$(date -u +%Y%m%dT%H%M%SZ)
  mkdir -p "$log_dir"
  log "one log per scenario in ${log_dir}"

  for scenario in "${ALL_SCENARIOS[@]}"; do
    printf '\n==> starting %s  [+%ss]  log %s\n' "$scenario" "$SECONDS" "$log_dir/${scenario}.log"
    "$0" "$scenario" $KEEP >"$log_dir/${scenario}.log" 2>&1 &
    names+=("$scenario")
    pids+=($!)
    logs+=("$log_dir/${scenario}.log")
  done
  # Ctrl-C ends the run, not one scenario: they are this process's children.
  trap 'kill "${pids[@]}" 2>/dev/null || true' INT TERM

  for i in "${!names[@]}"; do
    if wait "${pids[$i]}"; then
      results+=(ok)
    else
      results+=(FAILED)
      status=1
    fi
  done

  log "per scenario"
  for i in "${!names[@]}"; do
    # The scenario's own wall time, which counts from when it got a slot.
    wall=$(sed -n "s/^wall time (${names[$i]}): \(.*\)s$/\1/p" "${logs[$i]}" | tail -1)
    printf '  %-16s %6ss  %-7s %s\n' "${names[$i]}" "${wall:-?}" "${results[$i]}" "${logs[$i]}"
  done
  echo "wall time (all): ${SECONDS}s"
  if [ "$status" = 0 ]; then log "PASS (all)"; else log "FAIL (all)"; fi
  exit "$status"
}

if [ "$SCENARIO" = all ]; then
  all_run
fi

case "$SCENARIO" in
  fresh) CLUSTER=s5n-box; DOMAIN=box.example.test ;;
  jellyfin) CLUSTER=s5n-jf; DOMAIN=jf.example.test ;;
  preinstalled) CLUSTER=s5n-box-lb; DOMAIN=box.internal.example ;;
  foreign-gateway) CLUSTER=s5n-box-gw; DOMAIN=box.example.com ;;
  update) CLUSTER=s5n-box-update; DOMAIN=box.update.example.test ;;
  upgrade) CLUSTER=s5n-box-upgrade; DOMAIN=box.upgrade.example.test ;;
  migrate) CLUSTER=s5n-box-migrate; DOMAIN=box.migrate.example.test ;;
  migrate-keep) CLUSTER=s5n-box-migrate-keep; DOMAIN=box.keep.example.test ;;
  migrate-home) CLUSTER=s5n-box-home; DOMAIN=box.home.example.test ;;
  migrate-swizzin) CLUSTER=s5n-box-swizzin; DOMAIN=box.swizzin.example.test ;;
  plain-helm) CLUSTER=s5n-plain-helm; DOMAIN=helm.example.test ;;
  cell)
    # The app's own name is in the cluster's, so two cells never share a node: the
    # names are drawn from the catalog's, which are lowercase and hyphenated.
    case "${E2E_CELL_APP:-}" in
      [a-z0-9] | [a-z0-9][a-z0-9-]*) ;;
      *)
        echo "cell: E2E_CELL_APP='${E2E_CELL_APP:-}' is not a catalog app name; hack/e2ecells prints the matrix" >&2
        exit 2
        ;;
    esac
    CLUSTER="s5n-cell-${E2E_CELL_APP}"
    DOMAIN="cell-${E2E_CELL_APP}.example.test"
    ;;
  shard)
    # The shard's first app names its cluster and domain: an app is in one shard only,
    # so two shards of a selection never share a name, and a catalog name is a label.
    shard_first=${E2E_SHARD_NAME%% *}
    case "${shard_first:-}" in
      [a-z0-9] | [a-z0-9][a-z0-9-]*) ;;
      *)
        echo "shard: E2E_SHARD_NAME='${E2E_SHARD_NAME:-}' does not start with an app name; hack/e2ecells -shard prints the matrix" >&2
        exit 2
        ;;
    esac
    CLUSTER="s5n-shard-${shard_first}"
    DOMAIN="shard-${shard_first}.example.test"
    ;;
  group)
    # The group's own name is in the cluster's, so two groups never share a node.
    CLUSTER="s5n-group-${E2E_GROUP_NAME:-}"
    DOMAIN="group-${E2E_GROUP_NAME:-}.example.test"
    ;;
esac
# The id last, so a kind cluster still reads scenario first in `kind get clusters`.
CLUSTER="${CLUSTER}-${E2E_ID}"
# One of the machine's slots for the whole life of this process.
take_slot
# The fresh scenario proves the namespace a first run derives from its login; the others
# keep an explicit one, which still wins.
if [ "$SCENARIO" = fresh ]; then
  NS="s5n-${LOGIN}"
fi
# The names the catalog serves at a host of their own (Plex and Seerr).
PLEX_HOST="plex.${DOMAIN}"
SEERR_HOST="seerr.${DOMAIN}"
# PeerBanHelper's page calls /api/... from the site root, so it has a host of its own.
PBH_HOST="pbh.${DOMAIN}"
# Jellyfin's players are given a server address, so it has a name of its own.
JELLYFIN_HOST="jellyfin.${DOMAIN}"
# The fresh scenario points the production issuer at Pebble.
ACME_ARGS=()
# The development-only --dns-file: the e2e's stand-in for the test host's DNS.
DNS_ARGS=()
# The development-only --ca-file: Pebble's root, from the same writer a self-signed box uses.
CA_ARGS=()
CTX="kind-${CLUSTER}"
K="kubectl --context ${CTX}"
HELM="helm --kube-context ${CTX}"
WORK=$(mktemp -d)
REGISTRY=""

# ---- the seedbox's volume roots --------------------------------------------
# Every scenario but these keeps the roots inside the node, where box cannot reach
# them: --paths-in-node skips the stat a real host would pass. update, upgrade and the
# migration scenarios need the opposite, because they read or copy an app's config: the
# roots are host directories bind-mounted into the node at the same absolute path, so
# the PV's hostPath, the pod's /config and box's snapshot directory all name it.
DATA_PATH=/srv/s5n/data
CONFIG_PATH=/srv/s5n/config
KIND_CONFIG=hack/kind.yaml
if [ "$SCENARIO" = update ] || [ "$SCENARIO" = upgrade ] || [ "$SCENARIO" = jellyfin ] || [ "$SCENARIO" = migrate ] || [ "$SCENARIO" = migrate-keep ] || [ "$SCENARIO" = migrate-home ] || [ "$SCENARIO" = migrate-swizzin ] || [ "$SCENARIO" = cell ] || [ "$SCENARIO" = shard ] || [ "$SCENARIO" = group ]; then
  DATA_PATH="$WORK/hostfs/data"
  CONFIG_PATH="$WORK/hostfs/config"
  KIND_CONFIG="$WORK/kind.yaml"
  mkdir -p "$DATA_PATH" "$CONFIG_PATH"
  # box runs as whoever started the e2e and the apps as the grant's puid:pgid; on a
  # real host box is root and the tree belongs to the seedbox user. Both must be able
  # to write here, and nothing depends on the mode.
  chmod 0777 "$WORK/hostfs" "$DATA_PATH" "$CONFIG_PATH"
  # The whole work directory is mounted (the node's root is the one user that can read the
  # seedbox user's tree), with no propagation: a shared mount leaves every pod volume the
  # node's kubelet mounts mounted on this host after the cluster is deleted.
  awk -v mount="$WORK" '
    { print }
    /^  - role: control-plane$/ {
      print "    extraMounts:"
      print "      - hostPath: " mount
      print "        containerPath: " mount
    }
  ' hack/kind.yaml >"$KIND_CONFIG"
  grep -qF "containerPath: ${WORK}" "$KIND_CONFIG" || {
    echo "the kind config has no mount for ${WORK}"
    exit 1
  }
fi
if [ -n "${S5N_E2E_IMAGE_MIRROR_STATE:-}" ] && [ -f "$S5N_E2E_IMAGE_MIRROR_STATE" ]; then
  mirror_config="$WORK/kind-mirror.yaml"
  if ! e2e-images kind-config "$KIND_CONFIG" "$mirror_config"; then
    echo "could not add the cached image mirrors to ${KIND_CONFIG}" >&2
    exit 1
  fi
  KIND_CONFIG="$mirror_config"
fi
# The registry is a container on this host: it must not outlive the run.
# shellcheck disable=SC2317,SC2329 # the EXIT trap runs it, after the script's own last line
cleanup() {
  # The line every log ends with has to be the scenario's own answer.
  local code=$?
  if [ -n "$REGISTRY" ]; then
    docker rm -fv "$REGISTRY" >/dev/null 2>&1 || true
  fi
  # The update scenario's notice receiver, by pid.
  if [ -n "${NOTICE_PID:-}" ]; then
    kill "$NOTICE_PID" >/dev/null 2>&1 || true
  fi
  # The chart release page this run serves, by pid.
  if [ -n "${RELEASES_PID:-}" ]; then
    kill "$RELEASES_PID" >/dev/null 2>&1 || true
  fi
  # The chart serving a box inside the node starts, when it got that far.
  if [ -n "${NODE_REGISTRY:-}${NODE_RELEASES_PID:-}" ]; then
    box_node_stop
  fi
  # One scenario's source home lives on the host's tmpfs, outside $WORK.
  if [ -n "${MIGRATE_HOME_TMP:-}" ]; then
    rm -rf "$MIGRATE_HOME_TMP"
  fi
  # --keep keeps the work directory with the cluster, and prints its path.
  if [ "$KEEP" = --keep ]; then
    printf '\n==> kept work dir: %s\n' "$WORK"
  else
    # Part of the work directory belongs to other users, so root in the registry image removes it.
    if [ -n "${REGISTRY_IMAGE:-}" ] && [ -d "$WORK" ]; then
      docker run --rm -u 0 -v "$(dirname "$WORK"):/work-parent" --entrypoint /bin/rm \
        "$REGISTRY_IMAGE" -rf "/work-parent/$(basename "$WORK")" >/dev/null 2>&1 || true
    fi
    rm -rf "$WORK"
  fi
  printf 'E2E EXIT: %s\n' "$code"
}
trap cleanup EXIT

fail=0
# Where `all` put what it built once, empty for a scenario run directly: a scenario given it
# builds nothing, so a missing file stops the run.
PREBUILT=${S5N_E2E_PREBUILT:-}
prebuilt() { # prebuilt <file>: its path in the directory, or a refusal
  local file="${PREBUILT}/$1"
  [ -f "$file" ] || {
    echo "S5N_E2E_PREBUILT=${PREBUILT} has no $1: a scenario given that directory builds nothing, so run it without S5N_E2E_PREBUILT or run all" >&2
    exit 1
  }
  printf '%s' "$file"
}
# The images are in docker's store, so the directory names their tags instead.
prebuilt_image() {
  local tag prep_tag
  tag=$(cat "${PREBUILT}/image" 2>/dev/null || true)
  prep_tag=$(cat "${PREBUILT}/prep-image" 2>/dev/null || true)
  if [ "$tag" != "$IMAGE" ] || [ "$prep_tag" != "$PREP_IMAGE" ]; then
    echo "S5N_E2E_PREBUILT=${PREBUILT} carries images '${tag}' and '${prep_tag}', not ${IMAGE} and ${PREP_IMAGE}: a scenario given that directory builds nothing, so run it without S5N_E2E_PREBUILT or run all" >&2
    exit 1
  fi
}
# Refused before the registry or the cluster exists: another checkout's image.
[ -z "$PREBUILT" ] || prebuilt_image
# The torrent port the grant records, as the last assert_torrent_port read it.
TORRENT_PORT=""

# kind writes its context into KUBECONFIG and makes it current; `kind delete cluster`
# drops that context without restoring the previous one, so the e2e brings its own
# file and kind, kubectl and helm all read it -- ~/.kube/config is never opened.
# One file per scenario: two clusters created at once into one file lose each
# other's context. It lives outside $WORK so a kept cluster stays reachable.
KUBECONFIG=${S5N_E2E_KUBECONFIG:-${XDG_CACHE_HOME:-$HOME/.cache}/s5n-e2e/${E2E_ID}/${SCENARIO}/kubeconfig}
export KUBECONFIG
mkdir -p "$(dirname "$KUBECONFIG")"
[ -e "$KUBECONFIG" ] || : >"$KUBECONFIG"
chmod 600 "$KUBECONFIG"
log "scenario ${SCENARIO}: kubeconfig ${KUBECONFIG} (~/.kube/config is not used)"

# Every box run's transcript goes under $WORK, and nothing of box's stays on the host.
BOX_LOG_DIR="$WORK/logs"
export BOX_LOG_DIR

# box_log <command>: the newest run log that command wrote, where a folded line is asserted.
# shellcheck disable=SC2012 # box names its own logs, so no name here needs find's care
box_log() {
  ls -t "${BOX_LOG_DIR}"/"$1"-[0-9]*.log 2>/dev/null | head -1
}

# box_logs <command>: every log that command wrote, newest first.
box_logs() {
  ls -t "${BOX_LOG_DIR}"/"$1"-[0-9]*.log 2>/dev/null
}

# ---- the chart a user would get -------------------------------------------
# box only installs published charts (docs/box.md), so the e2e publishes one from this
# tree to a distribution container on 127.0.0.1 -- the only host box speaks plain HTTP
# to. The kind cluster never pulls the chart: box runs on the host.
REGISTRY_IMAGE=registry:3@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586  # renovate: datasource=docker
REGISTRY=s5n-e2e-registry-${SCENARIO}-${E2E_ID}
log "OCI registry (distribution 3.1.2) on 127.0.0.1 only (container ${REGISTRY})"
docker rm -fv "$REGISTRY" >/dev/null 2>&1 || true
docker run -d --rm --name "$REGISTRY" -p 127.0.0.1::5000 "$REGISTRY_IMAGE" >/dev/null
REGISTRY_PORT=$(docker port "$REGISTRY" 5000/tcp | head -1 | sed 's/.*://')
[ -n "$REGISTRY_PORT" ] || {
  echo "the local registry published no port"
  exit 1
}
for i in $(seq 1 30); do
  curl -fsS "http://127.0.0.1:${REGISTRY_PORT}/v2/" >/dev/null 2>&1 && break
  [ "$i" = 30 ] && {
    echo "the local registry never answered on 127.0.0.1:${REGISTRY_PORT}"
    exit 1
  }
  sleep 1
done

# The version the packaged chart declares, which box is built as and asks for.
CHART_VERSION=$(helm show chart charts/s5n | awk '$1 == "version:" {print $2}')
[ -n "$CHART_VERSION" ] || {
  echo "charts/s5n/Chart.yaml declares no version"
  exit 1
}
CHART_REPO="oci://127.0.0.1:${REGISTRY_PORT}/charts/s5n"

# ---- the release page a chart's signature is published on -------------------
# box reads <page>/releases/download/s5n-v<version>/chart.sig, the layout a GitHub
# release serves. This run cannot write a GitHub release, so the page is a directory on
# 127.0.0.1 and every chart the run pushes is signed into it with the run's key.
signing_setup "$WORK/signing"
RELEASES="$WORK/releases"
mkdir -p "$RELEASES/releases/download"
RELEASES_PORT=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
python3 -m http.server "$RELEASES_PORT" --bind 127.0.0.1 --directory "$RELEASES" >"$WORK/releases.log" 2>&1 &
RELEASES_PID=$!
CHART_RELEASES="http://127.0.0.1:${RELEASES_PORT}"
for i in $(seq 1 100); do
  if curl -fsS -o /dev/null "${CHART_RELEASES}/" 2>/dev/null; then break; fi
  [ "$i" = 100 ] && { echo "the release page never answered on ${CHART_RELEASES}"; cat "$WORK/releases.log"; exit 1; }
  sleep 0.1
done
log "the chart release page on ${CHART_RELEASES} (pid ${RELEASES_PID})"

# shellcheck source=hack/e2e/lib/charts.sh
. hack/e2e/lib/charts.sh
# shellcheck source=hack/e2e/lib/fetch.sh
. hack/e2e/lib/fetch.sh

# Kept for update_chart: a scenario may publish more than the tree's release.
mkdir -p "$WORK/charts"
if [ -n "$PREBUILT" ]; then
  # All built it from this commit; the scenario still publishes it to its own registry.
  chart_tgz=$(prebuilt "s5n-${CHART_VERSION}.tgz")
  log "pushing the chart ${CHART_VERSION} all built once to ${CHART_REPO}"
else
  log "packaging charts/s5n ${CHART_VERSION} from this commit and pushing it to ${CHART_REPO}"
  helm package charts/s5n --destination "$WORK/charts" >/dev/null
  chart_tgz="$WORK/charts/s5n-${CHART_VERSION}.tgz"
fi
helm push "$chart_tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
sign_chart "$CHART_VERSION" || exit 1


# A leftover cluster from an interrupted run is deleted, not reused: its platform would make
# the probes say "use".
if leftover_clusters=$($KIND get clusters 2>/dev/null) && grep -qx "$CLUSTER" <<<"$leftover_clusters"; then
  log "deleting the leftover kind cluster (this test needs a fresh one)"
  $KIND delete cluster --name "$CLUSTER"
fi

log "creating kind cluster ${CLUSTER}"
$KIND create cluster --name "$CLUSTER" --config "$KIND_CONFIG" --wait 120s

if [ -n "$PREBUILT" ]; then
  log "loading the s5n and s5n-prep images all built once into ${CLUSTER}"
else
  log "building the s5n and s5n-prep images (the wiring Job, dashboard API and the app pods' init commands)"
  # No -q: --quiet hides a failed RUN's own error under the final exit code.
  docker build -t "$IMAGE" .
  docker build -f Dockerfile.prep -t "$PREP_IMAGE" .
fi
$KIND load docker-image --name "$CLUSTER" "$IMAGE"
$KIND load docker-image --name "$CLUSTER" "$PREP_IMAGE"

if [ -n "$PREBUILT" ]; then
  # Copied, not run from where it was built: --keep promises the binary that wrote the logs.
  box_bin=$(prebuilt box)
  cp "$box_bin" "$WORK/box"
  log "using the box binary all built once as ${CHART_VERSION}"
else
  log "building box ${CHART_VERSION} (the version it pulls the chart as)"
  CGO_ENABLED=0 go build -overlay "$SIGN_OVERLAY" -ldflags "-X main.version=${CHART_VERSION}" -o "$WORK/box" ./cmd/box
fi
built=$("$WORK/box" version)
[ "$built" = "$CHART_VERSION" ] || {
  echo "box reports version '${built}', want the chart version ${CHART_VERSION}"
  fail=1
}
# Every scenario but upgrade installs with this tree's box and chart; upgrade starts published.
BOX_BIN="$WORK/box"
INSTALL_VERSION="$CHART_VERSION"
$KIND get kubeconfig --name "$CLUSTER" >"$WORK/kubeconfig"

# The login's password: generated per run, written where only `box configure` reads it, and
# never in box's output. The node's users database is seeded from the same file, because
# --paths-in-node means box cannot write there (hack/authelia-users is the same
# internal/authelia code). The second account is what proves a client cannot be
# authorized by someone the box did not name.
AUTHELIA_PASSWORD=$(openssl rand -hex 16)
printf '%s\n' "$AUTHELIA_PASSWORD" >"$WORK/authelia-password"
chmod 600 "$WORK/authelia-password"
SECOND_PASSWORD=$(openssl rand -hex 16)
printf '%s\n' "$SECOND_PASSWORD" >"$WORK/second-password"
chmod 600 "$WORK/second-password"

# The user the apps run as: 1000:1000, except where box reads an app's own config as
# this run's user. `box update` snapshots what a step moves, and an app writes its
# config 0750 or tighter, so box can only read it when it is this user's -- never root,
# or nothing about ownership is tested.
SEEDBOX_PUID=1000
SEEDBOX_PGID=1000
if { [ "$SCENARIO" = update ] || [ "$SCENARIO" = upgrade ] || [ "$SCENARIO" = jellyfin ]; } && [ "$(id -u)" != 0 ]; then
  SEEDBOX_PUID=$(id -u)
  SEEDBOX_PGID=$(id -g)
fi

# Only what `box configure` creates on a real host: the roots and one /config/<instance> per
# app (setup.settingsDirs). The data categories are the wiring Job's, and pre-creating
# them would hide a first install that cannot make its root folders.
log "preparing host paths (what box configure creates on real hosts)"
docker exec "${CLUSTER}-control-plane" bash -c "
  mkdir -p '$DATA_PATH' \\
           '$CONFIG_PATH'/{qbittorrent,prowlarr,sonarr,sonarr-4k,radarr,radarr-4k,lidarr,bazarr,bazarr-4k,sabnzbd,filebrowser,plex,tautulli,seerr,jellyfin,emby,qui,autobrr,flood,maintainerr,pbh,navidrome,nzbget,calibre-web,syncthing,netronome,jackett,nzbhydra2,transmission,rtorrent,deluge,jfa-go}
  chown -R $SEEDBOX_PUID:$SEEDBOX_PGID '$DATA_PATH' '$CONFIG_PATH'"

# The update, upgrade and jellyfin scenarios' extra step: group and other get the owner's rights.
if [ "$SCENARIO" = update ] || [ "$SCENARIO" = upgrade ] || [ "$SCENARIO" = jellyfin ]; then
  docker exec "${CLUSTER}-control-plane" chmod -R a+rwX "$CONFIG_PATH"
fi

# The login's state directory box configure creates: 0700, uid 65532, the users database in place.
log "seeding the login's state directory in the node (0700, uid 65532)"
go run ./hack/authelia-users --login "$LOGIN" --password-file "$WORK/authelia-password" \
  --login "$SECOND_LOGIN" --password-file "$WORK/second-password" --out "$WORK/users_database.yml"
docker exec -i "${CLUSTER}-control-plane" bash -c '
  mkdir -p /var/lib/s5n/authelia
  cat >/var/lib/s5n/authelia/users_database.yml
  chown -R 65532:65532 /var/lib/s5n/authelia
  chmod 700 /var/lib/s5n/authelia
  chmod 600 /var/lib/s5n/authelia/users_database.yml
' <"$WORK/users_database.yml"

# Nothing below may prepare the data categories: the wiring Job owns them, and a
# first install that cannot create its own root folders is the failure this e2e
# is here to catch. A guard rather than a comment, so a pre-create cannot creep
# back in. Every scenario installs through box, so this holds for all three.
for d in "$DATA_PATH/downloads" "$DATA_PATH/media"; do
  if docker exec "${CLUSTER}-control-plane" test -e "$d"; then
    echo "${d} already exists before the install: the e2e prepared a path the wiring Job must create"; fail=1
  fi
done

# Root's values file, written by hand: the tuning `box configure` must never touch.
# The wiring image is the locally built one, under the repository the chart's
# s5n variant names (the override hack/e2e-kind.sh passes as --set), and it is
# not a catalog question, so configure has no opinion about it. It has to exist
# before bootstrap: bootstrap hands over to configure, which reads it.
#
# A shard writes it again before each cell: a cell appends its app's block to this file,
# and without it the chart's default wiring image is a published tag this node has not
# got, which the network policy proof's pods would try to pull.
base_values() {
  cat >"$WORK/values.yaml" <<EOF
wiring:
  image:
    # The locally built image, under the repository the chart's s5n variant
    # names: the same override hack/e2e-kind.sh passes as --set. Its tag carries
    # this checkout's id (see THE RUN'S IDENTITY).
    tag: ${IMAGE_TAG}
EOF
}
log "root's values file: the tuning configure must leave alone"
base_values
# The fresh scenario's ACME server is Pebble, not Let's Encrypt: the values
# file forces the production issuer, so the Certificate names s5n-letsencrypt
# and the test can prove the HTTP-01 path without the internet.
if [ "$SCENARIO" = fresh ]; then
  cat >>"$WORK/values.yaml" <<'EOF'

tls:
  issuer: letsencrypt
EOF
fi

# APPS is the app list bootstrap and configure write into the grant. Every run wants
# the whole catalog in front of it; the one step that proves a box with nothing
# on sets it to `none`, the word for the empty list.
APPS="qbittorrent,sonarr,radarr,lidarr,bazarr,sabnzbd,filebrowser,prowlarr,plex,tautulli,seerr,jellyfin,qui,autobrr,maintainerr,pbh,navidrome"
# Fresh is the one scenario that proves a reader app through the real login: it has a
# books tree for Calibre-Web, and the checks below are what prove /opds. It also proves
# the invite page jfa-go makes public, on the same log in.
[ "$SCENARIO" = fresh ] && APPS="$APPS,calibre-web,jfa-go"
# The jellyfin scenario is the one box that runs no Plex: its request page is then the
# Jellyfin-mode Seerr, which is what it exists to prove.
[ "$SCENARIO" = jellyfin ] && APPS="qbittorrent,sonarr,radarr,bazarr,prowlarr,jellyfin,seerr"

# page_args: the chart's release page for this tree's box. The tree's box is built
# with the run's throwaway key and reads this run's page. A published box has the
# committed key and verifies the original GitHub chart.sig over the mirrored chart's
# preserved manifest digest, so it must get no --chart-releases.
page_args() {
  PAGE_ARGS=()
  [ "${PUBLISHED_BOX:-}" = "$BOX_BIN" ] || PAGE_ARGS=(--chart-releases "$CHART_RELEASES")
}

# box_bootstrap_args <extra...>: what every bootstrap here passes, without the flag
# that decides whether it asks. --record points the cluster decision at this work
# directory, since the e2e is not root. No --chart-version takes the default-version
# path, so the newest-release selection runs against a real registry; the fresh
# scenario names no namespace, so box derives it from the login.
box_bootstrap_args() { # box_bootstrap_args [extra...]
  local ns_args=()
  # The plan-only switch is this tree's; a published box (the upgrade scenario's
  # first install) does not know it, and an unknown flag is a usage error. The
  # guard's cannot-filter record is a host path the dev switch moves here.
  local guard_args=()
  if [ "$BOX_BIN" = "$WORK/box" ]; then
    guard_args=(--host-guard-plan-only --guard-state "$WORK/guard-state")
  fi
  [ "$SCENARIO" = fresh ] || ns_args=(--namespace "$NS")
  # A scenario installing a published release names it; the rest take the default path.
  local version_args=()
  [ "$INSTALL_VERSION" = "$CHART_VERSION" ] || version_args=(--chart-version "$INSTALL_VERSION")
  page_args
  BOX_ARGS=(--chart-repo "$CHART_REPO" ${PAGE_ARGS[@]+"${PAGE_ARGS[@]}"} ${version_args[@]+"${version_args[@]}"} ${ACME_ARGS[@]+"${ACME_ARGS[@]}"} ${DNS_ARGS[@]+"${DNS_ARGS[@]}"} ${CA_ARGS[@]+"${CA_ARGS[@]}"} ${UNIT_ARGS[@]+"${UNIT_ARGS[@]}"}
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml"
    ${ns_args[@]+"${ns_args[@]}"} --domain "$DOMAIN"
    --data-path "$DATA_PATH" --config-path "$CONFIG_PATH"
    --apps "$APPS"
    --puid "$SEEDBOX_PUID" --pgid "$SEEDBOX_PGID"
    --login "$LOGIN" --password-file "$WORK/authelia-password"
    --paths-in-node --record "$WORK/cluster.yaml"
    ${guard_args[@]+"${guard_args[@]}"}
    --kubeconfig "$WORK/kubeconfig" "$@")
}

bootstrap() { # bootstrap <output file>
  box_bootstrap_args
  "$BOX_BIN" bootstrap --yes "${BOX_ARGS[@]}" >"$1" 2>&1
}

# bootstrap_guided <output file>: the same install with a person in front of it, the
# one path that asks. The answers come from hack/answer-pty.py, one per prompt on a
# real terminal -- box refuses to ask where nobody can answer, and a pipe would
# buffer the rest of a script away from the next prompt. The pty ends every line
# with \r, so the transcript is stripped.
bootstrap_guided() { # bootstrap_guided <output file>
  box_bootstrap_args
  python3 hack/answer-pty.py "$BOX_BIN" bootstrap --plain "${BOX_ARGS[@]}" 2>&1 | tr -d '\r' >"$1"
}

configure() { # configure <output file> [extra dev flags]
  # --paths-in-node: the paths are in the kind node, not this host, so configure neither
  # reports nor creates them and apply skips its stat. --chart-version pins the
  # release to the package pushed above, which the apply handed over to installs.
  local ns_args=()
  [ "$SCENARIO" = fresh ] || ns_args=(--namespace "$NS")
  local guard_args=()
  if [ "$BOX_BIN" = "$WORK/box" ]; then guard_args=(--host-guard-plan-only); fi
  page_args
  "$BOX_BIN" configure --yes ${guard_args[@]+"${guard_args[@]}"} --chart-repo "$CHART_REPO" ${PAGE_ARGS[@]+"${PAGE_ARGS[@]}"} --chart-version "$INSTALL_VERSION" ${DNS_ARGS[@]+"${DNS_ARGS[@]}"} ${CA_ARGS[@]+"${CA_ARGS[@]}"} \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    ${ns_args[@]+"${ns_args[@]}"} --domain "$DOMAIN" \
    --data-path "$DATA_PATH" --config-path "$CONFIG_PATH" \
    --apps "$APPS" \
    --puid 1000 --pgid 1000 \
    --login "$LOGIN" --password-file "$WORK/authelia-password" \
    --paths-in-node "${@:2}" \
    --kubeconfig "$WORK/kubeconfig" >"$1" 2>&1
}

apply() { # apply <output file>
  # --paths-in-node: only a script that wrote those directories itself passes it.
  "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --record "$WORK/cluster.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$1" 2>&1
}

# storage_state: the claims and volumes by resourceVersion, since they are not release objects.
storage_state() {
  $K get pv ${NS}-s5n-data ${NS}-s5n-config -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.resourceVersion} {end}'
  $K -n "$NS" get pvc ${NS}-s5n-data ${NS}-s5n-config -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.resourceVersion} {end}'
}

revision() {
  $HELM list -n "$NS" -o json |
    python3 -c 'import json,sys; r=json.load(sys.stdin); print(r[0]["revision"] if r else 0)'
}
release_secrets() {
  $K -n "$NS" get secret -l owner=helm,name=s5n -o name | wc -l
}
# has_receipt: box's healthy wiring receipt, folded to one row; the checks are in the log.
has_receipt() { # has_receipt <transcript>
  grep -Eq '^✓ wiring +[0-9]+ checks · [0-9]+(h[0-9]+m[0-9]+s|m[0-9]+s|s)$' "$1"
}

# assert_netpol_proof: the apply proved the cluster's CNI enforces NetworkPolicy and
# the record carries the answer, so the scenario's later applies do not repeat it.
assert_netpol_proof() { # assert_netpol_proof <transcript> <record>
  grep -qF "network policy: testing deny-all enforcement in " "$1" ||
    { echo "the apply did not prove the cluster enforces NetworkPolicy"; fail=1; }
  grep -qF "network policy: enforced" "$1" ||
    { echo "the network policy proof did not report an outcome"; fail=1; }
  grep -qxF "netpolProof: passed" "$2" ||
    { echo "the cluster record does not carry netpolProof: passed"; fail=1; }
}
# assert_no_netpol_proof: a proved cluster is not proved again, and a proof that ran
# twice would cost pods on every apply.
assert_no_netpol_proof() { # assert_no_netpol_proof <transcript>
  if grep -qF "network policy: proving" "$1"; then
    echo "the apply proved a cluster the record already says enforces NetworkPolicy"; fail=1
  fi
}

status_field() { # status_field <python expression over `d`>
  $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.status\.json}' |
    python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"
}

helm_revision() { # helm_revision <namespace>
  $HELM list -n "$1" -o json |
    python3 -c 'import json,sys; r=json.load(sys.stdin); print(r[0]["revision"] if r else 0)'
}

# What box owns, not the whole object: a controller's status write or managedFields
# timestamp bumps resourceVersion without box having written, so status churn is not
# a write.
platform_spec() {
  python3 -c 'import json,sys; o=json.load(sys.stdin); print(json.dumps({"spec": o.get("spec"), "labels": o.get("metadata", {}).get("labels")}, sort_keys=True))'
}

# The probe is the Gateway's own status; a throwaway Service's name is a tripwire.
no_probe_service() {
  local service_names
  if service_names=$($K get service -A --no-headers -o custom-columns=NAME:.metadata.name 2>/dev/null) &&
    grep -qx box-loadbalancer-probe <<<"$service_names"; then
    echo "something created a box-loadbalancer-probe Service: the Gateway is the probe"
    fail=1
  fi
}


# https_get retries while the Gateway's data plane converges: replacing a
# Certificate's Secret briefly makes the listener's certificateRef unresolved, so
# Envoy withdraws and restores 443. -k skips verification for the self-signed case.
https_get() { # https_get <address> <path> <ca-file|-> [requests]
  local addr=$1 path=$2 ca=$3 requests=${4:-60} code="" i
  for i in $(seq 1 "$requests"); do
    if [ "$ca" = - ]; then
      code=$(curl -k -sS -o /dev/null -w '%{http_code}'         --resolve "${DOMAIN}:443:${addr}" "https://${DOMAIN}${path}" 2>"$WORK/https.err" || true)
    else
      code=$(curl -sS -o /dev/null -w '%{http_code}'         --resolve "${DOMAIN}:443:${addr}" --cacert "$ca" "https://${DOMAIN}${path}" 2>"$WORK/https.err" || true)
    fi
    [ "$code" = 200 ] && break
    sleep 1
  done
  printf '%s' "$code"
}

# same_cert: two PEM documents hold the same certificate, by fingerprint.
same_cert() { # same_cert <pem-a> <pem-b>
  local a b
  a=$(printf '%s' "$1" | openssl x509 -noout -fingerprint -sha256 2>/dev/null || true)
  b=$(printf '%s' "$2" | openssl x509 -noout -fingerprint -sha256 2>/dev/null || true)
  [ -n "$a" ] && [ "$a" = "$b" ]
}

# tls_serial: the serial in a cert-manager Secret -- a renewal is a new serial, not a new UID.
tls_serial() { # tls_serial <secret-name>
  $K -n s5n-gateway get secret "$1" -o jsonpath='{.data.tls\.crt}' 2>/dev/null |
    base64 -d 2>/dev/null |
    openssl x509 -noout -serial 2>/dev/null |
    sed 's/^serial=//'
}

# host_cert: the Certificate and Secret name box gives a host (internal/platform's CertificateName).
host_cert() { printf 's5n-tls-%s' "$(printf '%s' "$1" | tr '.' '-')"; }

# retag_pinned <repository> <digest> <tag>: give the node the image a release pins a
# new tag. The tag is made in the node's containerd, which holds the image, not on the
# host: on a docker that keeps images there a pulled image is a multi-platform index
# whose other platforms were never fetched, and kind's import fails on the first.
retag_pinned() {
  local node="${CLUSTER}-control-plane"
  local images
  if ! images=$(docker exec "$node" ctr --namespace k8s.io images ls -q) ||
    ! grep -qxF "$1@$2" <<<"$images"; then
    if ! docker exec "$node" crictl pull "$1@$2" >/dev/null; then
      echo "pulling $1@$2 into the node failed"
      return 1
    fi
  fi
  if ! docker exec "$node" ctr --namespace k8s.io images tag --force "$1@$2" "$1:$3" >/dev/null; then
    echo "tagging $1@$2 as $1:$3 in the node failed"
    return 1
  fi
}

# A re-run of configure on issued certificates is seconds: every wait answers on its first
# read. A step that takes minutes means a wait ran out on a name this cluster cannot
# issue for -- how this scenario once lost 183 s twice on an unanswered name. The
# budget is well under CertificateTimeout (3m), so a timeout fails the round.
CONFIGURE_BUDGET=${CONFIGURE_BUDGET:-120}
configure_took() { # configure_took <label> <seconds>
  echo "  configure ${1}: ${2}s (budget ${CONFIGURE_BUDGET}s)"
  [ "$2" -lt "$CONFIGURE_BUDGET" ] ||
    { echo "configure ${1} took ${2}s, over its ${CONFIGURE_BUDGET}s budget: a wait ran out on a name that could not issue"; fail=1; }
}

# shellcheck source=hack/e2e/lib/user-tables.sh
. hack/e2e/lib/user-tables.sh
# shellcheck source=hack/e2e/lib/pebble.sh
. hack/e2e/lib/pebble.sh
# shellcheck source=hack/e2e/lib/oidc.sh
. hack/e2e/lib/oidc.sh
# shellcheck source=hack/e2e/lib/front-door.sh
. hack/e2e/lib/front-door.sh
# shellcheck source=hack/e2e/lib/api-keys.sh
. hack/e2e/lib/api-keys.sh
# shellcheck source=hack/e2e/lib/dashboard.sh
. hack/e2e/lib/dashboard.sh
# shellcheck source=hack/e2e/lib/invite.sh
. hack/e2e/lib/invite.sh
# shellcheck source=hack/e2e/scenarios/fresh.sh
. hack/e2e/scenarios/fresh.sh
# shellcheck source=hack/e2e/scenarios/jellyfin.sh
. hack/e2e/scenarios/jellyfin.sh
# shellcheck source=hack/e2e/scenarios/preinstalled.sh
. hack/e2e/scenarios/preinstalled.sh
# shellcheck source=hack/e2e/scenarios/foreign-gateway.sh
. hack/e2e/scenarios/foreign-gateway.sh
# shellcheck source=hack/e2e/scenarios/update.sh
. hack/e2e/scenarios/update.sh
# shellcheck source=hack/e2e/scenarios/upgrade.sh
. hack/e2e/scenarios/upgrade.sh
# shellcheck source=hack/e2e/scenarios/migrate.sh
. hack/e2e/scenarios/migrate.sh
# shellcheck source=hack/e2e/scenarios/migrate-keep.sh
. hack/e2e/scenarios/migrate-keep.sh
# shellcheck source=hack/e2e/lib/source.sh
. hack/e2e/lib/source.sh
# shellcheck source=hack/e2e/lib/rtorrent-state.sh
. hack/e2e/lib/rtorrent-state.sh
# shellcheck source=hack/e2e/scenarios/migrate-home.sh
. hack/e2e/scenarios/migrate-home.sh
# shellcheck source=hack/e2e/scenarios/migrate-swizzin.sh
. hack/e2e/scenarios/migrate-swizzin.sh
# shellcheck source=hack/e2e/scenarios/plain-helm.sh
. hack/e2e/scenarios/plain-helm.sh
# shellcheck source=hack/e2e/scenarios/cell.sh
. hack/e2e/scenarios/cell.sh
# shellcheck source=hack/e2e/scenarios/group.sh
. hack/e2e/scenarios/group.sh
no_klog() {
  # Every transcript this run wrote: a new command names its file, and a
  # hand-written list once hid a klog line.
  for f in "$WORK"/*.txt; do
    [ -e "$f" ] || continue
    # A root run's page beside a snapshot is 0600; klog writes to the screen.
    if grep -Eq '^[IWE][0-9]{4} ' "$f" 2>/dev/null; then
      # A published box's transcript is a released binary's output: a client-go
      # line there is timing and is shown, not failed.
      case " ${PUBLISHED_TRANSCRIPTS:-} " in
        *" $f "*)
          echo "  a klog line in $(basename "$f"), written by the published box (not this tree's):"
          grep -E '^[IWE][0-9]{4} ' "$f" 2>/dev/null | sed 's/^/    /'
          continue
          ;;
      esac
      echo "client-go/klog noise in $(basename "$f"):"
      grep -E '^[IWE][0-9]{4} ' "$f" 2>/dev/null
      fail=1
    fi
  done
}

# A box built with -X main.version is what a release is; without it box skips
# the chart's min-box check and the e2e could pass a floor a real box cannot.
no_dev_notice() {
  for f in "$WORK"/*.txt; do
    [ -e "$f" ] || continue
    # A root run's page beside a snapshot is 0600; the notice goes to screen.
    grep -q "built without a version" "$f" 2>/dev/null || continue
    if true; then
      echo "box skipped the min-box check: $(basename "$f") says it was built without a version"
      fail=1
    fi
  done
}

if [ "$SCENARIO" = fresh ]; then
  fresh
elif [ "$SCENARIO" = jellyfin ]; then
  jellyfin_box
elif [ "$SCENARIO" = preinstalled ]; then
  preinstalled
elif [ "$SCENARIO" = update ]; then
  update_box
elif [ "$SCENARIO" = upgrade ]; then
  upgrade_box
elif [ "$SCENARIO" = migrate ]; then
  migrate_box
elif [ "$SCENARIO" = migrate-keep ]; then
  migrate_keep_box
elif [ "$SCENARIO" = migrate-home ]; then
  migrate_home_box
elif [ "$SCENARIO" = migrate-swizzin ]; then
  migrate_swizzin_box
elif [ "$SCENARIO" = plain-helm ]; then
  plain_helm
elif [ "$SCENARIO" = cell ] || [ "$SCENARIO" = shard ]; then
  shard_box
elif [ "$SCENARIO" = group ]; then
  group_box
else
  foreign_gateway
fi
no_klog
no_dev_notice

if [ "$fail" != 0 ]; then
  log "wiring Job logs"
  $K -n "$NS" logs job/s5n-wiring --tail=80 || true
  if [ "$SCENARIO" = cell ] || [ "$SCENARIO" = shard ]; then
    log "box migrate cutover"
    cat "$WORK/cutover.txt" 2>/dev/null || true
  else
    log "box bootstrap"
    cat "$WORK/bootstrap1.txt" 2>/dev/null || true
  fi
fi

elapsed=$SECONDS
# A scenario that is one of several (a cell, a shard, a group) says which in its own lines.
LABEL=${SCENARIO_LABEL:-$SCENARIO}
if [ "$fail" = 0 ]; then log "PASS (${LABEL})"; else log "FAIL (${LABEL})"; fi
echo "wall time (${LABEL}): ${elapsed}s"
# The update and migrate scenarios' volume roots are host directories the
# seedbox's user writes into, and migrate's config root is 0600 in places, so
# the tree goes as the node's root, before the node does.
if { [ "$SCENARIO" = update ] || [ "$SCENARIO" = upgrade ] || [ "$SCENARIO" = jellyfin ] || [ "$SCENARIO" = migrate ] || [ "$SCENARIO" = cell ] || [ "$SCENARIO" = shard ] || [ "$SCENARIO" = group ]; } && [ "$KEEP" != --keep ]; then
  docker exec "${CLUSTER}-control-plane" rm -rf "$WORK/hostfs" >/dev/null 2>&1 || true
fi
[ "$KEEP" = --keep ] || $KIND delete cluster --name "$CLUSTER"
exit "$fail"
