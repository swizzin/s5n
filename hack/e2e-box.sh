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
# Ten scenarios, ten clusters (`all` runs each once, with its own work directory,
# cluster name and exit code):
#   fresh         nothing installed: box installs MetalLB, the address answers from
#                 the host, a second bootstrap changes nothing and the claims outlive
#                 `helm uninstall`.
#   jellyfin      a box with no Plex: the request page is set up against Jellyfin by
#                 the wiring Job, and the person's own Jellyfin account signs in to it
#                 and sees the libraries the release made.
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
#                 every published chart mirrored, box 0.6.0 fetched and verified, and
#                 the update path its upgrade-from floors require. The only scenario
#                 that needs the internet.
#   migrate-keep  the same source cut over with its cluster kept: box installs onto
#                 it and adopts, the source's workloads left at 0 replicas.
#   migrate       an install box did not make, taken over by `box migrate discover`
#                 and `box migrate apply` after its cluster is thrown away; Plex's
#                 database is rewritten by a one-shot Job in its own image.
#   migrate-apps  the apps `migrate` does not move, each seeded and read back through
#                 its own API.
#   migrate-home  a Syncthing whose folders live in its home on another filesystem:
#                 apply refuses, the operator's printed mv moves them, and the run
#                 after it finishes.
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
# Usage: hack/e2e-box.sh [--keep] [fresh|jellyfin|preinstalled|foreign-gateway|update|upgrade|migrate|migrate-keep|migrate-apps|migrate-home|all]   (default: all)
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
CURL_IMAGE=${CURL_IMAGE:-docker.io/curlimages/curl:8.23.0@sha256:3fb7e13e5d179a845c97d78204f3f1064d1907037f26a3ebf91710571151fd93}  # renovate: datasource=docker

KEEP=""
SCENARIO=all
for arg in "$@"; do
  case "$arg" in
    --keep) KEEP=--keep ;;
    fresh | jellyfin | preinstalled | foreign-gateway | update | upgrade | migrate | migrate-keep | migrate-apps | migrate-home | all) SCENARIO=$arg ;;
    -h | --help)
      sed -n '2,/^set -euo pipefail/p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "unknown argument: $arg (want fresh, jellyfin, preinstalled, foreign-gateway, update, upgrade, migrate, migrate-keep, migrate-apps, migrate-home or all)" >&2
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
        SLOT_FD=$fd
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

ALL_SCENARIOS=(fresh jellyfin preinstalled foreign-gateway update upgrade migrate migrate-keep migrate-apps migrate-home)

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

# signing_setup <dir>: the throwaway seed and a signer that reads it, or nothing when
# `all` built them and exported the directory every scenario signs from.
signing_setup() { # signing_setup <dir>
  [ -n "$SIGN_DIR" ] || SIGN_DIR=$1
  SIGN_OVERLAY="$SIGN_DIR/overlay.json"
  if [ -x "$SIGN_DIR/sign" ]; then return 0; fi
  mkdir -p "$SIGN_DIR/internal/selfupdate"
  go run ./hack/sign keygen "$SIGN_DIR/box-signing.key" >/dev/null
  go run ./hack/sign public "$SIGN_DIR/box-signing.key" >"$SIGN_DIR/internal/selfupdate/signing.pub"
  python3 - "$PWD/internal/selfupdate/signing.pub" "$SIGN_DIR/internal/selfupdate/signing.pub" \
    "$SIGN_OVERLAY" <<'PY'
import json, sys
json.dump({"Replace": {sys.argv[1]: sys.argv[2]}}, open(sys.argv[3], "w"))
PY
  go build -o "$SIGN_DIR/sign" ./hack/sign
}

# ---- all: build once, then the scenarios at once ------------------------------
# The eight scenarios are separate processes, each with its own work directory, cluster,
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
  log "building the s5n image, box ${chart_version} and the chart package once for all ${#ALL_SCENARIOS[@]} scenarios"
  docker build -q -t "$IMAGE" .
  # The key every scenario's chart is signed with, compiled into the one box they run.
  signing_setup "$prebuilt/signing"
  export S5N_E2E_SIGNING_DIR=$SIGN_DIR
  CGO_ENABLED=0 go build -overlay "$SIGN_OVERLAY" -ldflags "-X main.version=${chart_version}" -o "$prebuilt/box" ./cmd/box
  helm package charts/s5n --destination "$prebuilt" >/dev/null
  [ -f "$prebuilt/s5n-${chart_version}.tgz" ] || {
    echo "helm package wrote no s5n-${chart_version}.tgz into ${prebuilt}"
    exit 1
  }
  # The image is in docker's store, so the directory names its tag.
  printf '%s\n' "$IMAGE" >"$prebuilt/image"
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
  migrate-apps) CLUSTER=s5n-box-apps; DOMAIN=box.apps.example.test ;;
  migrate-home) CLUSTER=s5n-box-home; DOMAIN=box.home.example.test ;;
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
# Every scenario but these four keeps the roots inside the node, where box cannot reach
# them: --paths-in-node skips the stat a real host would pass. update, upgrade, migrate
# and migrate-keep need the opposite, because they read or copy an app's config: the
# roots are host directories bind-mounted into the node at the same absolute path, so
# the PV's hostPath, the pod's /config and box's snapshot directory all name it.
DATA_PATH=/srv/s5n/data
CONFIG_PATH=/srv/s5n/config
KIND_CONFIG=hack/kind.yaml
if [ "$SCENARIO" = update ] || [ "$SCENARIO" = upgrade ] || [ "$SCENARIO" = migrate ] || [ "$SCENARIO" = migrate-keep ] || [ "$SCENARIO" = migrate-apps ] || [ "$SCENARIO" = migrate-home ]; then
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
# The registry is a container on this host: it must not outlive the run.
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
# The image is in docker's store, so the directory names the tag instead.
prebuilt_image() {
  local tag
  tag=$(cat "${PREBUILT}/image" 2>/dev/null || true)
  [ "$tag" = "$IMAGE" ] || {
    echo "S5N_E2E_PREBUILT=${PREBUILT} carries image '${tag}', not ${IMAGE}: a scenario given that directory builds nothing, so run it without S5N_E2E_PREBUILT or run all" >&2
    exit 1
  }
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
REGISTRY_IMAGE=registry:3@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c  # renovate: datasource=docker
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

# chart_digest <version>: the manifest digest the run's registry serves for a tag now,
# which is the digest a signature covers and box pulls by.
chart_digest() { # chart_digest <version>
  curl -fsSI -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
    "http://127.0.0.1:${REGISTRY_PORT}/v2/charts/s5n/manifests/$1" 2>/dev/null | tr -d '\r' |
    sed -n 's/^[Dd]ocker-[Cc]ontent-[Dd]igest:[[:space:]]*//p' | head -1
}

# sign_chart <version>: publish the signature over the digest that version's tag points
# at now, where box reads it. Every version this run pushes is signed, or box refuses it.
sign_chart() { # sign_chart <version>
  local version=$1 digest dir
  digest=$(chart_digest "$version") || true
  [ -n "$digest" ] || { echo "the registry serves no manifest digest for s5n ${version}"; return 1; }
  dir="$RELEASES/releases/download/s5n-v${version}"
  mkdir -p "$dir"
  (cd "$SIGN_DIR" && BOX_SIGNING_KEY=$(cat "$SIGN_DIR/box-signing.key") \
    "$SIGN_DIR/sign" sign-chart "$version" "$digest" "$dir" >/dev/null) ||
    { echo "could not sign s5n ${version} (${digest})"; return 1; }
  echo "  signed s5n ${version} (${digest})"
}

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
if $KIND get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  log "deleting the leftover kind cluster (this test needs a fresh one)"
  $KIND delete cluster --name "$CLUSTER"
fi

log "creating kind cluster ${CLUSTER}"
$KIND create cluster --name "$CLUSTER" --config "$KIND_CONFIG" --wait 120s

if [ -n "$PREBUILT" ]; then
  log "loading the s5n image all built once into ${CLUSTER}"
else
  log "building the s5n image (the wiring Job and the qBittorrent credential seed)"
  docker build -q -t "$IMAGE" .
fi
$KIND load docker-image --name "$CLUSTER" "$IMAGE"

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
if { [ "$SCENARIO" = update ] || [ "$SCENARIO" = upgrade ]; } && [ "$(id -u)" != 0 ]; then
  SEEDBOX_PUID=$(id -u)
  SEEDBOX_PGID=$(id -g)
fi

# Only what `box configure` creates on a real host: the roots and one /config/<instance> per
# app (setup.settingsDirs). The data categories are the wiring Job's, and pre-creating
# them would hide a first install that cannot make its root folders.
log "preparing host paths (what box configure creates on real hosts)"
docker exec "${CLUSTER}-control-plane" bash -c "
  mkdir -p '$DATA_PATH' \\
           '$CONFIG_PATH'/{qbittorrent,prowlarr,sonarr,sonarr-4k,radarr,radarr-4k,lidarr,bazarr,bazarr-4k,sabnzbd,filebrowser,plex,tautulli,seerr,jellyfin,qui,autobrr,maintainerr,pbh,navidrome,calibre-web,transmission,deluge,jfa-go}
  chown -R $SEEDBOX_PUID:$SEEDBOX_PGID '$DATA_PATH' '$CONFIG_PATH'"

# The update and upgrade scenarios' extra step: group and other get the owner's rights.
if [ "$SCENARIO" = update ] || [ "$SCENARIO" = upgrade ]; then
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
log "root's values file: the tuning configure must leave alone"
cat >"$WORK/values.yaml" <<EOF
wiring:
  image:
    # The locally built image, under the repository the chart's s5n variant
    # names: the same override hack/e2e-kind.sh passes as --set. Its tag carries
    # this checkout's id (see THE RUN'S IDENTITY).
    tag: ${IMAGE_TAG}
EOF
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
# The migration scenario carries a second torrent client, so its box runs one too.
[ "$SCENARIO" = migrate-apps ] && APPS="$APPS,transmission,deluge"

# page_args: the chart's signature page, for this tree's box. The published box the
# upgrade scenario installs with predates the flag and verifies nothing, so it gets none.
page_args() {
  PAGE_ARGS=(--chart-releases "$CHART_RELEASES")
  [ "${PUBLISHED_BOX:-}" != "$BOX_BIN" ] || PAGE_ARGS=()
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
  grep -qF "network policy: proving a deny-all policy is enforced in " "$1" ||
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
  if $K get service -A --no-headers -o custom-columns=NAME:.metadata.name 2>/dev/null |
    grep -qx box-loadbalancer-probe; then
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
  if ! docker exec "$node" ctr --namespace k8s.io images ls -q | grep -qxF "$1@$2"; then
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

# ---- the apps that own their user table --------------------------------------
# qui and autobrr hand out an API key only to a signed-in session, so the chart
# generates a password, each init container writes it in, and the Job signs in with
# it. A receipt is the Job's own word, so these read the apps back through their APIs.

# port_forward opens an API-server tunnel to one app pod and leaves it in PF_PORT
# (process in PF_PID) -- the only way to ask these apps directly: their ingress policy
# admits the Gateway and the Job alone, and the Job's image is distroless. The tunnel
# arrives on 127.0.0.1, which curl treats as a secure context, so qui's Secure cookie
# is replayed as the Job replays it.
port_forward() { # port_forward <pod> <container-port>
  local pod=$1 port=$2 i
  PF_PORT=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  $K -n "$NS" port-forward "pod/${pod}" "${PF_PORT}:${port}" >"$WORK/pf-${pod}.log" 2>&1 &
  PF_PID=$!
  for i in $(seq 1 30); do
    if curl -sS -o /dev/null --max-time 2 "http://127.0.0.1:${PF_PORT}/" 2>/dev/null; then
      return 0
    fi
    sleep 1
  done
  echo "port-forward to ${pod}:${port} never answered"
  sed 's/^/    /' "$WORK/pf-${pod}.log" 2>/dev/null || true
  return 1
}

port_forward_stop() {
  kill "$PF_PID" 2>/dev/null || true
  wait "$PF_PID" 2>/dev/null || true
}

# assert_torrent_port <step> [the port a re-run must still have]
#
# box picks the torrent port at configure from the band the API server does not
# assign by itself (Kubernetes' ServiceNodePortStaticSubrange: dynamic
# allocation starts at the top of the range and only spills into this band once
# that is full), records it in the grant, and the chart hands the same number to
# the peers Service and to qBittorrent. A fixed port in the upper part of the
# range -- the chart's own 31111 -- is one any Service asking for "any free
# port" can win first, and then every apply of this seedbox fails on the peers
# Service. So the four things asserted here are: the grant has a port in the
# band, the Service forwards it, nothing else holds it, and the app announces it.
assert_torrent_port() { # assert_torrent_port <step> [expected]
  local step=$1 want=${2:-} port svc_port listen_port others password code
  port=$(python3 - "$WORK/grant.yaml" <<'PY'
import sys, yaml
grant = yaml.safe_load(open(sys.argv[1])) or {}
torrent = (grant.get("apps") or {}).get("qbittorrent", {}).get("torrent") or {}
print(torrent.get("port", ""))
PY
  ) || true
  echo "  ${step}: the grant's torrent port is ${port:-absent}"
  case "$port" in
    ''|*[!0-9]*) echo "the grant records no torrent port"; fail=1; return 0 ;;
  esac
  if [ "$port" -lt 30000 ] || [ "$port" -gt 30085 ]; then
    echo "the torrent port ${port} is outside the band box picks from (30000-30085)"; fail=1
  fi
  if [ -n "$want" ] && [ "$port" != "$want" ]; then
    echo "the torrent port moved from ${want} to ${port}"; fail=1
  fi
  TORRENT_PORT=$port
  svc_port=$($K -n "$NS" get service qbittorrent-peers -o jsonpath='{.spec.ports[0].nodePort}' 2>/dev/null || true)
  echo "  ${step}: the peers Service is on ${svc_port}"
  [ "$svc_port" = "$port" ] ||
    { echo "the peers Service is on ${svc_port}, the grant says ${port}"; fail=1; }
  # Nothing else in the cluster holds it: the collision this decision exists for.
  others=$($K get services --all-namespaces -o json | python3 -c '
import json, sys
port, ns, name = sys.argv[1], sys.argv[2], sys.argv[3]
for svc in json.load(sys.stdin)["items"]:
    meta = svc["metadata"]
    if meta["namespace"] == ns and meta["name"] == name:
        continue
    if any(str(p.get("nodePort", "")) == port for p in svc["spec"].get("ports") or []):
        print(meta["namespace"] + "/" + meta["name"])
' "$port" "$NS" qbittorrent-peers || true)
  [ -z "$others" ] ||
    { echo "the torrent port ${port} is also held by ${others}"; fail=1; }
  # The chart hands the value to both sides, but only qBittorrent's own answer proves it took.
  password=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)
  if [ -z "$password" ]; then
    echo "the release Secret holds no qBittorrent password"; fail=1; return 0
  fi
  port_forward qbittorrent-0 8080 || { fail=1; return 0; }
  : >"$WORK/qbt-port.jar"
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 -c "$WORK/qbt-port.jar" \
    --data-urlencode "username=admin" --data-urlencode "password=${password}" \
    "http://127.0.0.1:${PF_PORT}/api/v2/auth/login" || true)
  listen_port=""
  # Any 2xx is a sign-in: qBittorrent 5 answers 204 with no body.
  case "$code" in
    2??)
      listen_port=$(curl -sS --max-time 15 -b "$WORK/qbt-port.jar" \
        "http://127.0.0.1:${PF_PORT}/api/v2/app/preferences" 2>/dev/null |
        python3 -c 'import json,sys; print(json.load(sys.stdin).get("listen_port",""))' 2>/dev/null || true)
      ;;
    *)
      echo "qBittorrent's API answered ${code:-nothing} to its own password"
      ;;
  esac
  port_forward_stop
  echo "  ${step}: qBittorrent listens on ${listen_port:-unknown}"
  [ "$listen_port" = "$port" ] ||
    { echo "qBittorrent listens on ${listen_port:-unknown}, the grant says ${port}"; fail=1; }
}

# qui_session signs in and leaves QUI_LOGIN_CODE and the raw cookie, captured because qui's
# is Secure and a jar would refuse it over http://.
qui_session() { # qui_session <base-url>
  local base=$1
  : >"$WORK/qui-headers"
  QUI_LOGIN_CODE=$(curl -sS -o "$WORK/qui-login.json" -D "$WORK/qui-headers" -w '%{http_code}' \
    -X POST "http://127.0.0.1:${PF_PORT}${base}/api/auth/login" \
    -H 'Content-Type: application/json' \
    --data "{\"username\":\"${QUI_USER}\",\"password\":\"${QUI_PASSWORD}\"}" 2>/dev/null || true)
  QUI_COOKIE=$(sed -n 's/^[Ss]et-[Cc]ookie: *\([^;]*\);.*/\1/p' "$WORK/qui-headers" | head -1 || true)
  QUI_LOGIN_BODY=$(head -c 300 "$WORK/qui-login.json" 2>/dev/null || true)
}

# qui_change_password changes the account as its settings page does: a PUT
# (internal/api/server.go:502), not a POST.
qui_change_password() { # qui_change_password <base-url> <current> <new>
  local base=$1 current=$2 next=$3
  curl -sS -o "$WORK/qui-change.json" -w '%{http_code}' \
    -X PUT "http://127.0.0.1:${PF_PORT}${base}/api/auth/change-password" \
    -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' \
    -H 'Content-Type: application/json' \
    --data "{\"currentPassword\":\"${current}\",\"newPassword\":\"${next}\"}" 2>/dev/null || true
}

# autobrr_session signs in with a cookie jar, its cookie not being Secure.
autobrr_session() { # autobrr_session <base-url> <jar>
  local base=$1 jar=$2
  AUTOBRR_LOGIN_CODE=$(curl -sS -c "$jar" -o /dev/null -w '%{http_code}' \
    -X POST "http://127.0.0.1:${PF_PORT}${base}/api/auth/login" \
    -H 'Content-Type: application/json' \
    --data "{\"username\":\"${AUTOBRR_USER}\",\"password\":\"${AUTOBRR_PASSWORD}\"}" 2>/dev/null || true)
}

# rerun_wiring runs the release's wiring Job again without moving the release: a helm
# upgrade would leave the release "failed" on a failing hook, and box refuses such a
# release, which would hide the rest of the run behind it.
rerun_wiring() { # rerun_wiring <output file>
  $K -n "$NS" delete job s5n-wiring-rerun --ignore-not-found >/dev/null 2>&1 || true
  $K -n "$NS" get job s5n-wiring -o json |
    python3 -c 'import json, sys
job = json.loads(sys.stdin.read())
meta = {"name": "s5n-wiring-rerun", "namespace": job["metadata"]["namespace"]}
if job["metadata"].get("labels"):
    meta["labels"] = job["metadata"]["labels"]
out = {"apiVersion": "batch/v1", "kind": "Job", "metadata": meta, "spec": job["spec"]}
# The selector belongs to the controller, so a copied Job drops it.
out["spec"].pop("selector", None)
# And the identity the controller writes into the template labels, refused twice.
for k in ("batch.kubernetes.io/controller-uid", "controller-uid",
          "batch.kubernetes.io/job-name", "job-name"):
    out["spec"]["template"]["metadata"]["labels"].pop(k, None)
print(json.dumps(out))' 2>/dev/null >"$1.json" || true
  if ! $K -n "$NS" apply -f "$1.json" >>"$1" 2>&1; then
    echo "could not create the re-run Job:"; tail -5 "$1"
    return 1
  fi
  # Complete *or* Failed: the changed-password case is deliberately a failing run.
  local i state
  for i in $(seq 1 150); do
    state=$($K -n "$NS" get job s5n-wiring-rerun \
      -o jsonpath='{.status.conditions[?(@.type=="Complete")].status}{.status.conditions[?(@.type=="Failed")].status}' \
      2>/dev/null || true)
    case "$state" in
      True* | *True) break ;;
    esac
    sleep 2
  done
  echo "s5n-wiring-rerun finished: ${state:-no condition}" >>"$1"
}

# ---- the ACME test server ----------------------------------------------------
# Pebble: Let's Encrypt's test ACME server, same protocol, no rate limits, its CA
# fetched from its management API and its HTTP-01 validated on port 80 through the
# Gateway. pebble_nodeports pins its two from the bottom of the static band, checked
# free first: a pin in the upper band can collide with a nodePort the API server
# already gave another Service, depending only on what else the cluster holds.
pebble_nodeports() {
  local existing used p out=()
  existing=$($K -n pebble get svc pebble -o jsonpath='{.spec.ports[*].nodePort}' 2>/dev/null || true)
  if [ "$(wc -w <<<"$existing")" -eq 2 ]; then echo "$existing"; return 0; fi
  used=" $($K get svc -A -o jsonpath='{.items[*].spec.ports[*].nodePort}' 2>/dev/null) "
  for p in $(seq 30085 -1 30000); do
    case "$used" in *" $p "*) continue ;; esac
    out+=("$p")
    [ "${#out[@]}" -eq 2 ] && break
  done
  [ "${#out[@]}" -eq 2 ] || { echo "no two free nodePorts in 30000-30085 for Pebble" >&2; return 1; }
  echo "${out[@]}"
}

install_pebble() {
  log "Pebble 2.10.1 (the ACME test server) in the cluster, pinned by digest"
  read -r PEBBLE_ACME_PORT PEBBLE_MGMT_PORT < <(pebble_nodeports) || { echo "Pebble has no nodePorts"; fail=1; return 0; }
  node_ip=$($K get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
  $K create namespace pebble --dry-run=client -o yaml | $K apply -f - >/dev/null
  cat <<EOF | $K apply -f - >/dev/null
apiVersion: v1
kind: ConfigMap
metadata:
  name: pebble
  namespace: pebble
data:
  pebble-config.json: |
    {
      "pebble": {
        "listenAddress": "0.0.0.0:14000",
        "managementListenAddress": "0.0.0.0:15000",
        "certificate": "/test/certs/localhost/cert.pem",
        "privateKey": "/test/certs/localhost/key.pem",
        "httpPort": 80,
        "tlsPort": 5001,
        "ocspResponderURL": "",
        "externalAccountBindingRequired": false
      }
    }
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: pebble
  namespace: pebble
spec:
  replicas: 1
  selector:
    matchLabels:
      app: pebble
  template:
    metadata:
      labels:
        app: pebble
    spec:
      containers:
        - name: pebble
          image: ${PEBBLE_IMAGE}
          args: ["-config", "/config/pebble-config.json"]
          ports:
            - {containerPort: 14000, name: acme}
            - {containerPort: 15000, name: management}
          readinessProbe:
            tcpSocket: {port: 14000}
            initialDelaySeconds: 2
          volumeMounts:
            - {name: config, mountPath: /config, readOnly: true}
      volumes:
        - name: config
          configMap:
            name: pebble
---
apiVersion: v1
kind: Service
metadata:
  name: pebble
  namespace: pebble
spec:
  type: NodePort
  selector:
    app: pebble
  ports:
    # Both are pinned, from the static band (pebble_nodeports).
    - {name: acme, port: 14000, targetPort: 14000, nodePort: ${PEBBLE_ACME_PORT}}
    - {name: management, port: 15000, targetPort: 15000, nodePort: ${PEBBLE_MGMT_PORT}}
EOF
  $K -n pebble rollout status deploy/pebble --timeout=180s || { echo "Pebble never rolled out"; fail=1; return 0; }
  for i in $(seq 1 60); do
    if curl -k -fsS "https://${node_ip}:${PEBBLE_MGMT_PORT}/roots/0" -o "$WORK/pebble-root.pem" 2>/dev/null; then
      break
    fi
    if [ "$i" = 60 ]; then
      echo "Pebble never served its root CA"; fail=1; return 0
    fi
    sleep 2
  done
  echo "  Pebble root CA in $WORK/pebble-root.pem"
}

# cert-manager's HTTP-01 self-check and Pebble resolve the test name themselves, so
# a CoreDNS hosts entry is the smallest change that points it at the Gateway. This is
# the test's own DNS; nothing in the chart or box depends on it.
patch_coredns() { # patch_coredns <gateway-address> <host>...
  local addr=$1; shift
  $K -n kube-system get cm coredns -o jsonpath='{.data.Corefile}' >"$WORK/Corefile" || return 1
  python3 - "$WORK/Corefile" "$addr" "$@" <<'PYEOF' || return 1
import sys
path, addr, hosts = sys.argv[1], sys.argv[2], sys.argv[3:]
text = open(path).read()
block = "    hosts {\n"
for host in hosts:
    if host in text:
        continue
    block += "        " + addr + " " + host + "\n"
block += "        fallthrough\n    }\n"
marker = "    forward . /etc/resolv.conf"
if marker not in text:
    raise SystemExit("the CoreDNS Corefile has no forward block to patch")
text = text.replace(marker, block + marker, 1)
open(path, "w").write(text)
PYEOF
  $K -n kube-system create cm coredns --from-file=Corefile="$WORK/Corefile" --dry-run=client -o yaml | $K apply -f - >/dev/null
  $K -n kube-system rollout restart deploy/coredns >/dev/null
  $K -n kube-system rollout status deploy/coredns --timeout=120s >/dev/null
}

# ---- the OIDC provider ------------------------------------------------------
# An app that signs in through the login dials https://<host>/auth, which resolves
# nowhere inside a cluster and is signed by the box's certificate: three things must
# hold at once -- the pod's alias, the trust root it verifies with, and a
# NetworkPolicy that lets it reach the proxy.
#
# Ready is proof of those three only for FileBrowser, whose discovery runs at start
# and is fatal (pkg/settings/config.go:562-571 at v2.1.0-stable). qui discovers on
# demand (internal/api/handlers/oidc.go:87-113 at v1.36.1) and autobrr retries in the
# background for about four minutes (internal/auth/oidc.go at v1.90.0), so for them
# the sign-in is what proves the client's configuration. The client secret is one
# Secret in this namespace and the login keeps only its digest; both are asserted.
assert_oidc() { # assert_oidc <domain> <app> <environment prefix>
  local domain=$1 app=$2 prefix=$3
  local secret_name proxy_ip alias_ip alias_host issuer client redirect ssl_dir disc
  local grant_ip cm_digest stored_digest plaintext policy provider has_hmac anchor eg_port
  local config
  # Ready proves nothing about the issuer for these clients, so the objects are read.
  $K -n "$NS" wait --for=condition=Ready "pod/${app}-0" --timeout=300s ||
    { echo "${app}-0 never became Ready"; fail=1; }
  case "$app" in
    filebrowser)
      # FileBrowser Quantum's config is a file the chart writes, which holds the client
      # id and issuer; its one secret has no file spelling, so it comes from the
      # Secret through the environment, as box wrote it.
      config=$($K -n "$NS" get configmap "${app}-config" -o jsonpath='{.data.config\.yaml}' 2>/dev/null || true)
      echo "  ${app} config: $(printf '%s' "$config" | grep -c '') lines"
      local want
      for want in 'oidc:' 'enabled: true' "clientId: \"${NS}-${app}\"" \
                  "issuerUrl: \"https://${domain}/auth\"" 'trustProxyHeaders: true' \
                  'password:' 'enabled: false'; do
        printf '%s' "$config" | grep -qF -- "$want" ||
          { echo "${app}'s config.yaml has no ${want}"; fail=1; }
      done
      printf '%s' "$config" | grep -qF 'noauth: true' &&
        { echo "${app}'s config.yaml carries noauth beside the provider"; fail=1; }
      printf '%s' "$config" | grep -qi 'clientSecret' &&
        { echo "${app}'s config.yaml carries the client secret: a ConfigMap is not a Secret"; fail=1; }
      secret_name=$($K -n "$NS" get statefulset "$app" -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="FILEBROWSER_OIDC_CLIENT_SECRET")].valueFrom.secretKeyRef.name}' 2>/dev/null || true)
      local secret_key
      secret_key=$($K -n "$NS" get statefulset "$app" -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="FILEBROWSER_OIDC_CLIENT_SECRET")].valueFrom.secretKeyRef.key}' 2>/dev/null || true)
      echo "  ${app} reads client secret from ${secret_name:-nothing}, key ${secret_key:-nothing}"
      [ "$secret_name" = "s5n-oidc-${app}" ] && [ "$secret_key" = client-secret ] ||
        { echo "${app} does not read the client secret box wrote"; fail=1; }
      ;;
    *)
      secret_name=$($K -n "$NS" get statefulset "$app" \
        -o jsonpath='{.spec.template.spec.volumes[?(@.name=="oidc")].secret.secretName}' 2>/dev/null || true)
      echo "  ${app} mounts client secret: ${secret_name:-nothing}"
      [ "$secret_name" = "s5n-oidc-${app}" ] ||
        { echo "${app} does not mount the client secret box wrote"; fail=1; }
      ;;
  esac

  proxy_ip=$($K -n envoy-gateway-system get service \
    -l 'app.kubernetes.io/name=envoy,gateway.envoyproxy.io/owning-gateway-name=s5n,gateway.envoyproxy.io/owning-gateway-namespace=s5n-gateway' \
    -o jsonpath='{.items[0].spec.clusterIP}' 2>/dev/null || true)
  alias_ip=$($K -n "$NS" get statefulset "$app" -o jsonpath='{.spec.template.spec.hostAliases[0].ip}' 2>/dev/null || true)
  alias_host=$($K -n "$NS" get statefulset "$app" -o jsonpath='{.spec.template.spec.hostAliases[0].hostnames[0]}' 2>/dev/null || true)
  echo "  ${app} alias: ${alias_host} -> ${alias_ip} (proxy Service ${proxy_ip})"
  [ -n "$proxy_ip" ] || { echo "the Gateway's proxy Service has no ClusterIP to alias"; fail=1; }
  [ "$alias_ip" = "$proxy_ip" ] ||
    { echo "${app} aliases ${alias_ip}, want the proxy Service's ${proxy_ip}"; fail=1; }
  [ "$alias_host" = "$domain" ] ||
    { echo "${app} aliases ${alias_host}, want the box's own name ${domain}"; fail=1; }

  # box wrote the address into the grant at configure: a user's apply never reads the Gateway's namespace.
  grant_ip=$(sed -n 's/^ *gatewayIP: *//p' "$WORK/grant.yaml" | head -1 || true)
  echo "  grant's gatewayIP: ${grant_ip:-absent}"
  [ "$grant_ip" = "$proxy_ip" ] ||
    { echo "the grant records ${grant_ip:-no address}, want the proxy Service's ${proxy_ip}"; fail=1; }

  # The login registered this client's redirect URI, so the client's own config must
  # agree: qui and autobrr are told theirs through the environment, and FileBrowser
  # builds it from the trusted proxy headers.
  ssl_dir=$($K -n "$NS" get statefulset "$app" -o jsonpath='{.spec.template.spec.containers[0].env[?(@.name=="SSL_CERT_DIR")].value}' 2>/dev/null || true)
  if [ "$app" != filebrowser ]; then
    issuer=$($K -n "$NS" get statefulset "$app" -o jsonpath="{.spec.template.spec.containers[0].env[?(@.name==\"${prefix}__OIDC_ISSUER\")].value}" 2>/dev/null || true)
    client=$($K -n "$NS" get statefulset "$app" -o jsonpath="{.spec.template.spec.containers[0].env[?(@.name==\"${prefix}__OIDC_CLIENT_ID\")].value}" 2>/dev/null || true)
    redirect=$($K -n "$NS" get statefulset "$app" -o jsonpath="{.spec.template.spec.containers[0].env[?(@.name==\"${prefix}__OIDC_REDIRECT_URL\")].value}" 2>/dev/null || true)
    echo "  ${app}: issuer ${issuer}, client ${client}, redirect ${redirect}, SSL_CERT_DIR ${ssl_dir}"
    [ "$issuer" = "https://${domain}/auth" ] || { echo "${app}'s issuer is ${issuer}"; fail=1; }
    [ "$client" = "${NS}-${app}" ] || { echo "${app}'s client id is ${client}"; fail=1; }
    [ "$redirect" = "https://${domain}/${app}/api/auth/oidc/callback" ] ||
      { echo "${app}'s redirect URI is ${redirect}: it must be the callback path it builds from its base URL"; fail=1; }
  else
    echo "  ${app}: issuer, client and callback are its config.yaml (asserted above), SSL_CERT_DIR ${ssl_dir}"
  fi
  [ "$ssl_dir" = /etc/s5n-host-ca ] ||
    { echo "SSL_CERT_DIR is ${ssl_dir}: the anchor is added to the bundle, never substituted for it"; fail=1; }

  # The digest the login's configuration holds is the one box stored beside the
  # signing material, and the plaintext is in this namespace. Looked up by client id:
  # two clients share the file.
  policy=$($K -n s5n-system get configmap s5n-authelia -o jsonpath='{.data.configuration\.yml}' 2>/dev/null || true)
  cm_digest=$(printf '%s' "$policy" | python3 -c 'import sys, yaml
conf = yaml.safe_load(sys.stdin.read()) or {}
for c in conf.get("identity_providers", {}).get("oidc", {}).get("clients", []):
    if c.get("client_id") == sys.argv[1]:
        print(c.get("client_secret", ""))
' "${NS}-${app}" || true)
  stored_digest=$($K -n s5n-system get secret s5n-authelia -o jsonpath="{.data.oidc-client-${NS}-${app}}" 2>/dev/null | base64 -d || true)
  plaintext=$($K -n "$NS" get secret "s5n-oidc-${app}" -o jsonpath='{.data.client-secret}' 2>/dev/null | base64 -d || true)
  echo "  ${app} client secret: ${#plaintext} characters in ${NS}/s5n-oidc-${app}, digest ${cm_digest:0:24}..."
  case "$cm_digest" in
    '$pbkdf2-sha512$310000$'*) : ;;
    *) echo "the login's client_secret for ${app} is not a pbkdf2-sha512 digest: ${cm_digest}"; fail=1 ;;
  esac
  [ "$cm_digest" = "$stored_digest" ] ||
    { echo "the configuration's digest and the one stored in the login's Secret differ for ${app}"; fail=1; }
  [ "${#plaintext}" -ge 40 ] ||
    { echo "the client secret in ${NS} is ${#plaintext} characters, want the generated 48"; fail=1; }

  # The signing material is a file in the same Secret, which the configuration omits.
  provider=$($K -n s5n-system get secret s5n-authelia -o jsonpath='{.data.oidc\.yml}' 2>/dev/null | base64 -d || true)
  has_hmac=$(printf '%s' "$provider" | grep -c "hmac_secret:" || true)
  echo "  provider file: ${#provider} bytes, hmac_secret lines ${has_hmac}"
  [ "$has_hmac" = 1 ] || { echo "the login's Secret carries no oidc.yml with an hmac_secret"; fail=1; }
  case "$provider" in
    *"BEGIN RSA PRIVATE KEY"*) : ;;
    *) echo "the login's Secret carries no RSA signing key"; fail=1 ;;
  esac

  # The policy is this seedbox's and admits only this box's account.
  printf '%s' "$policy" | grep -q "authorization_policy: '${NS}'" ||
    { echo "${app}'s client does not name this box's authorization policy"; fail=1; }
  printf '%s' "$policy" | grep -q "user:${LOGIN}" ||
    { echo "the policy admits no ${LOGIN}: the rule and the login's account disagree"; fail=1; }

  # The anchor, when the box's certificate is not publicly trusted: the root the pod mounts.
  anchor=$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null || true)
  if [ -n "$anchor" ]; then
    printf '%s' "$anchor" | grep -q "BEGIN CERTIFICATE" ||
      { echo "the anchor ConfigMap carries no certificate"; fail=1; }
    printf '%s' "$anchor" | grep -q "PRIVATE KEY" &&
      { echo "the anchor ConfigMap carries a private key"; fail=1; }
    echo "  anchor: $(printf '%s' "$anchor" | grep -c 'BEGIN CERTIFICATE') certificate(s) in ${NS}/s5n-host-ca"
  else
    echo "  anchor: none, and the box's certificate is publicly trusted"
  fi

  # Discovery from inside the app's pod, over the box's own name. curl here is
  # OpenSSL, whose directory lookup finds only subject-hash names (<hash>.0), so
  # SSL_CERT_DIR -- right for a Go client -- trusts nothing in it; curl gets the file.
  local ca_args=()
  if [ -n "$anchor" ]; then
    ca_args=(--cacert /etc/s5n-host-ca/ca.crt)
  fi
  disc=$($K -n "$NS" exec "${app}-0" -- curl -sS --max-time 15 "${ca_args[@]}" \
    "https://${domain}/auth/.well-known/openid-configuration" 2>"$WORK/oidc-discovery.err" || true)
  if [ -z "$disc" ]; then
    echo "${app}'s pod got no discovery document from https://${domain}/auth: the alias, the anchor or the egress rule is wrong"
    sed 's/^/    curl: /' "$WORK/oidc-discovery.err" 2>/dev/null || true
    fail=1
  else
    printf '%s' "$disc" >"$WORK/oidc-discovery.json"
    if python3 -c 'import json, sys
domain, path = sys.argv[1], sys.argv[2]
d = json.load(open(path))
want = "https://%s/auth" % domain
if d.get("issuer") != want:
    print("  discovery issuer is %r, want %r" % (d.get("issuer"), want)); sys.exit(1)
for key in ("authorization_endpoint", "token_endpoint", "jwks_uri", "userinfo_endpoint"):
    if not d.get(key, "").startswith(want + "/"):
        print("  %s is %r, want a URL under %r" % (key, d.get(key), want)); sys.exit(1)
print("  discovery: issuer %s, token %s, jwks %s" % (d["issuer"], d["token_endpoint"], d["jwks_uri"]))' "$domain" "$WORK/oidc-discovery.json"; then
      :
    else
      echo "the discovery document is not the one this box's issuer advertises"
      fail=1
    fi
  fi

  # Egress to the proxy's container port: 443 would admit nothing, NetworkPolicy coming after DNAT.
  eg_port=$($K -n "$NS" get networkpolicy "${app}-oidc-egress" -o jsonpath='{.spec.egress[0].ports[0].port}' 2>/dev/null || true)
  echo "  ${app}-oidc-egress port: ${eg_port:-missing}"
  [ "$eg_port" = 10443 ] || { echo "the ${app} OIDC egress rule names ${eg_port:-no port}, want 10443"; fail=1; }
}

# ---- an app's own sign-in: the OIDC round trip, without a browser ----------
# An app the catalog marks `oidc: true` is a client of the login's own provider, and
# its OIDC routes sit behind the edge's login like every path on the host, so one
# visit is two sign-ins that look like one. With a cookie jar: the app page's
# redirect, the portal's first factor, the app's own start (the authorization URL,
# which sets its state), Authelia's authorization endpoint, the callback, and an
# endpoint only that session opens -- refused without it, so a 200 cannot come from
# the edge alone.
#
# Authelia is asked twice, for the flow's two arms: with the portal's cookie the
# authorization endpoint answers at once (consent is implicit, no page appears),
# and without it, 303 to the portal with flow=openid_connect&flow_id=<id>, which the
# first factor is then asked with (internal/handlers/types.go:111 Flow/FlowID;
# response.go:155-313 resumes it). OIDC_JAR is the signed-in jar.

# portal_login <jar> <login> <password> <target url> <address> <ca-file|->: the browser's form.
portal_login() {
  local jar=$1 login=$2 password=$3 target=$4 addr=$5 ca=$6
  local ca_args=(--cacert "$ca") body
  [ "$ca" = - ] && ca_args=(-k)
  body=$(python3 -c 'import json, sys
print(json.dumps({"username": sys.argv[1], "password": sys.argv[2], "targetURL": sys.argv[3]}))' \
    "$login" "$password" "$target")
  PORTAL_CODE=$(curl -sS -o "$WORK/portal-login.json" -w '%{http_code}' \
    -b "$jar" -c "$jar" -X POST "https://${DOMAIN}/auth/api/firstfactor" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    -H 'Content-Type: application/json' --data "$body" 2>"$WORK/portal-login.err" || true)
  PORTAL_BODY=$(cat "$WORK/portal-login.json" 2>/dev/null || true)
}

# json_field: one field of a JSON file, or "" for a body that is not JSON.
json_field() { # json_field <file> <dotted.path>
  python3 -c 'import json, sys
try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
    for part in sys.argv[2].split("."):
        doc = doc[part]
    print(doc if isinstance(doc, str) else "")
except Exception:
    print("")' "$1" "$2" 2>/dev/null || true
}

# oidc_login <app> <base path> <api path> <address> <ca-file|->: an app's whole sign-in.
oidc_login() {
  local app=$1 base=$2 api=$3 addr=$4 ca=$5
  local ca_args=(--cacert "$ca")
  [ "$ca" = - ] && ca_args=(-k)
  local jar="$WORK/oidc-${app}-jar.txt"
  local expired="$WORK/oidc-${app}-expired.txt"
  local edge="$WORK/oidc-${app}-edge.txt"
  local hdrs="$WORK/oidc-${app}-headers.txt"
  local url="https://${DOMAIN}${base}"
  local code location rd auth_url flow_id redirect callback body
  OIDC_JAR=$jar
  rm -f "$jar" "$expired" "$edge"

  # 1. The app's page, no cookie: the edge's redirect carries where to come back.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "$url/" 2>"$WORK/oidc.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  ${app}: GET ${url}/ without a cookie: ${code} -> ${location}"
  [ "$code" = 302 ] || { echo "the unauthenticated ${base}/ answered ${code}, not the portal's redirect"; fail=1; }
  case "$location" in
    "https://${DOMAIN}/auth/"*) : ;;
    *) echo "the redirect does not point at the portal: ${location}"; fail=1 ;;
  esac
  rd=$(printf '%s' "$location" | python3 -c 'import sys, urllib.parse as u
print(u.parse_qs(u.urlparse(sys.stdin.read()).query).get("rd", [""])[0])' || true)
  # A portal redirect always carries rd; without one, the app's own page.
  [ -n "$rd" ] || rd="https://${DOMAIN}${base}/"

  # 2. The portal, with the password the run generated.
  portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "$rd" "$addr" "$ca"
  echo "  ${app}: POST /auth/api/firstfactor: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] || { echo "the portal refused the box's own account (${PORTAL_CODE})"; fail=1; }

  # 3. The app's own start, in the same jar that makes the callback (its state lives
  #    in its session). qui and autobrr answer with the URL as JSON, FileBrowser with
  #    a redirect; both set the state cookie the callback checks.
  if [ "$app" = filebrowser ]; then
    : >"$hdrs"
    code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
      -b "$jar" -c "$jar" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
      "$url/api/auth/oidc/login" 2>"$WORK/oidc.err" || true)
    auth_url=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
    echo "  ${app}: GET ${base}/api/auth/oidc/login: ${code}, authorization URL ${auth_url%%\?*}"
    [ "$code" = 302 ] || { echo "the app's OIDC start answered ${code}, not the provider's redirect"; fail=1; }
  else
    code=$(curl -sS -o "$WORK/oidc-${app}-config.json" -w '%{http_code}' \
      -b "$jar" -c "$jar" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
      "$url/api/auth/oidc/config" 2>"$WORK/oidc.err" || true)
    body=$(cat "$WORK/oidc-${app}-config.json" 2>/dev/null || true)
    auth_url=$(json_field "$WORK/oidc-${app}-config.json" authorizationUrl)
    echo "  ${app}: GET ${base}/api/auth/oidc/config: ${code}, authorization URL ${auth_url%%\?*}"
    [ "$code" = 200 ] || { echo "the app's OIDC start answered ${code}"; fail=1; }
  fi
  printf '%s\n' "$auth_url" >"$WORK/oidc-${app}-authurl"
  case "$auth_url" in
    "https://${DOMAIN}/auth/"*) : ;;
    *) echo "the authorization URL is not this box's issuer: ${auth_url}"; fail=1 ;;
  esac
  # autobrr 1.91: its own password login must stay routable for the Job's account
  # (off, the endpoint answers 403 and no downloader is registered), and the app's
  # automatic login keeps the form from a person. One decision, asserted once.
  if [ "$app" = autobrr ]; then
    auto=$(grep -o '"autoRedirect":[a-z]*' "$WORK/oidc-${app}-config.json" || true)
    builtin=$(grep -o '"disableBuiltInLogin":[a-z]*' "$WORK/oidc-${app}-config.json" || true)
    echo "  ${app}: login page ${auto:-no autoRedirect}, ${builtin:-no disableBuiltInLogin}"
    [ "$auto" = '"autoRedirect":true' ] ||
      { echo "autobrr's login page does not send a signed-out browser to the provider, so it offers its password form"; fail=1; }
    [ "$builtin" = '"disableBuiltInLogin":false' ] ||
      { echo "autobrr was told to switch its built-in login off, which also refuses the wiring Job's password login: ${builtin:-missing}"; fail=1; }
  fi

  # 4a. Signed in at the edge: the callback and a code, consent being implicit.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -b "$jar" -c "$jar" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    "$auth_url" 2>"$WORK/oidc.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  ${app}: the authorization endpoint, signed in: ${code} -> ${location%%\?*}"
  case "$code" in
    302 | 303) : ;;
    *) echo "the authorization endpoint answered ${code} to a signed-in request"; fail=1 ;;
  esac
  case "$location" in
    "https://${DOMAIN}${base}/api/auth/oidc/callback?"*) : ;;
    *) echo "the authorization endpoint sent the browser to ${location}, not the app's callback"; fail=1 ;;
  esac
  case "$location" in
    *"code="*) : ;;
    *) echo "the redirect to the callback carries no code"; fail=1 ;;
  esac

  # 4b. The other arm: the same request with the portal's cookie dropped, the app's state kept.
  cp "$jar" "$expired"
  python3 - "$expired" <<'PY'
import sys
path = sys.argv[1]
lines = [l for l in open(path, encoding="utf-8") if "authelia_session" not in l]
open(path, "w", encoding="utf-8").writelines(lines)
PY
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -b "$expired" -c "$expired" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    "$auth_url" 2>"$WORK/oidc.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  ${app}: the authorization endpoint without the portal's cookie: ${code} -> ${location}"
  [ "$code" = 303 ] ||
    { echo "an unauthenticated authorization request answered ${code}, want the portal's 303"; fail=1; }
  case "$location" in
    *"flow=openid_connect"*) : ;;
    *) echo "the portal's redirect carries no openid_connect flow: ${location}"; fail=1 ;;
  esac
  flow_id=$(printf '%s' "$location" | python3 -c 'import sys, urllib.parse as u
print(u.parse_qs(u.urlparse(sys.stdin.read()).query).get("flow_id", [""])[0])' || true)
  echo "  ${app}: portal flow id ${flow_id:-absent}"
  [ -n "$flow_id" ] || fail=1

  # The flow id is what makes the answer resume the OIDC request, not the app page.
  body=$(python3 -c 'import json, sys
print(json.dumps({"username": sys.argv[1], "password": sys.argv[2],
                  "flow": "openid_connect", "flowID": sys.argv[3]}))' \
    "$LOGIN" "$AUTHELIA_PASSWORD" "$flow_id")
  code=$(curl -sS -o "$WORK/oidc-${app}-flow.json" -w '%{http_code}' \
    -b "$expired" -c "$expired" -X POST "https://${DOMAIN}/auth/api/firstfactor" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    -H 'Content-Type: application/json' --data "$body" 2>"$WORK/oidc.err" || true)
  redirect=$(json_field "$WORK/oidc-${app}-flow.json" data.redirect)
  echo "  ${app}: POST /auth/api/firstfactor with the flow id: ${code}, next ${redirect%%\?*}"
  [ "$code" = 200 ] || { echo "the portal refused the flow's first factor (${code})"; fail=1; }
  [ -n "$redirect" ] ||
    { echo "the portal's first factor answered with no next step: $(head -c 200 "$WORK/oidc-${app}-flow.json" 2>/dev/null)"; fail=1; }
  case "$redirect" in
    "https://${DOMAIN}/auth/api/oidc/authorization?"*) : ;;
    *) echo "the flow's next step is ${redirect}, not the authorization endpoint"; fail=1 ;;
  esac
  # A consent step would be the page implicit consent exists to remove.
  case "$redirect" in
    *"/oidc/consent"*) echo "the flow asked for consent: ${redirect}"; fail=1 ;;
  esac

  # 5. Resume: the endpoint issues the code, the callback redeems it and opens a session.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -b "$expired" -c "$expired" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    "$redirect" 2>"$WORK/oidc.err" || true)
  callback=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  ${app}: the authorization endpoint, resumed: ${code} -> ${callback%%\?*}"
  case "$code" in
    302 | 303) : ;;
    *) echo "resuming the flow answered ${code}"; fail=1 ;;
  esac
  case "$callback" in
    "https://${DOMAIN}${base}/api/auth/oidc/callback?"*) : ;;
    *) echo "the resumed flow sent the browser to ${callback}, not the app's callback"; fail=1 ;;
  esac
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -b "$expired" -c "$expired" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    "$callback" 2>"$WORK/oidc.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  ${app}: GET the callback: ${code} -> ${location}"
  [ "$code" = 302 ] ||
    { echo "the callback answered ${code}: the code exchange did not complete"; fail=1; }
  # Where the app lands differs: qui answers an absolute URL, autobrr a path.
  case "$location" in
    "https://${DOMAIN}${base}"* | "${base}"*) : ;;
    *) echo "the callback sent the browser to ${location}, not back into the app"; fail=1 ;;
  esac
  # The app's session is in the jar the callback wrote, and OIDC_JAR is the caller's.
  cp "$expired" "$jar"

  # 6. An endpoint only the app's own session opens.
  code=$(curl -sS -o "$WORK/oidc-${app}-me.json" -w '%{http_code}' \
    -b "$expired" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    "https://${DOMAIN}${api}" 2>"$WORK/oidc.err" || true)
  body=$(cat "$WORK/oidc-${app}-me.json" 2>/dev/null || true)
  echo "  ${app}: GET ${api} with the session: ${code} ${body}"
  [ "$code" = 200 ] || { echo "${api} answered ${code} for a signed-in user"; fail=1; }
  # qui and autobrr answer with their own session document; FileBrowser with the user row.
  if [ "$app" = filebrowser ]; then
    if ! printf '%s' "$body" | python3 -c 'import json, sys
d = json.load(sys.stdin)
want = sys.argv[1]
bad = [f for f in ("username", "loginMethod") if d.get(f) != {"username": want, "loginMethod": "oidc"}[f]]
if bad:
    print("  the session says %s" % {f: d.get(f) for f in ("username", "loginMethod")})
    sys.exit(1)' "$LOGIN"; then
      echo "${api} does not identify ${LOGIN} as an OIDC session"
      fail=1
    fi
  elif ! printf '%s' "$body" | python3 -c 'import json, sys
d = json.load(sys.stdin)
want = sys.argv[1]
bad = [f for f in ("username", "auth_method") if d.get(f) != {"username": want, "auth_method": "oidc"}[f]]
if bad:
    print("  the session says %s" % {f: d.get(f) for f in ("username", "auth_method")})
    sys.exit(1)' "$LOGIN"; then
    echo "${api} does not identify ${LOGIN} as an OIDC session"
    fail=1
  fi

  # Without that session: the edge's login alone is not the app's.
  portal_login "$edge" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/" "$addr" "$ca"
  code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$edge" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${api}" \
    2>"$WORK/oidc.err" || true)
  echo "  ${app}: GET ${api} with the portal's cookie and no app session: ${code}"
  case "$code" in
    401 | 403) : ;;
    *) echo "${api} answered ${code} without the app's own session, want 401 or 403"; fail=1 ;;
  esac
  # No cookie at all is the edge's redirect: the app is never reached.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${api}" \
    2>"$WORK/oidc.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  ${app}: GET ${api} with no cookie: ${code} -> ${location%%\?*}"
  [ "$code" = 302 ] ||
    { echo "${api} answered ${code} with no cookie: the edge's login did not stand in front of it"; fail=1; }
}

# oidc_refuses_another_login <app> <base> <address> <ca-file|->
#
# The client's authorization policy is per seedbox: it admits user:<login> and denies
# everything else. A second account signs in at the portal (/auth is the bypass) and
# the authorization endpoint refuses it before any code exists. The authorization URL
# is taken with the box's own account, since the app's start sits behind the login.
oidc_refuses_another_login() {
  local app=$1 base=$2 addr=$3 ca=$4
  local ca_args=(--cacert "$ca")
  [ "$ca" = - ] && ca_args=(-k)
  local jar="$WORK/oidc-${app}-other.txt"
  local hdrs="$WORK/oidc-${app}-other-headers.txt"
  local code auth_url location
  rm -f "$jar"
  auth_url=$(cat "$WORK/oidc-${app}-authurl" 2>/dev/null || true)
  [ -n "$auth_url" ] || { echo "no authorization URL to test the policy with"; fail=1; return 0; }
  portal_login "$jar" "$SECOND_LOGIN" "$SECOND_PASSWORD" "https://${DOMAIN}/" "$addr" "$ca"
  echo "  ${app}: ${SECOND_LOGIN} signs in at the portal: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] ||
    { echo "the portal refused ${SECOND_LOGIN}'s first factor (${PORTAL_CODE}), so the client's policy was never asked"; fail=1; }
  code=$(curl -sS -o "$WORK/oidc-${app}-other.json" -D "$hdrs" -w '%{http_code}' \
    -b "$jar" -c "$jar" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    "$auth_url" 2>"$WORK/oidc.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  detail=$(printf '%s' "$location" | python3 -c 'import sys, urllib.parse as u
q = u.parse_qs(u.urlparse(sys.stdin.read()).query)
print(q.get("error", [""])[0], "-", q.get("error_description", [""])[0])' || true)
  echo "  ${app}: ${SECOND_LOGIN} at the authorization endpoint: ${code} (${detail:-no error parameter})"
  # Refused the OAuth way: the callback carries the error, and either shape is a refusal.
  case "$code" in
    302 | 303)
      case "$location" in
        "https://${DOMAIN}${base}/api/auth/oidc/callback?"*) : ;;
        *) echo "${SECOND_LOGIN} was redirected to ${location}, not the app's callback"; fail=1 ;;
      esac
      case "$location" in
        *"error=access_denied"*) : ;;
        *) echo "${SECOND_LOGIN} was not refused by the client's policy: ${location}"; fail=1 ;;
      esac
      ;;
    400 | 401 | 403) : ;;
    *) echo "${SECOND_LOGIN} got ${code} from the authorization endpoint, want a refusal"; fail=1 ;;
  esac
  case "$location" in
    *"code="*) echo "${SECOND_LOGIN} was issued a code: the client's policy admits another login"; fail=1 ;;
  esac
}

# location_path <location>: the path (and query) of a Location header, whether
# the app built it absolute or relative. Tautulli's are absolute and carry the
# scheme it is reached by inside the cluster -- http, since the pod's side of
# the Gateway is plain HTTP -- which is not the scheme a browser uses to reach
# the box. Only the path is the edge's and the app's shared business.
location_path() {
  case "$1" in
    *"://"*/*) printf '/%s\n' "${1#*://*/}" ;;
    *"://"*) printf '/\n' ;;
    *) printf '%s\n' "$1" ;;
  esac
}

# ---- the front door a browser meets -----------------------------------------
# What an API call never meets: an app whose redirects leave its prefix, an app whose
# own login stands in front of the box's, and a request carrying a header credential
# while its session cookie is valid.
#
# assert_front_door <address> <ca-file|->. Tautulli is the app under all three: served
# under /tautulli, its password form sealed off (internal/ttlconf: a non-empty
# http_password is what makes it ask), and its redirects absolute from its URL root --
# a route that stripped the prefix sent a signed-in browser to the host's /home.
#
# The header is PeerBanHelper's shape: "Authorization: Bearer ${authToken}" on every
# /api call (webui/src/service/utils.ts:20), which with no token is "Bearer ".
# Authelia 4.39.28 fails to parse that empty value before looking at the cookie, so a
# valid session answered 401 (a well-formed token of another provider is swallowed as
# errTokenIntent and the cookie is tried). The endpoint names CookieSession as its
# only strategy now, so a header cannot decide anything.
assert_front_door() {
  local addr=$1 ca=$2
  local ca_args=(--cacert "$ca")
  [ "$ca" = - ] && ca_args=(-k)
  local jar="$WORK/front-door-jar.txt"
  local hdrs="$WORK/front-door-headers.txt"
  local code location final

  # A person signs in at the portal; the app path is where they were going.
  rm -f "$jar"
  portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/tautulli/" "$addr" "$ca"
  echo "  front door: POST /auth/api/firstfactor: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] ||
    { echo "the portal refused the box's own account (${PORTAL_CODE})"; fail=1; }

  # Without a cookie the answer is the portal's redirect; Accept is a browser's navigation.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -H 'Accept: text/html,application/xhtml+xml' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/" \
    2>"$WORK/front-door.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  front door: /tautulli/ with no cookie: ${code} -> ${location%%\?*}"
  [ "$code" = 302 ] ||
    { echo "/tautulli/ answered ${code} with no session, want the portal's redirect"; fail=1; }
  case "$location" in
    "https://${DOMAIN}/auth/"*) : ;;
    *) echo "/tautulli/ sent the browser to ${location}, not the portal: the app is not behind the login"; fail=1 ;;
  esac

  # A page's background call is not a navigation, and an SPA reads a 302 to the login
  # as a broken endpoint: the edge answers 401 to Accept: application/json and to an
  # XHR (Authelia's IsXHR, which the SecurityPolicy must forward).
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -H 'Accept: application/json' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/api/v2" \
    2>"$WORK/front-door.err" || true)
  echo "  front door: /tautulli/api/v2 with no cookie, Accept: application/json: ${code}"
  [ "$code" = 401 ] ||
    { echo "/tautulli/api/v2 answered ${code} to a JSON request with no session, want 401: an SPA reads a redirect to the login as a broken endpoint"; fail=1; }
  # The same call as an XHR, with the Accept a fetch leaves alone.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -H 'Accept: */*' -H 'X-Requested-With: XMLHttpRequest' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/api/v2" \
    2>"$WORK/front-door.err" || true)
  echo "  front door: /tautulli/api/v2 with no cookie, X-Requested-With: ${code}"
  [ "$code" = 401 ] ||
    { echo "/tautulli/api/v2 answered ${code} to an XHR with no session, want 401: the header does not reach the login, or the login ignores it"; fail=1; }

  # Signed in, the app's redirect stays inside its prefix and the page renders. Only
  # the path is asserted: Tautulli builds an absolute URL in the scheme it is reached
  # by inside the cluster, so the page is asked again on the box's own TLS.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -b "$jar" -c "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/" \
    2>"$WORK/front-door.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  front door: /tautulli/ signed in: ${code} -> ${location}"
  case "$code" in
    301 | 302 | 303 | 307 | 308) : ;;
    *) echo "/tautulli/ answered ${code} to a signed-in browser, want the app's own redirect"; fail=1 ;;
  esac
  page=$(location_path "$location")
  case "$page" in
    /tautulli/*) : ;;
    *) echo "/tautulli/ sent the signed-in browser to ${location}: the app does not know the prefix it is served under"; fail=1 ;;
  esac
  case "$page" in
    */auth/* | */auth) echo "/tautulli/ sent the signed-in browser to ${location}: the app asked for its own login, which box seals off (internal/ttlconf)"; fail=1 ;;
  esac
  if [ -n "$page" ]; then
    code=$(curl -sS -o "$WORK/front-door-page.html" -w '%{http_code}' -b "$jar" -c "$jar" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${page}" \
      2>"$WORK/front-door.err" || true)
    echo "  front door: GET ${page} signed in: ${code}"
    [ "$code" = 200 ] || { echo "${page} did not serve the app's page: ${code}"; fail=1; }
    grep -qi '<!doctype html' "$WORK/front-door-page.html" ||
      { echo "${page} answered ${code} without an HTML document"; fail=1; }
    # The person signs in once, at the edge. A page holding Tautulli's own login
    # form is a second password they were never given.
    if grep -q 'id="login-form"' "$WORK/front-door-page.html"; then
      echo "${page} served Tautulli's own login form: its web login is back in front of the box's"
      fail=1
    fi
  fi

  # A prefix typed without its trailing slash is the gateway's redirect to it, signed
  # in or not: autobrr mounts its routes under "/autobrr/" as a string.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/autobrr" \
    2>"$WORK/front-door.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  front door: /autobrr signed in: ${code} -> ${location}"
  [ "$code" = 301 ] ||
    { echo "/autobrr answered ${code} to a signed-in browser, want the gateway's 301 to /autobrr/"; fail=1; }
  case "$(location_path "$location")" in
    /autobrr/) : ;;
    *) echo "/autobrr sent the browser to ${location}, want /autobrr/"; fail=1 ;;
  esac

  # A request carrying the app's own header credential (empty, since nobody gave it
  # one) is the app's redirect again: the cookie is what the edge checks.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -b "$jar" \
    -H 'Authorization: Bearer ' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/" \
    2>"$WORK/front-door.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  front door: /tautulli/ signed in, with a header credential of its own: ${code} -> ${location}"
  case "$code" in
    401) echo "/tautulli/ refused a signed-in request because it carried an Authorization header: the edge's authz checks the header instead of the session"; fail=1 ;;
  esac
  page=$(location_path "$location")
  case "$page" in
    /tautulli/*) : ;;
    *) [ "$code" = 401 ] || { echo "/tautulli/ answered ${code} and sent the browser to ${location}, want the app's redirect"; fail=1; } ;;
  esac

  # Navidrome signs the person in by the header the login forwards, not by a page: its
  # index carries the account and the admin flag the app resolved from Remote-User, and
  # the first account a header creates is the administrator (server/auth.go at v0.65.0).
  # Without the cookie the app is never asked: the edge answers first.
  if $K -n "$NS" get statefulset navidrome >/dev/null 2>&1; then
    : >"$hdrs"
    code=$(curl -sS -o "$WORK/navidrome-app.html" -D "$hdrs" -w '%{http_code}' -L -b "$jar" -c "$jar" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/navidrome/" \
      2>"$WORK/front-door.err" || true)
    echo "  front door: /navidrome/ signed in: ${code}"
    [ "$code" = 200 ] ||
      { echo "/navidrome/ did not serve the app's page to a signed-in browser: ${code}"; fail=1; }
    if ! python3 - "$WORK/navidrome-app.html" "$LOGIN" <<'PYNAV'
import json, re, sys

page, login = sys.argv[1:3]
html = open(page, encoding="utf-8", errors="replace").read()
# The page writes the config as a JS string literal holding JSON (html/template
# escapes it), and the UI parses it: the check unpacks the same two layers.
m = re.search(r'window\.__APP_CONFIG__ = ("(?:[^"\\]|\\.)*")', html, re.S)
if not m:
    sys.exit("/navidrome/ carries no app config: the page is not the app's index")
try:
    config = json.loads(json.loads(m.group(1)))
except ValueError as exc:
    sys.exit("/navidrome/'s app config is not JSON: %s" % exc)
auth = config.get("auth") or {}
problems = []
if auth.get("username") != login:
    problems.append("the app signed in %r, and the login admitted %r: Remote-User did not reach it"
                    % (auth.get("username"), login))
if auth.get("isAdmin") is not True:
    problems.append("the first account is not the administrator")
print("  navidrome: signed in as %r, isAdmin %r" % (auth.get("username"), auth.get("isAdmin")))
if problems:
    sys.exit("\n  ".join(["navidrome:"] + problems))
PYNAV
    then fail=1; fi

    # A phone app speaks Subsonic and sends a password, not a portal session: /rest is
    # exempt from the login, and the route removes the login's forwarding headers there.
    # (a) the password works without a cookie, (b) a forged Remote-User without one does
    # not, (c) the app's own path still gets the portal.
    nav_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.navidrome-user-password}' 2>/dev/null | base64 -d || true)
    [ -n "$nav_pw" ] ||
      { echo "the release Secret carries no navidrome-user-password"; fail=1; }
    code=$(curl -sS -o "$WORK/navidrome-rest.json" -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
      "https://${DOMAIN}/navidrome/rest/ping?u=${LOGIN}&p=${nav_pw}&v=1.16.1&c=s5n-e2e&f=json" \
      2>"$WORK/front-door.err" || true)
    nav_ok=$(python3 - "$WORK/navidrome-rest.json" <<'PYNAVREST'
import json, sys
try:
    with open(sys.argv[1], encoding="utf-8") as fh:
        print((json.load(fh).get("subsonic-response") or {}).get("status"))
except ValueError:
    print("unreadable")
PYNAVREST
)
    echo "  phone: /navidrome/rest/ping with the printed password, no cookie -> ${code} ${nav_ok}"
    [ "$code" = 200 ] && [ "$nav_ok" = ok ] ||
      { echo "the Subsonic API refused the password box printed, without a portal session: ${code} ${nav_ok}"; fail=1; }
    code=$(curl -sS -o "$WORK/navidrome-forged.json" -w '%{http_code}' \
      -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
      "https://${DOMAIN}/navidrome/rest/ping?v=1.16.1&c=s5n-e2e&f=json" \
      2>"$WORK/front-door.err" || true)
    nav_forged=$(python3 - "$WORK/navidrome-forged.json" <<'PYNAVREST'
import json, sys
try:
    with open(sys.argv[1], encoding="utf-8") as fh:
        print((json.load(fh).get("subsonic-response") or {}).get("status"))
except ValueError:
    print("unreadable")
PYNAVREST
)
    echo "  phone: /navidrome/rest/ping with a forged Remote-User alone -> ${code} ${nav_forged}"
    [ "$nav_forged" != ok ] ||
      { echo "a forged Remote-User authenticated to Navidrome's Subsonic API: the route did not remove the header"; fail=1; }
    : >"$WORK/navidrome-forged-headers"
    code=$(curl -sS -o /dev/null -D "$WORK/navidrome-forged-headers" -w '%{http_code}' \
      -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/navidrome/" \
      2>"$WORK/front-door.err" || true)
    nav_sent=$(grep -i '^location:' "$WORK/navidrome-forged-headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
    echo "  phone: /navidrome/ (not a client path) with a forged Remote-User -> ${code} ${nav_sent}"
    case "$code:$nav_sent" in
      302:*"/auth/"*) : ;;
      *) echo "a non-exempt path with a forged header answered ${code} ${nav_sent}, not the portal"; fail=1 ;;
    esac
  fi

  # An e-reader reads Calibre-Web's OPDS feed, which authenticates with HTTP basic auth
  # instead of the portal session: /opds is exempt, and the route removes the login's
  # forwarding headers there.
  if $K -n "$NS" get statefulset calibre-web >/dev/null 2>&1; then
    cw_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.calibre-web-user-password}' 2>/dev/null | base64 -d || true)
    [ -n "$cw_pw" ] ||
      { echo "the release Secret carries no calibre-web-user-password"; fail=1; }
    code=$(curl -sS -o "$WORK/calibre-opds.xml" -w '%{http_code}' \
      --user "${LOGIN}:${cw_pw}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/calibre-web/opds" \
      2>"$WORK/front-door.err" || true)
    echo "  reader: /calibre-web/opds with the printed password, no cookie -> ${code}"
    [ "$code" = 200 ] && grep -qi '<feed' "$WORK/calibre-opds.xml" ||
      { echo "OPDS refused the password box printed, without a portal session: ${code}"; fail=1; }
    code=$(curl -sS -o /dev/null -w '%{http_code}' \
      -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/calibre-web/opds" \
      2>"$WORK/front-door.err" || true)
    echo "  reader: /calibre-web/opds with a forged Remote-User alone -> ${code}"
    [ "$code" = 401 ] ||
      { echo "a forged Remote-User read the OPDS feed (${code}): the route did not remove the header"; fail=1; }
    : >"$WORK/calibre-forged-headers"
    code=$(curl -sS -o /dev/null -D "$WORK/calibre-forged-headers" -w '%{http_code}' \
      -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/calibre-web/" \
      2>"$WORK/front-door.err" || true)
    cw_sent=$(grep -i '^location:' "$WORK/calibre-forged-headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
    echo "  reader: /calibre-web/ (not a client path) with a forged Remote-User -> ${code} ${cw_sent}"
    case "$code:$cw_sent" in
      302:*"/auth/"*) : ;;
      *) echo "a non-exempt path with a forged header answered ${code} ${cw_sent}, not the portal"; fail=1 ;;
    esac
  fi
}

# ---- the one public page: an invite link ------------------------------------
# jfa-go's admin page and its API sit behind the box's login like every app's. Its
# invite page does not: the person opening it has no box login, which is what the app
# is for. What the login exempts is exactly the invite flow -- the page, the static
# bundle it loads, the sign-up call and the form's language list -- and each rule is
# anchored, so /invites (the admin page for the invites) is a different path.
#
# assert_jfa_go <address> <ca-file|->.
assert_jfa_go() {
  local addr=$1 ca=$2
  local ca_args=(--cacert "$ca")
  [ "$ca" = - ] && ca_args=(-k)
  $K -n "$NS" get statefulset jfa-go >/dev/null 2>&1 || return 0
  local jar="$WORK/jfa-go-jar.txt"
  local hdrs="$WORK/jfa-go-headers.txt"
  local code location token box_pw invite_code css_path

  # (c) The admin page and its API are behind the edge: without a session the answer is
  # the portal's redirect, and with the portal's cookie alone the API still refuses.
  for path in /jfa-go/ /jfa-go/accounts /jfa-go/invites /jfa-go/users; do
    : >"$hdrs"
    code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${path}" \
      2>"$WORK/jfa-go.err" || true)
    location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
    echo "  jfa-go: GET ${path} with no cookie: ${code} -> ${location%%\?*}"
    case "$code:$location" in
      302:*"/auth/"*) : ;;
      *) echo "${path} answered a request with no portal session (${code} ${location})"; fail=1 ;;
    esac
  done

  # A person signs in at the portal once, and the app's own sign-in is the Jellyfin
  # account it makes users with: the box's automation account answers.
  rm -f "$jar"
  portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/jfa-go/" "$addr" "$ca"
  [ "$PORTAL_CODE" = 200 ] ||
    { echo "the portal refused the box's own account (${PORTAL_CODE})"; fail=1; }
  box_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-box-password}' 2>/dev/null | base64 -d || true)
  [ -n "$box_pw" ] ||
    { echo "the release Secret carries no jellyfin-box-password"; fail=1; }
  code=$(curl -sS -o "$WORK/jfa-go-token.json" -w '%{http_code}' -b "$jar" \
    --user "s5n:${box_pw}" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/token/login" \
    2>"$WORK/jfa-go.err" || true)
  token=$(json_field "$WORK/jfa-go-token.json" token)
  echo "  jfa-go: /token/login as the automation account, with the portal session: ${code} (${token:+a token})"
  [ "$code" = 200 ] && [ -n "$token" ] ||
    { echo "jfa-go did not sign the release Secret's Jellyfin account in: ${code}"; fail=1; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$jar" -H "Authorization: Bearer ${token}" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/users" \
    2>"$WORK/jfa-go.err" || true)
  echo "  jfa-go: GET /jfa-go/users with the portal session and the app's token: ${code}"
  [ "$code" = 200 ] ||
    { echo "jfa-go's admin API refused the account its own sign-in made (${code})"; fail=1; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/users" \
    2>"$WORK/jfa-go.err" || true)
  echo "  jfa-go: GET /jfa-go/users with the portal cookie only: ${code}"
  [ "$code" = 401 ] ||
    { echo "jfa-go's admin API answered a portal session with no token of the app (${code}): it trusts the edge's cookie"; fail=1; }

  # The admin page itself: the app answers its base without the slash and redirects the
  # slash back, so the box's route must not redirect as well (a loop with no way in).
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/" \
    2>"$WORK/jfa-go.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  jfa-go: GET /jfa-go/ with the portal session: ${code} -> ${location}"
  case "$code:$location" in
    301:/jfa-go) : ;;
    *) echo "the admin page's trailing slash did not redirect to /jfa-go (${code} ${location}): the route and the app disagree"; fail=1 ;;
  esac
  code=$(curl -sS -o "$WORK/jfa-go-admin.html" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go" \
    2>"$WORK/jfa-go.err" || true)
  echo "  jfa-go: GET /jfa-go with the portal session: ${code}"
  [ "$code" = 200 ] ||
    { echo "jfa-go's admin page did not serve a signed-in browser (${code})"; fail=1; }
  grep -qi 'jfa-go' "$WORK/jfa-go-admin.html" ||
    { echo "the 200 at /jfa-go is not jfa-go's page"; fail=1; }

  # An invite, made the way the admin page makes one.
  code=$(curl -sS -o "$WORK/jfa-go-create.json" -w '%{http_code}' -b "$jar" \
    -H "Authorization: Bearer ${token}" -H 'Content-Type: application/json' \
    -d '{"label":"e2e","days":1}' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/invites" \
    2>"$WORK/jfa-go.err" || true)
  echo "  jfa-go: POST /invites with the token: ${code}"
  [ "$code" = 200 ] || { echo "jfa-go did not create an invite (${code})"; fail=1; }
  code=$(curl -sS -o "$WORK/jfa-go-invites.json" -w '%{http_code}' -b "$jar" \
    -H "Authorization: Bearer ${token}" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/invites" \
    2>"$WORK/jfa-go.err" || true)
  invite_code=$(python3 - "$WORK/jfa-go-invites.json" <<'PY'
import json, sys
try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
except ValueError:
    doc = {}
# The app answers {"invites": [...]}; an older one may answer the list itself.
invites = doc.get("invites", []) if isinstance(doc, dict) else doc
print(next((i.get("code", "") for i in invites if i.get("label") == "e2e"), ""))
PY
)
  echo "  jfa-go: GET /invites with the token: ${code}, the e2e invite ${invite_code:-missing}"
  [ "$code" = 200 ] && [ -n "$invite_code" ] ||
    { echo "the invite made through the admin API is not in the app's list (${code})"; fail=1; }

  # (a) The invite link opens with no portal session at all.
  code=$(curl -sS -o "$WORK/jfa-go-invite.html" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/invite/${invite_code}" \
    2>"$WORK/jfa-go.err" || true)
  echo "  invitee: GET /jfa-go/invite/${invite_code} with no cookie: ${code}"
  [ "$code" = 200 ] ||
    { echo "the invite link did not open without a portal session (${code})"; fail=1; }
  grep -q 'id="form-create"' "$WORK/jfa-go-invite.html" ||
    { echo "the invite link served something other than the sign-up form"; fail=1; }
  # The assets the page loads are exempt too, and none of them needs a session.
  css_path=$(python3 - "$WORK/jfa-go-invite.html" <<'PY'
import re, sys
html = open(sys.argv[1], encoding="utf-8", errors="replace").read()
m = re.search(r'href="(/jfa-go/css/[^"]+)"', html)
print(m.group(1) if m else "")
PY
)
  for asset in "$css_path" "/jfa-go/invite/js/form.js" "/jfa-go/lang/form"; do
    [ -n "$asset" ] || { echo "the invite page names no stylesheet"; fail=1; continue; }
    code=$(curl -sS -o /dev/null -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${asset}" \
      2>"$WORK/jfa-go.err" || true)
    echo "  invitee: GET ${asset} with no cookie: ${code}"
    [ "$code" = 200 ] ||
      { echo "an asset the invite page loads is not exempt (${asset}: ${code})"; fail=1; }
  done

  # (b) A code the app never issued is refused, by the page and by the sign-up call.
  code=$(curl -sS -o "$WORK/jfa-go-unknown.html" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/invite/this-code-was-never-issued" \
    2>"$WORK/jfa-go.err" || true)
  echo "  invitee: GET /jfa-go/invite/this-code-was-never-issued: ${code}"
  [ "$code" = 404 ] ||
    { echo "an unknown invite code drew ${code}, want the app's 404"; fail=1; }
  code=$(curl -sS -o "$WORK/jfa-go-bogus.json" -w '%{http_code}' -X POST \
    -H 'Content-Type: application/json' \
    -d '{"username":"nobody","password":"nobodypassword","code":"this-code-was-never-issued"}' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/user/invite" \
    2>"$WORK/jfa-go.err" || true)
  echo "  invitee: POST /jfa-go/user/invite with a code never issued: ${code}"
  [ "$code" = 401 ] ||
    { echo "the sign-up call made an account without an invite the app issued (${code})"; fail=1; }

  # (d) A forged Remote-User is nothing: the edge asks for a session, the invite page
  # still refuses an unknown code, and the admin API is not reached.
  for path in /jfa-go/ /jfa-go/users; do
    : >"$hdrs"
    code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${path}" \
      2>"$WORK/jfa-go.err" || true)
    location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
    echo "  jfa-go: GET ${path} with a forged Remote-User alone: ${code} -> ${location%%\?*}"
    case "$code:$location" in
      302:*"/auth/"*) : ;;
      *) echo "a forged Remote-User got ${code} from ${path}, not the portal"; fail=1 ;;
    esac
  done
  code=$(curl -sS -o "$WORK/jfa-go-forged.json" -w '%{http_code}' -X POST \
    -H "Remote-User: ${LOGIN}" -H 'Content-Type: application/json' \
    -d '{"username":"nobody","password":"nobodypassword","code":"this-code-was-never-issued"}' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/user/invite" \
    2>"$WORK/jfa-go.err" || true)
  echo "  invitee: POST /jfa-go/user/invite with a forged Remote-User and no code: ${code}"
  [ "$code" = 401 ] ||
    { echo "a forged Remote-User signed someone up (${code}): the route did not remove the header"; fail=1; }

  # An admin API path written under an exempt prefix, sent as a client wrote it: the
  # edge normalizes the path before the login answers, so /user/invite/../users is the
  # admin list, and it is refused where it lands.
  code=$(curl -sS -o "$WORK/jfa-go-traversal.json" -w '%{http_code}' --path-as-is \
    -H "Remote-User: ${LOGIN}" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/user/invite/../users" \
    2>"$WORK/jfa-go.err" || true)
  echo "  jfa-go: GET /jfa-go/user/invite/../users with no session: ${code}"
  case "$code" in
    200) echo "the admin API answered on a path under an exempt prefix (${code})"; fail=1 ;;
  esac
  if grep -q '"Name"' "$WORK/jfa-go-traversal.json" 2>/dev/null; then
    echo "the admin account list answered under an exempt prefix"
    fail=1
  fi

  # The sign-up the page makes works, and the code it used is spent.
  code=$(curl -sS -o "$WORK/jfa-go-signup.json" -w '%{http_code}' -X POST \
    -H 'Content-Type: application/json' \
    -d "{\"username\":\"invitee\",\"password\":\"inviteepassword\",\"code\":\"${invite_code}\"}" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/user/invite" \
    2>"$WORK/jfa-go.err" || true)
  echo "  invitee: POST /jfa-go/user/invite with the admin's code: ${code}"
  [ "$code" = 200 ] ||
    { echo "the invite the admin made did not create an account (${code}): $(cat "$WORK/jfa-go-signup.json" 2>/dev/null)"; fail=1; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST \
    -H 'Content-Type: application/json' \
    -d "{\"username\":\"invitee2\",\"password\":\"inviteepassword\",\"code\":\"${invite_code}\"}" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/jfa-go/user/invite" \
    2>"$WORK/jfa-go.err" || true)
  echo "  invitee: the same code a second time: ${code}"
  [ "$code" = 401 ] ||
    { echo "an invite code made a second account (${code})"; fail=1; }
}

# ---- scenario: fresh --------------------------------------------------------
fresh() {
  # The timer's units land in a directory this run names: the e2e is not root and this
  # host is not the box, so nothing may touch systemd (--unit-dir is the switch).
  UNIT_ARGS=(--unit-dir "$WORK/units")

  # ---- bootstrap 1: the platform and root's first install -------------------
  # The cluster has nothing, so the decision says install for each and bootstrap
  # applies all of it before configure writes root's files; --yes is the answer and the
  # configure half is the first install `box configure` prints on its own.
  #
  # MetalLB is the one step the plan cannot promise: the Gateway's own status settles
  # it after the confirm, and on a bare kind cluster nothing assigns an address, so
  # the question runs its 60 seconds and MetalLB follows. The ACME server and the DNS
  # entry come first, because bootstrap issues the host's certificate inside this run.
  install_pebble
  [ "$fail" = 0 ] || return 0
  # Pebble's root is this scenario's anchor: an ACME Secret carries no ca.crt.
  CA_ARGS=(--ca-file "$WORK/pebble-root.pem")
  # Every name the box serves: configure refuses an app name that does not answer where the domain does.
  patch_coredns "$node_ip" "$DOMAIN" "$PLEX_HOST" "$SEERR_HOST" "$PBH_HOST" "$JELLYFIN_HOST" ||
    { echo "could not patch CoreDNS for the box's names"; fail=1; return 0; }
  ACME_ARGS=(--acme-server "https://pebble.pebble.svc:14000/dir")

  # A person at the terminal: a fresh host is the one path that asks (docs/output.md).
  log "box bootstrap: the platform layer, then root's first install, one question"
  if bootstrap_guided "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1
  fi
  # One question for both halves, with both plans before it, so a second question would
  # mean the release asked again inside the apply. The answer is the bare enter the pty
  # sends, which also proves which way the default cuts.
  questions=$(grep -cE '^\? install the platform and .+\? \[Y/n\] $' "$WORK/bootstrap1.txt") || true
  [ "$questions" = 1 ] ||
    { echo "a guided install asked ${questions} questions, want one: the platform and the seedbox together";
      grep -nE '\[y/[Nn]\]|\[Y/n\]' "$WORK/bootstrap1.txt"; fail=1; }
  if grep -qE '^(\? )?apply s5n in .+\? \[[yY]/[nN]\] ' "$WORK/bootstrap1.txt"; then
    echo "the release asked its own question after the one answer"
    fail=1
  fi
  # configure's answers are gathered first, and the notice address is one of them.
  plan_line=$(grep -nE '^ *\+ cert-manager ' "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1) || true
  notice_line=$(grep -nF "Where should box post notices?" "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1) || true
  question_line=$(grep -nE '^\? install the platform and .+\? \[Y/n\] ' "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1) || true
  platform_row=$(grep -nE '^✓ Envoy Gateway ' "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1) || true
  if [ -z "$plan_line" ] || [ -z "$question_line" ] || [ -z "$platform_row" ]; then
    echo "the transcript is missing the plan, the question or the first install row"
    fail=1
  elif [ "$plan_line" -ge "$question_line" ]; then
    echo "the plan was not shown before the question (plan ${plan_line}, question ${question_line})"
    fail=1
  elif [ "$question_line" -ge "$platform_row" ]; then
    echo "the platform was installed before the answer (question ${question_line}, row ${platform_row})"
    fail=1
  fi
  if [ -z "$notice_line" ] || [ "$notice_line" -ge "$question_line" ]; then
    echo "configure's own questions do not come before the one question (notices ${notice_line:-none}, question ${question_line})"
    fail=1
  fi
  # The plan has a line for what this run installs and what it cannot decide yet.
  grep -qF "+ cert-manager ${CERT_MANAGER_VERSION} · Envoy Gateway ${ENVOY_GATEWAY_VERSION}" "$WORK/bootstrap1.txt" ||
    { echo "the plan did not install cert-manager and Envoy Gateway at their pins"; fail=1; }
  grep -qF "? MetalLB ${METALLB_CHART_VERSION}, unless the Gateway gets an address without it" "$WORK/bootstrap1.txt" ||
    { echo "the plan did not print MetalLB as conditional"; fail=1; }
  # The first run installs, it does not verify.
  if grep -qF "= cert-manager" "$WORK/bootstrap1.txt"; then
    echo "bootstrap thought cert-manager was already installed on a fresh cluster"; fail=1
  fi
  # kind's cluster is not box's: the first apply proved its CNI enforces
  # NetworkPolicy before it installed an app, and the record keeps the answer.
  assert_netpol_proof "$WORK/bootstrap1.txt" "$WORK/cluster.yaml"
  # The folded sub-steps are in the log, in the order they are applied.
  bootstrap_log=$(box_log bootstrap)
  [ -n "$bootstrap_log" ] ||
    { echo "box bootstrap wrote no run log under ${BOX_LOG_DIR}"; ls -l "${BOX_LOG_DIR}" 2>/dev/null | head; fail=1; }
  grep -qF "plan: + the s5n Gateway, HTTP on :80" "$bootstrap_log" ||
    { echo "the log does not carry the Gateway's step"; fail=1; }
  grep -qF "plan: ? Gateway s5n-gateway/s5n getting an address" "$bootstrap_log" ||
    { echo "the log does not carry the Gateway's address as the question"; fail=1; }
  grep -qF "plan: ? IPAddressPool: this node's IP as a /32, over L2" "$bootstrap_log" ||
    { echo "the log does not carry the MetalLB pool as conditional"; fail=1; }
  grep -qF "plan: + ClusterIssuers: Let's Encrypt, plus self-signed" "$bootstrap_log" ||
    { echo "the log does not carry root's ClusterIssuers"; fail=1; }
  # The Gateway's status decided the install and the address answered.
  grep -qF "the Gateway has no address (AddressNotAssigned) after waiting up to 15s; installing MetalLB" "$bootstrap_log" ||
    { echo "the Gateway's own status did not decide the install"; fail=1; }
  grep -qF "the Gateway answers on " "$bootstrap_log" ||
    { echo "box never checked that the Gateway's address answers from the host"; fail=1; }
  grep -qE "^✓ Envoy Gateway  [0-9.]+ · " "$WORK/bootstrap1.txt" ||
    { echo "the Gateway has no row of its own on the screen"; fail=1; }
  grep -qE "^✓ MetalLB  " "$WORK/bootstrap1.txt" ||
    { echo "MetalLB has no row of its own on the screen"; fail=1; }
  $K -n cert-manager rollout status deploy/cert-manager --timeout=180s >/dev/null ||
    { echo "cert-manager's controller never rolled out"; fail=1; }
  $K -n cert-manager rollout status deploy/cert-manager-webhook --timeout=180s >/dev/null ||
    { echo "cert-manager's webhook never rolled out"; fail=1; }
  cm_args=$($K -n cert-manager get deploy cert-manager -o jsonpath='{.spec.template.spec.containers[0].args}')
  case "$cm_args" in
    *--config=*) ;;
    *) echo "cert-manager was installed without its controller configuration"; fail=1 ;;
  esac
  cm_config=$($K -n cert-manager get cm cert-manager -o jsonpath='{.data.config\.yaml}')
  case "$cm_config" in
    *"gatewayAPI:"*"enabled: true"*) ;;
    *) echo "cert-manager was installed without Gateway API support"; fail=1 ;;
  esac
  # Root's issuers follow the Gateway they solve through; the production one keeps Let's Encrypt.
  grep -qF "applied ClusterIssuers s5n-letsencrypt and s5n-selfsigned, and the root they sign with" "$bootstrap_log" ||
    { echo "box did not apply root's ClusterIssuers"; fail=1; }
  for issuer in s5n-letsencrypt s5n-selfsigned; do
    $K get clusterissuer "$issuer" >/dev/null 2>&1 ||
      { echo "ClusterIssuer ${issuer} was not applied"; fail=1; }
  done
  # This scenario's issuer points at Pebble below.
  acme_server=$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.server}')
  [ "$acme_server" = "https://pebble.pebble.svc:14000/dir" ] ||
    { echo "s5n-letsencrypt points at ${acme_server}"; fail=1; }
  solver_ref=$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.solvers[0].http01.gatewayHTTPRoute.parentRefs[0].sectionName}' || true)
  [ -z "$solver_ref" ] ||
    { echo "the HTTP-01 solver pins sectionName '${solver_ref}': it must attach to the generic http listener and each host's http-<host> listener"; fail=1; }

  # The configure half ran in the same process: root's first release, and the namespace box
  # created because the cluster had none. The chart was pulled from the registry, and
  # the default version means the ref names the version box selected.
  grep -qE "^✓ chart +s5n ${CHART_VERSION}$" "$WORK/bootstrap1.txt" ||
    { echo "box did not name the chart it pulled on the screen"; fail=1; }
  grep -qF "chart s5n ${CHART_VERSION} (${CHART_REPO}:${CHART_VERSION})" "$bootstrap_log" ||
    { echo "box did not pull ${CHART_REPO}:${CHART_VERSION}"; fail=1; }
  grep -q "first install" "$WORK/bootstrap1.txt" || { echo "no 'first install' line"; fail=1; }
  has_receipt "$WORK/bootstrap1.txt" || { echo "box did not report a healthy receipt"; fail=1; }
  # The wait shows one Job log line at a time; the whole log is the run log's.
  bootstrap_log=$(box_log bootstrap)
  [ -n "$bootstrap_log" ] ||
    { echo "box bootstrap wrote no run log under ${BOX_LOG_DIR}"; fail=1; }
  if [ -n "$bootstrap_log" ]; then
    grep -qE '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z  wiring Job log:$' "$bootstrap_log" ||
      { echo "the run log has no copy of the wiring Job's log: ${bootstrap_log}"; fail=1; }
    grep -qE '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z  +qbittorrent/ready: ok \([^)]*\)$' "$bootstrap_log" ||
      { echo "the run log's copy of the Job's log is not the Job's lines:"; grep -n "qbittorrent/ready" "$bootstrap_log" | head -3; fail=1; }
  fi
  # The peer port, and the three places that must agree: grant, Service, app preference.
  assert_torrent_port "first install"
  # The data path was empty before this run: the Job makes both trees before the Arr steps
  # need them. The music folder is the one exception: Navidrome's pod has to be ready
  # before the Job's hook runs, and it makes that folder itself before it scans, so the
  # Job finds it there and says so.
  for d in downloads/tv media/tv downloads/movies media/movies downloads/music media/music; do
    got=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='data/dirs/$d'][0]" 2>/dev/null || echo missing)
    echo "  data/dirs/${d}: ${got}"
    case "$d:$got" in
      media/music:created|media/music:exists) ;;
      *:created) ;;
      *) echo "the wiring Job did not create data/dirs/${d}"; fail=1 ;;
    esac
  done
  # Created by the Job, so owned by the release's uid:gid.
  for d in /srv/s5n/data/downloads/tv /srv/s5n/data/media/tv; do
    got=$(docker exec "${CLUSTER}-control-plane" stat -c '%u:%g' "$d" 2>/dev/null || echo missing)
    echo "  ${d}: owner ${got}"
    [ "$got" = 1000:1000 ] || { echo "${d} is not owned by the release's uid:gid"; fail=1; }
  done
  # qui and autobrr keep their own user table, so the Job signs in with the chart's
  # account and registers their connections. PeerBanHelper's one downloader is ok only
  # once PBH's own status reports HEALTHY: its proof it logged in with the Job's
  # password.
  for step in qui/ready qui/login qui/instance autobrr/ready autobrr/login \
              autobrr/downloader/qbittorrent autobrr/downloader/sonarr autobrr/downloader/radarr \
              autobrr/downloader/lidarr pbh/ready pbh/downloader/qbittorrent \
              lidarr/downloadclient lidarr/rootfolder lidarr/hardlinks \
              prowlarr/application/lidarr qbittorrent/category/music \
              bazarr/ready bazarr/sonarr bazarr/radarr \
              sabnzbd/ready sabnzbd/data-contract \
              sabnzbd/category/tv sabnzbd/category/movies sabnzbd/category/music \
              sonarr/sabnzbd radarr/sabnzbd lidarr/sabnzbd; do
    res=$(status_field "[s['result'] for s in d['steps'] if s['name']=='$step'][0]" 2>/dev/null || echo missing)
    detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='$step'][0]" 2>/dev/null || echo missing)
    echo "  ${step}: ${res} ${detail}"
    [ "$res" = ok ] || { echo "${step} is ${res}: the Job did not register this connection"; fail=1; }
    case "$step" in
      qui/ready | autobrr/ready | qui/login | autobrr/login | pbh/ready | bazarr/ready | sabnzbd/ready) ;;
      # The init container seals the download paths before the app starts; updated here would
      # be the seal not reaching it.
      sabnzbd/data-contract) [ "$detail" = unchanged ] || { echo "${step} was ${res} ${detail}, want unchanged on a fresh install"; fail=1; } ;;
      # SABnzbd ships tv and movies as suggestions with no directory, so the Job sets those.
      sabnzbd/category/tv | sabnzbd/category/movies)
        [ "$detail" = updated ] || { echo "${step} was ${res} ${detail}, want updated on a fresh install"; fail=1; } ;;
      # An Arr's hardlink setting is on in the image's defaults, so the row says unchanged.
      lidarr/hardlinks) ;;
      # A Bazarr side is settings, not an object: both start off, so the row says updated.
      bazarr/sonarr | bazarr/radarr)
        [ "$detail" = updated ] || { echo "${step} was ${res} ${detail}, want updated on a fresh install"; fail=1; } ;;
      *) [ "$detail" = created ] || { echo "${step} was ${res} ${detail}, want created on a fresh install"; fail=1; } ;;
    esac
  done
  # SABnzbd has no news server on a fresh install, so its UI opens the first-run
  # wizard: the receipt says so, once, with the page that fixes it, and is not failed.
  sab_servers_res=$(status_field "[s['result'] for s in d['steps'] if s['name']=='sabnzbd/servers'][0]" 2>/dev/null || true)
  sab_servers_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='sabnzbd/servers'][0]" 2>/dev/null || true)
  echo "  sabnzbd/servers: ${sab_servers_res} ${sab_servers_detail}"
  [ "$sab_servers_res" = pending ] ||
    { echo "sabnzbd/servers is ${sab_servers_res:-missing}, want pending on a box with no news server"; fail=1; }
  [ "$sab_servers_detail" = "add your news server at https://${DOMAIN}/sabnzbd/config/server/" ] ||
    { echo "sabnzbd/servers detail = ${sab_servers_detail:-missing}, want the server page"; fail=1; }
  # The namespace was box's first write, s5n-<login>: no flag named it.
  grep -qF "+ Namespace ${NS} (Pod Security restricted)" "$WORK/bootstrap1.txt" ||
    { echo "the plan did not show the namespace it creates"; fail=1; }
  [ "$(sed -n 's/^namespace: *//p' "$WORK/grant.yaml")" = "$NS" ] ||
    { echo "the grant's namespace is not ${NS} (s5n-<login>):"; grep -n '^namespace:' "$WORK/grant.yaml"; fail=1; }
  echo "  the grant's namespace is ${NS}, which no flag named"

  # ---- root's config, and the timer that makes updates happen ---------------
  # bootstrap writes root's box.yaml once, beside the cluster record (the same
  # rule --record follows: move the record and the file moves with it), and
  # never again: the comments are its documentation and the answers below them
  # are root's. The mode is the notice address's, which can carry a token.
  conf="$WORK/box.yaml"
  [ -f "$conf" ] || { echo "bootstrap wrote no box.yaml beside the record"; fail=1; }
  cat >"$WORK/box.yaml.expected" <<'EOF'
# box's settings for this host. box never rewrites this file; edit it by hand.
update:
  timer: on        # off: no update checks and no health notices
  interval: 1h     # how often the timer checks for a newer release; 15m at least
  hold-box: false  # true: take no new box, the same as --hold-box on every run
notices:
  url: ""          # box POSTs a JSON notice here after updates and on health changes
EOF
  cmp -s "$WORK/box.yaml.expected" "$conf" ||
    { echo "box.yaml is not the file bootstrap writes:"; diff "$WORK/box.yaml.expected" "$conf" | head -5; fail=1; }
  conf_mode=$(stat -c '%a' "$conf" 2>/dev/null || true)
  [ "$conf_mode" = 600 ] ||
    { echo "box.yaml is mode ${conf_mode}, want 600: the notice address can carry a token"; fail=1; }
  conf_sha=$(sha256sum "$conf" | cut -d' ' -f1)

  # The timer is two files box wrote here because this run named a directory: the
  # service runs this binary for the three paths this run installed, and has no
  # timeout, because an update waits out an app's startup budget.
  units="$WORK/units"
  for unit in box-update.service box-update.timer; do
    [ -f "$units/$unit" ] || { echo "bootstrap wrote no ${unit}"; fail=1; continue; }
    unit_mode=$(stat -c '%a' "$units/$unit" 2>/dev/null || true)
    [ "$unit_mode" = 644 ] ||
      { echo "${unit} is mode ${unit_mode}, want 644: systemd reads it, not root alone"; fail=1; }
  done
  exec_start=$(sed -n 's/^ExecStart=//p' "$units/box-update.service" 2>/dev/null | sed 's/[[:space:]]*$//' || true)
  echo "  ExecStart: ${exec_start}"
  [ "$exec_start" = "${WORK}/box update --timer --record ${WORK}/cluster.yaml --grant ${WORK}/grant.yaml --values ${WORK}/values.yaml" ] ||
    { echo "box-update.service does not run this box for the files this run installed"; fail=1; }
  grep -qxF "TimeoutStartSec=0" "$units/box-update.service" 2>/dev/null ||
    { echo "box-update.service has a start timeout: an update can wait out an app's startup budget"; fail=1; }
  # The timer only wakes box, which decides what a wake is worth.
  for line in OnBootSec=10min OnUnitActiveSec=15min RandomizedDelaySec=10min WantedBy=timers.target; do
    grep -qxF "$line" "$units/box-update.timer" 2>/dev/null ||
      { echo "box-update.timer has no ${line}:"; cat "$units/box-update.timer" 2>/dev/null | head -12; fail=1; }
  done
  # What a re-run must not touch: the bytes, and the mtime a rewrite would move.
  unit_state() {
    for unit in box-update.service box-update.timer; do
      printf '%s %s %s\n' "$unit" "$(sha256sum "$units/$unit" | cut -d' ' -f1)" "$(stat -c '%y' "$units/$unit")"
    done
  }
  # --unit-dir starts nothing: the systemd these are for is not this host's.
  if grep -q "systemctl" "$WORK/bootstrap1.txt"; then
    echo "--unit-dir ran systemctl: $(grep -m1 "systemctl" "$WORK/bootstrap1.txt")"; fail=1
  fi
  # The timer is a row in the guard's block: on, its interval, and the one edit off.
  grep -qE "^✓ updates +on · checked every 1h$" "$WORK/bootstrap1.txt" &&
    grep -qF "set update.timer to off in box.yaml" "$WORK/bootstrap1.txt" ||
    { echo "bootstrap did not say what it scheduled"; fail=1; }

  # MetalLB is a release, its pool the node's /32, the Gateway reports that address, and it answered.
  no_probe_service
  [ "$(helm_revision metallb-system)" != 0 ] || { echo "MetalLB is not a Helm release after the install"; fail=1; }
  # The release is box's because box labelled it, not because of its name.
  $HELM get metadata metallb -n metallb-system -o json |
    python3 -c 'import json,sys; d=json.load(sys.stdin); m=d["labels"].get("app.kubernetes.io/managed-by"); print("  metallb release managed-by:", m); sys.exit(0 if m=="box" else 1)' || fail=1
  node_ip=$($K get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
  pool_addr=$($K -n metallb-system get ipaddresspool s5n-pool -o jsonpath='{.spec.addresses[0]}')
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}')
  gw_programmed=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.conditions[?(@.type=="Programmed")].status}')
  echo "  node ${node_ip}, MetalLB pool ${pool_addr}, Gateway ${gw_addr} (Programmed ${gw_programmed})"
  [ "$pool_addr" = "${node_ip}/32" ] || { echo "box's pool is ${pool_addr}, want ${node_ip}/32"; fail=1; }
  [ "$gw_addr" = "$node_ip" ] || { echo "the Gateway reports ${gw_addr}, want the pool's ${node_ip}"; fail=1; }
  [ "$gw_programmed" = True ] || { echo "the Gateway is not Programmed"; fail=1; }
  grep -qF "the Gateway answers on ${gw_addr}:80 (HTTP " "$bootstrap_log" ||
    { echo "box did not report the reachability check on ${gw_addr}"; fail=1; }
  grep -qE "^✓ Envoy Gateway  ${gw_addr} · " "$WORK/bootstrap1.txt" ||
    { echo "the Gateway's row does not carry the address it answers on"; fail=1; }

  # ---- TLS: Pebble proved HTTP-01 through the Gateway ------------------------
  # cert-manager created an order, Pebble fetched the challenge on port 80 through the
  # Gateway, and the chain is signed by Pebble's CA. https with --cacert proves the
  # listener serves it; the redirect and the challenge path prove which route wins.
  cert=s5n-tls-box-example-test
  # The run's hosts are one row: their issuer, how many names, and why.
  grep -qE "^· certificates +Let's Encrypt for 5 hosts · tls\.issuer=letsencrypt forces Let's Encrypt$" "$WORK/bootstrap1.txt" ||
    { echo "configure did not say the issuer was forced:";
      grep -E "Let's Encrypt" "$WORK/bootstrap1.txt" | head -3; fail=1; }
  grep -qE "^  ✓ ${DOMAIN} +https \\(Let's Encrypt\\)" "$WORK/bootstrap1.txt" ||
    { echo "box did not serve the box's own host from Let's Encrypt:";
      grep -E "front door|${DOMAIN}" "$WORK/bootstrap1.txt" | tail -3; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s ||
    { echo "the Certificate never became Ready"; fail=1; }
  cert_issuer=$($K -n s5n-gateway get certificate "$cert" -o jsonpath='{.spec.issuerRef.name}')
  [ "$cert_issuer" = s5n-letsencrypt ] || { echo "the Certificate names issuer ${cert_issuer}"; fail=1; }
  acme_server=$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.server}')
  [ "$acme_server" = "https://pebble.pebble.svc:14000/dir" ] ||
    { echo "s5n-letsencrypt points at ${acme_server}, not the test server"; fail=1; }
  # The test override accepts Pebble's self-signed endpoint.
  [ "$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.skipTLSVerify}')" = true ] ||
    { echo "the test issuer does not accept Pebble's certificate"; fail=1; }

  # The listener references the Certificate's Secret, and the shared generic http
  # listener stays from All so hosts without a certificate keep serving. This host's
  # own port-80 listener is hostname-matched and narrowed to s5n-gateway, which
  # listener isolation prefers: that is what makes the redirect win over an app
  # route's longer prefix without closing port 80 for any other host.
  listener_port=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="https-box-example-test")].port}')
  listener_secret=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="https-box-example-test")].tls.certificateRefs[0].name}')
  listener_routes=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="https-box-example-test")].allowedRoutes.namespaces.from}')
  http_routes=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http")].allowedRoutes.namespaces.from}')
  http_host_port=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].port}')
  http_host_hostname=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].hostname}')
  http_host_routes=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].allowedRoutes.namespaces.from}')
  http_host_selector=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].allowedRoutes.namespaces.selector.matchLabels.kubernetes\.io/metadata\.name}')
  echo "  listener https-box-example-test: ${listener_port} -> ${listener_secret}, 443 routes ${listener_routes}"
  echo "  listener http-box-example-test: ${http_host_port} ${http_host_hostname}, 80 routes ${http_host_routes} (${http_host_selector}); generic http routes ${http_routes}"
  [ "$listener_port" = 443 ] || { echo "no HTTPS listener on 443"; fail=1; }
  [ "$listener_secret" = "$cert" ] || { echo "the listener does not reference ${cert}"; fail=1; }
  [ "$listener_routes" = All ] || { echo "the HTTPS listener does not admit the seedbox's routes"; fail=1; }
  [ "$http_routes" = All ] || { echo "the shared http listener was narrowed (from ${http_routes}): it must keep serving every host"; fail=1; }
  [ "$http_host_port" = 80 ] || { echo "the host's own port-80 listener is on ${http_host_port}"; fail=1; }
  [ "$http_host_hostname" = "$DOMAIN" ] || { echo "the host's port-80 listener matches ${http_host_hostname}, want ${DOMAIN}"; fail=1; }
  [ "$http_host_routes" = Selector ] || { echo "the host's port-80 listener was not narrowed to s5n-gateway"; fail=1; }
  [ "$http_host_selector" = s5n-gateway ] || { echo "the host's port-80 listener selects ${http_host_selector}, want s5n-gateway"; fail=1; }

  # The redirect attaches to the host's own port-80 listener. The chart's routes attach
  # with no sectionName, so under isolation they land on HTTPS and the generic http
  # listener -- never on the host's port-80 one.
  redirect_section=$($K -n s5n-gateway get httproute s5n-tls-box-example-test-redirect -o jsonpath='{.spec.parentRefs[0].sectionName}')
  echo "  redirect route sectionName: ${redirect_section}"
  [ "$redirect_section" = "http-box-example-test" ] || { echo "the redirect does not attach to http-box-example-test"; fail=1; }
  $K -n "$NS" get httproute -o json | python3 -c '
import json, sys
items = json.load(sys.stdin).get("items", [])
bad = []
for r in items:
    for ref in r["spec"]["parentRefs"]:
        if ref.get("sectionName"):
            bad.append(r["metadata"]["name"] + " -> " + ref["sectionName"])
if bad:
    print("app routes pin a listener: " + ", ".join(bad))
    sys.exit(1)
print("  app routes: %d HTTPRoutes, none pins a sectionName" % len(items))
' || { echo "the chart's app routes must attach without a sectionName"; fail=1; }

  https_code=$(https_get "$gw_addr" /sonarr/ping "$WORK/pebble-root.pem")
  echo "  HTTPS ${DOMAIN}/sonarr/ping through the Gateway: ${https_code}"
  [ "$https_code" = 200 ] || { echo "HTTPS did not answer 200 with Pebble's CA"; fail=1; }

  http_code=$(curl -sS -D "$WORK/http-headers" -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}/sonarr/ping" || true)
  echo "  HTTP ${DOMAIN}/sonarr/ping: ${http_code}"
  [ "$http_code" = 301 ] || { echo "an app path on port 80 was not redirected"; fail=1; }
  grep -qi "^location: https://${DOMAIN}/sonarr/ping" "$WORK/http-headers" ||
    { echo "the redirect does not point at HTTPS"; fail=1; }

  # ---- the login: root's seedbox is behind Authelia --------------------------
  # The SecurityPolicy targets the Gateway itself, so every listener and route asks
  # Authelia first -- including the shared port-80 listener, which keeps an app from
  # being served unauthenticated over plain HTTP.
  log "the login: an unauthenticated app path redirects to the portal"
  authelia_pod=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.name}' || true)
  authelia_uid=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.uid}' || true)
  authelia_runas=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.template.spec.securityContext.runAsUser}' || true)
  authelia_image=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.template.spec.containers[0].image}' || true)
  policy_target=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.spec.targetRefs[0].kind}/{.spec.targetRefs[0].name}' || true)
  policy_accepted=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.status.ancestors[?(@.ancestorRef.name=="s5n")].conditions[?(@.type=="Accepted")].status}' || true)
  policy_failopen=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.spec.extAuth.failOpen}' || true)
  policy_headers=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.spec.extAuth.headersToExtAuth[*]}' || true)
  echo "  pod ${authelia_pod} (uid ${authelia_uid}), runAsUser ${authelia_runas}, image ${authelia_image}"
  echo "  SecurityPolicy -> ${policy_target}, Accepted ${policy_accepted}, failOpen ${policy_failopen}, headers [${policy_headers}]"
  [ -n "$authelia_pod" ] || { echo "the login has no pod"; fail=1; }
  [ "$authelia_runas" = 65532 ] || { echo "the login runs as ${authelia_runas}, want 65532"; fail=1; }
  [ "$authelia_image" = "$AUTHELIA_IMAGE" ] ||
    { echo "the login runs ${authelia_image}, want the pinned ${AUTHELIA_IMAGE}"; fail=1; }
  [ "$policy_target" = Gateway/s5n ] ||
    { echo "the SecurityPolicy targets ${policy_target}, want the Gateway itself"; fail=1; }
  [ "$policy_accepted" = True ] || { echo "Envoy Gateway never accepted the SecurityPolicy"; fail=1; }
  [ "$policy_failopen" = false ] || { echo "the SecurityPolicy fails open"; fail=1; }
  case " ${policy_headers} " in
    *" cookie "*) ;;
    *) echo "headersToExtAuth = [${policy_headers}]: without cookie every request is anonymous"; fail=1 ;;
  esac
  # Accept and X-Requested-With are what Authelia answers a page's own call with (401
  # for a non-navigation, 302 for one): neither is an Envoy ext_authz default, so both
  # must be named.
  case " ${policy_headers} " in
    *" accept "*) ;;
    *) echo "headersToExtAuth = [${policy_headers}]: every request would be answered as a navigation, including a page's own XHR"; fail=1 ;;
  esac
  case " ${policy_headers} " in
    *" x-requested-with "*) ;;
    *) echo "headersToExtAuth = [${policy_headers}]: a client that marks its call as an XHR has the mark dropped before the login sees it"; fail=1 ;;
  esac
  # The endpoint asks for the session cookie and nothing else, so no header an app
  # sends can decide whether a signed-in person is let in -- the empty `Authorization:
  # Bearer ` from a page holding no token once answered 401 beside a valid session
  # (install/platform/authelia/configuration.yml.tmpl).
  authz_strategies=$($K -n s5n-system get cm s5n-authelia -o json 2>/dev/null |
    python3 -c 'import json, sys, yaml
data = (json.load(sys.stdin).get("data") or {}).get("configuration.yml", "")
conf = yaml.safe_load(data) or {}
endpoint = ((conf.get("server") or {}).get("endpoints") or {}).get("authz", {}).get("ext-authz") or {}
print(",".join(s.get("name", "?") for s in endpoint.get("authn_strategies") or []))' 2>/dev/null || true)
  echo "  ext-authz asks for: ${authz_strategies:-nothing}"
  [ "$authz_strategies" = CookieSession ] ||
    { echo "the login's ext-authz endpoint asks for ${authz_strategies:-no strategy at all}: a header an app sends could decide who is let in"; fail=1; }
  # The state on the host, owned by the login's uid, with the digest the portal accepts below.
  for kind in authelia; do
    pv_phase=$($K get pv s5n-${kind} -o jsonpath='{.status.phase}' || true)
    pvc_phase=$($K -n s5n-system get pvc s5n-${kind} -o jsonpath='{.status.phase}' || true)
    pv_path=$($K get pv s5n-${kind} -o jsonpath='{.spec.hostPath.path}' || true)
    echo "  s5n-${kind}: ${pv_phase} -> ${pvc_phase} (path ${pv_path})"
    [ "$pv_phase" = Bound ] || fail=1
    [ "$pvc_phase" = Bound ] || fail=1
    [ "$pv_path" = /var/lib/s5n/authelia ] || { echo "the login's volume backs ${pv_path}"; fail=1; }
  done
  node_owner=$(docker exec "${CLUSTER}-control-plane" stat -c '%u:%g' /var/lib/s5n/authelia 2>/dev/null || echo missing)
  node_mode=$(docker exec "${CLUSTER}-control-plane" stat -c '%a' /var/lib/s5n/authelia 2>/dev/null || echo missing)
  echo "  /var/lib/s5n/authelia: owner ${node_owner}, mode ${node_mode}"
  [ "$node_owner" = 65532:65532 ] || { echo "the login's directory is not owned by its uid"; fail=1; }
  [ "$node_mode" = 700 ] || { echo "the login's directory is mode ${node_mode}, want 700"; fail=1; }
  $K -n s5n-system get secret s5n-authelia -o jsonpath='{.data.storage-encryption-key}' >/dev/null 2>&1 ||
    { echo "the login's storage encryption key is not in s5n-authelia"; fail=1; }
  # box's own words: one login row, and the run log names what it waited on.
  grep -qE "^✓ login +Authelia · " "$WORK/bootstrap1.txt" ||
    { echo "box did not report the login as one row"; grep -i login "$WORK/bootstrap1.txt" | head -5; fail=1; }
  grep -qF "login ready: s5n-system/authelia, SecurityPolicy s5n-gateway/s5n-authelia accepted" "$bootstrap_log" ||
    { echo "box did not say it installed the login and accepted its SecurityPolicy"; fail=1; }
  grep -qF "login: ${LOGIN} at https://${DOMAIN}/auth/" "$WORK/bootstrap1.txt" ||
    { echo "the final card did not print the login"; fail=1; }
  if grep -qF "$AUTHELIA_PASSWORD" "$WORK/bootstrap1.txt"; then
    echo "box printed the password: it is read from --password-file, and the card must not repeat it"
    fail=1
  fi
  # The login is installed before the release, so its Done line comes first.
  login_line=$(grep -nE "^✓ login " "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1)
  release_line=$(grep -nE "^✓ s5n " "$WORK/bootstrap1.txt" | head -1 | cut -d: -f1)
  echo "  transcript: login at line ${login_line}, release at line ${release_line}"
  if [ -z "$login_line" ] || [ -z "$release_line" ]; then
    echo "the transcript does not show both the login and the release"
    fail=1
  elif [ "$login_line" -ge "$release_line" ]; then
    echo "the login was not installed before the release"
    fail=1
  fi

  JAR="$WORK/authelia-jar.txt"
  rm -f "$JAR"
  unauth_headers="$WORK/unauth-headers.txt"
  unauth_code=$(curl -sS -o /dev/null -D "$unauth_headers" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/" 2>"$WORK/unauth.err" || true)
  unauth_location=$(grep -i '^location:' "$unauth_headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
  echo "  GET https://${DOMAIN}/sonarr/ without a cookie: ${unauth_code} -> ${unauth_location}"
  [ "$unauth_code" = 302 ] ||
    { echo "an unauthenticated app path answered ${unauth_code}, not a redirect to the login (sonarr was served open)"; fail=1; }
  case "$unauth_location" in
    "https://${DOMAIN}/auth/"*) ;;
    *) echo "the redirect does not point at the portal: ${unauth_location}"; fail=1 ;;
  esac
  case "$unauth_location" in
    *"rd="*) ;;
    *) echo "the redirect carries no rd=, so the portal cannot send the browser back"; fail=1 ;;
  esac

  # Every opt-in app is behind the same login, and none keeps one of its own.
  for app in qui autobrr maintainerr lidarr bazarr sabnzbd filebrowser navidrome; do
    app_headers="$WORK/unauth-${app}-headers.txt"
    app_code=$(curl -sS -o /dev/null -D "$app_headers" -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}/${app}/" 2>/dev/null || true)
    app_location=$(grep -i '^location:' "$app_headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
    echo "  GET https://${DOMAIN}/${app}/ without a cookie: ${app_code} -> ${app_location}"
    [ "$app_code" = 302 ] ||
      { echo "an unauthenticated /${app}/ answered ${app_code}, not a redirect to the login"; fail=1; }
    case "$app_location" in
      "https://${DOMAIN}/auth/"*) ;;
      *) echo "the /${app}/ redirect does not point at the portal: ${app_location}"; fail=1 ;;
    esac
  done

  # qBittorrent has no bypass at the edge, its API included: what reaches the WebUI
  # unauthenticated is only Envoy forwarding an admitted request or a pod the release's
  # NetworkPolicy lets in.
  for path in /qbittorrent/ /qbittorrent/api/v2/app/version; do
    qb_headers="$WORK/unauth-qbittorrent-headers.txt"
    : >"$qb_headers"
    qb_code=$(curl -sS -o /dev/null -D "$qb_headers" -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}${path}" 2>/dev/null || true)
    qb_location=$(sed -n 's/^[Ll]ocation: *//p' "$qb_headers" | tr -d '\r' | head -1 || true)
    echo "  GET https://${DOMAIN}${path} without a cookie: ${qb_code} -> ${qb_location}"
    [ "$qb_code" = 302 ] ||
      { echo "an unauthenticated ${path} answered ${qb_code}: qBittorrent is reachable through the edge without a login"; fail=1; }
    case "$qb_location" in
      "https://${DOMAIN}/auth/"*) ;;
      *) echo "the ${path} redirect does not point at the portal: ${qb_location}"; fail=1 ;;
    esac
  done

  # Port 80: this host's own listener carries no login, so an app URL gets the 301 -- never the UI.
  nl_section=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.spec.targetRefs[0].sectionName}' || true)
  nl_action=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.spec.authorization.defaultAction}' || true)
  nl_extauth=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.spec.extAuth}' || true)
  nl_accepted=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.status.ancestors[?(@.ancestorRef.sectionName=="http-box-example-test")].conditions[?(@.type=="Accepted")].status}' || true)
  echo "  port-80 Allow policy: sectionName ${nl_section}, defaultAction ${nl_action}, extAuth [${nl_extauth}], Accepted ${nl_accepted}"
  [ "$nl_section" = http-box-example-test ] ||
    { echo "the port-80 Allow targets ${nl_section}, want this host's own listener"; fail=1; }
  [ "$nl_action" = Allow ] || { echo "the port-80 policy does not allow: ${nl_action}"; fail=1; }
  [ -z "$nl_extauth" ] || { echo "the port-80 policy still carries extAuth"; fail=1; }
  [ "$nl_accepted" = True ] || { echo "Envoy Gateway never accepted the port-80 Allow"; fail=1; }

  # The Gateway-wide policy stays Accepted, and its Overridden condition names this host's port 80.
  gw_overridden=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.status.ancestors[?(@.ancestorRef.name=="s5n")].conditions[?(@.type=="Overridden")].status}' || true)
  gw_override_msg=$($K -n s5n-gateway get securitypolicy s5n-authelia -o jsonpath='{.status.ancestors[?(@.ancestorRef.name=="s5n")].conditions[?(@.type=="Overridden")].message}' || true)
  echo "  the Gateway-wide login is overridden on: ${gw_override_msg}"
  [ "$gw_overridden" = True ] ||
    { echo "Envoy Gateway does not report the Gateway-wide login overridden, so the port-80 Allow is not taking effect"; fail=1; }
  case "$gw_override_msg" in
    *"s5n-gateway/s5n/http-box-example-test"*) ;;
    *) echo "the login is not overridden on s5n-gateway/s5n/http-box-example-test: ${gw_override_msg}"; fail=1 ;;
  esac
  case "$gw_override_msg" in
    *"https-box-example-test"*) echo "the login is overridden on an HTTPS listener too: ${gw_override_msg}"; fail=1 ;;
  esac
  http_unauth=$(curl -sS -o "$WORK/port80-body" -D "$WORK/port80-headers" -w '%{http_code}' \
    --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}/sonarr/" 2>/dev/null || true)
  http_unauth_location=$(grep -i '^location:' "$WORK/port80-headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
  echo "  GET http://${DOMAIN}/sonarr/ (port 80) without a cookie: ${http_unauth} -> ${http_unauth_location}"
  [ "$http_unauth" = 301 ] ||
    { echo "port 80 answered ${http_unauth} for an app path: it must redirect to HTTPS, not ask for a login or serve Sonarr"; fail=1; }
  [ "$http_unauth_location" = "https://${DOMAIN}/sonarr/" ] ||
    { echo "port 80 redirected to ${http_unauth_location}"; fail=1; }
  if grep -qi '<title>Sonarr' "$WORK/port80-body"; then
    echo "port 80 served Sonarr's UI in plaintext"
    fail=1
  fi

  # The shared generic http listener keeps the login, so a host with no certificate is
  # not served and not redirected into someone else's name. It has no hostname, so any
  # Host this host's listener does not match lands on it; with no route at all the
  # router answers 404 -- ext_authz attaches per route, so there is nothing to guard.
  shared_code=$(curl -sS -o "$WORK/shared-body" -w '%{http_code}' \
    --resolve "other.example.test:80:${gw_addr}" "http://other.example.test/sonarr/" 2>/dev/null || true)
  echo "  GET http://other.example.test/sonarr/ (the shared listener, no certificate): ${shared_code}"
  case "$shared_code" in
    404) ;;
    *) echo "the shared port-80 listener answered ${shared_code} for a host with no route and no certificate: want the router's 404, not an app"; fail=1 ;;
  esac
  if grep -qi '<title>Sonarr' "$WORK/shared-body"; then
    echo "the shared listener served Sonarr to a host with no certificate"
    fail=1
  fi

  # The portal is the login page and its assets resolve under /auth/, its own path.
  portal_code=$(curl -sS -o "$WORK/portal.html" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/auth/" 2>"$WORK/portal.err" || true)
  echo "  GET https://${DOMAIN}/auth/: ${portal_code} ($(wc -c <"$WORK/portal.html" 2>/dev/null || echo 0) bytes)"
  [ "$portal_code" = 200 ] || { echo "the portal did not answer 200"; fail=1; }
  grep -q 'manifest.json' "$WORK/portal.html" || { echo "the portal is not Authelia's HTML"; fail=1; }
  asset_code=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/auth/manifest.json" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/auth/manifest.json: ${asset_code}"
  [ "$asset_code" = 200 ] || { echo "the portal's assets do not resolve under /auth/"; fail=1; }

  # The login carries box's stylesheet, the stylesheet answers, and Authelia still
  # declares the tokens it overrides. The first assert catches the filter going away
  # (the path would fall through to the SPA as text/html and the browser would refuse
  # the sheet); the last catches an Authelia upgrade renaming a token, which leaves a
  # perfect stylesheet doing nothing.
  grep -q 'href="/auth/s5n-login.css"' "$WORK/portal.html" ||
    { echo "the login page carries no s5n stylesheet (filter missing?)"; fail=1; }
  login_css_code=$(curl -sS -o "$WORK/login.css" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/auth/s5n-login.css" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/auth/s5n-login.css: ${login_css_code}"
  [ "$login_css_code" = 200 ] || { echo "the s5n stylesheet did not answer 200 (${login_css_code})"; fail=1; }
  grep -q -- '--primary: #3dd6b5' "$WORK/login.css" ||
    { echo "the s5n stylesheet does not carry the accent"; fail=1; }
  app_css=$(sed -n 's/.*href="[./]*\(static\/css\/[^"]*\)".*/\1/p' "$WORK/portal.html" | head -1)
  app_css_code=$(curl -sS -o "$WORK/authelia.css" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/auth/${app_css}" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/auth/${app_css:-no-style-link}: ${app_css_code}"
  grep -q -- '--primary:' "$WORK/authelia.css" ||
    { echo "Authelia no longer declares --primary: the palette tokens moved"; fail=1; }

  # The digest in the node's users database is the one this password hashes to.
  login_json=$(printf '{"username":"%s","password":"%s","targetURL":"https://%s/sonarr/"}' \
    "$LOGIN" "$AUTHELIA_PASSWORD" "$DOMAIN")
  ff_headers="$WORK/firstfactor-headers.txt"
  ff_code=$(curl -sS -o "$WORK/firstfactor.json" -D "$ff_headers" -w '%{http_code}' \
    -c "$JAR" -X POST "https://${DOMAIN}/auth/api/firstfactor" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    -H 'Content-Type: application/json' --data "$login_json" 2>"$WORK/firstfactor.err" || true)
  echo "  POST /auth/api/firstfactor: ${ff_code}"
  [ "$ff_code" = 200 ] || { echo "the login did not accept the password (${ff_code})"; sed -n 1,3p "$WORK/firstfactor.json" || true; fail=1; }
  grep -qi 'set-cookie: authelia_session=' "$ff_headers" ||
    { echo "no authelia_session cookie was set"; fail=1; }

  # A wrong password is refused once: Authelia bans an address after a handful of failures.
  wrong_code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST "https://${DOMAIN}/auth/api/firstfactor" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    -H 'Content-Type: application/json' \
    --data "$(printf '{"username":"%s","password":"not-the-password","targetURL":"https://%s/sonarr/"}' "$LOGIN" "$DOMAIN")" \
    2>/dev/null || true)
  echo "  POST /auth/api/firstfactor with a wrong password: ${wrong_code}"
  [ "$wrong_code" = 401 ] || { echo "a wrong password answered ${wrong_code}, want 401 from the portal"; fail=1; }

  # With the jar: the app itself, and the two prefixes that carry their own credentials.
  authed_code=$(curl -sS -o "$WORK/sonarr-authed.html" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/sonarr/ with the session: ${authed_code}"
  [ "$authed_code" = 200 ] || { echo "the login did not give access to Sonarr (${authed_code})"; fail=1; }
  grep -qi '<title>Sonarr' "$WORK/sonarr-authed.html" ||
    { echo "the 200 was not Sonarr's page: the cookie may not be in scope"; fail=1; }
  api_code=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/api/v3/system/status" 2>/dev/null || true)
  ping_code=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/ping" 2>/dev/null || true)
  echo "  without a cookie: /sonarr/api/v3/system/status ${api_code}, /sonarr/ping ${ping_code}"
  [ "$api_code" = 401 ] ||
    { echo "the API without a key answered ${api_code}: it must be Sonarr's own 401, not the login's redirect (the API bypass is missing)"; fail=1; }
  [ "$ping_code" = 200 ] || { echo "/sonarr/ping answered ${ping_code}: the ping bypass is missing"; fail=1; }

  # qBittorrent's API answers with no qBittorrent login: the edge's session is the only credential.
  qb_version=$(curl -sS -o "$WORK/qbittorrent-version.txt" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/qbittorrent/api/v2/app/version" 2>/dev/null || true)
  echo "  with the session: /qbittorrent/api/v2/app/version ${qb_version} ($(cat "$WORK/qbittorrent-version.txt" 2>/dev/null || true))"
  [ "$qb_version" = 200 ] ||
    { echo "qBittorrent's API answered ${qb_version} through the edge with a session: it is asking for a second login"; fail=1; }
  case "$(cat "$WORK/qbittorrent-version.txt" 2>/dev/null || true)" in
    v5.*) ;;
    *) echo "the 200 from qBittorrent's API is not its version string: the WebUI answered a login form instead"; fail=1 ;;
  esac

  # The WebUI's login is skipped for the Gateway's private address, so the edge's cookie
  # is the only gate in front of its API -- and that cookie is on the whole domain. What
  # tells a page on another host of this box from the UI's own writes is qBittorrent's
  # CSRF check, and a write it refuses must leave the setting alone.
  qb_prefs() {
    curl -sS -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}/qbittorrent/api/v2/app/preferences" 2>/dev/null |
      python3 -c 'import json,sys; print(json.load(sys.stdin).get("save_path"))' 2>/dev/null || true
  }
  qb_set_path() { # qb_set_path <origin|-> <save path>: the status of a preference write
    local args=()
    [ "$1" != - ] && args=(-H "Origin: $1")
    curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" "${args[@]}" \
      --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      --data-urlencode "json={\"save_path\":\"$2\"}" \
      "https://${DOMAIN}/qbittorrent/api/v2/app/setPreferences" 2>/dev/null || true
  }
  csrf_code=$(qb_set_path "https://${SEERR_HOST}" /data/downloads/csrf-should-not-apply)
  echo "  POST /qbittorrent/api/v2/app/setPreferences, Origin ${SEERR_HOST}: ${csrf_code}"
  case "$csrf_code" in
    401 | 403) : ;;
    *) echo "a POST from another host's page answered ${csrf_code}: qBittorrent's CSRF check is off, and the edge's cookie is all its API has"; fail=1 ;;
  esac
  csrf_saved=$(qb_prefs)
  [ "$csrf_saved" = /data/downloads ] ||
    { echo "the refused cross-origin write applied anyway: qBittorrent's save path is ${csrf_saved:-unreadable}"; fail=1; }
  own_code=$(qb_set_path "https://${DOMAIN}" /data/downloads)
  echo "  POST the same, Origin ${DOMAIN} (the UI's own): ${own_code}"
  [ "$own_code" = 200 ] ||
    { echo "the UI's own Origin answered ${own_code}: a browser's own writes are refused, so the Origin and the Host qBittorrent compares it with disagree"; fail=1; }
  job_code=$(qb_set_path - /data/downloads)
  echo "  POST the same, no Origin at all (the Job's shape): ${job_code}"
  [ "$job_code" = 200 ] ||
    { echo "a request carrying no Origin answered ${job_code}: the wiring Job, the Arrs and qui POST like this"; fail=1; }

  # Bazarr serves itself under the prefix its init container sealed into
  # general.base_url, so its page must be its own behind the session and its API accept
  # the key that container minted.
  bazarr_code=$(curl -sS -o "$WORK/bazarr-authed.html" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/bazarr/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/bazarr/ with the session: ${bazarr_code}"
  [ "$bazarr_code" = 200 ] || { echo "the login did not give access to Bazarr (${bazarr_code})"; fail=1; }
  grep -qi '<base href="/bazarr/"' "$WORK/bazarr-authed.html" ||
    { echo "the 200 was not Bazarr's page under its prefix: the base URL was not sealed"; fail=1; }
  bazarr_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.bazarr-apikey}' | base64 -d)
  bazarr_settings=$(curl -sS -w '\n%{http_code}' -b "$JAR" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    -H "X-API-KEY: ${bazarr_key}" "https://${DOMAIN}/bazarr/api/system/settings" 2>/dev/null || true)
  bazarr_code=${bazarr_settings##*$'\n'}; bazarr_body=${bazarr_settings%$'\n'*}
  echo "  GET /bazarr/api/system/settings with its key: ${bazarr_code}"
  [ "$bazarr_code" = 200 ] ||
    { echo "Bazarr refused the API key the init container sealed into its config.yaml (${bazarr_code})"; fail=1; }
  pair=$(printf '%s' "$bazarr_body" | python3 -c 'import json,sys
d=json.load(sys.stdin)
print(d["sonarr"]["ip"], d["radarr"]["ip"], d["general"]["use_sonarr"], d["general"]["use_radarr"])' 2>/dev/null || true)
  echo "  /bazarr reads its pair: ${pair}"
  [ "$pair" = "sonarr radarr True True" ] ||
    { echo "Bazarr is not pointed at this release's own Sonarr and Radarr: ${pair}"; fail=1; }

  # SABnzbd's page behind the session and its API with the sealed key. The 200s prove
  # both 403 switches: the Host is in the image's own whitelist, and verify_xff_header
  # off stops the Gateway's X-Forwarded-For reading as external. Its root answers a 303
  # to its wizard until a news server is configured, so the check follows it.
  sab_code=$(curl -sSL -o "$WORK/sabnzbd-authed.html" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sabnzbd/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/sabnzbd/ with the session: ${sab_code}"
  [ "$sab_code" = 200 ] || { echo "the login did not give access to SABnzbd (${sab_code})"; fail=1; }
  grep -qi '<html' "$WORK/sabnzbd-authed.html" ||
    { echo "the 200 was not SABnzbd's page"; fail=1; }
  sab_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.sabnzbd-apikey}' | base64 -d)
  sab_version=$(curl -sS -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sabnzbd/api?mode=version&output=json" 2>/dev/null || true)
  sab_cats=$(curl -sS -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sabnzbd/api?mode=get_config&section=categories&output=json&apikey=${sab_key}" 2>/dev/null || true)
  sab_misc=$(curl -sS -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sabnzbd/api?mode=get_config&section=misc&keyword=complete_dir&output=json&apikey=${sab_key}" 2>/dev/null || true)
  printf '%s' "$sab_version" >"$WORK/sabnzbd-version.json"
  printf '%s' "$sab_cats" >"$WORK/sabnzbd-categories.json"
  printf '%s' "$sab_misc" >"$WORK/sabnzbd-misc.json"
  python3 - "$WORK/sabnzbd-version.json" "$WORK/sabnzbd-categories.json" "$WORK/sabnzbd-misc.json" <<'PY' || fail=1
import json, sys
version = json.load(open(sys.argv[1], encoding="utf-8"))
complete = json.load(open(sys.argv[3], encoding="utf-8"))["config"]["misc"]["complete_dir"]
cats = {c["name"]: c["dir"] for c in json.load(open(sys.argv[2], encoding="utf-8"))["config"]["categories"]}
problems = []
if not version.get("version"):
    problems.append(f"mode=version answered {version!r}")
if complete.rstrip("/") != "/data/downloads":
    problems.append(f"complete_dir = {complete!r}, want the data claim")
for name, direction in {"tv": "tv", "movies": "movies", "music": "music"}.items():
    if cats.get(name) != direction:
        problems.append(f"{name}: dir {cats.get(name)!r}, want {direction!r}")
if problems:
    print("SABnzbd: " + "; ".join(problems))
    sys.exit(1)
print(f"  SABnzbd {version['version']}: {complete}, categories {sorted(cats)}")
PY


  # ---- the login is reachable only through the Gateway ----------------------
  # Authelia believes X-Forwarded-Proto and -Host, so a pod calling 9091 directly could
  # answer for any host -- the measured hole when s5n-system had no NetworkPolicy. The
  # probe carries no release label, so it proves the login's ingress policy.
  log "the login refuses every caller but the Gateway"
  # A bare `kubectl run` is refused by Pod Security, and that refusal must not read as the timeout.
  # The pod runs as the seedbox's own user, the only one the grant's binding admits.
  probe_out=$(timeout 90 $K -n "$NS" run oidc-probe --rm -i --restart=Never \
    --labels=s5n.io/probe=oidc --image="$CURL_IMAGE" --quiet \
    --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":'"$SEEDBOX_PUID"',"runAsGroup":'"$SEEDBOX_PGID"',"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"oidc-probe","image":"'"$CURL_IMAGE"'","command":["curl","-s","-o","/dev/null","--max-time","5","-w","%{http_code}","http://authelia.s5n-system:9091/auth/api/health"],"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"runAsNonRoot":true,"runAsUser":'"$SEEDBOX_PUID"'}}]}}' \
    2>&1 || true)
  echo "  probe (no release label) -> authelia.s5n-system:9091/auth/api/health: ${probe_out:-timed out}"
  case "$probe_out" in
    *000*) : ;;
    200* | *200*) echo "the login answered a pod directly: its ingress policy is missing or admits the wrong peer"; fail=1 ;;
    "") echo "the probe produced no answer at all, so it proves nothing"; fail=1 ;;
    *Forbidden* | *violates* | *Invalid*)
      echo "the probe pod was refused before it ran, so the login was never asked: ${probe_out}"; fail=1 ;;
    *) echo "the probe answered ${probe_out}, which is not a timeout"; fail=1 ;;
  esac
  # And the proxy is still admitted: the cookie-jar block above logged in this run.
  $K -n "$NS" delete pod oidc-probe --ignore-not-found >/dev/null 2>&1 || true

  # ---- the apps with a host of their own ------------------------------------
  # Seerr and Plex at seerr.<domain> and plex.<domain>: their own Pebble certificate,
  # their own listeners and a route by Host.
  log "the app hosts: a certificate and a listener each, and Seerr on its own name"
  for app_host in "plex:${PLEX_HOST}" "seerr:${SEERR_HOST}" "pbh:${PBH_HOST}" "jellyfin:${JELLYFIN_HOST}"; do
    app=${app_host%%:*}; host=${app_host##*:}
    label=${host//./-}
    cert=s5n-tls-${label}
    grep -qE "^  ✓ ${host} +https \\(Let's Encrypt\\)" "$WORK/bootstrap1.txt" ||
      { echo "box did not serve ${host} from Let's Encrypt"; fail=1; }
    $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s ||
      { echo "the ${app} host's Certificate never became Ready"; fail=1; }
    got_issuer=$($K -n s5n-gateway get certificate "$cert" -o jsonpath='{.spec.issuerRef.name}' || true)
    [ "$got_issuer" = s5n-letsencrypt ] || { echo "${cert} names issuer ${got_issuer}"; fail=1; }
    got_secret=$($K -n s5n-gateway get gateway s5n \
      -o jsonpath="{.spec.listeners[?(@.name==\"https-${label}\")].tls.certificateRefs[0].name}" || true)
    got_http=$($K -n s5n-gateway get gateway s5n \
      -o jsonpath="{.spec.listeners[?(@.name==\"http-${label}\")].hostname}" || true)
    echo "  ${host}: certificate ${cert}, https listener -> ${got_secret}, http listener on ${got_http}"
    [ "$got_secret" = "$cert" ] || { echo "the ${app} host's HTTPS listener references ${got_secret}"; fail=1; }
    [ "$got_http" = "$host" ] || { echo "the ${app} host's port-80 listener matches ${got_http}"; fail=1; }
  done

  # Seerr's page on its own name. It has a bypass -- it signs users in through Plex --
  # so no cookie means Seerr's own login, not Authelia's portal, and the portal's cookie
  # (whose domain covers the subdomain) still gets the same page.
  seerr_unauth=$WORK/seerr-unauth.html
  # Its root is a redirect of its own, fetched the way a browser gets it.
  seerr_code=$(curl -sS -L -o "$seerr_unauth" -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/ without a session (following Seerr's redirect): ${seerr_code}"
  [ "$seerr_code" = 200 ] || { echo "Seerr's own host answered ${seerr_code}"; fail=1; }
  grep -qi '<!doctype html' "$seerr_unauth" || { echo "Seerr's host did not serve an HTML page"; fail=1; }
  seerr_asset=$(grep -oE '(src|href)="/[^"]+\.(js|css)"' "$seerr_unauth" | head -1 | sed 's/^[a-z]*="//; s/"$//' || true)
  echo "  asset the page references: ${seerr_asset}"
  case "$seerr_asset" in
    "/"*) ;;
    "") echo "Seerr's page referenced no script or stylesheet"; fail=1 ;;
    *) echo "the asset ${seerr_asset} is not absolute: Seerr is not served from its own root"; fail=1 ;;
  esac
  if [ -n "$seerr_asset" ]; then
    asset_code=$(curl -sS -o /dev/null -w '%{http_code}' \
      --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${SEERR_HOST}${seerr_asset}" 2>/dev/null || true)
    echo "  GET https://${SEERR_HOST}${seerr_asset}: ${asset_code}"
    [ "$asset_code" = 200 ] || { echo "Seerr's asset does not resolve on its own host"; fail=1; }
  fi
  seerr_authed=$(curl -sS -L -o "$WORK/seerr-authed.html" -w '%{http_code}' -b "$JAR" \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/ with the portal's session cookie: ${seerr_authed}"
  [ "$seerr_authed" = 200 ] || { echo "Seerr's own host answered ${seerr_authed} with a session cookie"; fail=1; }
  # Authelia's cookie is named for the box, which a browser sends to a subdomain too.
  cookie_domain=$($K -n s5n-system get cm s5n-authelia -o jsonpath='{.data.configuration\.yml}' |
    python3 -c 'import sys, re; print(re.search(r"- domain: \x27([^\x27]+)\x27", sys.stdin.read()).group(1))' 2>/dev/null || true)
  echo "  the login's session cookie domain: ${cookie_domain}"
  [ "$cookie_domain" = "$DOMAIN" ] || { echo "the cookie domain is ${cookie_domain}, want ${DOMAIN} (it covers its subdomains)"; fail=1; }
  # ---- PeerBanHelper: one login, and its API behind it -----------------------
  # The chart switches PBH's own WebUI login off: its page sends /api/... with a token
  # only the browser could hold. So the edge's login is the only one, measured here:
  # without the portal's cookie the page redirects, and with it the API answers.
  pbh_headers="$WORK/pbh-unauth-headers.txt"
  : >"$pbh_headers"
  pbh_unauth=$(curl -sS -o /dev/null -D "$pbh_headers" -w '%{http_code}' \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/" 2>/dev/null || true)
  pbh_location=$(sed -n 's/^[Ll]ocation: *//p' "$pbh_headers" | tr -d '\r' | head -1)
  echo "  GET https://${PBH_HOST}/ without a session: ${pbh_unauth} -> ${pbh_location}"
  [ "$pbh_unauth" = 302 ] ||
    { echo "PBH's own host answered ${pbh_unauth} without a session: the app is served open"; fail=1; }
  case "$pbh_location" in
    "https://${DOMAIN}/auth/"*) ;;
    *) echo "PBH's redirect does not point at the portal: ${pbh_location}"; fail=1 ;;
  esac
  pbh_api=$(curl -sS -o "$WORK/pbh-downloaders.json" -w '%{http_code}' -b "$JAR" \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/api/downloaders" 2>/dev/null || true)
  echo "  GET https://${PBH_HOST}/api/downloaders with the portal's session: ${pbh_api}"
  [ "$pbh_api" = 200 ] ||
    { echo "PBH answered the app's own API with ${pbh_api}: it is asking for a second login"; fail=1; }
  # A browser that has been there sends PBH's own token as `Authorization: Bearer ...`.
  # The same call with a token this box never issued, beside the portal's session, is the
  # app's answer -- not a redirect and not a 401: a header of the app's own must never
  # lock a signed-in person out.
  pbh_stale=$(curl -sS -o "$WORK/pbh-stale.json" -w '%{http_code}' -b "$JAR" \
    -H 'Authorization: Bearer stale-token-from-a-browser' \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/api/downloaders" 2>/dev/null || true)
  echo "  GET https://${PBH_HOST}/api/downloaders with the session and a stale Bearer: ${pbh_stale}"
  [ "$pbh_stale" = 200 ] ||
    { echo "PBH answered a signed-in request carrying its own stale token with ${pbh_stale}: the edge is reading the header instead of the session"; fail=1; }
  python3 - "$WORK/pbh-stale.json" <<'PYSTALE' || fail=1
import json, sys
try:
    rows = json.load(open(sys.argv[1], encoding="utf-8"))["data"]
except Exception as exc:
    print("  the 200 is not PBH's downloader list: %s" % exc)
    sys.exit(1)
if len(rows) != 1 or rows[0].get("id") != "qbittorrent":
    print("  the 200 is not PBH's answer: %r" % (rows,))
    sys.exit(1)
PYSTALE
  # Its page posts an empty token on load, and a 200 is the token dialog not appearing.
  pbh_login=$(curl -sS -o "$WORK/pbh-login.json" -w '%{http_code}' -b "$JAR" \
    -X POST -H 'Content-Type: application/json' -d '{"token":""}' \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/api/auth/login" 2>/dev/null || true)
  echo "  POST https://${PBH_HOST}/api/auth/login with the portal's session: ${pbh_login} $(head -c 120 "$WORK/pbh-login.json" 2>/dev/null || true)"
  [ "$pbh_login" = 200 ] ||
    { echo "PBH answered the page's first call with ${pbh_login}: a browser shows its token dialog"; fail=1; }
  grep -qi "Skipping WebUI login" "$WORK/pbh-login.json" ||
    { echo "PBH's login answered 200 without saying the switch skipped it, so it may be a different 200: $(head -c 200 "$WORK/pbh-login.json")"; fail=1; }
  pbh_id=$(python3 -c 'import json,sys
rows = json.load(open(sys.argv[1], encoding="utf-8"))["data"]
print(rows[0]["id"] if len(rows) == 1 else "")' "$WORK/pbh-downloaders.json" 2>/dev/null || true)
  echo "  PBH holds one downloader: ${pbh_id}"
  [ "$pbh_id" = qbittorrent ] || { echo "PBH holds ${pbh_id}, want the one downloader the Job registers"; fail=1; }
  # Its config carries no credential either: HEALTHY is PBH's verdict that it polls qBittorrent.
  pbh_status=$(curl -sS -o "$WORK/pbh-status.json" -w '%{http_code}' -b "$JAR" \
    --resolve "${PBH_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${PBH_HOST}/api/downloaders/qbittorrent/status" 2>/dev/null || true)
  echo "  GET https://${PBH_HOST}/api/downloaders/qbittorrent/status: ${pbh_status}"
  [ "$pbh_status" = 200 ] || { echo "PBH did not answer its own status endpoint (${pbh_status})"; fail=1; }
  python3 - "$WORK/pbh-status.json" <<'PYPBH' || fail=1
import json, sys
status = json.load(open(sys.argv[1], encoding="utf-8"))["data"]
cfg = status.get("config") or {}
print("  PBH's downloader: %s, username %r, password %d characters"
      % (status.get("lastStatus"), cfg.get("username"), len(cfg.get("password") or "")))
ok = True
if status.get("lastStatus") != "HEALTHY":
    print("  PBH is not healthy on qBittorrent: %s" % status.get("lastStatusMessage"))
    ok = False
if cfg.get("username") or cfg.get("password"):
    print("  PBH holds a qBittorrent credential: HEALTHY proves it needs none")
    ok = False
sys.exit(0 if ok else 1)
PYPBH

  # The old path is gone: no route, so the box's own host answers 404 there.
  old_path=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/seerr/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/seerr/ (the old path): ${old_path}"
  [ "$old_path" = 404 ] || { echo "/seerr still answers ${old_path}: a path route was left behind"; fail=1; }
  # The card says nothing about missing records: every name answered here.
  if grep -qE "add a DNS record for" "$WORK/bootstrap1.txt"; then
    echo "configure printed the no-DNS card row on a host whose names all resolve"
    fail=1
  fi

  # Path normalisation: Envoy normalises before its filters run (normalize_path is on
  # by default), so /sonarr/api/../ is a request for / -- not the API and not a bypass.
  # %2e%2e is not a separator and stays on the wire. Both are asserted against the UI.
  dotdot_code=$(curl -sS --path-as-is -o "$WORK/dotdot.html" -D "$WORK/dotdot-headers" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/api/../" 2>/dev/null || true)
  escaped_code=$(curl -sS --path-as-is -o "$WORK/escaped.html" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/api/%2e%2e/" 2>/dev/null || true)
  echo "  --path-as-is /sonarr/api/../: ${dotdot_code}; /sonarr/api/%2e%2e/: ${escaped_code}"
  [ "$dotdot_code" = 302 ] ||
    { echo "/sonarr/api/../ answered ${dotdot_code}: Envoy did not normalise it to /, so the login did not run"; fail=1; }
  if grep -qi '<title>Sonarr' "$WORK/dotdot.html"; then
    echo "/sonarr/api/../ served Sonarr's UI"
    fail=1
  fi
  if [ "$escaped_code" = 200 ] && grep -qi '<title>Sonarr' "$WORK/escaped.html"; then
    echo "/sonarr/api/%2e%2e/ served Sonarr's UI through the API bypass"
    fail=1
  fi

  # The challenge path is not asserted here: the renewal below observes the solver route.

  # ---- Jellyfin: its own accounts and a closed first-run window -------------
  # The chart's startup-wizard init container completes the wizard inside the pod, on
  # localhost, before the app starts. box makes the password, the chart keeps it in the
  # release Secret and box shows it once -- the line below is that once.
  log "Jellyfin: the person's account, the Job's account, and no window in front"
  jf_user_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-user-password}' | base64 -d || true)
  jf_box_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-box-password}' | base64 -d || true)
  [ -n "$jf_user_pw" ] || { echo "the release Secret has no jellyfin-user-password"; fail=1; }
  [ -n "$jf_box_pw" ] || { echo "the release Secret has no jellyfin-box-password"; fail=1; }
  grep -qF "jellyfin password: ${jf_user_pw}" "$WORK/bootstrap1.txt" ||
    { echo "configure did not show the Jellyfin password once: the person has no way to sign in"; fail=1; }
  grep -qF "sign in to Jellyfin as ${LOGIN}" "$WORK/bootstrap1.txt" ||
    { echo "the shown password does not name the account it belongs to (${LOGIN})"; fail=1; }

  # The init container's record: it succeeded, it bound to loopback, the app never had the password.
  jf_init_exit=$($K -n "$NS" get pod jellyfin-0 -o jsonpath='{.status.initContainerStatuses[?(@.name=="startup-wizard")].state.terminated.exitCode}' || true)
  echo "  startup-wizard init container exit: ${jf_init_exit}"
  [ "$jf_init_exit" = 0 ] || { echo "the wizard's init container did not succeed (${jf_init_exit})"; fail=1; }
  jf_init_log=$($K -n "$NS" logs jellyfin-0 -c startup-wizard 2>/dev/null || true)
  printf '%s\n' "$jf_init_log" | grep -q 'startup wizard: complete' ||
    { echo "the init container has no 'startup wizard: complete' line"; fail=1; }
  printf '%s\n' "$jf_init_log" | grep -q 'Kestrel is listening on 127.0.0.1' ||
    { echo "the init container's server did not bind loopback"; fail=1; }
  jf_main_mounts=$($K -n "$NS" get pod jellyfin-0 -o jsonpath='{range .spec.containers[?(@.name=="jellyfin")]}{range .volumeMounts[*]}{.name}{"\n"}{end}{end}' || true)
  if printf '%s\n' "$jf_main_mounts" | grep -qxF keys; then
    echo "the app container mounts the person's Jellyfin password"
    fail=1
  fi

  jf_code=$(curl -sS -o "$WORK/jf-info.json" -w '%{http_code}' \
    --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${JELLYFIN_HOST}/System/Info/Public" 2>/dev/null || true)
  echo "  GET https://${JELLYFIN_HOST}/System/Info/Public: ${jf_code}"
  [ "$jf_code" = 200 ] || fail=1
  grep -q '"StartupWizardCompleted":true' "$WORK/jf-info.json" ||
    { echo "Jellyfin reports the wizard incomplete: the init container did not finish it"; fail=1; }
  jf_ui=$(curl -sS -L -o "$WORK/jellyfin.html" -w '%{http_code}' \
    --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${JELLYFIN_HOST}/" 2>/dev/null || true)
  echo "  GET https://${JELLYFIN_HOST}/: ${jf_ui}"
  [ "$jf_ui" = 200 ] && grep -qi '<!doctype html' "$WORK/jellyfin.html" ||
    { echo "Jellyfin's own host did not serve its UI: ${jf_ui}"; fail=1; }

  # jf_token <user> <password>: a session token, empty when refused.
  jf_token() {
    curl -sS --max-time 30 --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      -H 'Content-Type: application/json' -d "{\"Username\":\"$1\",\"Pw\":\"$2\"}" \
      -H "Authorization: MediaBrowser Client=\"s5n\", Device=\"e2e\", DeviceId=\"e2e\", Version=\"1.0\"" \
      "https://${JELLYFIN_HOST}/Users/AuthenticateByName" 2>/dev/null |
      python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("AccessToken") or "")
except Exception: print("")' || true
  }
  jf_user_token=$(jf_token "$LOGIN" "$jf_user_pw")
  [ -n "$jf_user_token" ] ||
    { echo "${LOGIN} cannot sign in with the password box showed"; fail=1; }
  jf_box_token=$(jf_token s5n "$jf_box_pw")
  [ -n "$jf_box_token" ] || { echo "the Job's own Jellyfin account cannot sign in"; fail=1; }
  jf_api() {
    local token=$1; shift
    curl -sS --max-time 30 --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      -H "Authorization: MediaBrowser Client=\"s5n\", Device=\"e2e\", DeviceId=\"e2e\", Version=\"1.0\", Token=\"${token}\"" "$@"
  }
  # The libraries the Job created, from the receipt it published.
  jf_status=$($K -n "$NS" get configmap s5n-wiring -o jsonpath='{.data.status\.json}' 2>/dev/null || true)
  echo "$jf_status" >"$WORK/jf-status.json"
  # A receipt read that cannot parse is a failed scenario, never a silent pass.
  python3 - "$WORK/jf-status.json" <<'PYLIBS' || { echo "the receipt's Jellyfin library rows could not be read"; fail=1; }
import json, sys
try:
    steps = json.load(open(sys.argv[1])).get("steps") or []
except Exception as exc:
    print("  the Job published no receipt to read: %s" % exc)
    sys.exit(1)
byName = {s.get("name"): s for s in steps}
missing = [n for n in ("sonarr", "radarr", "lidarr") if byName.get("jellyfin/library/" + n, {}).get("result") != "ok"]
if missing:
    print("  the receipt has no ok row for %s: the Job built no library for them" % ", ".join(missing))
    sys.exit(1)
PYLIBS
  # The administrator's endpoint answers through the Gateway, and the box's key lists the same.
  jf_libs_code=$(jf_api "$jf_user_token" -o "$WORK/jf-libs.json" -w '%{http_code}' \
    "https://${JELLYFIN_HOST}/Library/VirtualFolders" || true)
  echo "  GET /Library/VirtualFolders as ${LOGIN}: ${jf_libs_code}"
  [ "$jf_libs_code" = 200 ] ||
    { echo "the person cannot manage their own libraries: ${jf_libs_code}"; fail=1; }
  # This scenario runs the plain Arr pair and Lidarr, so the libraries are those
  # three, named for a person ("TV", "Movies", "Music") and typed by the marker
  # Jellyfin writes (Emby.Server.Implementations/Library/LibraryManager.cs:3844-3849
  # and :1674-1686 at v12.4): an untyped TV library is one nobody can browse.
  python3 - "$WORK/jf-libs.json" <<'PY' || fail=1
import json, sys
try:
    libs = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"Jellyfin's libraries could not be read: {exc}")
byPath = {}
for lib in libs:
    for loc in lib.get("Locations") or []:
        byPath[loc.rstrip("/")] = lib
want = {
    "/data/media/movies": ("Movies", "movies"),
    "/data/media/tv": ("TV", "tvshows"),
    "/data/media/music": ("Music", "music"),
}
problems = []
for path, (name, ctype) in want.items():
    lib = byPath.get(path)
    if not lib:
        problems.append(f"no library over {path}")
        continue
    if lib.get("Name") != name:
        problems.append(f"{path} is named {lib.get('Name')!r}, want {name!r}")
    if (lib.get("CollectionType") or "").lower() != ctype:
        problems.append(f"{path} has collection type {lib.get('CollectionType')!r}, want {ctype!r}")
    if not lib.get("ItemId"):
        problems.append(f"{path} has no ItemId for a refresh to name")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY
  jf_api "$jf_box_token" "https://${JELLYFIN_HOST}/Auth/Keys" >"$WORK/jf-keys.json" || true
  grep -q '"AppName":"s5n"' "$WORK/jf-keys.json" ||
    { echo "the Job minted no API key named s5n"; fail=1; }
  # The window as an outsider sees it: past the wizard, every once-anonymous call is
  # the app's own refusal. The spellings matter: Gateway API path matching is
  # case-sensitive and ASP.NET's routing is not.
  for spelling in /Startup/User /startup/user /STARTUP/USER; do
    jf_startup=$(curl -sS -X POST -H 'Content-Type: application/json' \
      -d '{"Name":"intruder","Password":"intruder-password"}' \
      -o /dev/null -w '%{http_code}' \
      --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${JELLYFIN_HOST}${spelling}" 2>/dev/null || true)
    echo "  POST https://${JELLYFIN_HOST}${spelling} from outside: ${jf_startup} (want 401/403)"
    case "$jf_startup" in
      401|403) ;;
      *) echo "an outsider's ${spelling} was not refused by Jellyfin (${jf_startup})"; fail=1 ;;
    esac
  done
  jf_drives=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${JELLYFIN_HOST}/Environment/Drives" 2>/dev/null || true)
  echo "  GET https://${JELLYFIN_HOST}/Environment/Drives unauthenticated: ${jf_drives} (want 401/403)"
  case "$jf_drives" in
    401|403) ;;
    *) echo "an outsider browsed the server's filesystem (${jf_drives})"; fail=1 ;;
  esac
  [ -z "$(jf_token intruder intruder-password)" ] ||
    { echo "an outsider claimed Jellyfin through the Gateway"; fail=1; }
  # A new sign-in for the same device replaces the token, so this is the one below uses.
  jf_user_token=$(jf_token "$LOGIN" "$jf_user_pw")
  [ -n "$jf_user_token" ] ||
    { echo "the person cannot sign in after the claim attempt"; fail=1; }

  # Through the Gateway the peer is the proxy's pod, so an app that trusts nothing
  # records that pod as the client and reads every request as its own network -- and
  # the endpoints it answers a local caller without a credential are then open to the
  # internet. The proof is the address recorded for this session: outside the proxy.
  jf_api "$jf_user_token" "https://${JELLYFIN_HOST}/System/Configuration/network" >"$WORK/jf-network.json" || true
  jf_api "$jf_user_token" "https://${JELLYFIN_HOST}/Sessions" >"$WORK/jf-sessions.json" || true
  python3 - "$WORK/jf-network.json" "$WORK/jf-sessions.json" "$LOGIN" <<'PYNET' || fail=1
import ipaddress, json, sys
try:
    network = json.load(open(sys.argv[1]))
    sessions = json.load(open(sys.argv[2]))
except Exception as exc:
    print("  Jellyfin's own report did not parse: %s" % exc)
    sys.exit(1)
proxies = network.get("KnownProxies") or network.get("knownProxies") or []
if not proxies:
    print("  KnownProxies is empty: the app is not told whose address to trust")
    sys.exit(1)
trusted = [ipaddress.ip_network(p, strict=False) for p in proxies]
rows = [s for s in sessions if (s.get("UserName") or s.get("userName")) == sys.argv[3]]
if not rows:
    print("  the app has no session for %s: nothing recorded the client's address" % sys.argv[3])
    sys.exit(1)
row = max(rows, key=lambda s: s.get("DateCreated") or s.get("dateCreated") or "")
remote = (row.get("RemoteEndPoint") or row.get("remoteEndPoint") or "").rsplit(":", 1)[0]
if not remote:
    print("  the session has no RemoteEndPoint")
    sys.exit(1)
addr = ipaddress.ip_address(remote)
if any(addr in net for net in trusted):
    print("  the server recorded the client as %s, inside the proxy network it trusts (%s): the forwarded address was ignored"
          % (remote, ", ".join(proxies)))
    sys.exit(1)
print("  KnownProxies: %s; the client it recorded: %s (outside them)" % (", ".join(proxies), remote))
PYNET

  # ---- a renewal, with the redirect and the narrowed listener in place -------
  # Triggered the way `cmctl renew` does: the Issuing condition set to
  # True/ManuallyTriggered, so cert-manager orders a new certificate and updates the
  # Secret in place. Deleting the Secret would be a different event -- Envoy drops :443
  # while the certificateRef is unresolved, which no renewal does. HTTPS is polled
  # throughout and must answer 200 with a new serial, and the solver's exact-path
  # route is caught while it exists: that precedence is what renewals depend on.
  log "renewal: a new order through the same port 80, with the redirect in place"
  old_serial=$(tls_serial "$cert")
  [ -n "$old_serial" ] || { echo "could not read the first certificate's serial"; fail=1; }
  stamp=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  if ! $K -n s5n-gateway patch certificate "$cert" --subresource=status --type=merge \
    -p "{\"status\":{\"conditions\":[{\"type\":\"Issuing\",\"status\":\"True\",\"reason\":\"ManuallyTriggered\",\"message\":\"e2e renewal\",\"lastTransitionTime\":\"${stamp}\"}]}}" >/dev/null; then
    echo "could not trigger the renewal"
    fail=1
  fi
  solver_seen=""
  new_serial=""
  https_ok=0
  https_bad=0
  for i in $(seq 1 240); do
    if [ -z "$solver_seen" ]; then
      # The solver route under renewal is this host's; another host's can be here at the same moment.
      solver=$($K -n s5n-gateway get httproute -o json 2>/dev/null | python3 -c '
import json, sys
domain = sys.argv[1]
items = json.load(sys.stdin).get("items", [])
for r in items:
    name = r["metadata"]["name"]
    if not name.startswith("cm-acme-http-solver"):
        continue
    if domain not in (r["spec"].get("hostnames") or []):
        continue
    ref = r["spec"]["parentRefs"][0]
    for rule in r["spec"].get("rules", []):
        for m in rule.get("matches", []):
            path = m.get("path", {})
            if path.get("type") == "Exact" and path.get("value", "").startswith("/.well-known/acme-challenge/"):
                print(name + " " + path["value"] + " " + str(ref.get("sectionName", "")))
                sys.exit(0)
' "$DOMAIN" || true)
      if [ -n "$solver" ]; then
        solver_seen=$(echo "$solver" | awk '{print $2}')
        solver_section=$(echo "$solver" | awk '{print $3}')
        [ -z "$solver_section" ] || { echo "the solver route pins the ${solver_section} listener instead of attaching to every admitting listener"; fail=1; }
        solver_code=$(curl -sS -o /dev/null -w '%{http_code}' \
          --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}${solver_seen}" || true)
        echo "  solver path ${solver_seen}: ${solver_code}"
        case "$solver_code" in
          301 | 302 | 307 | 308) echo "the solver's path was redirected"; fail=1 ;;
        esac
      fi
    fi
    code=$(curl -sS -o /dev/null -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}/sonarr/ping" 2>"$WORK/https.err" || true)
    if [ "$code" = 200 ]; then
      https_ok=$((https_ok + 1))
    else
      https_bad=$((https_bad + 1))
    fi
    new_serial=$(tls_serial "$cert")
    if [ -n "$new_serial" ] && [ "$new_serial" != "$old_serial" ]; then
      break
    fi
    sleep 1
  done
  echo "  HTTPS during the renewal: ${https_ok} answers 200, ${https_bad} did not"
  if [ "$https_bad" != 0 ]; then
    echo "HTTPS did not answer throughout the renewal:"
    sed -n '1,5p' "$WORK/https.err" 2>/dev/null || true
    fail=1
  fi
  [ "$https_ok" -gt 0 ] || { echo "HTTPS was never checked successfully during the renewal"; fail=1; }
  if [ -z "$solver_seen" ]; then
    # The route lives about as long as Pebble's validation sleep (5s); the new serial is the proof.
    echo "  the solver route was not observed (it exists only during the challenge)"
  fi
  echo "  certificate serial ${old_serial} -> ${new_serial}"
  [ -n "$new_serial" ] && [ "$new_serial" != "$old_serial" ] ||
    { echo "the renewal did not issue a new certificate"; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s ||
    { echo "the renewed Certificate never became Ready"; fail=1; }
  # Pebble generates its CA at startup; re-fetch it in case the pod restarted.
  re=$(curl -k -fsS "https://${gw_addr}:${PEBBLE_MGMT_PORT}/roots/0" 2>/dev/null || true)
  if [ -n "$re" ]; then
    printf '%s\n' "$re" >"$WORK/pebble-root.pem"
  fi
  https_code=$(https_get "$gw_addr" /sonarr/ping "$WORK/pebble-root.pem")
  echo "  renewed HTTPS: ${https_code}"
  [ "$https_code" = 200 ] || { echo "HTTPS did not answer after the renewal"; fail=1; }

  $K -n "$NS" wait --for=condition=Ready pod -l 'app.kubernetes.io/instance=s5n,s5n.io/app' --timeout=300s || fail=1
  # ---- the OIDC provider: both clients are Ready on the first install --------
  log "the provider: both clients, the issuer they dial, and the anchor"
  assert_oidc "$DOMAIN" qui QUI
  assert_oidc "$DOMAIN" autobrr AUTOBRR
  assert_oidc "$DOMAIN" filebrowser FILEBROWSER
  # ---- the sign-in itself ----------------------------------------------------
  # Ready proves a pod read the discovery document, not that anyone can sign in, so the
  # flow is run as a browser runs it for each client; a second account then shows the
  # client's policy is this seedbox's alone.
  log "the sign-in: every client's OIDC round trips, and the client that refuses another login"
  oidc_login qui /qui /qui/api/auth/me "$gw_addr" "$WORK/pebble-root.pem"
  oidc_refuses_another_login qui /qui "$gw_addr" "$WORK/pebble-root.pem"
  oidc_login autobrr /autobrr /autobrr/api/auth/validate "$gw_addr" "$WORK/pebble-root.pem"
  oidc_refuses_another_login autobrr /autobrr "$gw_addr" "$WORK/pebble-root.pem"
  oidc_login filebrowser /filebrowser "/filebrowser/api/users?username=self" "$gw_addr" "$WORK/pebble-root.pem"
  oidc_refuses_another_login filebrowser /filebrowser "$gw_addr" "$WORK/pebble-root.pem"

  # FileBrowser Quantum behind the same session and then behind its own: a client of the
  # login's provider, whose page a signed-in person gets and whose API needs its session.
  # Its listing of /data's top level proves the source the chart sealed is the claim.
  fb_code=$(curl -sS -o "$WORK/filebrowser-authed.html" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/filebrowser/" 2>/dev/null || true)
  echo "  GET https://${DOMAIN}/filebrowser/ with the session: ${fb_code}"
  [ "$fb_code" = 200 ] || { echo "the login did not give access to FileBrowser Quantum (${fb_code})"; fail=1; }
  grep -qi '<!doctype html' "$WORK/filebrowser-authed.html" ||
    { echo "the 200 was not FileBrowser Quantum's page"; fail=1; }
  # The edge's session alone opens the page and not the files.
  fb_api_code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/filebrowser/api/resources/items?source=data&path=/" 2>/dev/null || true)
  echo "  GET /filebrowser/api/resources/items with the portal's cookie only: ${fb_api_code}"
  case "$fb_api_code" in
    401 | 403) : ;;
    *) echo "the app's API answered ${fb_api_code} to the edge's cookie alone: the chart's own login is not standing"; fail=1 ;;
  esac
  # The readiness path, asked as a browser asks it: the portal's cookie is what reaches
  # the app, which serves this one without a login of its own (the probe itself dials the
  # pod, past the edge).
  fb_health=$(curl -sS -o "$WORK/filebrowser-health.json" -w '%{http_code}' \
    -b "$JAR" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/filebrowser/health" 2>/dev/null || true)
  echo "  GET /filebrowser/health with the session: ${fb_health}"
  [ "$fb_health" = 200 ] ||
    { echo "/filebrowser/health answered ${fb_health}: the chart's readiness path is not the one the app serves"; fail=1; }
  # The index is built after start, so the poll waits for the first scan. The jar is OIDC_JAR.
  fb_items=""
  for _ in $(seq 1 60); do
    fb_items=$(curl -sS -b "$WORK/oidc-filebrowser-jar.txt" --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
      "https://${DOMAIN}/filebrowser/api/resources/items?source=data&path=/" 2>/dev/null || true)
    case "$fb_items" in *'"downloads"'*'"media"'*) break ;; esac
    sleep 2
  done
  printf '%s' "$fb_items" >"$WORK/filebrowser-items.json"
  python3 - "$WORK/filebrowser-items.json" <<'PY' || fail=1
import json, sys
try:
    d = json.load(open(sys.argv[1], encoding="utf-8"))
except ValueError:
    print(f"the items API answered no JSON: {open(sys.argv[1]).read()[:200]!r}")
    sys.exit(1)
folders = set(d.get("folders") or [])
missing = {"downloads", "media"} - folders
if missing:
    print(f"FileBrowser Quantum's /data has no {', '.join(sorted(missing))}: {sorted(folders)}")
    sys.exit(1)
print(f"  FileBrowser Quantum lists /data: {sorted(folders)}")
PY
  # ---- the front door a browser meets ---------------------------------------
  # An API client never sees these: Tautulli's own login, its prefix, and a header
  # credential.
  log "the front door: signed in, an app under its prefix, and a header the edge ignores"
  assert_front_door "$gw_addr" "$WORK/pebble-root.pem"
  # ---- the one public page ---------------------------------------------------
  log "jfa-go: its admin page behind the login, its invite links public"
  assert_jfa_go "$gw_addr" "$WORK/pebble-root.pem"
  # ---- storage: box created the claims, and they are bound ----
  for kind in data config; do
    pv=${NS}-s5n-${kind}
    pvc=$pv
    pv_phase=$($K get pv "$pv" -o jsonpath='{.status.phase}')
    pvc_phase=$($K -n "$NS" get pvc "$pvc" -o jsonpath='{.status.phase}')
    pv_manager=$($K get pv "$pv" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')
    pv_path=$($K get pv "$pv" -o jsonpath='{.spec.hostPath.path}')
    pv_claim=$($K get pv "$pv" -o jsonpath='{.spec.claimRef.name}')
    pv_reclaim=$($K get pv "$pv" -o jsonpath='{.spec.persistentVolumeReclaimPolicy}')
    pvc_volume=$($K -n "$NS" get pvc "$pvc" -o jsonpath='{.spec.volumeName}')
    pvc_class=$($K -n "$NS" get pvc "$pvc" -o jsonpath='{.spec.storageClassName}')
    echo "  ${pv}: ${pv_phase} -> ${pvc}/${pvc_phase} (path ${pv_path}, claimRef ${pv_claim}, reclaim ${pv_reclaim}, managed-by ${pv_manager}, volumeName ${pvc_volume}, class '${pvc_class}')"
    [ "$pv_phase" = Bound ] || fail=1
    [ "$pvc_phase" = Bound ] || fail=1
    [ "$pv_manager" = box ] || fail=1
    [ "$pv_claim" = "$pvc" ] || fail=1
    [ "$pv_reclaim" = Retain ] || fail=1
    [ "$pvc_volume" = "$pv" ] || fail=1
    [ -z "$pvc_class" ] || fail=1
  done
  [ "$($K get pv ${NS}-s5n-data -o jsonpath='{.spec.hostPath.path}')" = /srv/s5n/data ] || fail=1
  [ "$($K get pv ${NS}-s5n-config -o jsonpath='{.spec.hostPath.path}')" = /srv/s5n/config ] || fail=1

  # ---- the namespace: box created it, at restricted ----
  # configure owns it on a fresh cluster, so it is what proves the claims could be written.
  # The labels are root's `adduser`: enforce admits a pod, audit and warn say the same.
  ns_label() { $K get namespace "$NS" -o jsonpath="{.metadata.labels.pod-security\.kubernetes\.io/$1}"; }
  ns_enforce=$(ns_label enforce); ns_audit=$(ns_label audit); ns_warn=$(ns_label warn)
  ns_manager=$($K get namespace "$NS" -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')
  echo "  namespace ${NS}: enforce=${ns_enforce} audit=${ns_audit} warn=${ns_warn} managed-by=${ns_manager}"
  [ "$ns_enforce" = restricted ] || { echo "the namespace does not enforce restricted"; fail=1; }
  [ "$ns_audit" = restricted ] || { echo "the namespace does not audit restricted"; fail=1; }
  [ "$ns_warn" = restricted ] || { echo "the namespace does not warn restricted"; fail=1; }
  # ---- admission: a seedbox namespace may not touch the login ----------------
  # A namespace-scoped kubeconfig can write a SecurityPolicy in its own namespace, and
  # Envoy Gateway lets a route-targeted policy override the Gateway's -- a working
  # bypass. The bindings root creates at adduser refuse it (hack/render-grant is the same
  # renderer), and the grant's own port and uid:gid are used so the peers Service and the
  # chart's pods are admitted too.
  log "admission: the login cannot be removed or overridden from ${NS}"
  go run ./hack/render-grant charts/s5n "$NS" "${TORRENT_PORT:-}" NodePort \
    "$SEEDBOX_PUID" "$SEEDBOX_PGID" | $K apply -f - >/dev/null
  $K apply -f - >/dev/null <<EOF
apiVersion: v1
kind: ServiceAccount
metadata:
  name: box-user
  namespace: ${NS}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: box-user
  namespace: ${NS}
rules:
  - apiGroups: ["*"]
    resources: ["*"]
    verbs: ["*"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: box-user
  namespace: ${NS}
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: box-user
subjects:
  - kind: ServiceAccount
    name: box-user
    namespace: ${NS}
EOF
  SA="system:serviceaccount:${NS}:box-user"
  denied=""
  # The object has to be one the API server would otherwise accept: the CRD's schema is
  # checked first, so a fixture missing extAuth's http block never reaches the policy.
  # This one is a working bypass; only the grant's policy stands in its way.
  for i in $(seq 1 30); do
    if ! $K --as="$SA" -n "$NS" create --dry-run=server -f - >"$WORK/login-deny.txt" 2>&1 <<'EOF'
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: SecurityPolicy
metadata:
  name: e2e-bypass
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: HTTPRoute
      name: sonarr
  extAuth:
    failOpen: true
    http:
      backendRefs:
        - name: authelia
          namespace: s5n-system
          port: 9091
      path: /api/authz/ext-authz/
EOF
    then
      grep -q "the login in front of the Gateway is root's" "$WORK/login-deny.txt" && { denied=yes; break; }
    fi
    sleep 1
  done
  echo "  a SecurityPolicy create in ${NS} as the user: ${denied:-allowed}"
  [ "$denied" = yes ] || {
    cat "$WORK/login-deny.txt" 2>/dev/null || true
    echo "a seedbox user could write a SecurityPolicy over the login"
    fail=1
  }

  # ---- admission: a route may not reach the sign-in path ---------------------
  # Authelia serves ^/auth without a login and Gateway API gives the request to the most
  # specific route, so a user's HTTPRoute under /auth would be served unauthenticated.
  log "admission: a route under /auth cannot be created from ${NS}"
  # The fixture is otherwise accepted; the path is the only thing under test.
  httproute() { # <name> <type> <path>
    cat <<EOF
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: $1
spec:
  parentRefs:
    - name: s5n
      namespace: s5n-gateway
  rules:
    - matches:
        - path:
            type: $2
            value: "$3"
      backendRefs:
        - name: sonarr
          port: 8989
EOF
  }
  # The binding lands a moment after the grant: a dry-run admitted meanwhile is retried.
  deny_route() { # <name> <type> <path> <message> <out>
    local name=$1 type=$2 path=$3 want=$4 out=$5
    : >"$out"
    for _ in $(seq 1 30); do
      if httproute "$name" "$type" "$path" |
        $K --as="$SA" -n "$NS" create --dry-run=server -f - >"$out" 2>&1; then
        sleep 1
        continue
      fi
      grep -q "$want" "$out"
      return
    done
    return 1
  }
  allow_route() { # <namespace> <name> <type> <path> <out>
    httproute "$2" "$3" "$4" |
      $K --as="$SA" -n "$1" create --dry-run=server -f - >"$5" 2>&1
  }
  auth_case() { # <label> <name> <type> <path> <message>
    if deny_route "$2" "$3" "$4" "$5" "$WORK/auth-$2.txt"; then
      echo "  $1: denied ($(sed -n 's/.*denied request: //p' "$WORK/auth-$2.txt" | head -1))"
    else
      echo "  $1: admitted, or refused for another reason"
      cat "$WORK/auth-$2.txt" || true
      fail=1
    fi
  }
  auth_case "PathPrefix /auth/x" e2e-auth-prefix PathPrefix /auth/x \
    "s5n: /auth is root's sign-in path; a seedbox route may not match it"
  auth_case "Exact /auth" e2e-auth-exact Exact /auth \
    "s5n: /auth is root's sign-in path; a seedbox route may not match it"
  auth_case "RegularExpression /a.th/.*" e2e-auth-regex RegularExpression "/a.th/.*" \
    "may not use a RegularExpression path"
  # The CRD allows %61, so this reaches the policy; if a future CRD refuses it, this says which layer.
  auth_case "PathPrefix /%61uth/x" e2e-auth-percent PathPrefix "/%61uth/x" \
    "may not use a percent-encoded path"
  if allow_route "$NS" e2e-auth-neighbour PathPrefix /authx "$WORK/auth-neighbour.txt"; then
    echo "  PathPrefix /authx: admitted"
  else
    echo "  PathPrefix /authx: refused"
    cat "$WORK/auth-neighbour.txt" || true
    fail=1
  fi
  # The policy is bound to one namespace: the same route in an unbound one is admitted.
  $K create namespace s5n-e2e-unbound --dry-run=client -o yaml | $K apply -f - >/dev/null
  $K apply -f - >/dev/null <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: box-user
  namespace: s5n-e2e-unbound
rules:
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["httproutes"]
    verbs: ["create"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: box-user
  namespace: s5n-e2e-unbound
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: box-user
subjects:
  - kind: ServiceAccount
    name: box-user
    namespace: ${NS}
EOF
  if allow_route s5n-e2e-unbound e2e-auth-unbound PathPrefix /auth/x "$WORK/auth-unbound.txt"; then
    echo "  PathPrefix /auth/x in an unbound namespace: admitted"
  else
    echo "  an unbound namespace refused /auth/x: the policy is not scoped"
    cat "$WORK/auth-unbound.txt" || true
    fail=1
  fi

  # ---- admission: a pod runs as the grant's uid and gid -----------------------
  # Pod Security restricted refuses uid 0 and says nothing about the rest, so the grant's
  # own pair is what holds a pod to this seedbox's user. Every fixture carries a blessed
  # image and a restricted security context, so the id in each case is the only reason
  # left to refuse it; the first two are the chart's own shape and must be admitted.
  log "admission: a pod may only run as its seedbox's own uid and gid in ${NS}"
  # idpod <name> <pod securityContext> <container securityContext>: "none" leaves that
  # level's securityContext out.
  idpod() {
    local name=$1 podctx=$2 containerctx=$3
    printf 'apiVersion: v1\nkind: Pod\nmetadata:\n  name: %s\nspec:\n  restartPolicy: Never\n' "$name"
    [ "$podctx" = none ] || printf '  securityContext:\n%s\n' "$podctx"
    printf '  containers:\n    - name: probe\n      image: %s\n      securityContext:\n' "$IMAGE"
    printf '        allowPrivilegeEscalation: false\n        capabilities: {drop: ["ALL"]}\n'
    [ "$containerctx" = none ] || printf '%s\n' "$containerctx"
  }
  # ctx <indent> <uid|none> <gid|none> [fsGroup|none] [supplementalGroups]: one
  # restricted-valid block at that indent.
  ctx() {
    local pad=$1 uid=$2 gid=$3 fs=${4:-none} sup=${5:-}
    [ "$uid" = none ] || printf '%srunAsUser: %s\n' "$pad" "$uid"
    [ "$gid" = none ] || printf '%srunAsGroup: %s\n' "$pad" "$gid"
    [ "$fs" = none ] || printf '%sfsGroup: %s\n' "$pad" "$fs"
    [ -z "$sup" ] || printf '%ssupplementalGroups: %s\n' "$pad" "$sup"
    printf '%srunAsNonRoot: true\n%sseccompProfile: {type: RuntimeDefault}\n' "$pad" "$pad"
  }
  granted_pod=$(ctx '    ' "$SEEDBOX_PUID" "$SEEDBOX_PGID" "$SEEDBOX_PGID")
  granted_container=$(ctx '        ' "$SEEDBOX_PUID" "$SEEDBOX_PGID")
  # A dry run creates nothing; the binding lands a moment after the grant, so a denial is
  # retried the way the routes above are.
  id_case() { # id_case <label> <name> <pod ctx> <container ctx> <allow|deny> <message>
    local label=$1 name=$2 podctx=$3 containerctx=$4 verdict=$5 want=$6
    local out="$WORK/ids-$name.txt"
    : >"$out"
    for _ in $(seq 1 30); do
      if idpod "$name" "$podctx" "$containerctx" |
        $K --as="$SA" -n "$NS" create --dry-run=server -f - >"$out" 2>&1; then
        if [ "$verdict" = allow ]; then echo "  ${label}: admitted"; return 0; fi
        sleep 1
        continue
      fi
      if [ "$verdict" = deny ] && grep -q "$want" "$out"; then
        echo "  ${label}: denied ($(sed -n 's/.*denied request: //p' "$out" | head -1))"
        return 0
      fi
      if [ "$verdict" = allow ]; then
        echo "  ${label}: refused"
      else
        echo "  ${label}: admitted, or refused for another reason"
      fi
      sed 's/^/    /' "$out" || true
      fail=1
      return 0
    done
    echo "  ${label}: no answer from the API server"
    fail=1
  }
  id_case "the chart's own shape" e2e-ids-granted "$granted_pod" none allow ""
  # A container's own id wins over the pod's, so this pair is the grant's.
  id_case "ids set per container" e2e-ids-container \
    "$(ctx '    ' 65534 65534)" "$granted_container" allow ""
  id_case "another uid" e2e-ids-uid "$(ctx '    ' 65534 "$SEEDBOX_PGID")" none deny \
    "a container may only run as its seedbox's own uid"
  id_case "no runAsUser at all" e2e-ids-nouid "$(ctx '    ' none "$SEEDBOX_PGID")" none deny \
    "a container may only run as its seedbox's own uid"
  id_case "a container that overrides the pod's uid" e2e-ids-cuid \
    "$granted_pod" "$(ctx '        ' 65534 "$SEEDBOX_PGID")" deny \
    "a container may only run as its seedbox's own uid"
  id_case "runAsGroup 0" e2e-ids-gid0 "$(ctx '    ' "$SEEDBOX_PUID" 0)" none deny \
    "a container may only run as its seedbox's own gid"
  id_case "fsGroup another gid" e2e-ids-fsgroup \
    "$(ctx '    ' "$SEEDBOX_PUID" "$SEEDBOX_PGID" 65534)" none deny \
    "fsGroup may only be its seedbox's own gid"
  id_case "supplementalGroups [0]" e2e-ids-sup \
    "$(ctx '    ' "$SEEDBOX_PUID" "$SEEDBOX_PGID" none '[0]')" none deny \
    "supplementalGroups may only name its seedbox's own gid"
  # `kubectl debug` writes `pods/ephemeralcontainers`, which a rule for pods does not
  # match: the pod here is admitted at the grant's ids, so only a debug container at
  # another uid can be refused.
  log "admission: a debug container may not run as another uid either"
  idpod e2e-ids-debug "$granted_pod" none |
    $K --as="$SA" -n "$NS" create -f - >/dev/null ||
    { echo "the grant's own pod was refused"; fail=1; }
  debug_patch='{"spec":{"ephemeralContainers":[{"name":"dbg","image":"'"$IMAGE"'","securityContext":{"runAsUser":65534,"runAsGroup":'"$SEEDBOX_PGID"',"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}'
  if $K --as="$SA" -n "$NS" patch pod e2e-ids-debug --subresource=ephemeralcontainers \
    --type=merge -p "$debug_patch" >"$WORK/ids-debug.txt" 2>&1; then
    echo "  a debug container at another uid: admitted"; fail=1
  else
    grep -q "a container may only run as its seedbox's own uid" "$WORK/ids-debug.txt" &&
      echo "  a debug container at another uid: denied" ||
      { echo "  a debug container at another uid: refused for another reason"; cat "$WORK/ids-debug.txt"; fail=1; }
  fi
  $K --as="$SA" -n "$NS" delete pod e2e-ids-debug --ignore-not-found >/dev/null 2>&1 || true

  # Zero writes includes the storage: the same resourceVersions after apply 2.
  storage_before=$(storage_state)
  ns_before=$($K get namespace "$NS" -o jsonpath='{.metadata.resourceVersion}')

  rev1=$(revision); secrets1=$(release_secrets)
  echo "release revision ${rev1} (${secrets1} release secrets)"
  [ "$rev1" = 1 ] || { echo "first apply is not revision 1"; fail=1; }

  # ---- bootstrap 2: nothing installed, nothing to install -------------------
  # The platform's idempotence contract: the probes find the CRDs and an Accepted
  # GatewayClass, the releases are at their pins, and box's objects are applies it
  # already owns. A second bootstrap may only verify -- no Helm revision, no changed
  # resourceVersion, both seedbox files byte-identical. MetalLB is box's own release at
  # its pin, which is itself the answer the question looks for.
  platform_state() {
    echo "releases=$(helm_revision envoy-gateway-system),$(helm_revision metallb-system),$(helm_revision "$NS")"
    echo "gatewayclass=$($K get gatewayclass eg -o json | platform_spec)"
    echo "gateway=$($K -n s5n-gateway get gateway s5n -o json | platform_spec)"
    echo "pool=$($K -n metallb-system get ipaddresspool s5n-pool -o json | platform_spec)"
    echo "l2=$($K -n metallb-system get l2advertisement s5n-l2 -o json | platform_spec)"
    echo "issuer-le=$($K get clusterissuer s5n-letsencrypt -o json | platform_spec)"
    echo "issuer-ss=$($K get clusterissuer s5n-selfsigned -o json | platform_spec)"
    for p in s5n-blessed-images s5n-granted-service s5n-granted-ids s5n-no-login-changes s5n-no-auth-routes; do
      echo "vap-${p}=$($K get validatingadmissionpolicy "$p" -o json | platform_spec)"
    done
    echo "s5n-system=$($K get namespace s5n-system -o json | platform_spec)"
  }
  platform_before=$(platform_state)
  grant_before2=$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)
  values_before2=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  unit_before2=$(unit_state)

  # The second bootstrap re-applies gateway.yaml under manager box with the Certificate
  # already Ready. Under the old design that re-opened the shared listener between the
  # two writes and served /sonarr/ in plaintext, so the app path is polled throughout:
  # every sample is the 301 to HTTPS.
  port80_window="$WORK/port80-window.log"
  : >"$port80_window"
  rm -f "$WORK/port80-stop"
  (
    while [ ! -e "$WORK/port80-stop" ]; do
      window_code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 3 \
        --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}/sonarr/" 2>/dev/null || true)
      printf '%s\n' "$window_code" >>"$port80_window"
      sleep 0.2
    done
  ) &
  port80_poll=$!

  log "box bootstrap: a second run must install nothing and change nothing"
  if bootstrap "$WORK/bootstrap2.txt"; then
    cat "$WORK/bootstrap2.txt"
  else
    cat "$WORK/bootstrap2.txt"; fail=1
  fi
  touch "$WORK/port80-stop"
  wait "$port80_poll" || true
  port80_samples=$(grep -c . "$port80_window" || true)
  port80_200=$(grep -cx 200 "$port80_window" || true)
  port80_redirect=$(grep -cx 301 "$port80_window" || true)
  port80_other=$(grep -vxE '301|000' "$port80_window" | grep -c . || true)
  echo "  port 80 during the second bootstrap: ${port80_samples} samples, ${port80_redirect} x 301, ${port80_200} x 200, ${port80_other} other"
  [ "$port80_samples" -gt 0 ] || { echo "the second bootstrap was too quick to sample port 80"; fail=1; }
  [ "$port80_redirect" -gt 0 ] || { echo "port 80 never redirected an app path during the second bootstrap"; fail=1; }
  if [ "$port80_200" != 0 ]; then
    echo "port 80 served the app in plaintext during the second bootstrap:"
    grep -n '^200$' "$port80_window" | head -5 || true
    fail=1
  fi
  if [ "$port80_other" != 0 ]; then
    echo "port 80 answered something other than the redirect during the second bootstrap:"
    grep -vxE '301|000' "$port80_window" | sort | uniq -c | head -5 || true
    fail=1
  fi
  grep -qE "^  = .*MetalLB ${METALLB_CHART_VERSION}" "$WORK/bootstrap2.txt" ||
    { echo "the second run did not verify MetalLB";
      grep -E "^  = " "$WORK/bootstrap2.txt" | head -2; fail=1; }
  # box's own MetalLB is the answer, so the second run does not ask or wait.
  if grep -q "getting an address" "$WORK/bootstrap2.txt"; then
    echo "the second run asked whether the Gateway needed MetalLB it already owns"; fail=1
  fi
  # Envoy Gateway is used, not managed, once its CRDs and an Accepted class are there.
  if grep -q "envoy-gateway" "$WORK/bootstrap2.txt"; then
    echo "the second run took the Envoy Gateway release back over"; fail=1
  fi
  # cert-manager is by then a working install its own probe uses, so it is left alone.
  if grep -qE '^\s+[+~] cert-manager ' "$WORK/bootstrap2.txt"; then
    echo "the second run took the cert-manager release back over"; fail=1
  fi
  if grep -qE "^\s+[+?] (Envoy Gateway|MetalLB) " "$WORK/bootstrap2.txt"; then
    echo "the second run planned an install on an installed platform"; fail=1
  fi
  grep -q "already says this" "$WORK/bootstrap2.txt" || { echo "the second configure did not say the grant was already right"; fail=1; }
  grep -q "nothing to change" "$WORK/bootstrap2.txt" || { echo "the second configure did not say nothing to change"; fail=1; }
  no_probe_service
  # The login must be as still as the platform: the same configuration, pod template
  # annotation and SecurityPolicy. A restarted pod would be a changed hash, so its uid is
  # the assertion; the session cookie from before is the user-visible half.
  authelia_uid_after=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.uid}' || true)
  echo "  login pod uid: ${authelia_uid} -> ${authelia_uid_after}"
  [ "$authelia_uid_after" = "$authelia_uid" ] ||
    { echo "the second bootstrap restarted the login (a changed configuration rolls the pod)"; fail=1; }
  session_after=$(curl -sS -o /dev/null -w '%{http_code}' -b "$JAR" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  echo "  the session from before the second bootstrap: ${session_after}"
  [ "$session_after" = 200 ] || { echo "the second bootstrap logged everyone out"; fail=1; }

  platform_after=$(platform_state)
  if [ "$platform_after" != "$platform_before" ]; then
    echo "the second bootstrap touched the platform"
    echo "  before: ${platform_before}"
    echo "  after:  ${platform_after}"
    fail=1
  else
    echo "platform untouched: ${platform_after}"
  fi
  # Each host's two listeners have their own manager, so neither apply removes the other's.
  https_after=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="https-box-example-test")].port}')
  http_host_after=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http-box-example-test")].port}')
  http_after=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.spec.listeners[?(@.name=="http")].allowedRoutes.namespaces.from}')
  [ "$https_after" = 443 ] ||
    { echo "the second bootstrap dropped the HTTPS listener (port ${https_after})"; fail=1; }
  [ "$http_host_after" = 80 ] ||
    { echo "the second bootstrap dropped the host's port-80 listener (port ${http_host_after})"; fail=1; }
  [ "$http_after" = All ] ||
    { echo "the second bootstrap narrowed the shared http listener (from ${http_after})"; fail=1; }

  # Which manager owns which listener, from the Gateway's managedFields: the generic
  # http listener is box's, each host's two have a manager each, and no field is owned
  # by two box managers, so no bootstrap can flip one under the other.
  $K -n s5n-gateway get gateway s5n -o json --show-managed-fields | python3 -c '
import json, sys
g = json.load(sys.stdin)
want = {
    "box": {"http"},
    "box-tls-box-example-test-http": {"http-box-example-test"},
    "box-tls-box-example-test-https": {"https-box-example-test"},
}
got = {}
for entry in g["metadata"].get("managedFields") or []:
    manager = entry.get("manager", "")
    listeners = (entry.get("fieldsV1") or {}).get("f:spec", {}).get("f:listeners", {})
    names = set()
    for key in listeners:
        if key.startswith("k:"):
            names.add(json.loads(key[2:])["name"])
    if names:
        got.setdefault(manager, set()).update(names)
print("  managedFields listeners:", {m: sorted(v) for m, v in sorted(got.items())})
for manager, names in want.items():
    if got.get(manager) != names:
        print("manager %s owns %s, want %s" % (manager, sorted(got.get(manager, [])), sorted(names)))
        sys.exit(1)
owner = {}
for manager, names in got.items():
    for name in names:
        if name in owner:
            print("listener %s is owned by both %s and %s" % (name, owner[name], manager))
            sys.exit(1)
        owner[name] = manager
' || { echo "the Gateway's listeners are not owned one-manager-each"; fail=1; }

  # After the re-apply the app path on port 80 is still the redirect and its Allow is
  # still there. A different host name with no certificate still reaches the generic
  # listener, where the login refuses the plain-HTTP target outright (400, before any
  # rule) -- so not even /ping answers: a host without a certificate stays closed on
  # port 80. The route written here is the one a second, certificate-less box would own.
  http_code=$(curl -sS -D "$WORK/http-headers2" -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:80:${gw_addr}" "http://${DOMAIN}/sonarr/" || true)
  echo "  HTTP ${DOMAIN}/sonarr/ after the second bootstrap: ${http_code}"
  [ "$http_code" = 301 ] || { echo "an app path on port 80 answered ${http_code} after the second bootstrap, want the 301"; fail=1; }
  grep -qi "^location: https://${DOMAIN}/sonarr/" "$WORK/http-headers2" ||
    { echo "the redirect after the second bootstrap does not point at HTTPS"; fail=1; }
  nl_after=$($K -n s5n-gateway get securitypolicy s5n-no-login-box-example-test -o jsonpath='{.spec.authorization.defaultAction}' 2>/dev/null || true)
  [ "$nl_after" = Allow ] || { echo "the second bootstrap removed the port-80 Allow"; fail=1; }
  $K apply -f - >/dev/null <<EOF
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: e2e-other-host
  namespace: ${NS}
spec:
  parentRefs:
    - name: s5n
      namespace: s5n-gateway
  hostnames:
    - other.example.test
  rules:
    - matches:
        - path:
            type: PathPrefix
            value: /sonarr
      backendRefs:
        - name: sonarr
          port: 8989
EOF
  other_code=""
  for i in $(seq 1 30); do
    other_code=$(curl -sS -o /dev/null -w '%{http_code}' \
      --resolve "other.example.test:80:${gw_addr}" "http://other.example.test/sonarr/ping" || true)
    [ "$other_code" = 400 ] && break
    sleep 1
  done
  echo "  HTTP other.example.test/sonarr/ping (no certificate): ${other_code}"
  [ "$other_code" = 400 ] ||
    { echo "a host with no certificate answered ${other_code} on plain HTTP: the login must refuse its route (400, an http target) rather than serve it"; fail=1; }
  $K -n "$NS" delete httproute e2e-other-host --ignore-not-found >/dev/null || fail=1
  [ "$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)" = "$grant_before2" ] ||
    { echo "the second bootstrap rewrote the grant"; fail=1; }
  [ "$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)" = "$values_before2" ] ||
    { echo "the second bootstrap rewrote the values file"; fail=1; }

  # Root's config and the timer are box's too: the file is root's from bootstrap's write
  # on, and units whose bytes are unchanged are not written again (a rewrite would
  # restart the timer for no reason).
  [ "$(sha256sum "$conf" | cut -d' ' -f1)" = "$conf_sha" ] ||
    { echo "the second bootstrap rewrote box.yaml"; fail=1; }
  unit_after=$(unit_state)
  if [ "$unit_after" != "$unit_before2" ]; then
    echo "the second bootstrap rewrote the timer's units"
    echo "  before: ${unit_before2}"
    echo "  after:  ${unit_after}"
    fail=1
  else
    echo "the timer's units are untouched: ${unit_after}"
  fi
  if grep -q "systemctl" "$WORK/bootstrap2.txt"; then
    echo "the second bootstrap ran systemctl: $(grep -m1 "systemctl" "$WORK/bootstrap2.txt")"; fail=1
  fi

  # ---- configure 2: the same answers ---------------------------------------------
  # Every question is prefilled from the files, so identical answers splice nothing and
  # both files come out byte for byte; its apply then has nothing to change.
  log "box configure: the same answers must splice nothing and apply nothing"
  grant_before=$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)
  values_before=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  if configure "$WORK/apply2.txt"; then
    cat "$WORK/apply2.txt"
  else
    cat "$WORK/apply2.txt"; fail=1
  fi
  grant_after=$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)
  values_after=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  echo "grant   ${grant_before} -> ${grant_after}"
  echo "values  ${values_before} -> ${values_after}"
  [ "$grant_before" = "$grant_after" ] || { echo "the second configure spliced into the grant"; fail=1; }
  [ "$values_before" = "$values_after" ] || { echo "the second configure spliced into the values file"; fail=1; }
  # The peer port is where the first run left it: a re-run keeps the grant's port.
  assert_torrent_port "after the second configure" "$TORRENT_PORT"
  grep -q "already says this" "$WORK/apply2.txt" || { echo "configure did not say the grant was already right"; fail=1; }
  grep -q "nothing to change" "$WORK/apply2.txt" || { echo "box did not say nothing to change"; fail=1; }
  rev2=$(revision); secrets2=$(release_secrets)
  echo "release revision ${rev2} (${secrets2} release secrets)"
  # Zero writes: no Helm revision, no release secret and no duplicated app state.
  [ "$rev2" = "$rev1" ] || { echo "the unchanged apply created revision ${rev2}"; fail=1; }
  [ "$secrets2" = "$secrets1" ] || { echo "the unchanged apply wrote a release secret"; fail=1; }
  storage_after=$(storage_state)
  if [ "$storage_after" != "$storage_before" ]; then
    echo "the unchanged apply touched storage"
    echo "  before: ${storage_before}"
    echo "  after:  ${storage_after}"
    fail=1
  else
    echo "storage untouched: ${storage_after}"
  fi
  ns_after=$($K get namespace "$NS" -o jsonpath='{.metadata.resourceVersion}')
  if [ "$ns_after" != "$ns_before" ]; then
    echo "the unchanged apply touched the namespace"
    echo "  before: ${ns_before}"
    echo "  after:  ${ns_after}"
    fail=1
  else
    echo "namespace untouched: ${ns_after}"
  fi

  # ---- the timer's wake: due, then not due, then off -------------------------
  # A wake follows update.json's last check: the first on a box that never checked is
  # due, and on the newest release it is a registry listing and nothing else; the second
  # wake, seconds later, is not due at all.
  update_state="$WORK/update.json"
  revision_before_wake=$(revision)
  last_before=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("lastCheck") or "")' "$update_state" 2>/dev/null || true)
  echo "  last check before the wake: '${last_before}'"
  log "box update --timer: a due wake on a box that is already current"
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-wake.txt" 2>&1; then
    cat "$WORK/update-wake.txt"
  else
    cat "$WORK/update-wake.txt"; fail=1
  fi
  grep -qF "s5n ${CHART_VERSION} is current" "$WORK/update-wake.txt" ||
    { echo "the due wake did not check the registry and find the box current:"; grep -i "current\|chart" "$WORK/update-wake.txt" | head -5; fail=1; }
  revision_after_wake=$(revision)
  [ "$revision_after_wake" = "$revision_before_wake" ] ||
    { echo "the due wake moved the release to revision ${revision_after_wake} (was ${revision_before_wake})"; fail=1; }
  last_after=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("lastCheck") or "")' "$update_state") || true
  echo "  last check after the due wake: '${last_after}'"
  [ -n "$last_after" ] ||
    { echo "the due wake did not record when it checked: the next wake would be due again"; fail=1; }

  log "box update --timer: the next wake is not due, so it asks the registry nothing"
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-wake2.txt" 2>&1; then
    cat "$WORK/update-wake2.txt"
  else
    cat "$WORK/update-wake2.txt"; fail=1
  fi
  if grep -q "^chart: " "$WORK/update-wake2.txt"; then
    echo "a wake that is not due loaded a chart: it contacted the registry:"; grep "^chart: " "$WORK/update-wake2.txt" | head -3; fail=1
  fi
  last_notdue=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("lastCheck") or "")' "$update_state") || true
  [ "$last_notdue" = "$last_after" ] ||
    { echo "a wake that is not due moved lastCheck from ${last_after} to ${last_notdue}"; fail=1; }
  revision_after_wake2=$(revision)
  [ "$revision_after_wake2" = "$revision_before_wake" ] ||
    { echo "a wake that is not due moved the release to revision ${revision_after_wake2}"; fail=1; }

  # box status is the screen the four facts are read from: a header naming box's own
  # version, the box and the release, then one summary line with the guard, the
  # update, the next check and anything held.
  log "box status: the header and the summary, from the files box already wrote"
  status_out=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --unit-dir "$units" 2>&1) || true
  echo "  ${status_out}"
  status_first=$(printf '%s\n' "$status_out" | sed -n 1p)
  status_summary=$(printf '%s\n' "$status_out" | sed -n 2p)
  case "$status_first" in
    "box ${CHART_VERSION} · "*) ;;
    *) echo "box status does not open with box's version, want 'box ${CHART_VERSION} · ': ${status_first}"; fail=1 ;;
  esac
  case "$status_first" in
    *"· s5n ${CHART_VERSION}") ;;
    *) echo "box status does not end its first line with the release it is on, want '· s5n ${CHART_VERSION}': ${status_first}"; fail=1 ;;
  esac
  case "$status_summary" in
    *"next check "*) ;;
    *) echo "box status does not say when box checks next: ${status_summary}"; fail=1 ;;
  esac
  case "$status_summary" in
    *"last update none"*) ;;
    *) echo "box status names a last update on a box that has never stepped: ${status_summary}"; fail=1 ;;
  esac
  case "$status_summary" in
    *"guard on ("*) echo "box status still prints the guard's networks: ${status_summary}"; fail=1 ;;
  esac
  # Every app is a row, ready ones included: the fresh box's qBittorrent is up, on
  # the image it runs in its own column.
  printf '%s\n' "$status_out" | grep -qE '^· qbittorrent +[^ ]+ +ready ' ||
    { echo "the apps block does not list qbittorrent on its image and ready:"; printf '%s\n' "$status_out" | grep -iE 'qbittorrent' | head -3; fail=1; }
  # No timer file where status looks is "timer not installed", before any clock time.
  status_none=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --unit-dir "$WORK/no-units" 2>&1) || true
  echo "  ${status_none}"
  case "$status_none" in
    *"timer not installed"*) ;;
    *) echo "box status did not say the timer is not installed where no unit is"; fail=1 ;;
  esac

  # box logs reads an installed app's own log and refuses one this box does not have.
  log "box logs: an app's newest lines, and an unknown app"
  logs_code=0
  logs_out=$("$WORK/box" logs qbittorrent --lines 5 --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || logs_code=$?
  logs_lines=$(printf '%s\n' "$logs_out" | grep -c . || true)
  echo "  box logs qbittorrent exits ${logs_code}, ${logs_lines} line(s)"
  [ "$logs_code" = 0 ] || { echo "box logs qbittorrent failed:"; printf '%s\n' "$logs_out"; fail=1; }
  [ "$logs_lines" -ge 1 ] && [ "$logs_lines" -le 5 ] ||
    { echo "box logs qbittorrent printed ${logs_lines} lines, want 1 to 5"; fail=1; }
  logs_unknown_code=0
  logs_unknown=$("$WORK/box" logs e2e-not-an-app --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || logs_unknown_code=$?
  echo "  box logs on an unknown app exits ${logs_unknown_code}"
  [ "$logs_unknown_code" = 1 ] ||
    { echo "box logs on an unknown app exited ${logs_unknown_code}, want 1"; fail=1; }
  case "$logs_unknown" in
    *qbittorrent*) ;;
    *) echo "box logs on an unknown app does not name an installed app: ${logs_unknown}"; fail=1 ;;
  esac

  # `update.timer: off` in root's file: the wake obeys it, and update.json's bytes are the proof.
  log "update.timer: off: the wake says so, exits 0, and writes nothing"
  sed -i 's/^  timer: on  /  timer: off /' "$conf"
  grep -q "^  timer: off " "$conf" || { echo "could not turn the timer off in ${conf}"; fail=1; }
  state_before_off=$(sha256sum "$update_state" | cut -d' ' -f1)
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-off.txt" 2>&1; then
    cat "$WORK/update-off.txt"
  else
    cat "$WORK/update-off.txt"; echo "a wake with the timer off exited non-zero"; fail=1
  fi
  grep -qxF "· updates        off       ${conf} says update.timer: off" "$WORK/update-off.txt" ||
    { echo "the switched-off wake did not say the one line naming the file:"; cat "$WORK/update-off.txt"; fail=1; }
  [ "$(sha256sum "$update_state" | cut -d' ' -f1)" = "$state_before_off" ] ||
    { echo "a wake with the timer off wrote update.json"; fail=1; }
  if grep -q "^chart: " "$WORK/update-off.txt"; then
    echo "a wake with the timer off contacted the registry"; fail=1
  fi
  status_off=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --unit-dir "$units" 2>&1) || true
  echo "  ${status_off}"
  case "$(printf '%s\n' "$status_off" | sed -n 2p)" in
    *"   timer off") ;;
    *) echo "box status does not end its summary with 'timer off' while the file says off"; fail=1 ;;
  esac
  # Put the switch back: root's file is bootstrap's to leave alone.
  sed -i 's/^  timer: off /  timer: on  /' "$conf"
  grep -q "^  timer: on  " "$conf" || { echo "could not put the timer back on in ${conf}"; fail=1; }

  # ---- apply 3: one key edited -----------------------------------------------
  log "box apply: one edited value is diffed and applied"
  # A resources limit, not a claim size: kind's local-path class cannot resize a PVC, so
  # a size edit would fail inside the release. A limit is mutable and lands in the
  # workload spec, so this proves a real rollout too.
  # configure wrote every app's switch, so the file has sonarr's block already: the
  # limit goes under that key, never a second apps: section.
  python3 - "$WORK/values.yaml" <<'PY' || { echo "could not edit the values file"; fail=1; }
import re, sys
path = sys.argv[1]
text = open(path).read()
block = "    resources:\n      limits:\n        memory: 1Gi\n"
updated, count = re.subn(r"(?m)^  sonarr:\n", lambda m: m.group(0) + block, text)
if count != 1:
    sys.exit("the values file has %d sonarr blocks, want the one configure wrote" % count)
open(path, "w").write(updated)
PY
  if apply "$WORK/apply3.txt"; then
    cat "$WORK/apply3.txt"
  else
    cat "$WORK/apply3.txt"; fail=1
  fi
  grep -qF '+ apps.sonarr.resources.limits.memory: "1Gi"' "$WORK/apply3.txt" ||
    { echo "the diff did not name the edited key"; fail=1; }
  # The record carried the proof the first apply made.
  assert_no_netpol_proof "$WORK/apply3.txt"
  changes=$(grep -cE '^[+~] ' "$WORK/apply3.txt" || true)
  echo "changed keys printed: ${changes}"
  [ "$changes" = 1 ] || { echo "expected exactly one changed key, got ${changes}"; fail=1; }
  rev3=$(revision)
  echo "release revision ${rev3}"
  [ "$rev3" = "$((rev1 + 1))" ] || { echo "the edited apply did not create one new revision"; fail=1; }
  $HELM get values s5n -n "$NS" -o json |
    python3 -c 'import json,sys; d=json.load(sys.stdin); v=d["apps"]["sonarr"]["resources"]["limits"]["memory"]; print("release sonarr memory limit =", v); sys.exit(0 if v=="1Gi" else 1)' ||
    { echo "the release does not hold the edited value"; fail=1; }
  # The container spec carrying the new limit is the proof it reached the workload.
  $K -n "$NS" get statefulset sonarr -o jsonpath='{.spec.template.spec.containers[0].resources.limits.memory}' |
    grep -qx '1Gi' || { echo "sonarr's pod spec does not carry the new limit"; fail=1; }

  # The other file must be untouched: the grant is root's and nothing changed.
  [ "$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)" = "$grant_before" ] ||
    { echo "box rewrote the grant"; fail=1; }

  # ---- a host that has none of the three objects it needs ---------------------
  # The release renders a route on seerr.<domain> while nothing answers there, so the app
  # is unreachable and nothing says so (docs/box.md, "No run leaves an app host without
  # its listener"). The box is put in the state an install without Seerr leaves: the app
  # off, and the Certificate, both listeners and the login's access_control rule gone.
  # apply must write the rule too: a host with a listener and a Certificate but no rule
  # answers the login's default deny, a 403 nobody gets past.
  log "turning Seerr off, then removing everything root had written for its host"
  if "$WORK/box" remove seerr --yes --paths-in-node \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-off.txt" 2>&1; then
    cat "$WORK/apply-off.txt"
  else
    cat "$WORK/apply-off.txt"; fail=1
  fi
  seerr_label=${SEERR_HOST//./-}
  seerr_cert=s5n-tls-${seerr_label}
  $K -n s5n-gateway delete certificate "$seerr_cert" --ignore-not-found >/dev/null || fail=1
  # Both listeners, by index from the back so the earlier ones keep theirs.
  listener_patch=$(python3 - "$($K -n s5n-gateway get gateway s5n -o json)" "$seerr_label" <<'PY'
import json, sys
gateway = json.loads(sys.argv[1])
label = sys.argv[2]
gone = {"https-" + label, "http-" + label}
print(json.dumps([{"op": "remove", "path": "/spec/listeners/%d" % i}
                  for i, l in reversed(list(enumerate(gateway["spec"]["listeners"])))
                  if l["name"] in gone]))
PY
) || { echo "could not read the Gateway's listeners"; fail=1; }
  $K -n s5n-gateway patch gateway s5n --type=json -p "$listener_patch" >/dev/null ||
    { echo "could not remove ${SEERR_HOST}'s listeners"; fail=1; }
  if $K -n s5n-gateway get certificate "$seerr_cert" >/dev/null 2>&1; then
    echo "the Certificate ${seerr_cert} is still there"
    fail=1
  fi
  for gone in "https-${seerr_label}" "http-${seerr_label}"; do
    still=$($K -n s5n-gateway get gateway s5n \
      -o jsonpath="{.spec.listeners[?(@.name==\"${gone}\")].protocol}" 2>/dev/null || true)
    [ -z "$still" ] || { echo "the listener ${gone} is still on the Gateway"; fail=1; }
  done

  # The login's rule went with the app: root's apply renders the whole configuration
  # each run, so turning Seerr off removed its access_control rule -- which is what a box
  # installed without Seerr looks like, and box got it there, not this script.
  log "the apply that turned Seerr off also removed the login's rule for ${SEERR_HOST}"
  $K -n s5n-system rollout status deploy/authelia --timeout=180s >/dev/null ||
    { echo "the login did not come back on the rule-less configuration"; fail=1; }
  authelia_uid_before=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.uid}' || true)
  still_ruled=$($K -n s5n-system get cm s5n-authelia -o jsonpath='{.data.configuration\.yml}' | grep -cF "'${SEERR_HOST}'" || true)
  echo "  rules for ${SEERR_HOST} in the login's configuration: ${still_ruled}"
  [ "$still_ruled" = 0 ] || { echo "the login still has a rule for ${SEERR_HOST}"; fail=1; }

  # Turning the app back on is the user's, in their values.
  log "box install: an app host with none of its objects gets all three before the release moves"
  if "$WORK/box" install seerr --yes --paths-in-node \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-seerr.txt" 2>&1; then
    cat "$WORK/apply-seerr.txt"
  else
    cat "$WORK/apply-seerr.txt"; fail=1
  fi
  grep -qF "Certificate, listener and login rule for ${SEERR_HOST}" "$WORK/apply-seerr.txt" ||
    { echo "apply did not show the login rule it would write for ${SEERR_HOST}"; fail=1; }
  grep -qE "^  ✓ ${SEERR_HOST} +https \\(Let's Encrypt\\)" "$WORK/apply-seerr.txt" ||
    { echo "apply did not serve ${SEERR_HOST} from Let's Encrypt"; fail=1; }
  # The rule write is one row; the name itself is the run log's.
  grep -qE "^✓ login rules +written +1 host$" "$WORK/apply-seerr.txt" ||
    { echo "apply did not write the login's rule for ${SEERR_HOST}:";
      grep -E "login rules" "$WORK/apply-seerr.txt" | head -3; fail=1; }
  # The order is the promise: the host is served before the route that renders it moves.
  seerr_cert_line=$(grep -nE "^  ✓ ${SEERR_HOST} +https" "$WORK/apply-seerr.txt" | head -1 | cut -d: -f1 || true)
  seerr_rule_line=$(grep -nE "^✓ login rules +written" "$WORK/apply-seerr.txt" | head -1 | cut -d: -f1 || true)
  seerr_helm_line=$(grep -nE "^✓ s5n " "$WORK/apply-seerr.txt" | head -1 | cut -d: -f1 || true)
  echo "  login rule at line ${seerr_rule_line}, certificate at line ${seerr_cert_line}, release at line ${seerr_helm_line}"
  if [ -z "$seerr_rule_line" ] || [ -z "$seerr_cert_line" ] || [ -z "$seerr_helm_line" ] ||
     [ "$seerr_rule_line" -ge "$seerr_helm_line" ] || [ "$seerr_cert_line" -ge "$seerr_helm_line" ]; then
    echo "the per-host step did not run before the release moved"
    fail=1
  fi
  seerr_port=$($K -n s5n-gateway get gateway s5n \
    -o jsonpath="{.spec.listeners[?(@.name==\"https-${seerr_label}\")].port}" 2>/dev/null || true)
  echo "  the listener https-${seerr_label} is on port ${seerr_port}"
  [ "$seerr_port" = 443 ] || { echo "apply did not add the HTTPS listener for ${SEERR_HOST}"; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/${seerr_cert}" --timeout=180s ||
    { echo "the Certificate ${seerr_cert} never became Ready"; fail=1; }
  # The rule is in the file the login starts with, and the pod that is answering
  # is the one that read it: a pod left on the old hash would answer with the old
  # rules however right the ConfigMap looked.
  ruled_after=$($K -n s5n-system get cm s5n-authelia -o jsonpath='{.data.configuration\.yml}' | grep -cF -- "- domain: ['${SEERR_HOST}']" || true)
  echo "  rules for ${SEERR_HOST} in the login's configuration: ${ruled_after}"
  [ "$ruled_after" = 1 ] || { echo "the login has ${ruled_after} rules for ${SEERR_HOST}, want one"; fail=1; }
  config_hash=$($K -n s5n-system get cm s5n-authelia -o jsonpath='{.data.configuration\.yml}' | sha256sum | cut -d' ' -f1)
  pod_hash=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.template.metadata.annotations.s5n\.io/config-hash}' || true)
  echo "  configuration hash ${config_hash}, the login's pod template has ${pod_hash}"
  [ "$pod_hash" = "$config_hash" ] || { echo "the login's pod template hash is not its configuration's: the rule is written but not read"; fail=1; }
  authelia_uid_after=$($K -n s5n-system get pod -l app.kubernetes.io/name=authelia -o jsonpath='{.items[0].metadata.uid}' || true)
  [ -n "$authelia_uid_after" ] && [ "$authelia_uid_after" != "$authelia_uid_before" ] ||
    { echo "the login's pod did not restart onto its new configuration"; fail=1; }
  # And the app answers through Envoy by Host: the route the release rendered is
  # now attached to a listener that serves the name, behind a login that admits
  # it. Before the rule this was a 403 from the login, which is the whole bug.
  seerr_code=$(curl -sS -L -o "$WORK/seerr-again.html" -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/ after the apply: ${seerr_code}"
  [ "$seerr_code" = 200 ] || { echo "the app host did not answer after apply served it: ${seerr_code}"; fail=1; }
  grep -qi '<!doctype html' "$WORK/seerr-again.html" || { echo "the app host served no HTML after apply"; fail=1; }

  # ---- qui and autobrr: one account, and what the Job did with it -----------
  # Both apps keep their own user table and mint an API key only for a session,
  # so the chart generates a password in the release Secret and each app's configure
  # container writes it into the app on every start. The receipt says the Job
  # signed in; these assertions ask the apps. Reading them needs the Secret's
  # The Secret's password is also the proof that the local account and the edge's OIDC
  # provider coexist: the person signs in through the provider, the Job through the account.
  log "qui and autobrr: the account the chart owns, read back through both APIs"
  read -r QUI_URL QUI_BASE QUI_USER AUTOBRR_URL AUTOBRR_BASE AUTOBRR_USER QBIT_URL <<<"$(
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' |
      python3 -c 'import json, sys
cfg = json.load(sys.stdin)
print(cfg["qui"]["url"], cfg["qui"]["urlBase"], cfg["qui"]["username"],
      cfg["autobrr"]["url"], cfg["autobrr"]["urlBase"], cfg["autobrr"]["username"],
      cfg["qbittorrent"]["url"])' 2>/dev/null || true)"
  [ -n "$QUI_USER" ] && [ -n "$AUTOBRR_USER" ] ||
    { echo "the wiring config names no qui/autobrr account: the render did not reach the Job"; fail=1; }
  QUI_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qui-password}' 2>/dev/null | base64 -d || true)
  AUTOBRR_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.autobrr-password}' 2>/dev/null | base64 -d || true)
  QBIT_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)
  [ ${#QUI_PASSWORD} -ge 8 ] && [ -n "$AUTOBRR_PASSWORD" ] ||
    { echo "the release Secret carries no account passwords"; fail=1; }
  echo "  account ${QUI_USER} (${#QUI_PASSWORD} char password), qui ${QUI_URL}${QUI_BASE}, autobrr ${AUTOBRR_URL}${AUTOBRR_BASE}"

  # owned_ids: the ids are the whole identity, so a duplicate shows up here.
  owned_ids() {
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.owned\.json}' |
      python3 -c 'import json, sys
rec = json.load(sys.stdin)
print("qui=%s" % rec["qui"]["instance"],
      " ".join("%s=%s" % (k, v) for k, v in sorted(rec["autobrr"]["clients"].items())),
      "pbh=%s" % (rec.get("pbh") or {}).get("downloader", ""))' 2>/dev/null || true
  }
  ids_before=$(owned_ids)
  echo "  owned.json: ${ids_before:-none}"
  case "$ids_before" in
    qui=0* | "" | *"=0"*) echo "owned.json records no qui instance or autobrr client: ${ids_before}"; fail=1 ;;
  esac
  case "$ids_before" in
    *"pbh=qbittorrent"*) ;;
    *) echo "owned.json records no PeerBanHelper downloader: ${ids_before}"; fail=1 ;;
  esac

  # A second run must change nothing and keep the ids -- which is also the proof that
  # neither app grew a duplicate row (qui has no uniqueness on name or host, autobrr none
  # on name).
  rerun_wiring "$WORK/rerun-quiet.txt" || fail=1
  created=$(status_field 'd["writes"]["created"]' 2>/dev/null || echo missing)
  updated=$(status_field 'd["writes"]["updated"]' 2>/dev/null || echo missing)
  ids_after=$(owned_ids)
  echo "  second run: ${created} created, ${updated} updated; ids ${ids_before} -> ${ids_after}"
  [ "$created" = 0 ] && [ "$updated" = 0 ] || { echo "an unchanged release wrote ${created} created / ${updated} updated"; fail=1; }
  [ "$ids_before" = "$ids_after" ] || { echo "the second run recorded different ids"; fail=1; }

  # ---- Seerr's row: the address it names, and the box with no to-do -----------
  # Seerr's bundle loads its assets from the site root, so the chart serves it at
  # seerr.<domain> with a listener of its own, and the row asking a human to sign in has
  # to name that address. The row is a to-do only for a Seerr with no admin: a migrated
  # one carries its admin and prints nothing.
  log "Seerr's row: the address it names, and the box whose Seerr already has an admin"
  seerr_row=$(status_field "[s['result'] for s in d['steps'] if s['name']=='seerr/plex'][0]" 2>/dev/null || true)
  seerr_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='seerr/plex'][0]" 2>/dev/null || true)
  echo "  receipt: seerr/plex ${seerr_row:-missing} (${seerr_detail:-no detail})"
  [ "$seerr_row" = pending ] ||
    { echo "the receipt's seerr/plex is ${seerr_row:-missing}, want pending: nothing has signed in to this Seerr"; fail=1; }
  [ "$seerr_detail" = "Seerr has no admin account yet: sign in once at ${SEERR_HOST} with Plex to let the wiring Job take over" ] ||
    { echo "the receipt's seerr/plex says ${seerr_detail:-nothing}, want the row that names ${SEERR_HOST}"; fail=1; }
  # Seerr's settings.json is the only record of an admin, so the flag is written and the app restarted.
  docker exec -i "${CLUSTER}-control-plane" cat "$CONFIG_PATH/seerr/settings.json" >"$WORK/seerr-settings.json" 2>/dev/null ||
    { echo "the release's Seerr wrote no settings.json"; fail=1; }
  python3 - "$WORK/seerr-settings.json" <<'PY' || fail=1
import json, sys
path = sys.argv[1]
settings = json.load(open(path, encoding="utf-8"))
settings.setdefault("public", {})["initialized"] = True
with open(path, "w", encoding="utf-8") as f:
    json.dump(settings, f, indent=2)
print("  seerr: its settings.json now says initialized, as a migrated Seerr's does")
PY
  docker exec -i "${CLUSTER}-control-plane" bash -c "
    cat >'$CONFIG_PATH/seerr/settings.json'
    chown 1000:1000 '$CONFIG_PATH/seerr/settings.json'" <"$WORK/seerr-settings.json" ||
    { echo "could not put the migrated Seerr settings in place"; fail=1; }
  $K -n "$NS" rollout restart statefulset/seerr >/dev/null
  $K -n "$NS" rollout status statefulset/seerr --timeout=300s >/dev/null ||
    { echo "Seerr did not come back on the migrated settings"; fail=1; }
  rerun_wiring "$WORK/rerun-seerr.txt" || fail=1
  seerr_after=$(status_field "[s['result'] for s in d['steps'] if s['name']=='seerr/plex'][0]" 2>/dev/null || true)
  after_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='seerr/ready'][0]" 2>/dev/null || true)
  echo "  after the migrated settings: seerr/ready ${after_detail:-missing}, seerr/plex ${seerr_after:-absent}"
  [ -z "$seerr_after" ] ||
    { echo "the receipt still prints a seerr/plex row (${seerr_after}) for a Seerr that has its admin"; fail=1; }
  [ -n "$after_detail" ] ||
    { echo "the second run did not reach Seerr at all: the row went because the app was skipped, not because it has an admin"; fail=1; }
  created=$(status_field 'd["writes"]["created"]' 2>/dev/null || echo missing)
  updated=$(status_field 'd["writes"]["updated"]' 2>/dev/null || echo missing)
  echo "  that run: ${created} created, ${updated} updated"
  [ "$created" = 0 ] && [ "$updated" = 0 ] ||
    { echo "a Seerr that only reports its admin made the Job write ${created} created / ${updated} updated"; fail=1; }

  # ---- what qui holds, through its API ---------------------------------------
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  echo "  qui: POST ${QUI_BASE}/api/auth/login with the Secret's password: ${QUI_LOGIN_CODE}"
  [ "$QUI_LOGIN_CODE" = 200 ] || { echo "qui refused the account the chart owns: ${QUI_LOGIN_BODY}"; fail=1; }
  curl -sS -H "Cookie: ${QUI_COOKIE}" "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/" >"$WORK/qui-instances.json" 2>/dev/null || true
  qui_id=$(python3 -c 'import json, sys
try:
    rows = json.load(open(sys.argv[1]))
except Exception:
    rows = []
print(rows[0]["id"] if len(rows) == 1 else "")' "$WORK/qui-instances.json" 2>/dev/null || true)
  qui_test=$(curl -sS -X POST -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' \
    "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/${qui_id}/test" 2>/dev/null || true)
  port_forward_stop
  echo "  qui instance ${qui_id:-none}, test: ${qui_test:-no answer}"
  python3 - "$WORK/qui-instances.json" "$QBIT_URL" "$qui_test" <<'PY' || fail=1
import json, sys
rows = json.load(open(sys.argv[1], encoding="utf-8"))
want_host, test_body = sys.argv[2], sys.argv[3]
if len(rows) != 1:
    print("  qui holds %d instances, want exactly 1" % len(rows))
    sys.exit(1)
row = rows[0]
print("  qui instance: %s -> %s (local filesystem access %s)" %
      (row.get("name"), row.get("host"), row.get("hasLocalFilesystemAccess")))
ok = True
if row.get("host") != want_host:
    print("  the instance points at %r, want qBittorrent's %r" % (row.get("host"), want_host))
    ok = False
if not row.get("hasLocalFilesystemAccess"):
    print("  the instance has no local filesystem access: /data is the same mount in both apps")
    ok = False
# qBittorrent skips its login for the release's addresses, so the instance carries no credential.
if row.get("username") or row.get("password"):
    print("  the instance holds a qBittorrent credential (%r/%r): none should"
          % (row.get("username"), row.get("password")))
    ok = False
try:
    tested = json.loads(test_body)
except Exception:
    tested = {}
if not tested.get("connected"):
    print("  qui's own test does not report a connection: %r" % (test_body,))
    ok = False
sys.exit(0 if ok else 1)
PY

  # ---- qui's Arr instances ---------------------------------------------------
  # qui resolves a title to an ID through a registered Sonarr or Radarr, so the Job
  # writes one row per Arr instance: its address with the URL base, its key, enabled.
  # qui's test is an Arr API call from its pod, so it also proves the catalog's `calls`
  # and the callee's ingress agree.
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  curl -sS -H "Cookie: ${QUI_COOKIE}" "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/arr/instances" >"$WORK/qui-arr-instances.json" 2>/dev/null || true
  QUI_ARR_PORTS=()
  for instance in $($K -n "$NS" get statefulset -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' 2>/dev/null |
      grep -E '^(sonarr|radarr)(-4k)?$' | sort || true); do
    QUI_ARR_PORTS+=("${instance}=$(release_port "$instance")")
  done
  [ "${#QUI_ARR_PORTS[@]}" -gt 0 ] || { echo "the release runs no Sonarr or Radarr to register in qui"; fail=1; }
  echo "  qui: Arr rows for ${QUI_ARR_PORTS[*]}"
  python3 - "$WORK/qui-arr-instances.json" "http://127.0.0.1:${PF_PORT}${QUI_BASE}" "$QUI_COOKIE" \
    "${QUI_ARR_PORTS[@]}" <<'PY' || fail=1
import json, sys, urllib.error, urllib.request

path, base, cookie, *specs = sys.argv[1:]
ports = dict(spec.split("=", 1) for spec in specs)
rows = json.load(open(path, encoding="utf-8"))
problems = []
if len(rows) != len(ports):
    problems.append("qui holds %d Arr instances for %d Arrs on the box: %s"
                    % (len(rows), len(ports), [r.get("base_url") for r in rows]))
for instance, port in sorted(ports.items()):
    want = "http://%s:%s/%s" % (instance, port, instance)
    match = [r for r in rows if r.get("base_url") == want]
    if not match:
        problems.append("%s: no row at %s" % (instance, want))
        continue
    row = match[0]
    if row.get("name") != instance:
        problems.append("%s: the row is named %r" % (instance, row.get("name")))
    if not row.get("enabled"):
        problems.append("%s: the row is disabled, so qui never looks anything up with it" % instance)
    request = urllib.request.Request(
        "%s/api/arr/instances/%d/test" % (base, row["id"]),
        data=b"", method="POST",
        headers={"Cookie": cookie, "X-Requested-With": "XMLHttpRequest"})
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            tested = json.loads(response.read() or b"{}")
    except urllib.error.HTTPError as err:
        problems.append("%s: qui's test answered %d: %s" % (instance, err.code, err.read()[:200]))
        continue
    print("  qui Arr %s -> %s (id %s), test: %s" % (instance, want, row["id"], tested))
    if not tested.get("success"):
        problems.append("%s: qui cannot reach it: %s" % (instance, tested.get("error")))
if problems:
    print("\n".join("  " + problem for problem in problems))
    sys.exit(1)
PY
  port_forward_stop

  # ---- what autobrr holds, through its API -----------------------------------
  port_forward autobrr-0 7474 || fail=1
  autobrr_session "$AUTOBRR_BASE" "$WORK/autobrr-live.jar"
  echo "  autobrr: POST ${AUTOBRR_BASE}/api/auth/login with the Secret's password: ${AUTOBRR_LOGIN_CODE}"
  [ "$AUTOBRR_LOGIN_CODE" = 204 ] || { echo "autobrr refused the account the chart owns (${AUTOBRR_LOGIN_CODE})"; fail=1; }
  curl -sS -b "$WORK/autobrr-live.jar" "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/downloaders" >"$WORK/autobrr-downloaders.json" 2>/dev/null || true
  autobrr_test=$(curl -sS -o /dev/null -w '%{http_code}' -b "$WORK/autobrr-live.jar" \
    -X POST "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/downloaders/test" \
    -H 'Content-Type: application/json' \
    --data "{\"name\":\"qBittorrent\",\"type\":\"QBITTORRENT\",\"enabled\":true,\"host\":\"${QBIT_URL}\",\"username\":\"\",\"password\":\"\",\"settings\":{\"rules\":{\"enabled\":false}}}" 2>/dev/null || true)
  port_forward_stop
  echo "  autobrr's qBittorrent client test: ${autobrr_test}"
  [ "$autobrr_test" = 204 ] || { echo "autobrr could not reach qBittorrent with the client the Job registers (${autobrr_test})"; fail=1; }
  python3 - "$WORK/autobrr-downloaders.json" "$QBIT_URL" \
    "$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}')" <<'PY' || fail=1
import json, sys
rows = json.load(open(sys.argv[1], encoding="utf-8"))
qbit_url = sys.argv[2]
# Every enabled Arr instance is one client, its host the address the Arr answers on.
cfg = json.loads(sys.argv[3])
want = {i["name"]: i["url"].rstrip("/") + i["urlBase"] for i in cfg["instances"]}
by_name = {}
for row in rows:
    by_name.setdefault(row.get("name"), []).append(row)
print("  autobrr holds: %s" % ", ".join("%s(%s)" % (r["name"], r["type"]) for r in rows))
ok = True
qbit = [r for r in rows if r.get("type") == "QBITTORRENT"]
if len(qbit) != 1:
    print("  autobrr holds %d qBittorrent clients, want 1" % len(qbit))
    ok = False
elif qbit[0].get("host") != qbit_url:
    print("  the qBittorrent client dials %r, want %r" % (qbit[0].get("host"), qbit_url))
    ok = False
if qbit and qbit[0].get("username"):
    print("  the qBittorrent client holds username %r: qBittorrent needs none" % qbit[0].get("username"))
    ok = False
if len(rows) != len(want) + 1:
    print("  autobrr holds %d clients, want %d (qBittorrent + one per Arr)" % (len(rows), len(want) + 1))
    ok = False
for name in want:
    if len(by_name.get(name, [])) != 1:
        print("  autobrr holds %d clients named %s, want 1" % (len(by_name.get(name, [])), name))
        ok = False
for name, host in want.items():
    if not any(r.get("name") == name and r.get("host") == host for r in rows):
        print("  no client for %s dials %r: the Arr's base path is part of the host" % (name, host))
        ok = False
sys.exit(0 if ok else 1)
PY

  # ---- rotating the qBittorrent password: nothing else holds it -------------
  # The credential is sealed into qBittorrent.conf and given to no app, so a rotation is
  # qBittorrent's alone: its init container re-seals the Secret's value at the next start
  # and the Job -- which reads no password -- rewrites nothing. No app has to be stopped,
  # since nothing polls with a stale password.
  log "rotating the qBittorrent password: nothing but qBittorrent itself holds it"
  QBIT_PASSWORD=$(openssl rand -hex 12)
  $K -n "$NS" patch secret s5n-keys --type=merge \
    -p "{\"data\":{\"qbittorrent-password\":\"$(printf '%s' "$QBIT_PASSWORD" | base64 -w0)\"}}" >/dev/null ||
    { echo "could not rotate the qBittorrent password in the release Secret"; fail=1; }
  $K -n "$NS" rollout restart statefulset/qbittorrent >/dev/null
  $K -n "$NS" rollout status statefulset/qbittorrent --timeout=300s >/dev/null ||
    { echo "qBittorrent did not come back on the rotated password"; fail=1; }
  # The init container carried the new value into the file and the login endpoint proves it took.
  port_forward qbittorrent-0 8080 || fail=1
  : >"$WORK/qbt-rotated.jar"
  rotated_login=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 -c "$WORK/qbt-rotated.jar" \
    --data-urlencode "username=admin" --data-urlencode "password=${QBIT_PASSWORD}" \
    "http://127.0.0.1:${PF_PORT}/api/v2/auth/login" 2>/dev/null || true)
  port_forward_stop
  case "$rotated_login" in
    2??) ;;
    *) echo "qBittorrent refused the rotated password (${rotated_login:-no answer}): the init container did not seal the Secret's new value"; fail=1 ;;
  esac

  rerun_wiring "$WORK/rerun-rotate.txt" || fail=1
  created=$(status_field 'd["writes"]["created"]' 2>/dev/null || echo missing)
  updated=$(status_field 'd["writes"]["updated"]' 2>/dev/null || echo missing)
  echo "  after the rotation: ${created} created, ${updated} updated"
  [ "$created" = 0 ] && [ "$updated" = 0 ] ||
    { echo "the rotation wrote ${created} created / ${updated} updated: something still holds the qBittorrent password"; fail=1; }
  for step in qui/instance autobrr/downloader/qbittorrent pbh/downloader/qbittorrent sonarr/downloadclient radarr/downloadclient lidarr/downloadclient; do
    detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='$step'][0]" 2>/dev/null || echo missing)
    echo "  ${step}: ${detail}"
    [ "$detail" = unchanged ] || { echo "${step} changed after a qBittorrent password rotation: it holds a copy"; fail=1; }
  done

  # Every caller still reaches qBittorrent with the credential it stored (none).
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  curl -sS -H "Cookie: ${QUI_COOKIE}" "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/" >"$WORK/qui-instances-rotated.json" 2>/dev/null || true
  qui_id=$(python3 -c 'import json, sys
rows = json.load(open(sys.argv[1]))
print(rows[0]["id"] if len(rows) == 1 else "")' "$WORK/qui-instances-rotated.json" 2>/dev/null || true)
  qui_test=$(curl -sS -X POST -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' \
    "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/${qui_id}/test" 2>/dev/null || true)
  port_forward_stop
  case "$qui_test" in
    *'"connected":true'*) echo "  qui still reaches qBittorrent on the rotated password: ok" ;;
    *) echo "qui lost qBittorrent on the rotated password: ${qui_test}"; fail=1 ;;
  esac

  port_forward autobrr-0 7474 || fail=1
  autobrr_session "$AUTOBRR_BASE" "$WORK/autobrr-rotated.jar"
  autobrr_test=$(curl -sS -o /dev/null -w '%{http_code}' -b "$WORK/autobrr-rotated.jar" \
    -X POST "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/downloaders/test" \
    -H 'Content-Type: application/json' \
    --data "{\"name\":\"qBittorrent\",\"type\":\"QBITTORRENT\",\"enabled\":true,\"host\":\"${QBIT_URL}\",\"username\":\"\",\"password\":\"\",\"settings\":{\"rules\":{\"enabled\":false}}}" 2>/dev/null || true)
  port_forward_stop
  echo "  autobrr's qBittorrent client on the rotated password: ${autobrr_test}"
  [ "$autobrr_test" = 204 ] || { echo "autobrr lost qBittorrent on the rotated password (${autobrr_test})"; fail=1; }

  # The Arrs' clients are fetched empty, and Sonarr's own test decides whether qBittorrent accepts.
  sonarr_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.sonarr-apikey}' 2>/dev/null | base64 -d || true)
  [ -n "$sonarr_key" ] || { echo "the release Secret has no sonarr API key"; fail=1; }
  $K -n "$NS" exec sonarr-0 -- curl -s -H "X-Api-Key: ${sonarr_key}" \
    "http://localhost:8989/sonarr/api/v3/downloadclient" >"$WORK/sonarr-clients-rotated.json" 2>/dev/null || true
  if python3 - "$WORK/sonarr-clients-rotated.json" >"$WORK/sonarr-client-test.json" <<'PYSONARR'
import json, sys
clients = json.load(open(sys.argv[1], encoding="utf-8"))
qbit = [c for c in clients if str(c.get("implementation", "")).lower() == "qbittorrent"]
if len(qbit) != 1:
    sys.exit("sonarr holds %d qBittorrent clients, want 1" % len(qbit))
body = qbit[0]
fields = {f.get("name"): f.get("value") for f in body.get("fields") or []}
if fields.get("username") or fields.get("password"):
    sys.exit("sonarr's download client still holds a credential (%r/%r)"
             % (fields.get("username"), fields.get("password")))
print(json.dumps(body))
PYSONARR
  then
    sonarr_test=$($K -n "$NS" exec -i sonarr-0 -- curl -s -o /dev/null -w '%{http_code}' \
      -X POST -H "X-Api-Key: ${sonarr_key}" -H 'Content-Type: application/json' \
      --data-binary @- "http://localhost:8989/sonarr/api/v3/downloadclient/test" \
      2>/dev/null <"$WORK/sonarr-client-test.json" || true)
    echo "  sonarr's qBittorrent client on the rotated password: ${sonarr_test}"
    case "$sonarr_test" in
      200 | 201 | 204) ;;
      *) echo "sonarr could not reach qBittorrent with the client the Job wrote (${sonarr_test})"; fail=1 ;;
    esac
  else
    echo "could not read Sonarr's download clients back: $(head -c 300 "$WORK/sonarr-clients-rotated.json" 2>/dev/null)"
    fail=1
  fi

  # autobrr's init container on a restart: a second create-user fails with the one
  # message that means "already there", which is why the script matches that sentence
  # rather than ignoring the exit code; the password is set again after it.
  $K -n "$NS" rollout restart statefulset/autobrr >/dev/null
  $K -n "$NS" rollout status statefulset/autobrr --timeout=300s >/dev/null 2>&1 ||
    { echo "autobrr did not come back after its restart"; fail=1; }
  autobrr_init=$($K -n "$NS" logs autobrr-0 -c account 2>/dev/null || true)
  echo "  autobrr's init container: $(printf '%s' "$autobrr_init" | tr '\n' ' ' | cut -c1-220)"
  case "$autobrr_init" in
    *"account already exists (autobrrctl: only 1 user account is supported)"*) ;;
    *) echo "autobrr's init container did not meet the existing account as expected"; fail=1 ;;
  esac
  case "$autobrr_init" in
    *"successfully updated password for user"*) ;;
    *) echo "autobrr's init container did not set the Secret's password again"; fail=1 ;;
  esac

  # ---- a password changed inside qui ----------------------------------------
  # An operator can change the account there, and the Job then cannot sign in until the
  # pod restarts and the init container writes the Secret's password back; the receipt
  # must say that and name the command.
  log "a password changed inside qui is reported, and a restart puts it back"
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  [ "$QUI_LOGIN_CODE" = 200 ] || { echo "qui refused the Secret's password before the change (${QUI_LOGIN_CODE})"; fail=1; }
  QUI_INSIDE_PASSWORD="inside-$(openssl rand -hex 8)"
  change_code=$(qui_change_password "$QUI_BASE" "$QUI_PASSWORD" "$QUI_INSIDE_PASSWORD")
  echo "  changed qui's password through its API: ${change_code} $(head -c 120 "$WORK/qui-change.json" 2>/dev/null)"
  # The change took and the Secret's password no longer opens a session.
  qui_session "$QUI_BASE"
  echo "  the Secret's password after the change: ${QUI_LOGIN_CODE} ${QUI_LOGIN_BODY}"
  port_forward_stop
  [ "$change_code" = 200 ] || { echo "qui refused the password change (${change_code})"; fail=1; }
  [ "$QUI_LOGIN_CODE" = 401 ] || { echo "the Secret's password still opens a session after the change (${QUI_LOGIN_CODE})"; fail=1; }

  rerun_wiring "$WORK/rerun-changed.txt" || fail=1
  login_result=$(status_field "[s['result'] for s in d['steps'] if s['name']=='qui/login'][0]" 2>/dev/null || echo missing)
  login_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='qui/login'][0]" 2>/dev/null || echo missing)
  echo "  qui/login: ${login_result}: ${login_detail}"
  [ "$login_result" = failed ] ||
    { echo "the Job signed in although the password was changed inside qui"; fail=1; }
  case "$login_detail" in
    *"changed inside the app"*"kubectl rollout restart statefulset/qui"*) ;;
    *) echo "the receipt does not name the cause and the fix: ${login_detail}"; fail=1 ;;
  esac

  $K -n "$NS" rollout restart statefulset/qui >/dev/null
  $K -n "$NS" rollout status statefulset/qui --timeout=300s >/dev/null ||
    { echo "qui did not come back after the restart"; fail=1; }
  # On a re-run the init container says the account exists and the password was set again.
  qui_init=$($K -n "$NS" logs qui-0 -c account 2>/dev/null || true)
  echo "  qui's init container: $(printf '%s' "$qui_init" | tr '\n' ' ' | cut -c1-220)"
  case "$qui_init" in
    *"User account already exists"*) ;;
    *) echo "qui's init container did not report the account already existing"; fail=1 ;;
  esac
  case "$qui_init" in
    *"Password changed successfully for user '${QUI_USER}'"*) ;;
    *) echo "qui's init container did not set the Secret's password again"; fail=1 ;;
  esac
  rerun_wiring "$WORK/rerun-restored.txt" || fail=1
  for step in qui/login qui/instance; do
    res=$(status_field "[s['result'] for s in d['steps'] if s['name']=='$step'][0]" 2>/dev/null || echo missing)
    echo "  ${step} after the restart: ${res}"
    [ "$res" = ok ] || { echo "${step} is ${res} after the restart that put the Secret's password back"; fail=1; }
  done
  port_forward qui-0 7476 || fail=1
  qui_session "$QUI_BASE"
  echo "  qui after the restart: POST login with the Secret's password: ${QUI_LOGIN_CODE}"
  port_forward_stop
  [ "$QUI_LOGIN_CODE" = 200 ] ||
    { echo "the account did not come back to the Secret's password (${QUI_LOGIN_CODE})"; fail=1; }

  # ---- autobrr's onboarding endpoint ----------------------------------------
  # It was open while autobrr's user table was empty, which is how a stranger could
  # take the app over; the init container's account closes it. Asked through the
  # Gateway with the edge's session, the only way in for a person.
  log "autobrr's onboarding endpoint is refused now that the account exists"
  portal_login "$WORK/edge-onboard-jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/autobrr/" "$gw_addr" "$WORK/pebble-root.pem"
  echo "  portal sign-in for the request: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] || { echo "the portal refused the box's own account (${PORTAL_CODE})"; fail=1; }
  onboard_code=$(curl -sS -o "$WORK/onboard.json" -w '%{http_code}' -b "$WORK/edge-onboard-jar" \
    --resolve "${DOMAIN}:443:${gw_addr}" --cacert "$WORK/pebble-root.pem" \
    -X POST "https://${DOMAIN}/autobrr/api/auth/onboard" -H 'Content-Type: application/json' \
    --data '{"username":"intruder","password":"intruder-pass-123"}' 2>/dev/null || true)
  echo "  POST /autobrr/api/auth/onboard with the edge session: ${onboard_code} $(head -c 160 "$WORK/onboard.json" 2>/dev/null)"
  [ "$onboard_code" = 503 ] ||
    { echo "autobrr's onboarding endpoint answered ${onboard_code}: the account that closes it is missing"; fail=1; }
  grep -q 'onboarding unavailable' "$WORK/onboard.json" ||
    { echo "the refusal is not autobrr's own onboarding one"; fail=1; }

  # ---- FileBrowser waits for the login instead of crash-looping ---------------
  # FileBrowser exits on a provider that will not answer at start. The login may keep its
  # sessions in memory, so this comes after the scenario's last signed-in jar, and both
  # workloads are put back on every path.
  log "the login gone: FileBrowser's pod waits in wait-for-login and its app never restarts"
  authelia_replicas=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.replicas}' || true)
  $K -n s5n-system scale deploy/authelia --replicas=0 >/dev/null || fail=1
  authelia_pods=still
  for _ in $(seq 1 60); do
    authelia_pods=$($K -n s5n-system get pods -l app.kubernetes.io/name=authelia -o name 2>/dev/null || true)
    [ -z "$authelia_pods" ] && break
    sleep 1
  done
  echo "  the login at 0 replicas: pods '${authelia_pods}'"
  [ -z "$authelia_pods" ] || { echo "the login's pod is still there after scaling it to 0: ${authelia_pods}"; fail=1; }
  $K -n "$NS" delete pod filebrowser-0 --wait=false >/dev/null 2>&1 || fail=1
  wait_state=absent
  for _ in $(seq 1 120); do
    wait_state=$($K -n "$NS" get pod filebrowser-0 \
      -o jsonpath='{.status.initContainerStatuses[?(@.name=="wait-for-login")].state}' 2>/dev/null || true)
    case "$wait_state" in *running*) break ;; esac
    sleep 1
  done
  echo "  filebrowser-0's wait-for-login: ${wait_state:-absent}"
  case "$wait_state" in
    *running*) ;;
    *) echo "FileBrowser's pod is not waiting in wait-for-login with the login gone"; fail=1 ;;
  esac
  fb_restarts=$($K -n "$NS" get pod filebrowser-0 \
    -o jsonpath='{.status.containerStatuses[?(@.name=="filebrowser")].restartCount}' 2>/dev/null || true)
  fb_started=$($K -n "$NS" get pod filebrowser-0 \
    -o jsonpath='{.status.containerStatuses[?(@.name=="filebrowser")].started}' 2>/dev/null || true)
  echo "  its app container: '${fb_restarts}' restarts, started '${fb_started}'"
  [ "${fb_restarts:-unset}" = 0 ] ||
    { echo "FileBrowser restarted ${fb_restarts:-once} with the login gone: the wait is not holding it"; fail=1; }
  [ "${fb_started:-unset}" = false ] || { echo "FileBrowser started before the login answered"; fail=1; }
  # box status is the screen that has to explain the wait to a person; it exits 1 here, since
  # a waiting app is a problem.
  status_wait=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --unit-dir "$units" 2>&1) || true
  echo "  box status with the login gone: ${status_wait}"
  case "$status_wait" in
    *"not ready: waiting for the login"*) ;;
    *) echo "box status does not say FileBrowser waits for the login"; fail=1 ;;
  esac
  $K -n s5n-system scale deploy/authelia --replicas="${authelia_replicas:-1}" >/dev/null || fail=1
  $K -n s5n-system rollout status deploy/authelia --timeout=300s >/dev/null ||
    { echo "the login did not come back after being scaled to 0"; fail=1; }
  $K -n "$NS" rollout status statefulset/filebrowser --timeout=600s >/dev/null ||
    { echo "FileBrowser did not become ready once the login answered again"; fail=1; }
  fb_restarts_after=$($K -n "$NS" get pod filebrowser-0 \
    -o jsonpath='{.status.containerStatuses[?(@.name=="filebrowser")].restartCount}' 2>/dev/null || true)
  echo "  FileBrowser ready again: its app container has '${fb_restarts_after}' restarts"
  [ "${fb_restarts_after:-unset}" = 0 ] ||
    { echo "FileBrowser restarted ${fb_restarts_after:-once} on the way back: the wait did not hold it"; fail=1; }

  # ---- the host guard, written for real in the node ---------------------------
  # box_root runs in this host's network namespace, so every other call here is
  # plan-only: a real write would filter the machine running the test. This is the
  # one real write, inside the kind node's namespaces, where the table belongs to
  # the cluster's own "host" and goes away with the cluster.
  log "the host guard: written in the node, proved, unloaded, loaded, and refused"
  if ! node_chart_serving; then
    echo "could not serve the chart to a box inside the node"; fail=1; return 0
  fi
  # The record names this file. The node's own address answers from the node and
  # from this host; the node's hostname answers only inside the node.
  node_addr=$($K get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
  [ -n "$node_addr" ] || { echo "the node reports no address to reach the API on"; fail=1; return 0; }
  $KIND get kubeconfig --name "$CLUSTER" >"$WORK/kubeconfig" ||
    { echo "could not write the kubeconfig the node reaches"; fail=1; return 0; }
  sed -i "s#https://127\.0\.0\.1:[0-9]\+#https://${node_addr}:6443#" "$WORK/kubeconfig"
  grep -qF "server: https://${node_addr}:6443" "$WORK/kubeconfig" ||
    { echo "the kubeconfig does not name the node's own address"; fail=1; return 0; }
  echo "  box reaches the API at https://${node_addr}:6443, from this host and from the node"
  guard_node="${CLUSTER}-control-plane"

  # The two answers a person checks after touching the packet filter: unchanged.
  login_before=$(https_get "$gw_addr" /auth/ "$WORK/pebble-root.pem")
  app_before=$(https_get "$gw_addr" /sonarr/ping "$WORK/pebble-root.pem")
  [ "$login_before" = 200 ] && [ "$app_before" = 200 ] ||
    { echo "the Gateway answered the login ${login_before} and an app ${app_before} before the guard"; fail=1; }

  guard_code=0
  node_bootstrap "$guard_node" box_node_root "$WORK/guard-live.txt" || guard_code=$?
  cat "$WORK/guard-live.txt"
  [ "$guard_code" = 0 ] || { echo "box bootstrap with the host guard live exited ${guard_code}"; fail=1; }
  # The proof is a detail line, which is the run log's (say.Plain.Detail).
  guard_log=$(box_log bootstrap)
  [ -n "$guard_log" ] || { echo "the guard run wrote no log under ${BOX_LOG_DIR}"; fail=1; }
  if [ -n "$guard_log" ]; then
    grep -qE 'the host guard answers: root reaches .+, uid 65534 is refused' "$guard_log" ||
      { echo "the guard's proof did not hold: $(grep -i 'host guard' "$guard_log" | tail -2)"; fail=1; }
  fi
  if grep -qE "^! .*(host guard|kernel can.t filter)" "$WORK/guard-live.txt"; then
    echo "the guard wrote a warning on a host that can filter: $(grep -E '^! ' "$WORK/guard-live.txt")"; fail=1
  fi

  # The table itself: the address sets, the trusted uids, and the output chain that
  # is the rule (s5n-host is hostguard.TableName, spelled here because a shell
  # script imports no Go).
  guard_table=$(docker exec "$guard_node" nft list table inet s5n-host 2>&1) || true
  echo "  the node's table: $(printf '%s' "$guard_table" | tr '\n' ' ' | cut -c1-200)"
  case "$guard_table" in *"set cluster4"*) ;; *) echo "the guard's table has no cluster4 set"; fail=1 ;; esac
  case "$guard_table" in *"set trusted"*) ;; *) echo "the guard's table has no trusted set"; fail=1 ;; esac
  case "$guard_table" in *"chain output"*) ;; *) echo "the guard's table has no output chain"; fail=1 ;; esac
  if [ "$($K get node -o jsonpath='{.items[0].spec.podCIDRs[*]}' | wc -w)" -gt 1 ]; then
    case "$guard_table" in *"set cluster6"*) ;; *) echo "the guard's table has no cluster6 set on a dual-stack cluster"; fail=1 ;; esac
  fi

  # The dial the rule decides: root reaches a pod, uid 65534 is refused, and with
  # the table gone 65534 reaches it again. The address is the one the guard's own
  # proof dials: the Envoy Gateway controller, which no NetworkPolicy covers, so
  # the table is the only thing that can refuse it. The target is read before each
  # probe: the controller moves with its pod.
  guard_probe_target() {
    local ip port
    ip=$($K -n envoy-gateway-system get pod -l control-plane=envoy-gateway -o jsonpath='{.items[0].status.podIP}') || return 1
    port=$($K -n envoy-gateway-system get svc envoy-gateway -o jsonpath='{.spec.ports[0].port}') || return 1
    [ -n "$ip" ] && [ -n "$port" ] || return 1
    printf '%s:%s' "$ip" "$port"
  }
  probe_target=$(guard_probe_target) ||
    { echo "could not read the controller pod's address and port to dial"; fail=1; }
  echo "  the guard's proof addresses the cluster: ${probe_target}"
  root_code=0
  box_node_root "$guard_node" host-guard probe --address "$probe_target" >"$WORK/probe-root.txt" 2>&1 || root_code=$?
  nobody_code=0
  box_node_nobody "$guard_node" host-guard probe --address "$probe_target" >"$WORK/probe-nobody.txt" 2>&1 || nobody_code=$?
  echo "  box host-guard probe ${probe_target}: root ${root_code}, uid 65534 ${nobody_code}: $(head -1 "$WORK/probe-nobody.txt")"
  [ "$root_code" = 0 ] || { echo "root did not reach the pod through the guard (${root_code})"; fail=1; }
  [ "$nobody_code" = 3 ] || { echo "uid 65534 was not refused by the guard (${nobody_code}, want 3)"; fail=1; }

  # The cluster survives a rule on its own host. A guard that stops kubelet or the
  # control plane shows up over minutes, not at once, so the cluster runs its own
  # traffic for two minutes before every pod is read again.
  sleep 120
  if ! $K -n "$NS" wait --for=condition=Ready pod -l 'app.kubernetes.io/instance=s5n,s5n.io/app' --timeout=120s >/dev/null 2>&1; then
    echo "an app pod is not Ready two minutes after the guard was written:"; $K -n "$NS" get pods; fail=1
  fi
  if ! $K -n kube-system wait --for=condition=Ready pod --all --timeout=120s >/dev/null 2>&1; then
    echo "a kube-system pod is not Ready two minutes after the guard was written:"; $K -n kube-system get pods; fail=1
  fi
  # A pod kubelet itself starts and probes under the guard.
  $K -n "$NS" rollout restart statefulset/filebrowser >/dev/null || fail=1
  $K -n "$NS" rollout status statefulset/filebrowser --timeout=300s >/dev/null 2>&1 ||
    { echo "FileBrowser did not come back with the host guard on: kubelet's probes are being refused"; fail=1; }
  login_after=$(https_get "$gw_addr" /auth/ "$WORK/pebble-root.pem")
  app_after=$(https_get "$gw_addr" /sonarr/ping "$WORK/pebble-root.pem")
  echo "  through the Gateway with the guard on: /auth/ ${login_after}, /sonarr/ping ${app_after}"
  [ "$login_after" = "$login_before" ] ||
    { echo "the login page answered ${login_after} with the guard, ${login_before} before it"; fail=1; }
  [ "$app_after" = "$app_before" ] ||
    { echo "an app route answered ${app_after} with the guard, ${app_before} before it"; fail=1; }

  # A second write replaces the table, never adds a second one.
  guard2_code=0
  node_bootstrap "$guard_node" box_node_root "$WORK/guard-live2.txt" || guard2_code=$?
  cat "$WORK/guard-live2.txt"
  [ "$guard2_code" = 0 ] || { echo "the guard's second write exited ${guard2_code}"; fail=1; }
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  echo "  tables named s5n-host after the second write: ${tables}"
  [ "$tables" = 1 ] || { echo "the second write left ${tables} s5n-host tables, want one"; fail=1; }

  # Off is the table gone and the uid free again; load is the boot unit's command.
  unload_code=0
  box_node_root "$guard_node" host-guard unload --record "$WORK/cluster.yaml" >"$WORK/guard-unload.txt" 2>&1 || unload_code=$?
  cat "$WORK/guard-unload.txt"
  [ "$unload_code" = 0 ] || { echo "box host-guard unload exited ${unload_code}"; fail=1; }
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  echo "  tables named s5n-host after unload: ${tables}"
  [ "$tables" = 0 ] || { echo "unload left ${tables} s5n-host tables"; fail=1; }
  nobody_code=0
  probe_target=$(guard_probe_target) || { echo "could not read the controller pod's address after unload"; fail=1; }
  for i in $(seq 1 5); do
    nobody_code=0
    box_node_nobody "$guard_node" host-guard probe --address "$probe_target" >"$WORK/probe-off.txt" 2>&1 || nobody_code=$?
    [ "$nobody_code" = 0 ] && break
    sleep 1
  done
  echo "  box host-guard probe ${probe_target} with the guard off: uid 65534 ${nobody_code}: $(head -1 "$WORK/probe-off.txt")"
  [ "$nobody_code" = 0 ] || { echo "uid 65534 was still refused with the guard off (${nobody_code})"; fail=1; }
  load_code=0
  box_node_root "$guard_node" host-guard load --record "$WORK/cluster.yaml" >"$WORK/guard-load.txt" 2>&1 || load_code=$?
  cat "$WORK/guard-load.txt"
  [ "$load_code" = 0 ] || { echo "box host-guard load exited ${load_code}"; fail=1; }
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  echo "  tables named s5n-host after load: ${tables}"
  [ "$tables" = 1 ] || { echo "load put back ${tables} s5n-host tables, want one"; fail=1; }
  nobody_code=0
  box_node_nobody "$guard_node" host-guard probe --address "$probe_target" >/dev/null 2>&1 || nobody_code=$?
  [ "$nobody_code" = 3 ] || { echo "the loaded guard did not refuse uid 65534 (${nobody_code})"; fail=1; }

  # Off again: the rest of this scenario starts from no table, as it did before.
  box_node_root "$guard_node" host-guard unload --record "$WORK/cluster.yaml" >/dev/null 2>&1 || fail=1
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  [ "$tables" = 0 ] || { echo "the guard's last unload left ${tables} s5n-host tables"; fail=1; }

  # ---- a host that cannot filter packets -------------------------------------
  # The same bootstrap as root with no NET_ADMIN, which is what a container VPS
  # gives box: it says so once, leaves no table, records the fact in box's own
  # state, and touches neither root's answer nor status's truth.
  log "the host guard: root without NET_ADMIN says so and the run carries on"
  guard_conf_before=$(sha256sum "$WORK/box.yaml" | cut -d' ' -f1)
  nocap_code=0
  node_bootstrap "$guard_node" box_node_root_nocap "$WORK/guard-nocap.txt" || nocap_code=$?
  cat "$WORK/guard-nocap.txt"
  [ "$nocap_code" = 0 ] ||
    { echo "box bootstrap without NET_ADMIN exited ${nocap_code}, want the run to carry on"; fail=1; }
  grep -qF "host guard off: this kernel can't filter packets" "$WORK/guard-nocap.txt" ||
    { echo "the screen does not say the guard is off because the kernel cannot filter"; fail=1; }
  guard_conf_after=$(sha256sum "$WORK/box.yaml" | cut -d' ' -f1)
  echo "  box.yaml with no NET_ADMIN: ${guard_conf_after}"
  [ "$guard_conf_after" = "$guard_conf_before" ] ||
    { echo "a host that cannot filter packets rewrote root's answer"; fail=1; }
  [ -f "$WORK/guard-state" ] ||
    { echo "the run did not record the host that cannot filter packets"; fail=1; }
  tables=$(docker exec "$guard_node" nft list tables inet 2>/dev/null | grep -cx 'table inet s5n-host' || true)
  echo "  tables named s5n-host with no NET_ADMIN: ${tables}"
  [ "$tables" = 0 ] || { echo "a run without NET_ADMIN left ${tables} s5n-host tables"; fail=1; }
  guard_status=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" --guard-state "$WORK/guard-state" 2>&1) || true
  echo "  box status: $(printf '%s\n' "$guard_status" | sed -n 2p)"
  case "$(printf '%s\n' "$guard_status" | sed -n 2p)" in
    *"guard off · kernel can't filter"*) ;;
    *) echo "box status does not lead with a guard that cannot filter: $(printf '%s\n' "$guard_status" | sed -n 2p)"; fail=1 ;;
  esac

  # A last unload: nothing of this block may filter anything after it.
  box_node_root "$guard_node" host-guard unload --record "$WORK/cluster.yaml" >/dev/null 2>&1 || fail=1
  box_node_stop

  # ---- a box with no apps at all --------------------------------------------
  # An empty box is a state box installs and reports: what `box configure --apps none`
  # writes and what migrate apply adopts into. The release must still be deployed
  # and the Job must publish an ok receipt -- it is the release's Helm hook, so a
  # Job that failed on an app-less config would make an empty box uninstallable.
  log "box configure --apps none: every app off is an install, not a refusal"
  APPS=none
  if configure "$WORK/configure-none.txt"; then
    cat "$WORK/configure-none.txt"
  else
    cat "$WORK/configure-none.txt"; fail=1
  fi
  apps_on=$(python3 - "$WORK/values.yaml" <<'PY' || true
import sys, yaml
values = yaml.safe_load(open(sys.argv[1])) or {}
print(",".join(n for n, a in (values.get("apps") or {}).items() if (a or {}).get("enabled")))
PY
  )
  echo "  apps on after --apps none: ${apps_on:-none}"
  [ -z "$apps_on" ] || { echo "the values still have ${apps_on} on after --apps none"; fail=1; }
  grep -qF "nothing runs yet" "$WORK/configure-none.txt" ||
    { echo "configure did not say what an empty box is"; fail=1; }
  # The wiring Job ran inside that apply: its receipt is the one `box apply` waits for.
  wiring_status=$(status_field 'd["status"]' 2>/dev/null || echo missing)
  created=$(status_field 'd["writes"]["created"]' 2>/dev/null || echo missing)
  updated=$(status_field 'd["writes"]["updated"]' 2>/dev/null || echo missing)
  echo "  receipt after --apps none: ${wiring_status}, created ${created}, updated ${updated}"
  [ "$wiring_status" = ok ] || { echo "the Job's receipt is ${wiring_status}, want ok: it is the release's hook"; fail=1; }
  [ "$created" = 0 ] && [ "$updated" = 0 ] ||
    { echo "a run with no apps created ${created} and updated ${updated} objects"; fail=1; }

  # And nothing of the apps is left running: an app-less release has no workload.
  apps_pods() {
    $K -n "$NS" get pods -o name 2>/dev/null |
      grep -cE 'pod/(qbittorrent|sonarr|radarr|lidarr|bazarr|sabnzbd|filebrowser|prowlarr|plex|tautulli|seerr|qui|autobrr|maintainerr|pbh|navidrome)(-|$)' || true
  }
  for i in $(seq 1 120); do
    [ "$(apps_pods)" = 0 ] && break
    sleep 2
  done
  echo "  app pods after --apps none: $(apps_pods)"
  [ "$(apps_pods)" = 0 ] ||
    { echo "the apps are still running after --apps none: $($K -n "$NS" get pods -o name | tr '\n' ' ')"; fail=1; }

  # `box status` is the screen an operator reads, and an empty box is on it: a header
  # naming the release, no problem, and an apps block with no rows.
  if ! status_out=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1); then
    echo "box status failed on an empty box"
    printf '%s\n' "${status_out}"; fail=1
  fi
  echo "  box status: ${status_out}"
  status_first=$(printf '%s\n' "$status_out" | sed -n 1p)
  case "$status_first" in
    *"· s5n ${CHART_VERSION}") ;;
    *) echo "box status does not report the deployed release on an empty box: ${status_first}"; fail=1 ;;
  esac
  printf '%s\n' "$status_out" | sed -n 2p | grep -qE '^  ● ok ' ||
    { echo "box status lists a problem on an empty box"; fail=1; }
  printf '%s\n' "$status_out" | grep -qxF "apps" ||
    { echo "box status has no apps block on an empty box"; fail=1; }
  # The heading is followed by its one `none` row, never by an app.
  printf '%s\n' "$status_out" | sed -n '/^apps$/,+1p' | grep -qxF '· none' ||
    { echo "the apps block on an empty box does not say none"; fail=1; }

  # ---- the claims outlive the release ----------------------------------------
  # `helm uninstall` must not take the data: the claims and their volumes are not
  # release objects, which is what "not Helm's" means. Worth asserting, not assuming.
  log "helm uninstall keeps the claims and their volumes"
  $HELM uninstall s5n -n "$NS" >/dev/null 2>&1 || { echo "helm uninstall failed"; fail=1; }
  for kind in data config; do
    pv=${NS}-s5n-${kind}
    $K get pv "$pv" >/dev/null 2>&1 || { echo "helm uninstall deleted ${pv}"; fail=1; }
    $K -n "$NS" get pvc "$pv" >/dev/null 2>&1 || { echo "helm uninstall deleted claim ${pv}"; fail=1; }
    echo "  ${pv}: PV and claim still there"
  done

  # ---- a chart nothing signed ------------------------------------------------
  # Every release above was signed, which is why box installed it. This one is pushed
  # with nothing on the page, and box must refuse it by name before it touches the
  # release: the registry, the page and the refusal are all the real ones.
  log "a chart no signature covers is refused, and nothing of it is installed"
  unsigned=$(next_patch "$CHART_VERSION") || true
  [ -n "$unsigned" ] || { echo "could not name a version above ${CHART_VERSION}"; fail=1; return 0; }
  rm -rf "$WORK/chart-unsigned"
  cp -R charts/s5n "$WORK/chart-unsigned"
  sed -i "s/^version: .*/version: ${unsigned}/" "$WORK/chart-unsigned/Chart.yaml"
  helm package "$WORK/chart-unsigned" --destination "$WORK/charts" >/dev/null
  helm push "$WORK/charts/s5n-${unsigned}.tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
  unsigned_sig="${RELEASES}/releases/download/s5n-v${unsigned}/chart.sig"
  if [ -e "$unsigned_sig" ]; then
    echo "${unsigned_sig} exists: the unsigned case proves nothing"; fail=1
  fi
  echo "  published s5n ${unsigned} with nothing at ${unsigned_sig}"
  unsigned_code=0
  "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --chart-version "$unsigned" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/unsigned.txt" 2>&1 || unsigned_code=$?
  echo "  box apply --chart-version ${unsigned}: exit ${unsigned_code}"
  [ "$unsigned_code" != 0 ] ||
    { echo "box installed a chart that nothing signed"; cat "$WORK/unsigned.txt"; fail=1; }
  grep -qF "no signature at ${CHART_RELEASES}/releases/download/s5n-v${unsigned}/chart.sig" "$WORK/unsigned.txt" ||
    { echo "the refusal does not name the missing signature:"; tail -3 "$WORK/unsigned.txt"; fail=1; }
  # The refusal is the chart's, not a cluster's: it comes before a client and a revision.
  unsigned_rev=$(helm_revision "$NS") || true
  [ "$unsigned_rev" = 0 ] ||
    { echo "the unsigned chart got as far as release revision ${unsigned_rev}"; fail=1; }
}

# install_metallb puts MetalLB on the cluster the way a user would: the upstream
# manifest and an L2 pool from the top of the kind docker network, not through box.
# It sets MANUAL_POOL; the preinstalled scenario needs an address layer box did not
# install and must not touch.
install_metallb() {
  log "MetalLB ${METALLB_VERSION} from the upstream manifest, not through box"
  $K apply -f "https://raw.githubusercontent.com/metallb/metallb/${METALLB_VERSION}/config/manifests/metallb-native.yaml" >/dev/null
  $K -n metallb-system rollout status deploy/controller --timeout=180s
  $K -n metallb-system rollout status daemonset/speaker --timeout=180s
  # The pool below passes MetalLB's validating webhook, which the controller serves;
  # wait for its endpoints and retry the apply, because an endpoint address only says
  # the pod is Ready and the webhook can still be loading its certificate.
  for i in $(seq 1 30); do
    ep=$($K -n metallb-system get endpoints metallb-webhook-service -o jsonpath='{.subsets[0].addresses[0].ip}' 2>/dev/null || true)
    [ -n "$ep" ] && break
    sleep 2
  done

  # Carve a small L2 pool from the top of the kind subnet, as hack/e2e-kind.sh does;
  # the name is deliberately not box's, so s5n-pool existing at all means a bug. Every
  # kind cluster here puts its nodes on that one bridge and announces its addresses
  # there, so the block is chosen by this checkout's id: 32 blocks of 8 from the top,
  # which docker's IPAM never reaches.
  kind_subnet=$(docker network inspect kind -f '{{range .IPAM.Config}}{{.Subnet}} {{end}}' | tr ' ' '\n' | grep -v ':' | head -1)
  pool=$(python3 - "$kind_subnet" "${E2E_ID}:preinstalled" <<'PY'
import hashlib, ipaddress, sys
hosts = list(ipaddress.ip_network(sys.argv[1], strict=False).hosts())
block = int(hashlib.sha256(sys.argv[2].encode()).hexdigest()[:8], 16) % 32
ips = hosts[-8 * (block + 1):len(hosts) - 8 * block]
print(f"{ips[0]}-{ips[-1]}")
PY
)
  echo "  address pool: ${pool}"
  preinstalled_pool() {
    $K apply -f - >/dev/null <<EOF
apiVersion: metallb.io/v1beta1
kind: IPAddressPool
metadata:
  name: pre-existing-pool
  namespace: metallb-system
spec:
  addresses:
    - ${pool}
---
apiVersion: metallb.io/v1beta1
kind: L2Advertisement
metadata:
  name: pre-existing-l2
  namespace: metallb-system
spec:
  ipAddressPools:
    - pre-existing-pool
EOF
  }
  for i in $(seq 1 30); do
    preinstalled_pool 2>"$WORK/metallb.err" && break
    [ "$i" = 30 ] && { cat "$WORK/metallb.err" >&2; fail=1; }
    sleep 2
  done
  MANUAL_POOL=$pool
}

# ---- scenario: jellyfin ------------------------------------------------------
# A box whose one media server is Jellyfin, not Plex. Seerr talks to exactly one server,
# so this release's request page is the Jellyfin-mode one: its owner is the person's own
# Jellyfin account -- which the Job signs in itself, because the password is in the
# release Secret -- and the libraries the release made on the server are the ones it can
# be asked for. What this asserts is the whole chain: the Job's setup, and the person
# signing in to Seerr afterwards and seeing those libraries.
jellyfin_box() {
  UNIT_ARGS=(--unit-dir "$WORK/units")

  # Nothing here resolves on this machine, so root decides on a self-signed certificate:
  # the anchor it writes into the namespace is what the curls below trust. --yes answers
  # the install's one question, so no terminal is needed.
  log "box bootstrap: the platform layer, then a Jellyfin-only seedbox"
  if bootstrap "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1; return 0
  fi
  has_receipt "$WORK/bootstrap1.txt" ||
    { echo "the install printed no wiring receipt row"; fail=1; }
  apps_ready jellyfin "after the install"

  # Bazarr refreshes this box's one media server after a subtitle download: its
  # Jellyfin section is the release's URL, the box's single s5n API key, and the two
  # libraries that hold the pair's own media. Read through the app's API on a tunnel,
  # which is the same view its UI has, without needing the edge login.
  if port_forward bazarr-0 6767; then
    bazarr_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.bazarr-apikey}' | base64 -d || true)
    curl -sS --max-time 30 -H "X-API-KEY: ${bazarr_key}" \
      "http://127.0.0.1:${PF_PORT}/bazarr/api/system/settings" -o "$WORK/bazarr-settings.json" 2>/dev/null || true
    port_forward_stop
  else
    fail=1
  fi
  python3 - "$WORK/bazarr-settings.json" <<'PY' || fail=1
import json, sys
try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"Bazarr's settings could not be read: {exc}")
jf = doc.get("jellyfin") or {}
general = doc.get("general") or {}
problems = []
if general.get("use_jellyfin") is not True:
    problems.append("general.use_jellyfin is off")
if not str(jf.get("url") or "").startswith("http://jellyfin:"):
    problems.append(f"jellyfin.url is {jf.get('url')!r}, want the in-release Service")
if not jf.get("apikey"):
    problems.append("jellyfin.apikey is empty")
if jf.get("movie_library") != ["Movies"]:
    problems.append(f"jellyfin.movie_library is {jf.get('movie_library')!r}, want the release's Movies library")
if jf.get("series_library") != ["TV"]:
    problems.append(f"jellyfin.series_library is {jf.get('series_library')!r}, want the release's TV library")
for key in ("movie_library_ids", "series_library_ids"):
    if not jf.get(key):
        problems.append(f"jellyfin.{key} is empty, so a refresh names no library")
for key in ("update_movie_library", "update_series_library"):
    if jf.get(key) is not True:
        problems.append(f"jellyfin.{key} is off, so a subtitle download refreshes nothing")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY

  # The Job's entry for Seerr names the server this release runs, and the address people
  # reach it at: Seerr stores it and builds its own links from it.
  $K -n "$NS" get configmap s5n-wiring -o jsonpath='{.data.wiring\.json}' >"$WORK/wiring.json" ||
    { echo "the release published no wiring config"; fail=1; return 0; }
  python3 - "$WORK/wiring.json" "${JELLYFIN_HOST}" <<'PY' || fail=1
import json, sys
entries = json.load(open(sys.argv[1], encoding="utf-8"))["seerrs"]
seerr = next((e for e in entries if e.get("name") == "seerr"), {})
problems = []
if [e.get("name") for e in entries] != ["seerr"]:
    problems.append(f"the Job was given {[e.get('name') for e in entries]} for Seerr, want the one instance")
if seerr.get("mediaServer") != "jellyfin":
    problems.append(f"the Job's Seerr entry is a {seerr.get('mediaServer')!r} one")
if seerr.get("mediaServerUrl") != f"https://{sys.argv[2]}":
    problems.append(f"it names {seerr.get('mediaServerUrl')!r} as the server's address, want https://{sys.argv[2]}")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY

  # The Job's own rows: the sign-in that made the person's account the owner, the
  # libraries it switched on, the server's address, and the initialize.
  for row in seerr/ready seerr/login seerr/libraries seerr/media-server seerr/initialize; do
    result=$(status_field "[s['result'] for s in d['steps'] if s['name']=='${row}'][0]" 2>/dev/null || true)
    echo "  receipt: ${row} ${result:-missing}"
    [ "$result" = ok ] || { echo "the receipt's ${row} is ${result:-missing}, want ok"; fail=1; }
  done
  # A Plex-mode row would mean the Job treated this box as the other server's.
  if plex_row=$(status_field "[s['result'] for s in d['steps'] if s['name']=='seerr/plex'][0]" 2>/dev/null); then
    echo "a Jellyfin-only box printed a Plex-mode Seerr row (${plex_row})"
    fail=1
  fi

  # ---- the person signs in to Seerr -----------------------------------------
  jf_user_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-user-password}' | base64 -d || true)
  [ -n "$jf_user_pw" ] || { echo "the release Secret has no jellyfin-user-password"; fail=1; return 0; }
  anchor=$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null || true)
  [ -n "$anchor" ] || { echo "a self-signed box wrote no s5n-host-ca for this namespace"; fail=1; return 0; }
  printf '%s' "$anchor" >"$WORK/anchor.pem"
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}') ||
    { echo "the Gateway has no address to ask Seerr at"; fail=1; return 0; }

  # Seerr's public settings say what this instance is: set up, against Jellyfin.
  curl -sS --max-time 30 -o "$WORK/seerr-public.json" \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://${SEERR_HOST}/api/v1/settings/public" 2>/dev/null || true
  python3 - "$WORK/seerr-public.json" <<'PY' || fail=1
import json, sys
try:
    public = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"Seerr's public settings could not be read: {exc}")
problems = []
if public.get("initialized") is not True:
    problems.append("the instance is not initialized")
# MediaServerType: JELLYFIN is 2 (server/constants/server.ts at v3.5.2).
if public.get("mediaServerType") != 2:
    problems.append(f"mediaServerType is {public.get('mediaServerType')!r}, want 2 (Jellyfin)")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY

  # The account box showed the person, on Seerr's own host, through the login the app's
  # form makes: username and password, and the session it answers with.
  python3 - "$LOGIN" "$jf_user_pw" >"$WORK/seerr-login.json" <<'PY'
import json, sys
print(json.dumps({"username": sys.argv[1], "password": sys.argv[2], "email": sys.argv[1]}))
PY
  login_code=$(curl -sS --max-time 30 -o "$WORK/seerr-login-out.json" -c "$WORK/seerr-cookies" \
    -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    -H 'Content-Type: application/json' --data-binary @"$WORK/seerr-login.json" \
    "https://${SEERR_HOST}/api/v1/auth/jellyfin" 2>/dev/null || true)
  echo "  POST https://${SEERR_HOST}/api/v1/auth/jellyfin as ${LOGIN}: ${login_code}"
  [ "$login_code" = 200 ] ||
    { echo "the person cannot sign in to Seerr with their own Jellyfin account: ${login_code}"; fail=1; }
  # Seerr's first user is its owner: the account that signed in is user 1.
  python3 - "$WORK/seerr-login-out.json" <<'PY' || fail=1
import json, sys
try:
    user = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"the sign-in answered no user: {exc}")
if user.get("id") != 1:
    sys.exit(f"the account that signed in is user {user.get('id')!r}, want 1 (Seerr's owner)")
PY

  # And it sees the libraries the release made, switched on.
  libs_code=$(curl -sS --max-time 30 -o "$WORK/seerr-libs.json" -b "$WORK/seerr-cookies" \
    -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://${SEERR_HOST}/api/v1/settings/jellyfin" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/api/v1/settings/jellyfin as ${LOGIN}: ${libs_code}"
  [ "$libs_code" = 200 ] ||
    { echo "the owner cannot read Seerr's media-server settings: ${libs_code}"; fail=1; }
  python3 - "$WORK/seerr-libs.json" "${JELLYFIN_HOST}" <<'PY' || fail=1
import json, sys
try:
    row = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"Seerr's media-server settings could not be read: {exc}")
enabled = sorted(lib["name"] for lib in row.get("libraries") or [] if lib.get("enabled"))
problems = []
if enabled != ["Movies", "TV"]:
    problems.append(f"the libraries Seerr can be asked for are {enabled}, want the release's Movies and TV")
if row.get("externalHostname") != f"https://{sys.argv[2]}":
    problems.append(f"Seerr's external hostname is {row.get('externalHostname')!r}, want https://{sys.argv[2]}")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY

  # The page itself: a bundle that did not load is a request page nobody can use.
  seerr_ui=$(curl -sS -L -o "$WORK/seerr.html" -w '%{http_code}' --max-time 30 \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/: ${seerr_ui}"
  [ "$seerr_ui" = 200 ] && grep -qi '<!doctype html' "$WORK/seerr.html" ||
    { echo "Seerr's host did not serve its UI: ${seerr_ui}"; fail=1; }

  # ---- a renamed host: the one it stopped serving is removed ---------------
  # The Seerr instance moves to requests.<domain>: its listener, Certificate and login rule
  # follow it, and the pair for the old name is removed rather than left answering forever.
  # Nothing redirects from the old name -- it is simply not served.
  log "box apply: Seerr moves to requests.${DOMAIN}"
  python3 - "$WORK/grant.yaml" <<'PY' || { echo "could not rename the Seerr host in the grant"; fail=1; }
import sys, yaml
path = sys.argv[1]
grant = yaml.safe_load(open(path, encoding="utf-8"))
# The instance list is the grant's to write as a whole: configure leaves the chart's default in
# place, so the rename states the list it wants. Whether the instance runs is the values' key.
seerr = grant.setdefault("apps", {}).setdefault("seerr", {})
seerr["instances"] = [{"suffix": "", "host": "requests"}]
open(path, "w", encoding="utf-8").write(yaml.safe_dump(grant, sort_keys=False))
PY
  [ "$fail" = 0 ] || return 0
  if apply "$WORK/apply-host.txt"; then
    cat "$WORK/apply-host.txt"
  else
    cat "$WORK/apply-host.txt"; fail=1; return 0
  fi
  # The row names what went, and Seerr's own setting is the person's to change.
  grep -qE '^✓ hosts +removed +seerr\.' "$WORK/apply-host.txt" ||
    { echo "box did not say it removed the old host:"; grep -iE "host|certificate" "$WORK/apply-host.txt" | head -5; fail=1; }
  grep -qF "Seerr's Application URL" "$WORK/apply-host.txt" ||
    { echo "box did not say Seerr's Application URL is the person's to update"; fail=1; }

  old_flat=$(printf '%s' "${SEERR_HOST}" | tr '.' '-')
  new_flat=$(printf 'requests.%s' "${DOMAIN}" | tr '.' '-')
  box_flat=$(printf '%s' "${DOMAIN}" | tr '.' '-')
  listeners=$($K -n s5n-gateway get gateway s5n -o jsonpath='{range .spec.listeners[*]}{.name}{"\n"}{end}')
  certs=$($K -n s5n-gateway get certificate -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
  for want in "http-${new_flat}" "https-${new_flat}" "https-${box_flat}"; do
    printf '%s\n' "$listeners" | grep -qx -- "$want" ||
      { echo "the Gateway has no listener ${want} after the rename:"; printf '%s\n' "$listeners"; fail=1; }
  done
  for gone in "http-${old_flat}" "https-${old_flat}"; do
    if printf '%s\n' "$listeners" | grep -qx -- "$gone"; then
      echo "the Gateway still has the listener ${gone} for a name box no longer serves"
      fail=1
    fi
  done
  printf '%s\n' "$certs" | grep -qx -- "s5n-tls-${new_flat}" ||
    { echo "requests.${DOMAIN} has no Certificate after the rename:"; printf '%s\n' "$certs"; fail=1; }
  if printf '%s\n' "$certs" | grep -qx -- "s5n-tls-${old_flat}"; then
    echo "the Certificate for ${SEERR_HOST} outlived the name box stopped serving"
    fail=1
  fi

  # The new name serves Seerr; the old one is not there, on 443 or as a redirect on 80.
  moved_code=$(curl -sS -L -o "$WORK/seerr-moved.html" -w '%{http_code}' --max-time 30 \
    --resolve "requests.${DOMAIN}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://requests.${DOMAIN}/" 2>/dev/null || true)
  echo "  GET https://requests.${DOMAIN}/: ${moved_code}"
  [ "$moved_code" = 200 ] || { echo "the new name does not serve Seerr: ${moved_code}"; fail=1; }
  old_code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/ (the old name): ${old_code:-no answer}"
  [ "$old_code" != 200 ] || { echo "the old name still serves Seerr after the rename"; fail=1; }
  old_80=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 \
    --resolve "${SEERR_HOST}:80:${gw_addr}" "http://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET http://${SEERR_HOST}/ (the old name, port 80): ${old_80:-no answer}"
  case "$old_80" in
    301|302|308) echo "port 80 still redirects the old name, so box wrote a redirect for a name it dropped"; fail=1 ;;
  esac

}

# ---- scenario: preinstalled --------------------------------------------------
# The state a box on k3s (servicelb), on a cloud provider, or with MetalLB installed by
# hand already has: LoadBalancer Services get addresses before box runs. box must find
# out by asking, install nothing, and leave the operator's address layer alone.
preinstalled() {
  install_metallb
  [ "$fail" = 0 ] || return 0
  pool=$MANUAL_POOL

  # The proof the cluster is in the state under test: a LoadBalancer answers before box runs.
  $K create namespace lb-check --dry-run=client -o yaml | $K apply -f - >/dev/null
  $K -n lb-check apply -f - >/dev/null <<'EOF'
apiVersion: v1
kind: Service
metadata:
  name: before-box
spec:
  type: LoadBalancer
  ports:
    - port: 80
EOF
  before_addr=""
  for i in $(seq 1 30); do
    before_addr=$($K -n lb-check get service before-box -o jsonpath='{.status.loadBalancer.ingress[0].ip}' 2>/dev/null || true)
    [ -n "$before_addr" ] && break
    sleep 1
  done
  $K delete namespace lb-check --wait=false >/dev/null
  [ -n "$before_addr" ] || { echo "the pre-installed MetalLB did not answer a LoadBalancer Service"; fail=1; }
  echo "  a LoadBalancer answers before box runs: ${before_addr}"

  # ---- a port in box's band, held by someone else -------------------------
  # The band is where the API server does not allocate, so the only way a port there
  # is taken is a Service that asked for it by number; box has to see it and pick
  # around it.
  $K create namespace port-holder --dry-run=client -o yaml | $K apply -f - >/dev/null
  $K -n port-holder apply -f - >/dev/null <<'EOF'
apiVersion: v1
kind: Service
metadata:
  name: holder
spec:
  type: NodePort
  ports:
    - port: 80
      nodePort: 30000
EOF
  held_port=$($K -n port-holder get service holder -o jsonpath='{.spec.ports[0].nodePort}' || true)
  [ "$held_port" = 30000 ] ||
    { echo "could not hold nodePort 30000 in another namespace (got ${held_port:-nothing})"; fail=1; }
  echo "  another namespace holds nodePort 30000 before box runs"

  # ---- bootstrap: box must use what answers ---------------------------------
  log "box bootstrap: the Gateway gets an address without MetalLB, so none is installed"
  if bootstrap "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1
  fi
  grep -qF "? MetalLB ${METALLB_CHART_VERSION}, unless the Gateway gets an address without it" "$WORK/bootstrap1.txt" ||
    { echo "the plan did not print MetalLB as conditional"; fail=1; }
  # The plan prints the question every run; what must not happen is the answer, or a foreign release.
  if grep -q "installing metallb" "$WORK/bootstrap1.txt"; then
    echo "box installed MetalLB beside the one that was already there"; fail=1
  fi
  if grep -q "= metallb" "$WORK/bootstrap1.txt"; then
    echo "box treated the pre-installed MetalLB as its own release"; fail=1
  fi
  pre_log=$(box_log bootstrap)
  grep -q "the Gateway already has an address: " "$pre_log" ||
    { echo "the Gateway's own address did not answer the question"; fail=1; }
  if grep -qE "^✓ MetalLB  " "$WORK/bootstrap1.txt"; then
    echo "MetalLB has a row on a run that installed none"; fail=1
  fi
  has_receipt "$WORK/bootstrap1.txt" || { echo "box did not report a healthy receipt"; fail=1; }
  # kind's cluster is not box's: bootstrap's apply proved its CNI enforces
  # NetworkPolicy before it installed an app, and the record keeps the answer.
  assert_netpol_proof "$WORK/bootstrap1.txt" "$WORK/cluster.yaml"
  # One wait for the run's Certificates, not one per host: a box whose names cannot
  # issue pays one CertificateTimeout for the run, and the Done line says how many
  # came Ready.
  cert_waits=$(grep -cE "^✓ certificates +[0-9]+ of [0-9]+" "$WORK/bootstrap1.txt" || true)
  [ "$cert_waits" = 1 ] ||
    { echo "configure printed ${cert_waits} certificate rows, want one for the run's hosts"; fail=1; }
  grep -qE "^✓ certificates +[0-9]+ of [0-9]+" "$WORK/bootstrap1.txt" ||
    { echo "configure's certificate row did not say how many of the run's hosts came Ready"; fail=1; }
  grep -qE "Certificates to be Ready" "$(box_log bootstrap)" ||
    { echo "the run log does not carry the certificate wait's budget"; fail=1; }
  # A port in the band was held by an unrelated Service, and box must not have picked it.
  assert_torrent_port "the port another Service already held"
  picked=$TORRENT_PORT
  [ "$picked" != 30000 ] ||
    { echo "box picked the nodePort the holder Service was created with"; fail=1; }

  # Nothing box owns was installed: no release, pool, advertisement or probe Service.
  [ "$(helm_revision metallb-system)" = 0 ] ||
    { echo "box created a metallb Helm release beside the one that was already there"; fail=1; }
  if $K -n metallb-system get ipaddresspool s5n-pool >/dev/null 2>&1; then
    echo "box created its own IPAddressPool beside the one that was already there"; fail=1
  fi
  if $K -n metallb-system get l2advertisement s5n-l2 >/dev/null 2>&1; then
    echo "box created its own L2Advertisement beside the one that was already there"; fail=1
  fi
  no_probe_service
  # The operator's pool is untouched: still its range, not the node's /32.
  pool_now=$($K -n metallb-system get ipaddresspool pre-existing-pool -o jsonpath='{.spec.addresses[0]}')
  [ "$pool_now" = "$pool" ] || { echo "box rewrote the pool it did not own: ${pool_now}"; fail=1; }

  # The Gateway's address comes from the pre-existing pool, and box has to have said so.
  lb_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}')
  gw_programmed=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.conditions[?(@.type=="Programmed")].status}')
  echo "  Gateway address: ${lb_addr} (Programmed ${gw_programmed})"
  [ -n "$lb_addr" ] || { echo "the Gateway has no address"; fail=1; }
  [ "$gw_programmed" = True ] || { echo "the Gateway is not Programmed"; fail=1; }
  grep -qF "the Gateway already has an address: ${lb_addr}; MetalLB and its address pool are not installed" "$pre_log" ||
    { echo "box did not say the Gateway's own address meant no MetalLB"; fail=1; }
  grep -qF "the Gateway answers on ${lb_addr}:80 (HTTP " "$pre_log" ||
    { echo "box did not report the reachability check on ${lb_addr}"; fail=1; }
  grep -qE "^✓ Envoy Gateway  ${lb_addr} · " "$WORK/bootstrap1.txt" ||
    { echo "the Gateway's row does not carry the address that answered"; fail=1; }
  python3 - "$lb_addr" "$pool" <<'PY' || fail=1
import ipaddress, sys
addr, pool = sys.argv[1], sys.argv[2]
first, last = pool.split("-")
if not (ipaddress.ip_address(first) <= ipaddress.ip_address(addr) <= ipaddress.ip_address(last)):
    print(f"the Gateway's address {addr} is not from the pool that was already there ({pool})")
    sys.exit(1)
PY

  # ---- TLS: a name that does not resolve gets the self-signed issuer ---------
  # No CoreDNS entry and a reserved TLD: configure resolves nothing and picks
  # s5n-selfsigned. -k is the honest client behaviour for a box nobody can reach.
  cert=s5n-tls-box-internal-example
  # Every name is self-signed for the same reason, so they are one row.
  grep -qE "^· certificates +self-signed for [0-9]+ hosts · does not resolve" "$WORK/bootstrap1.txt" ||
    { echo "configure did not report that the domain does not resolve, and chose self-signed";
      grep -E "self-signed" "$WORK/bootstrap1.txt" | head -3; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=120s ||
    { echo "the self-signed Certificate never became Ready"; fail=1; }
  cert_issuer=$($K -n s5n-gateway get certificate "$cert" -o jsonpath='{.spec.issuerRef.name}')
  [ "$cert_issuer" = s5n-selfsigned ] || { echo "the self-signed Certificate names issuer ${cert_issuer}"; fail=1; }
  # The production issuer was not touched by this scenario: no Pebble override.
  acme_server=$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.server}')
  [ "$acme_server" = "https://acme-v02.api.letsencrypt.org/directory" ] ||
    { echo "s5n-letsencrypt was pointed away from Let's Encrypt"; fail=1; }
  [ -z "$($K get clusterissuer s5n-letsencrypt -o jsonpath='{.spec.acme.skipTLSVerify}')" ] ||
    { echo "the production issuer skips ACME endpoint verification"; fail=1; }

  # ---- the anchor: the box root travels into the seedbox's namespace ---------
  # A self-signed host chains to one root box owns, copied into the seedbox's
  # namespace for an app fetching the login's OIDC documents from its own pod. The
  # ConfigMap carries the certificate and never a key.
  root_crt=$($K -n cert-manager get secret s5n-root-ca -o jsonpath='{.data.tls\.crt}' | base64 -d || true)
  [ -n "$root_crt" ] || { echo "the box root's Secret cert-manager/s5n-root-ca is empty or missing"; fail=1; }
  # Browsers are withdrawing trust from CA keys on P-256, so box writes a P-384 one.
  printf '%s\n' "$root_crt" >"$WORK/root-ca.pem"
  openssl x509 -in "$WORK/root-ca.pem" -noout -text 2>/dev/null | grep -q "ASN1 OID: secp384r1" ||
    { echo "the box root's key is not ECDSA P-384"; fail=1; }
  # A CA issuer over the root, not the bare self-signed one 0.3.0 shipped.
  [ "$($K get clusterissuer s5n-selfsigned -o jsonpath='{.spec.ca.secretName}' || true)" = s5n-root-ca ] ||
    { echo "s5n-selfsigned is not a CA issuer over s5n-root-ca"; fail=1; }
  anchor=$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null || true)
  [ -n "$anchor" ] || { echo "root's run did not write ConfigMap ${NS}/s5n-host-ca for a self-signed host"; fail=1; }
  same_cert "$anchor" "$root_crt" ||
    { echo "s5n-host-ca does not hold the box root's certificate"; fail=1; }
  anchor_keys=$($K -n "$NS" get configmap s5n-host-ca -o json 2>/dev/null |
    python3 -c 'import json,sys;print(",".join(sorted(json.load(sys.stdin).get("data",{}).keys())))' || true)
  [ "$anchor_keys" = ca.crt ] || { echo "s5n-host-ca carries ${anchor_keys}, want the key ca.crt alone"; fail=1; }
  printf '%s\n' "$anchor" >"$WORK/anchor-ca.pem"

  # The served certificate is the root's child, verified against that ConfigMap.
  # 0.3.0's shape would pass a naive check (the leaf was its own CA), so the leaf is
  # also compared with the root.
  echo | openssl s_client -connect "${lb_addr}:443" -servername "${DOMAIN}" -showcerts \
    >"$WORK/served-chain.pem" 2>/dev/null || true
  awk '/BEGIN CERTIFICATE/{n++} n==1' "$WORK/served-chain.pem" >"$WORK/served-leaf.pem"
  if [ ! -s "$WORK/served-leaf.pem" ]; then
    echo "openssl s_client through the Gateway returned no certificate"
    fail=1
  else
    echo "  served: $(openssl x509 -in "$WORK/served-leaf.pem" -noout -subject -issuer 2>/dev/null | tr '\n' ' ')"
    if openssl verify -CAfile "$WORK/anchor-ca.pem" "$WORK/served-leaf.pem" >"$WORK/verify.txt" 2>&1; then
      echo "  verify: $(cat "$WORK/verify.txt")"
    else
      echo "the certificate ${DOMAIN} serves does not verify against s5n-host-ca"
      cat "$WORK/verify.txt"
      fail=1
    fi
    if same_cert "$(cat "$WORK/served-leaf.pem")" "$root_crt"; then
      echo "the served certificate is the root itself, not a leaf signed by it"
      fail=1
    fi
  fi
  # A client that trusts nothing but the anchor gets the app's own answer.
  verified_code=$(https_get "$lb_addr" /sonarr/ping "$WORK/anchor-ca.pem" || true)
  echo "  HTTPS ${DOMAIN}/sonarr/ping with s5n-host-ca as the only anchor: ${verified_code}"
  [ "$verified_code" = 200 ] || { echo "the host did not answer 200 with s5n-host-ca as the only anchor"; fail=1; }

  https_code=$(https_get "$lb_addr" /sonarr/ping -)
  echo "  HTTPS ${DOMAIN}/sonarr/ping (self-signed): ${https_code}"
  [ "$https_code" = 200 ] || { echo "HTTPS did not answer 200 with the self-signed certificate"; fail=1; }
  http_code=$(curl -sS -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:80:${lb_addr}" "http://${DOMAIN}/sonarr/ping" || true)
  echo "  HTTP ${DOMAIN}/sonarr/ping: ${http_code}"
  [ "$http_code" = 301 ] || { echo "an app path on port 80 was not redirected"; fail=1; }
  # The host's port-80 listener carries no login, so the UI path gets the 301 too.
  http_ui=$(curl -sS -D "$WORK/preinstalled-http-headers" -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:80:${lb_addr}" "http://${DOMAIN}/sonarr/" || true)
  echo "  HTTP ${DOMAIN}/sonarr/: ${http_ui}"
  [ "$http_ui" = 301 ] || { echo "an app UI path on port 80 answered ${http_ui}, want the 301"; fail=1; }
  grep -qi "^location: https://${DOMAIN}/sonarr/" "$WORK/preinstalled-http-headers" ||
    { echo "the port-80 redirect on this host does not point at HTTPS"; fail=1; }

  # An app UI is never served unauthenticated: no cookie means the portal.
  unauth_headers="$WORK/preinstalled-unauth-headers.txt"
  unauth_code=$(curl -sS -k -o /dev/null -D "$unauth_headers" -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${lb_addr}" "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  unauth_location=$(grep -i '^location:' "$unauth_headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
  echo "  GET https://${DOMAIN}/sonarr/ without a cookie: ${unauth_code} -> ${unauth_location}"
  [ "$unauth_code" = 302 ] || { echo "an unauthenticated app path answered ${unauth_code}"; fail=1; }
  case "$unauth_location" in
    "https://${DOMAIN}/auth/"*) ;;
    *) echo "the redirect does not point at the portal: ${unauth_location}"; fail=1 ;;
  esac

  $K -n "$NS" wait --for=condition=Ready pod -l 'app.kubernetes.io/instance=s5n,s5n.io/app' --timeout=300s || fail=1

  # ---- the provider, on a self-signed box ----------------------------------
  # Nothing public signs this host, so root's configure copied the root into the namespace
  # and the pod trusts it with SSL_CERT_DIR. Ready on the first install is the whole
  # proof: qui does not start until it can read the discovery document.
  log "the provider on a self-signed host: the box root is the anchor"
  assert_oidc "$DOMAIN" qui QUI
  assert_oidc "$DOMAIN" autobrr AUTOBRR
  assert_oidc "$DOMAIN" filebrowser FILEBROWSER
  # The browser's side trusts s5n-host-ca alone, as it does after importing the box's root.
  log "the sign-in on a self-signed host: every client's OIDC round trips"
  oidc_login qui /qui /qui/api/auth/me "$lb_addr" "$WORK/anchor-ca.pem"
  oidc_refuses_another_login qui /qui "$lb_addr" "$WORK/anchor-ca.pem"
  oidc_login autobrr /autobrr /autobrr/api/auth/validate "$lb_addr" "$WORK/anchor-ca.pem"
  oidc_refuses_another_login autobrr /autobrr "$lb_addr" "$WORK/anchor-ca.pem"
  oidc_login filebrowser /filebrowser "/filebrowser/api/users?username=self" "$lb_addr" "$WORK/anchor-ca.pem"
  oidc_refuses_another_login filebrowser /filebrowser "$lb_addr" "$WORK/anchor-ca.pem"
  log "the front door on a self-signed host: the same three answers"
  assert_front_door "$lb_addr" "$WORK/anchor-ca.pem"

  # ---- a second bootstrap: still nothing installed -------------------------
  # box's MetalLB is not a release it can see, so the run asks the same question and
  # takes the same answer, with no install and no new revision.
  platform_state() {
    echo "releases=$(helm_revision envoy-gateway-system),$(helm_revision metallb-system),$(helm_revision "$NS")"
    echo "gatewayclass=$($K get gatewayclass eg -o json | platform_spec)"
    echo "gateway=$($K -n s5n-gateway get gateway s5n -o json | platform_spec)"
    echo "pool=$($K -n metallb-system get ipaddresspool pre-existing-pool -o json | platform_spec)"
    echo "l2=$($K -n metallb-system get l2advertisement pre-existing-l2 -o json | platform_spec)"
    echo "issuer-le=$($K get clusterissuer s5n-letsencrypt -o json | platform_spec)"
    echo "issuer-ss=$($K get clusterissuer s5n-selfsigned -o json | platform_spec)"
    for p in s5n-blessed-images s5n-granted-service s5n-granted-ids s5n-no-login-changes s5n-no-auth-routes; do
      echo "vap-${p}=$($K get validatingadmissionpolicy "$p" -o json | platform_spec)"
    done
    echo "s5n-system=$($K get namespace s5n-system -o json | platform_spec)"
  }
  platform_before=$(platform_state)
  grant_before=$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)
  values_before=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  rev1=$(revision)

  log "box bootstrap: a second run installs nothing either"
  if bootstrap "$WORK/bootstrap2.txt"; then
    cat "$WORK/bootstrap2.txt"
  else
    cat "$WORK/bootstrap2.txt"; fail=1
  fi
  grep -qF "the Gateway already has an address: " "$(box_log bootstrap)" ||
    { echo "the second run did not ask the same question"; fail=1; }
  if grep -q "installing metallb" "$WORK/bootstrap2.txt"; then
    echo "the second run installed MetalLB"; fail=1
  fi
  grep -q "nothing to change" "$WORK/bootstrap2.txt" || { echo "the second configure did not say nothing to change"; fail=1; }
  # The second run keeps the port the first one recorded.
  assert_torrent_port "after the second bootstrap" "$TORRENT_PORT"
  [ "$(helm_revision metallb-system)" = 0 ] ||
    { echo "the second run created a metallb Helm release"; fail=1; }
  if $K -n metallb-system get ipaddresspool s5n-pool >/dev/null 2>&1; then
    echo "the second run created box's pool"; fail=1
  fi
  no_probe_service
  platform_after=$(platform_state)
  if [ "$platform_after" != "$platform_before" ]; then
    echo "the second bootstrap touched the platform"
    echo "  before: ${platform_before}"
    echo "  after:  ${platform_after}"
    fail=1
  else
    echo "platform untouched: ${platform_after}"
  fi
  [ "$(sha256sum "$WORK/grant.yaml" | cut -d' ' -f1)" = "$grant_before" ] ||
    { echo "the second bootstrap rewrote the grant"; fail=1; }
  [ "$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)" = "$values_before" ] ||
    { echo "the second bootstrap rewrote the values file"; fail=1; }
  [ "$(revision)" = "$rev1" ] || { echo "the second bootstrap created a release revision"; fail=1; }


  # ---- a renewal keeps the anchor -------------------------------------------
  # Force a re-issue with the trigger box itself uses, the Issuing condition `cmctl
  # renew` sets, and prove the anchor did not move: a new leaf, one anchor, no pod
  # restarted.
  serial_before_renewal=$(tls_serial "$cert" || true)
  anchor_rv_before=$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.metadata.resourceVersion}' || true)
  $K -n s5n-gateway get certificate "$cert" -o json | python3 -c '
import json, sys
crt = json.load(sys.stdin)
conds = [c for c in crt["status"].get("conditions", []) if c["type"] != "Issuing"]
conds.append({"type": "Issuing", "status": "True", "reason": "ManuallyTriggered",
              "message": "Certificate re-issuance manually triggered",
              "observedGeneration": crt["metadata"]["generation"],
              "lastTransitionTime": "2026-01-01T00:00:00Z"})
print(json.dumps({"status": {"conditions": conds}}))' >"$WORK/cert-status.json"
  $K -n s5n-gateway patch certificate "$cert" --subresource=status --type=merge \
    -p "$(cat "$WORK/cert-status.json")" >/dev/null ||
    { echo "could not set the Issuing condition on ${cert}"; fail=1; }
  serial_after_renewal=""
  for i in $(seq 1 60); do
    serial_after_renewal=$(tls_serial "$cert" || true)
    [ -n "$serial_after_renewal" ] && [ "$serial_after_renewal" != "$serial_before_renewal" ] && break
    sleep 2
  done
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=120s || fail=1
  [ -n "$serial_after_renewal" ] && [ "$serial_after_renewal" != "$serial_before_renewal" ] ||
    { echo "the forced renewal did not produce a new serial (was ${serial_before_renewal})"; fail=1; }
  echo "  renewal serial: ${serial_before_renewal} -> ${serial_after_renewal}"
  same_cert "$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' || true)" "$anchor" ||
    { echo "the anchor's certificate changed with the renewal"; fail=1; }
  [ "$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.metadata.resourceVersion}' || true)" = "$anchor_rv_before" ] ||
    { echo "the anchor ConfigMap was rewritten by a renewal"; fail=1; }
  # And the Gateway serves the new leaf, still verifying against that anchor.
  served_serial=""
  for i in $(seq 1 30); do
    echo | openssl s_client -connect "${lb_addr}:443" -servername "${DOMAIN}" -showcerts \
      >"$WORK/renewed-chain.pem" 2>/dev/null || true
    awk '/BEGIN CERTIFICATE/{n++} n==1' "$WORK/renewed-chain.pem" >"$WORK/renewed-leaf.pem"
    served_serial=$(openssl x509 -in "$WORK/renewed-leaf.pem" -noout -serial 2>/dev/null | sed 's/^serial=//' || true)
    [ "$served_serial" = "$serial_after_renewal" ] && break
    sleep 2
  done
  [ "$served_serial" = "$serial_after_renewal" ] ||
    { echo "the Gateway still serves serial ${served_serial}, want the renewed ${serial_after_renewal}"; fail=1; }
  openssl verify -CAfile "$WORK/anchor-ca.pem" "$WORK/renewed-leaf.pem" >"$WORK/verify2.txt" 2>&1 ||
    { echo "the renewed certificate does not verify against the unchanged anchor"; cat "$WORK/verify2.txt"; fail=1; }

  # ---- a record appears before the certificate moves: the anchor stays -------
  # The operator adds the DNS record and runs `box apply` before `box configure`, so the
  # host still serves the certificate configure wrote and the anchor must stay: an apply
  # that followed DNS once took it away and every restarted app stopped trusting
  # the login.
  log "a public record and an apply: the anchor stays until the certificate moves"
  cat >"$WORK/dns-window" <<EOF
192.0.2.10 ${DOMAIN} ${PLEX_HOST} ${SEERR_HOST} ${PBH_HOST} ${JELLYFIN_HOST}
EOF
  anchor_rv_window=$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.metadata.resourceVersion}')
  if "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --dns-file "$WORK/dns-window" --paths-in-node --record "$WORK/cluster.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-dns-window.txt" 2>&1; then
    cat "$WORK/apply-dns-window.txt"
  else
    cat "$WORK/apply-dns-window.txt"; fail=1
  fi
  grep -qF "nothing to change" "$WORK/apply-dns-window.txt" ||
    { echo "the apply over a self-signed host had work to do"; fail=1; }
  # The record carried the proof bootstrap's apply made.
  assert_no_netpol_proof "$WORK/apply-dns-window.txt"
  [ "$($K -n s5n-gateway get certificate "$cert" -o jsonpath='{.spec.issuerRef.name}')" = s5n-selfsigned ] ||
    { echo "the host's Certificate moved to another issuer without configure"; fail=1; }
  same_cert "$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' || true)" "$anchor" ||
    { echo "a public DNS answer moved the anchor while the host still served box's own certificate"; fail=1; }
  [ "$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.metadata.resourceVersion}')" = "$anchor_rv_window" ] ||
    { echo "the anchor ConfigMap was rewritten by an apply that saw a public record"; fail=1; }
  echo "  s5n-host-ca untouched: the certificate is still self-signed"

  # ---- an upgraded box: a leaf from 0.3.0's bare self-signed issuer ----------
  # 0.3.0 shipped s5n-selfsigned as `selfSigned: {}`, so every host certificate was
  # its own CA. This recreates that state by hand, under box's own field manager, as
  # an installed 0.3.0 box has it -- which is what lets the next apply take the field.
  if $K apply --server-side --field-manager=box --force-conflicts -f - >/dev/null <<'EOF'
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: s5n-selfsigned
  labels:
    app.kubernetes.io/part-of: s5n
    app.kubernetes.io/managed-by: box
spec:
  selfSigned: {}
EOF
  then :; else echo "could not restore the 0.3.0 self-signed issuer"; fail=1; fi
  [ -z "$($K get clusterissuer s5n-selfsigned -o jsonpath='{.spec.ca}' || true)" ] ||
    { echo "the hand-made 0.3.0 issuer still names a CA"; fail=1; }
  $K -n s5n-gateway delete secret "$cert" --ignore-not-found >/dev/null ||
    { echo "could not delete the certificate's Secret for the 0.3.0 shape"; fail=1; }
  serial_old_shape=""
  for i in $(seq 1 60); do
    serial_old_shape=$(tls_serial "$cert" || true)
    [ -n "$serial_old_shape" ] && break
    sleep 2
  done
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s ||
    { echo "the 0.3.0-shaped certificate never came back"; fail=1; }
  old_shape_ca=$($K -n s5n-gateway get secret "$cert" -o jsonpath='{.data.ca\.crt}' | base64 -d || true)
  old_shape_leaf=$($K -n s5n-gateway get secret "$cert" -o jsonpath='{.data.tls\.crt}' | base64 -d || true)
  same_cert "$old_shape_ca" "$old_shape_leaf" ||
    { echo "the hand-made certificate is not its own CA, so this is not the 0.3.0 shape"; fail=1; }
  echo "  pre-upgrade leaf is its own CA (serial ${serial_old_shape})"

  log "box bootstrap: an upgraded box's host certificate is re-issued from the root"
  if bootstrap "$WORK/bootstrap-upgrade.txt"; then
    cat "$WORK/bootstrap-upgrade.txt"
  else
    cat "$WORK/bootstrap-upgrade.txt"; fail=1
  fi
  grep -qF "re-issued from box's root" "$WORK/bootstrap-upgrade.txt" ||
    { echo "box did not report re-issuing the host certificate"; fail=1; }
  [ "$($K get clusterissuer s5n-selfsigned -o jsonpath='{.spec.ca.secretName}' || true)" = s5n-root-ca ] ||
    { echo "bootstrap did not restore s5n-selfsigned as a CA issuer"; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s || fail=1
  serial_after_upgrade=$(tls_serial "$cert" || true)
  [ -n "$serial_after_upgrade" ] && [ "$serial_after_upgrade" != "$serial_old_shape" ] ||
    { echo "the host certificate was not re-issued after the upgrade (still ${serial_after_upgrade})"; fail=1; }
  same_cert "$($K -n s5n-gateway get secret "$cert" -o jsonpath='{.data.ca\.crt}' | base64 -d || true)" "$root_crt" ||
    { echo "the re-issued certificate does not chain to the box root"; fail=1; }
  echo "  upgraded serial: ${serial_old_shape} -> ${serial_after_upgrade}, chained to s5n-root-ca"

  # ---- an upgraded box: the previous release's ECDSA P-256 root --------------
  # box writes a P-384 root now, so a box whose root is on another key gets a new
  # root once: this run re-issues every self-signed host from it and rewrites the
  # anchor. Put the old key back the way the previous release left it, then let one
  # bootstrap move the root.
  log "the previous release's root: an ECDSA P-256 key"
  $K -n cert-manager patch certificate s5n-root-ca --type=merge \
    -p '{"spec":{"privateKey":{"size":256}}}' >/dev/null ||
    { echo "could not put the root's Certificate back on P-256"; fail=1; }
  $K -n cert-manager delete secret s5n-root-ca --ignore-not-found >/dev/null ||
    { echo "could not delete the root's Secret to re-make it on P-256"; fail=1; }
  p256_root=""
  for i in $(seq 1 90); do
    p256_root=$($K -n cert-manager get secret s5n-root-ca -o jsonpath='{.data.tls\.crt}' 2>/dev/null | base64 -d || true)
    [ -n "$p256_root" ] && break
    sleep 2
  done
  [ -n "$p256_root" ] || { echo "the P-256 root never came back"; fail=1; }
  printf '%s\n' "$p256_root" >"$WORK/root-ca-p256.pem"
  openssl x509 -in "$WORK/root-ca-p256.pem" -noout -text 2>/dev/null | grep -q "ASN1 OID: prime256v1" ||
    { echo "the simulated previous root is not ECDSA P-256"; fail=1; }
  # A host issued from that root is what the upgrade has to move.
  $K -n s5n-gateway delete secret "$cert" --ignore-not-found >/dev/null ||
    { echo "could not delete the host's Secret to issue it from the P-256 root"; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s ||
    { echo "the host certificate never came back from the P-256 root"; fail=1; }
  same_cert "$($K -n s5n-gateway get secret "$cert" -o jsonpath='{.data.ca\.crt}' | base64 -d || true)" "$p256_root" ||
    { echo "the host certificate is not a child of the P-256 root"; fail=1; }
  echo "  a host certificate chains to the P-256 root"

  log "box bootstrap: the root is re-keyed to P-384 and the host follows it"
  if bootstrap "$WORK/bootstrap-rekey.txt"; then
    cat "$WORK/bootstrap-rekey.txt"
  else
    cat "$WORK/bootstrap-rekey.txt"; fail=1
  fi
  grep -qF "its key was P-256" "$WORK/bootstrap-rekey.txt" ||
    { echo "box did not report replacing the P-256 root"; fail=1; }
  grep -qF "box's root: P-384, replacing its P-256 key" "$WORK/bootstrap-rekey.txt" ||
    { echo "the plan did not name the root's replacement"; fail=1; }
  rekey_root=$($K -n cert-manager get secret s5n-root-ca -o jsonpath='{.data.tls\.crt}' | base64 -d || true)
  printf '%s\n' "$rekey_root" >"$WORK/root-ca-rekeyed.pem"
  openssl x509 -in "$WORK/root-ca-rekeyed.pem" -noout -text 2>/dev/null | grep -q "ASN1 OID: secp384r1" ||
    { echo "the root is not ECDSA P-384 after the upgrade"; fail=1; }
  [ "$rekey_root" != "$p256_root" ] ||
    { echo "bootstrap kept the P-256 root"; fail=1; }
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$cert" --timeout=180s || fail=1
  serial_after_rekey=$(tls_serial "$cert" || true)
  [ -n "$serial_after_rekey" ] && [ "$serial_after_rekey" != "$serial_after_upgrade" ] ||
    { echo "the host certificate was not re-issued after the re-key (still ${serial_after_rekey})"; fail=1; }
  same_cert "$($K -n s5n-gateway get secret "$cert" -o jsonpath='{.data.ca\.crt}' | base64 -d || true)" "$rekey_root" ||
    { echo "the host certificate does not chain to the P-384 root"; fail=1; }
  same_cert "$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' || true)" "$rekey_root" ||
    { echo "the anchor was not rewritten to the P-384 root"; fail=1; }
  echo "  re-keyed serial: ${serial_after_upgrade} -> ${serial_after_rekey}, chained to the P-384 root"

  # ---- an upgraded box: the Arr's stored qBittorrent password is cleared -----
  # The previous release's wiring wrote its own copy of the password into every Arr's
  # client. Both credential fields are now owned as empty, so the Job clears the
  # stored copy. Measured the only way an API allows: put a password back through
  # Sonarr's endpoint, run the Job, read the client again.
  log "an upgraded box: the Arr's stored qBittorrent password is cleared"
  sonarr_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.sonarr-apikey}' 2>/dev/null | base64 -d || true)
  [ -n "$sonarr_key" ] || { echo "the release Secret has no sonarr API key"; fail=1; }
  $K -n "$NS" exec sonarr-0 -- curl -s -H "X-Api-Key: ${sonarr_key}" \
    "http://localhost:8989/sonarr/api/v3/downloadclient" >"$WORK/sonarr-before-upgrade.json" 2>/dev/null || true
  sonarr_client_id=$(python3 - "$WORK/sonarr-before-upgrade.json" "$WORK/sonarr-with-password.json" <<'PYSEED'
import json, sys
clients = json.load(open(sys.argv[1], encoding="utf-8"))
qbit = [c for c in clients if str(c.get("implementation", "")).lower() == "qbittorrent"]
if len(qbit) != 1:
    sys.exit("sonarr holds %d qBittorrent clients, want 1" % len(qbit))
body = qbit[0]
for field in body.get("fields") or []:
    if field.get("name") == "username":
        field["value"] = "admin"
    if field.get("name") == "password":
        field["value"] = "left-over-password"
with open(sys.argv[2], "w", encoding="utf-8") as out:
    json.dump(body, out)
print(body.get("id", ""))
PYSEED
  ) || true
  [ -n "$sonarr_client_id" ] || { echo "could not read Sonarr's qBittorrent client id"; fail=1; }
  seeded=$($K -n "$NS" exec -i sonarr-0 -- curl -s -o /dev/null -w '%{http_code}' \
    -X PUT -H "X-Api-Key: ${sonarr_key}" -H 'Content-Type: application/json' \
    --data-binary @- "http://localhost:8989/sonarr/api/v3/downloadclient/${sonarr_client_id}?forceSave=true" \
    2>/dev/null <"$WORK/sonarr-with-password.json" || true)
  echo "  PUT the previous release's credentials back into Sonarr's client ${sonarr_client_id}: ${seeded}"
  # Sonarr answers 202 Accepted on a download client PUT, not 200.
  case "$seeded" in
    200 | 201 | 202 | 204) ;;
    *) echo "Sonarr refused the seeded download client: ${seeded}"; fail=1 ;;
  esac

  # What the Arr answers for a set privacy field, so the empty form after the Job means something.
  $K -n "$NS" exec sonarr-0 -- curl -s -H "X-Api-Key: ${sonarr_key}" \
    "http://localhost:8989/sonarr/api/v3/downloadclient" >"$WORK/sonarr-seeded.json" 2>/dev/null || true
  python3 - "$WORK/sonarr-seeded.json" <<'PYSEEDREAD' || fail=1
import json, sys
clients = json.load(open(sys.argv[1], encoding="utf-8"))
qbit = [c for c in clients if str(c.get("implementation", "")).lower() == "qbittorrent"]
fields = {f.get("name"): f.get("value") for f in (qbit[0].get("fields") or [])} if qbit else {}
print("  Sonarr's client with the password set: username %r, password %r"
      % (fields.get("username"), fields.get("password")))
if not fields.get("password"):
    sys.exit("the seeded password did not take: the Arr answers %r" % (fields.get("password"),))
PYSEEDREAD

  rerun_wiring "$WORK/rerun-upgrade.txt" || fail=1
  upgrade_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='sonarr/downloadclient'][0]" 2>/dev/null || echo missing)
  echo "  sonarr/downloadclient after the upgrade run: ${upgrade_detail}"
  [ "$upgrade_detail" = updated ] ||
    { echo "the Job did not rewrite the Arr's download client: the stored password was left in place"; fail=1; }

  $K -n "$NS" exec sonarr-0 -- curl -s -H "X-Api-Key: ${sonarr_key}" \
    "http://localhost:8989/sonarr/api/v3/downloadclient" >"$WORK/sonarr-after-upgrade.json" 2>/dev/null || true
  # A set password comes back as its mask and an empty one as empty: no plaintext is left.
  if python3 - "$WORK/sonarr-after-upgrade.json" <<'PYCHECK'
import json, sys
clients = json.load(open(sys.argv[1], encoding="utf-8"))
qbit = [c for c in clients if str(c.get("implementation", "")).lower() == "qbittorrent"]
if len(qbit) != 1:
    sys.exit("sonarr holds %d qBittorrent clients, want 1" % len(qbit))
fields = {f.get("name"): f.get("value") for f in qbit[0].get("fields") or []}
password = fields.get("password")
print("  Sonarr's client after the upgrade: username %r, password %r"
      % (fields.get("username"), password))
if fields.get("username") or password not in (None, ""):
    print("  Sonarr still holds a credential: the Job's empty owned fields did not reach it")
    sys.exit(1)
sys.exit(0)
PYCHECK
  then :; else fail=1; fi

  # ---- the no-DNS card, then the move to an issued certificate --------------
  # Run 1 had no DNS answers: configure installed self-signed certificates and its final
  # card said per host that the name has no record and a re-run moves it.
  log "the no-DNS final card names every host and its record"
  cert=$(host_cert "$DOMAIN")
  app_cert=$(host_cert "$SEERR_HOST")
  # Every name this scenario installs for, and each one's Certificate. The move to
  # ACME is asserted on all of them: a name left out of the cluster's DNS never
  # issues, and the install stays green while it serves its self-signed one.
  hosts=("$DOMAIN" "$PLEX_HOST" "$SEERR_HOST" "$PBH_HOST" "$JELLYFIN_HOST")
  certs=()
  for host in "${hosts[@]}"; do certs+=("$(host_cert "$host")"); done
  # What the run leaves: one to-finish block, a row per thing, and the command that clears it.
  rows_of "$WORK/bootstrap1.txt" >"$WORK/bootstrap1-rows.txt"
  grep -qxF "! to finish" "$WORK/bootstrap1.txt" ||
    { echo "the run left no to-finish block:"; tail -6 "$WORK/bootstrap1.txt"; fail=1; }
  no_dns_lines=$(grep -c "add a DNS record for" "$WORK/bootstrap1-rows.txt" || true)
  [ "$no_dns_lines" = 1 ] ||
    { echo "the final card prints ${no_dns_lines:-no} no-DNS rows, want one naming every host:";
      grep "DNS record" "$WORK/bootstrap1.txt" || true; fail=1; }
  no_dns_line=$(grep "add a DNS record for" "$WORK/bootstrap1-rows.txt" | head -1 || true)
  for host in "${hosts[@]}"; do
    case "$no_dns_line" in
      *"$host"*) ;;
      *) echo "the one no-DNS row does not name ${host}: ${no_dns_line}"; fail=1 ;;
    esac
  done
  case "$no_dns_line" in
    *"box configure"*) ;;
    *) echo "the no-DNS row does not name the command that moves them: ${no_dns_line}"; fail=1 ;;
  esac
  $K -n s5n-gateway wait --for=condition=Ready "certificate/$app_cert" --timeout=120s ||
    { echo "the app host's self-signed Certificate never became Ready"; fail=1; }
  [ "$($K -n s5n-gateway get certificate "$app_cert" -o jsonpath='{.spec.issuerRef.name}')" = s5n-selfsigned ] ||
    { echo "the app host's Certificate is not self-signed on a box with no records"; fail=1; }
  old_serial=$(tls_serial "$cert")
  old_app_serial=$(tls_serial "$app_cert")
  echo "  self-signed serials: ${DOMAIN} ${old_serial}, ${SEERR_HOST} ${old_app_serial}"
  # The serial every name holds before the move, so the assertion after is per name.
  : >"$WORK/serials-before.txt"
  for name in "${certs[@]}"; do printf '%s %s\n' "$name" "$(tls_serial "$name")" >>"$WORK/serials-before.txt"; done

  # --dns-file is the test's own answer for the host's resolver: one file for every
  # name, a public address, so configure's rule (public answer -> Let's Encrypt) has
  # something real to decide on. Pebble and cert-manager resolve through CoreDNS.
  log "a record exists: configure again moves the same hosts to Let's Encrypt"
  cat >"$WORK/dns" <<EOF
192.0.2.10 ${DOMAIN} ${PLEX_HOST} ${SEERR_HOST} ${PBH_HOST} ${JELLYFIN_HOST}
EOF
  install_pebble
  [ "$fail" = 0 ] || return 0
  # Pebble's root is this scenario's anchor: an ACME Secret carries no ca.crt.
  CA_ARGS=(--ca-file "$WORK/pebble-root.pem")
  # Every name the install serves: one missing from CoreDNS never validates.
  patch_coredns "$lb_addr" "${hosts[@]}" ||
    { echo "could not patch CoreDNS for the box's names"; fail=1; }
  ACME_ARGS=(--acme-server "https://pebble.pebble.svc:14000/dir")
  DNS_ARGS=(--dns-file "$WORK/dns")
  log "box bootstrap: the names answer now, so the same certificates are issued"
  if bootstrap "$WORK/bootstrap3.txt"; then
    cat "$WORK/bootstrap3.txt"
  else
    cat "$WORK/bootstrap3.txt"; fail=1
  fi
  # One row for the names the move is about: all five resolve to one address.
  grep -qE "^· certificates +Let's Encrypt for 5 hosts · resolves to 192\.0\.2\.10$" "$WORK/bootstrap3.txt" ||
    { echo "configure did not move the box's names to Let's Encrypt";
      grep -E "^· (certificates|[a-z.]+ +Let's)" "$WORK/bootstrap3.txt" | head -3; fail=1; }
  if grep -qE "add a DNS record for" "$WORK/bootstrap3.txt"; then
    echo "the card still says a name has no record after the record was added"
    fail=1
  fi
  # Every name the move re-issued, not two: Ready means Ready for the current
  # generation (a previous certificate's Ready made this look done once), and the
  # serial is polled because issuance is asynchronous.
  for name in "${certs[@]}"; do
    got=$($K -n s5n-gateway get certificate "$name" -o jsonpath='{.spec.issuerRef.name}')
    [ "$got" = s5n-letsencrypt ] || { echo "${name} still names issuer ${got}"; fail=1; }
    was=$(awk -v n="$name" '$1 == n {print $2}' "$WORK/serials-before.txt")
    new_serial=""
    for _ in $(seq 1 60); do
      new_serial=$(tls_serial "$name")
      [ -n "$new_serial" ] && [ "$new_serial" != "$was" ] && break
      sleep 2
    done
    echo "  ${name}: serial ${was} -> ${new_serial:-none}"
    if [ -z "$new_serial" ] || [ "$new_serial" = "$was" ]; then
      echo "the certificate ${name} serves was not re-issued: the name has no answer in the cluster's DNS, so its challenge cannot validate"
      fail=1
      continue
    fi
    $K -n s5n-gateway wait --for=condition=Ready "certificate/$name" --timeout=60s ||
      { echo "${name} was re-issued but is not Ready"; fail=1; }
  done

  # --ca-file is the anchor's only source: an ACME Secret carries no ca.crt.
  same_cert "$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null || true)" \
    "$(cat "$WORK/pebble-root.pem")" ||
    { echo "the anchor after the move is not the one --ca-file gave"; fail=1; }

  # --ca-file is the same writer with another source, for the one mode with nothing
  # to copy. A configure run without the flag takes the ConfigMap away again, so the flag
  # feeds the product path rather than adding a test-only one.
  $K -n "$NS" delete configmap s5n-host-ca --ignore-not-found >/dev/null
  log "box configure --ca-file: an ACME host's anchor comes from the file"
  started=$(date +%s)
  if configure "$WORK/configure-ca.txt" --ca-file "$WORK/pebble-root.pem"; then
    grep -qE "^✓ host CA +written +box's root certificate$" "$WORK/configure-ca.txt" ||
      { echo "box did not report writing the anchor from --ca-file"; cat "$WORK/configure-ca.txt"; fail=1; }
  else
    cat "$WORK/configure-ca.txt"; fail=1
  fi
  configure_took "with --ca-file" $(( $(date +%s) - started ))
  same_cert "$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null || true)" \
    "$(cat "$WORK/pebble-root.pem")" ||
    { echo "--ca-file did not reach ${NS}/s5n-host-ca"; fail=1; }
  log "box configure: an ACME host's anchor goes again"
  # Without the dev flag: a public host carries no anchor.
  CA_ARGS=()
  started=$(date +%s)
  if configure "$WORK/configure-noca.txt"; then :; else cat "$WORK/configure-noca.txt"; fail=1; fi
  configure_took "without --ca-file" $(( $(date +%s) - started ))
  if $K -n "$NS" get configmap s5n-host-ca >/dev/null 2>&1; then
    echo "the anchor survived a configure run without --ca-file on an ACME host"; fail=1
  fi
  https_code=$(https_get "$lb_addr" /sonarr/ping "$WORK/pebble-root.pem")
  echo "  HTTPS ${DOMAIN}/sonarr/ping with Pebble's CA: ${https_code}"
  [ "$https_code" = 200 ] || { echo "HTTPS did not answer 200 with Pebble's CA after the move"; fail=1; }
  seerr_https=$(curl -sS -L -o /dev/null -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${lb_addr}" --cacert "$WORK/pebble-root.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  HTTPS ${SEERR_HOST}/ with Pebble's CA (following Seerr's redirect): ${seerr_https}"
  [ "$seerr_https" = 200 ] || { echo "the app host did not serve the issued certificate"; fail=1; }

  # The holder Service was this scenario's setup, not part of the install.
  $K delete namespace port-holder --wait=false >/dev/null 2>&1 || true
}

# ---- scenario: foreign-gateway ----------------------------------------------
# NGINX Gateway Fabric v2: one Deployment plus a data-plane pod per Gateway, its
# chart creating GatewayClass `nginx`. box supports Envoy Gateway alone (logins are
# checked at the edge by one provider through Envoy's SecurityPolicy), so an Accepted
# foreign class is a refusal that names class and controller and writes nothing.
foreign_gateway() {
  log "Gateway API ${GATEWAY_API_VERSION} (the standard channel NGINX Gateway Fabric is built against)"
  $K apply -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/${GATEWAY_API_VERSION}/standard-install.yaml" >/dev/null

  log "NGINX Gateway Fabric ${NGF_VERSION}, not through box"
  $HELM upgrade --install ngf oci://ghcr.io/nginx/charts/nginx-gateway-fabric \
    --version "${NGF_VERSION}" -n nginx-gateway --create-namespace --wait --timeout 5m >/dev/null
  accepted=""
  for i in $(seq 1 60); do
    accepted=$($K get gatewayclass nginx -o jsonpath='{.status.conditions[?(@.type=="Accepted")].status}' 2>/dev/null || true)
    [ "$accepted" = True ] && break
    sleep 2
  done
  [ "$accepted" = True ] || { echo "the NGINX Gateway Fabric GatewayClass was never Accepted, so the scenario proves nothing"; fail=1; return 0; }

  # ---- bootstrap: box refuses the cluster ----------------------------------
  log "box bootstrap: a foreign Gateway implementation is refused, and nothing is written"
  if bootstrap "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
    echo "box bootstrap accepted a cluster whose only GatewayClass is NGINX Gateway Fabric's"
    fail=1
  else
    cat "$WORK/bootstrap1.txt"
  fi
  grep -qF 'GatewayClass "nginx" (controller gateway.nginx.org/nginx-gateway-controller) is Accepted, but box supports only Envoy Gateway' "$WORK/bootstrap1.txt" ||
    { echo "box did not refuse the foreign class with the decided wording"; fail=1; }

  # Nothing was written: no record, no namespace, no GatewayClass, no release, no Gateway.
  [ ! -e "$WORK/cluster.yaml" ] || { echo "box wrote the cluster record on a refused cluster"; fail=1; }
  for ns in "$NS" s5n-system s5n-gateway envoy-gateway-system metallb-system; do
    if $K get namespace "$ns" >/dev/null 2>&1; then
      echo "box created namespace ${ns} on a refused cluster"; fail=1
    fi
  done
  if $K get gatewayclass eg >/dev/null 2>&1; then
    echo "box created GatewayClass eg beside the foreign implementation"; fail=1
  fi
  releases=$($HELM list -A -o json 2>/dev/null || echo '[]')
  echo "  helm releases: ${releases}"
  python3 - "$releases" <<'PY' || fail=1
import json, sys
rels = json.loads(sys.argv[1]) if sys.argv[1].strip() else []
names = {r["name"] for r in rels}
for want in ("envoy-gateway", "metallb"):
    if want in names:
        print(f"box installed the {want} release on a refused cluster")
        sys.exit(1)
PY

  # The operator's implementation is untouched: same controller, still its own class.
  class_controller=$($K get gatewayclass nginx -o jsonpath='{.spec.controllerName}')
  class_manager=$($K get gatewayclass nginx -o jsonpath='{.metadata.labels.app\.kubernetes\.io/managed-by}')
  [ "$class_controller" = gateway.nginx.org/nginx-gateway-controller ] || { echo "box rewrote the class controller"; fail=1; }
  [ "$class_manager" != box ] || { echo "box labelled the operator's GatewayClass as its own"; fail=1; }

  # ---- a second bootstrap: the same refusal, still nothing written ----------
  # No record was written, so a re-run decides from the cluster alone.
  log "box bootstrap: the refusal is the same on a re-run"
  if bootstrap "$WORK/bootstrap2.txt"; then
    cat "$WORK/bootstrap2.txt"
    echo "a second bootstrap accepted the foreign implementation"; fail=1
  else
    cat "$WORK/bootstrap2.txt"
  fi
  grep -qF 'box supports only Envoy Gateway' "$WORK/bootstrap2.txt" ||
    { echo "the second run did not refuse the foreign class"; fail=1; }
  [ ! -e "$WORK/cluster.yaml" ] || { echo "the second run wrote the cluster record"; fail=1; }
}

# ---- scenario: update -------------------------------------------------------
# `box update` on a real cluster, where one app's new image cannot start: box must put
# that app back on the image it ran (pods gone, config restored, a hold naming it),
# leave the other app moved and the release at the new version. A re-apply keeps the
# hold, a release pinning another image lapses it, `box rollback --pin` restores the
# newest copy as an ordinary values pin, and `box apply` keeps the installed release
# while copying sonarr before a pin moves it.
#
# Three images are not in any chart: a sonarr that rewrites a snapshot-globbed file and
# exits (B), prowlarr's own image retagged (B), sonarr's own image retagged (C). A
# built or retagged image has no digest, so those releases pin by tag alone -- the
# shape a hold and a step must read for a tag-only release to move or lapse.

# The two new releases' tags: the built one carries this checkout's id, in the machine's store.
BROKEN_TAG="e2e-broken-${E2E_ID}"
MOVED_TAG=e2e-moved
RESTORED_TAG=e2e-restored
# What the operator pins sonarr to by hand, so the app `box apply` moves comes back healthy.
APPLIED_TAG=e2e-applied
# busybox 1.37.0, the base of release B's sonarr image: a migration that cannot serve.
BUSYBOX_VERSION=1.37.0
BUSYBOX_IMAGE=${BUSYBOX_IMAGE:-busybox:${BUSYBOX_VERSION}@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec}  # renovate: datasource=docker
# The line release A's config.xml carries (a file the catalog's snapshot globs name),
# and what the failing image writes instead: only box's copy can hold the first and
# none of the second.
MARKER='<!-- s5n-e2e-update-marker -->'
BROKEN_WROTE='s5n-e2e-broken-image-rewrote-this'

# next_patch <version>: the next patch, which is what an image-only chart is published as.
next_patch() {
  python3 -c 'import sys; v = sys.argv[1].split("."); v[-1] = str(int(v[-1]) + 1); print(".".join(v))' "$1"
}

# variant_pin <app>: "repository tag digest" from this tree's variants.yaml, the image release A runs.
variant_pin() {
  python3 - "$1" <<'PY'
import re, sys
app, cur, pin = sys.argv[1], None, {}
for line in open("charts/s5n/variants.yaml"):
    head = re.match(r'^([A-Za-z0-9_.-]+):\s*$', line)
    if head:
        cur = head.group(1)
        continue
    if cur != app:
        continue
    m = re.match(r'^\s+(\w+):\s*"?([^"\s]*)"?\s*$', line)
    if m:
        pin.setdefault(m.group(1), m.group(2))
if not pin.get("repository") or not pin.get("tag"):
    sys.exit("charts/s5n/variants.yaml names no default image for " + app)
print(pin["repository"], pin["tag"], pin.get("digest", ""))
PY
}

# chart_image <app>: the chart's pin as one reference a pod and a docker run both take.
chart_image() {
  variant_pin "$1" |
    awk '{ if ($3 != "") printf "%s:%s@%s\n", $1, $2, $3; else printf "%s:%s\n", $1, $2 }'
}

# repin_variant <variants.yaml> <app> <tag>: one app's default variant names a tag in
# its own repository and no digest -- the repository stays, because a hold puts an app
# back by tag and digest a snapshot recorded and the chart supplies the repository.
repin_variant() {
  python3 - "$1" "$2" "$3" <<'PY'
import re, sys
path, app, tag = sys.argv[1], sys.argv[2], sys.argv[3]
out, cur = [], None
for line in open(path):
    head = re.match(r'^([A-Za-z0-9_.-]+):\s*$', line)
    if head:
        cur = head.group(1)
    m = re.match(r'^(\s+)(tag|digest):', line)
    if cur == app and m:
        if m.group(2) == "tag":
            out.append('%stag: "%s"\n' % (m.group(1), tag))
        continue
    out.append(line)
open(path, "w").write("".join(out))
PY
}

# update_chart <dest> <version> <app> <tag> [...] : this tree's chart at another version, re-pinned.
update_chart() {
  local dest=$1 version=$2
  shift 2
  rm -rf "$dest"
  cp -R charts/s5n "$dest"
  sed -i "s/^version: .*/version: ${version}/" "$dest/Chart.yaml"
  while [ "$#" -gt 0 ]; do
    repin_variant "$dest/variants.yaml" "$1" "$2"
    shift 2
  done
  helm package "$dest" --destination "$WORK/charts" >/dev/null
  helm push "$WORK/charts/s5n-${version}.tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
  sign_chart "$version" || return 1
  echo "  published s5n ${version}"
}

# vintage_chart <version>: this tree's chart as a release published before platform.yaml.
vintage_chart() {
  local version=$1 dest="$WORK/chart-vintage"
  rm -rf "$dest"
  cp -R charts/s5n "$dest"
  sed -i "s/^version: .*/version: ${version}/" "$dest/Chart.yaml"
  rm -f "$dest/platform.yaml"
  helm package "$dest" --destination "$WORK/charts" >/dev/null
  helm push "$WORK/charts/s5n-${version}.tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
  sign_chart "$version" || return 1
  echo "  published s5n ${version} without platform.yaml, as a release from before the platform layer"
}

# pod_image <pod>: the image reference the pod's app container runs.
pod_image() {
  $K -n "$NS" get pod "$1" -o jsonpath='{.spec.containers[0].image}' 2>/dev/null || true
}

# wait_image_ready <pod> <image>: the step that puts an app back re-renders the
# release and the StatefulSet replaces the pod, so image and readiness arrive after
# the command; a deadline, never a bare sleep.
wait_image_ready() {
  local pod=$1 want=$2 got="" ready="" i
  for i in $(seq 1 150); do
    got=$(pod_image "$pod") || true
    ready=$($K -n "$NS" get pod "$pod" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null) || true
    if [ "$got" = "$want" ] && [ "$ready" = True ]; then
      echo "  ${pod} ${got} (${ready})"
      return 0
    fi
    sleep 2
  done
  echo "  ${pod}: image ${got:-none}, Ready ${ready:-none}"
  return 1
}

# helm_chart_version: the chart version Helm has deployed, as "0.4.1".
helm_chart_version() {
  $HELM list -n "$NS" -o json |
    python3 -c 'import json,sys; r=json.load(sys.stdin); print(r[0]["chart"].split("-",1)[1] if r else "")'
}

# platform_pins <when> <slug>: every component box manages runs this tree's pin:
# Envoy Gateway, MetalLB and cert-manager as their Helm release's chart version, and the
# login as the image its Deployment runs. The Gateway, its ClusterIssuers and the
# admission policy are manifests box writes, so they carry no version of their own; the
# login's pin moves with the release apply, and is asserted here because it is the
# security-relevant one.
platform_pins() {
  local when="$1" slug="$2"
  if ! $HELM list -A -o json >"$WORK/platform-releases-${slug}.json" 2>"$WORK/platform-releases-${slug}.err"; then
    echo "could not list the platform's releases ${when}:"
    sed 's/^/    /' "$WORK/platform-releases-${slug}.err"
    fail=1
    return 1
  fi
  python3 - "$WORK/platform-releases-${slug}.json" "$ENVOY_GATEWAY_VERSION" "$METALLB_CHART_VERSION" "$CERT_MANAGER_VERSION" "$when" <<'PY' || fail=1
import json, sys
path, envoy, metallb, certmanager, when = sys.argv[1:6]
want = {"gateway-helm": envoy, "metallb": metallb, "cert-manager": certmanager}
releases = json.load(open(path))
got = {}
for release in releases:
    chart = release.get("chart", "")
    for name in want:
        if chart.startswith(name + "-"):
            got[name] = chart[len(name) + 1:]
bad = []
for name, pin in want.items():
    if name not in got:
        bad.append(f"{name}: no release, want {pin}")
    elif got[name] != pin:
        bad.append(f"{name}: {got[name]}, want {pin}")
if bad:
    sys.exit(f"the platform is not this tree's pin {when}:\n  " + "\n  ".join(bad))
print("  platform " + when + ": " + ", ".join(f"{name} {want[name]}" for name in sorted(want)))
PY
  local login_image
  login_image=$($K -n s5n-system get deploy authelia -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || true)
  if [ "$login_image" != "$AUTHELIA_IMAGE" ]; then
    echo "the login runs '${login_image}', want this tree's pin ${AUTHELIA_IMAGE} ${when}"
    fail=1
  else
    echo "  login ${when}: ${AUTHELIA_IMAGE}"
  fi
}

# holds_assert <config root> <app> held|gone <tag> <digest>: the box's hold file, read as box reads it.
holds_assert() {
  python3 - "$1" "$2" "$3" "$4" "$5" <<'PY'
import json, os, sys
root, app, state, tag, digest = sys.argv[1:6]
path = os.path.join(root, ".box", "holds.json")
if not os.path.exists(path):
    if state == "gone":
        print(f"  {path} is gone: {app} is not held")
        sys.exit(0)
    sys.exit(f"no hold file at {path}: {app} is not held")
holds = json.load(open(path)).get("holds") or []
mine = [h for h in holds if h.get("app") == app]
if state == "gone":
    if mine:
        sys.exit(f"{path} still holds {app}: {mine}")
    print(f"  {path} names no hold for {app}")
    sys.exit(0)
if len(mine) != 1:
    sys.exit(f"{path} names {app} {len(mine)} times, want once: {holds}")
h = mine[0]
if h["at"].get("tag") != tag or (h["at"].get("digest") or "") != digest:
    sys.exit(f"{app}'s hold is at {h['at']}, want {tag}@{digest}")
if h.get("by") != "update":
    sys.exit(f"{app}'s hold was written by {h.get('by')!r}, want 'update'")
print(f"  {path}: {app} held at {tag}@{digest}, avoiding {h['avoiding'].get('tag')}")
PY
}

update_box() {
  # ---- release A ------------------------------------------------------------
  log "box bootstrap: the platform layer, then root's first install (release A, ${CHART_VERSION})"
  if bootstrap "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1; return 0
  fi
  grep -qF "chart s5n ${CHART_VERSION} (${CHART_REPO}:${CHART_VERSION})" "$(box_log bootstrap)" ||
    { echo "box did not pull ${CHART_REPO}:${CHART_VERSION}"; fail=1; }
  has_receipt "$WORK/bootstrap1.txt" ||
    { echo "box did not report a healthy receipt"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- a granted mount: a second host directory under /data -----------------
  # --paths-in-node is the scenario's standing switch, so the mount's point under the
  # data root is prepared here as `box configure` makes it on a real host (its own
  # mkdir is a unit test); the host directory a pod writes into is the subject.
  log "box configure --mount hdd: a host directory every app sees at /data/hdd"
  MOUNT_PATH="$WORK/hostfs/hdd"
  mkdir -p "$MOUNT_PATH" "$DATA_PATH/hdd"
  chmod 0777 "$MOUNT_PATH"
  chmod 0775 "$DATA_PATH/hdd"
  chown "$SEEDBOX_PUID:$SEEDBOX_PGID" "$DATA_PATH/hdd" 2>/dev/null || true
  if configure "$WORK/configure-mount.txt" --puid "$SEEDBOX_PUID" --pgid "$SEEDBOX_PGID" \
    --mount "hdd=${MOUNT_PATH}"; then
    cat "$WORK/configure-mount.txt"
  else
    cat "$WORK/configure-mount.txt"; fail=1; return 0
  fi
  grep -qF "+ PersistentVolume ${NS}-s5n-mount-hdd (hostPath ${MOUNT_PATH})" "$WORK/configure-mount.txt" ||
    { echo "the plan did not name the mount's volume"; fail=1; }
  $K get pv "${NS}-s5n-mount-hdd" >/dev/null 2>&1 ||
    { echo "the mount has no PersistentVolume"; fail=1; }
  $K -n "$NS" get pvc "${NS}-s5n-mount-hdd" >/dev/null 2>&1 ||
    { echo "the mount has no claim"; fail=1; }
  apps_ready mount "after the mount's apply" || return 0

  log "the app sees /data/hdd, and what it writes there is the host directory's"
  $K -n "$NS" exec sonarr-0 -c sonarr -- /bin/sh -c 'echo s5n-e2e > /data/hdd/from-pod.txt' ||
    { echo "the app could not write to /data/hdd"; fail=1; }
  [ -f "$MOUNT_PATH/from-pod.txt" ] ||
    { echo "the pod's /data/hdd is not ${MOUNT_PATH}"; fail=1; }
  file_owner=$(stat -c %u "$MOUNT_PATH/from-pod.txt" 2>/dev/null || true)
  [ "$file_owner" = "$SEEDBOX_PUID" ] ||
    { echo "the file the pod wrote is owned by ${file_owner:-nobody}, want ${SEEDBOX_PUID}"; fail=1; }

  log "box configure --mount hdd=: the claim and the volume go, the files stay"
  if configure "$WORK/configure-mount-drop.txt" --puid "$SEEDBOX_PUID" --pgid "$SEEDBOX_PGID" \
    --mount "hdd="; then
    cat "$WORK/configure-mount-drop.txt"
  else
    cat "$WORK/configure-mount-drop.txt"; fail=1; return 0
  fi
  grep -qF -- "- mount hdd (hostPath ${MOUNT_PATH}, and its files stay there)" "$WORK/configure-mount-drop.txt" ||
    { echo "the plan did not say the mount's claim and volume go and its files stay"; fail=1; }
  mount_gone=0
  for _ in $(seq 1 60); do
    if ! $K get pv "${NS}-s5n-mount-hdd" >/dev/null 2>&1 &&
      ! $K -n "$NS" get pvc "${NS}-s5n-mount-hdd" >/dev/null 2>&1; then
      mount_gone=1
      break
    fi
    sleep 2
  done
  [ "$mount_gone" = 1 ] ||
    { echo "the dropped mount's volume or claim is still there"; fail=1; }
  [ -f "$MOUNT_PATH/from-pod.txt" ] ||
    { echo "dropping the mount took the host directory's file with it"; fail=1; }

  # ---- an old box: no recorded peer port ------------------------------------
  # Before box recorded the port, the chart defaulted it to 31111: that is what the
  # release renders and what the peers Service is on. Dropping the key is that box,
  # and what follows proves the upgrade keeps the number.
  old_port=$(python3 - "$WORK/grant.yaml" <<'PY'
import sys, yaml
grant = yaml.safe_load(open(sys.argv[1])) or {}
qbt = (grant.get("apps") or {}).get("qbittorrent") or {}
print((qbt.get("torrent") or {}).get("port", ""))
PY
  ) || true
  case "$old_port" in
    ''|*[!0-9]*) echo "the grant records no torrent port before the removal, so there is nothing to keep"; fail=1; return 0 ;;
  esac
  python3 - "$WORK/grant.yaml" <<'PY' || { fail=1; return 0; }
import sys, yaml
path = sys.argv[1]
text = open(path).read()
# Root assigns a port at allow, so every allowed app with a torrent block has one:
# distinct numbers, each from the range Kubernetes gives node ports.
ports = {}
for name, entry in ((yaml.safe_load(text) or {}).get("apps") or {}).items():
    torrent = (entry or {}).get("torrent") or {}
    if "port" not in torrent:
        continue
    port = torrent["port"]
    if not isinstance(port, int) or not 30000 <= port <= 32767:
        sys.exit(f"{path}: apps.{name}.torrent.port is {port!r}, not a NodePort")
    ports[name] = port
if "qbittorrent" not in ports:
    sys.exit(f"{path}: qbittorrent's torrent block records no port to keep")
if len(set(ports.values())) != len(ports):
    sys.exit(f"{path}: two apps share a torrent port: {ports}")
# Drop only qbittorrent's block; the other allowed apps keep the ports root allowed.
out, apps, app, torrent = [], False, None, None
for line in text.splitlines(keepends=True):
    bare = line.strip()
    indent = len(line) - len(line.lstrip())
    if indent == 0 and bare and not bare.startswith("#"):
        apps, app, torrent = bare == "apps:", None, None
    elif apps and indent == 2 and bare.endswith(":") and not bare.startswith("#"):
        app, torrent = bare[:-1], None
    elif app == "qbittorrent":
        if torrent is None and bare == "torrent:":
            torrent = indent
            continue
        if torrent is not None:
            if bare and indent <= torrent:
                torrent = None
            else:
                continue
    out.append(line)
# An app key left with nothing under it is a null, which the grant refuses: drop it too,
# as a box from before the port was recorded never wrote one.
def indent_of(line):
    return len(line) - len(line.lstrip())
kept = []
for i, line in enumerate(out):
    if line.rstrip() == "  qbittorrent:":
        rest = [l for l in out[i + 1:] if l.strip() and not l.strip().startswith("#")]
        if not rest or indent_of(rest[0]) <= 2:
            continue
    kept.append(line)
out = kept
if [l for l in out if l.strip()] and out[-1].strip() == "apps:":
    out.pop()
open(path, "w").write("".join(out))
print(f"  grant: apps.qbittorrent.torrent dropped, as a box installed before box recorded one ({len(ports)} allowed apps held distinct torrent ports)")
PY
  svc_port=$($K -n "$NS" get service qbittorrent-peers -o jsonpath='{.spec.ports[0].nodePort}' 2>/dev/null || true)
  [ "$svc_port" = "$old_port" ] ||
    { echo "the peers Service is on ${svc_port}, the grant said ${old_port}"; fail=1; return 0; }
  echo "  the box runs on the port its release renders (${old_port}), and its grant no longer names it"

  # ---- notices: the receiver box posts to -----------------------------------
  # box on this host posts to root's address and the pods never do. A stdlib
  # http.server appends each body as one line on a kernel-picked port, killed by pid.
  cat >"$WORK/notice-receiver.py" <<'PY'
import http.server, os, sys
port_file, log = sys.argv[1], sys.argv[2]

class Handler(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        with open(log, "a") as f:
            f.write(body.decode("utf-8", "replace") + "\n")
        self.send_response(204)
        self.end_headers()

    def log_message(self, *args):
        pass

server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file + ".tmp", "w") as f:
    f.write(str(server.server_port))
os.replace(port_file + ".tmp", port_file)
server.serve_forever()
PY
  rm -f "$WORK/notice-port" "$WORK/notices.log"
  python3 "$WORK/notice-receiver.py" "$WORK/notice-port" "$WORK/notices.log" &
  NOTICE_PID=$!
  for i in $(seq 1 100); do
    [ -s "$WORK/notice-port" ] && break
    sleep 0.1
  done
  NOTICE_PORT=$(cat "$WORK/notice-port" 2>/dev/null || true)
  [ -n "$NOTICE_PORT" ] || { echo "the notice receiver never bound a port"; fail=1; return 0; }
  echo "  notice receiver on 127.0.0.1:${NOTICE_PORT} (pid ${NOTICE_PID})"
  # Root's file, edited the way an operator edits it: the address is a secret.
  NOTICE_URL="http://127.0.0.1:${NOTICE_PORT}/hook/T00/s3cret?token=abc"
  sed -i "s|^  url: \"\".*|  url: \"${NOTICE_URL}\"|" "$WORK/box.yaml"
  grep -qF "${NOTICE_URL}" "$WORK/box.yaml" ||
    { echo "could not set notices.url in $WORK/box.yaml"; fail=1; return 0; }

  # ---- the marker, and what both apps run before the update ------------------
  log "sonarr's config gets a marker only the snapshot can bring back"
  sonarr_image=$(pod_image sonarr-0) || true
  prowlarr_image=$(pod_image prowlarr-0) || true
  if [ -z "$sonarr_image" ] || [ -z "$prowlarr_image" ]; then
    echo "sonarr-0/prowlarr-0 do not say what they run: '${sonarr_image}' '${prowlarr_image}'"
    fail=1; return 0
  fi
  echo "  sonarr runs ${sonarr_image}"
  echo "  prowlarr runs ${prowlarr_image}"
  # Written through the pod, so the file the failing image overwrites is the one box copies.
  $K -n "$NS" exec sonarr-0 -c sonarr -- /bin/sh -c "
    set -eu
    grep -qF '$MARKER' /config/config.xml && exit 0
    sed -i 's#</Config>#    $MARKER\n</Config>#' /config/config.xml
    grep -qF '$MARKER' /config/config.xml" ||
    { echo "could not put the marker into sonarr's config through the pod"; fail=1; return 0; }
  grep -qF "$MARKER" "$CONFIG_PATH/sonarr/config.xml" ||
    { echo "the marker the pod wrote is not in ${CONFIG_PATH}/sonarr/config.xml: the pod's /config is not the tree box copies"; fail=1; return 0; }

  # ---- release B ------------------------------------------------------------
  log "release B: sonarr moves to an image that cannot start, prowlarr to another tag"
  release_b=$(next_patch "$CHART_VERSION") || true
  release_c=$(next_patch "$release_b") || true
  sonarr_pin=$(variant_pin sonarr) || true
  prowlarr_pin=$(variant_pin prowlarr) || true
  if [ -z "$release_b" ] || [ -z "$release_c" ] || [ -z "$sonarr_pin" ] || [ -z "$prowlarr_pin" ]; then
    echo "could not read the next two releases ('${release_b}', '${release_c}') or the chart's sonarr/prowlarr pins ('${sonarr_pin}', '${prowlarr_pin}')"
    fail=1; return 0
  fi
  read -r sonarr_repo sonarr_tag sonarr_digest <<<"$sonarr_pin"
  read -r prowlarr_repo prowlarr_tag prowlarr_digest <<<"$prowlarr_pin"

  # Release B's sonarr image: a shell that rewrites config.xml and exits, so the
  # kubelet restarts it until box calls it a crashloop. Pinned busybox, loaded into
  # the node because a kind node cannot reach this host's registry.
  mkdir -p "$WORK/image"
  cat >"$WORK/image/Dockerfile" <<EOF
# busybox ${BUSYBOX_VERSION}, the base of the image release B ships for sonarr.
FROM ${BUSYBOX_IMAGE}
COPY entrypoint.sh /entrypoint.sh
ENTRYPOINT ["/bin/sh", "/entrypoint.sh"]
EOF
  cat >"$WORK/image/entrypoint.sh" <<EOF
#!/bin/sh
# What a migration that rewrote its config and then could not serve looks like
# from outside. config.xml is a file the catalog says an upgrade can rewrite, so
# the copy box took before the step is what holds the state this replaced.
set -eu
printf '%s\n' '<Config><System><Version>${BROKEN_WROTE}</Version></System></Config>' >/config/config.xml
echo "s5n e2e: this image cannot start" >&2
exit 1
EOF
  docker build -q -t "${sonarr_repo}:${BROKEN_TAG}" "$WORK/image" >/dev/null
  $KIND load docker-image --name "$CLUSTER" "${sonarr_repo}:${BROKEN_TAG}" >/dev/null

  # The app the same step moves and box must leave alone: prowlarr's own image, retagged.
  retag_pinned "$prowlarr_repo" "$prowlarr_digest" "$MOVED_TAG" || { fail=1; return 0; }

  update_chart "$WORK/chart-b" "$release_b" sonarr "$BROKEN_TAG" prowlarr "$MOVED_TAG"

  # ---- the step -------------------------------------------------------------
  # A release from before the platform layer is in the registry too, below the one this
  # box runs: a listing that pulled every version ever published would stop here.
  log "the registry holds a release older than the installed one, with no platform.yaml"
  vintage_chart 0.0.1

  log "box update: the step moves both apps, and box puts sonarr back on the image it ran"
  update_b_started=$(date -u +%Y-%m-%dT%H:%M:%SZ) || true
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-b.txt" 2>&1; then
    cat "$WORK/update-b.txt"
  else
    cat "$WORK/update-b.txt"; fail=1; return 0
  fi

  # The release from before the platform layer was passed over, not read: the plan
  # starts at the release this box runs.
  # The version alone, not inside an address: 127.0.0.1 holds the same digits.
  if grep -qE '(^|[^0-9.])0\.0\.1([^0-9.]|$)' "$WORK/update-b.txt"; then
    echo "box read release 0.0.1, which is below the installed release:"
    grep -E '(^|[^0-9.])0\.0\.1([^0-9.]|$)' "$WORK/update-b.txt" | head -3
    fail=1
  fi
  grep -qF "s5n ${CHART_VERSION} → ${release_b} · 1 step" "$WORK/update-b.txt" ||
    { echo "the update did not plan from the installed release ${CHART_VERSION} to ${release_b}:"; head -3 "$WORK/update-b.txt"; fail=1; }

  # ---- the peer port the box already had ------------------------------------
  # The grant named none, so this apply settled it: the number the release already
  # renders is the one it keeps, it says so, the Service does not move, and the
  # values Helm stores carry it as the record every later run reads.
  grep -qF "torrent port: ${old_port} (already this box's; kept)" "$WORK/update-b.txt" ||
    { echo "box did not keep ${old_port} for a box whose grant names no port:"; grep -i "torrent" "$WORK/update-b.txt" | head -5; fail=1; }
  svc_port=$($K -n "$NS" get service qbittorrent-peers -o jsonpath='{.spec.ports[0].nodePort}' 2>/dev/null || true)
  [ "$svc_port" = "$old_port" ] ||
    { echo "the peer port moved from ${old_port} to ${svc_port} on an upgrade that recorded none"; fail=1; }
  $HELM get values s5n -n "$NS" -o json |
    python3 -c 'import json,sys; print("release torrent port =", json.load(sys.stdin)["apps"]["qbittorrent"]["torrent"]["port"])' >"$WORK/stored-port.txt" 2>&1 ||
    { echo "the release holds no torrent port after the upgrade:"; cat "$WORK/stored-port.txt"; fail=1; }
  grep -qxF "release torrent port = ${old_port}" "$WORK/stored-port.txt" ||
    { echo "the release does not hold the port the box runs on:"; cat "$WORK/stored-port.txt"; fail=1; }

  # What box says: the ✗ row is what failed, the ✓ what it put back, the ! what is next.
  grep -Eq "^✗ sonarr +crashed [0-9]+ times on the new image$" "$WORK/update-b.txt" ||
    { echo "box did not say sonarr crashed on the new image:"; grep -i "sonarr" "$WORK/update-b.txt" | head -5; fail=1; }
  grep -Eq "^✓ sonarr +rolled back to ${sonarr_tag} · its [0-9]{2}:[0-9]{2} snapshot$" "$WORK/update-b.txt" ||
    { echo "box did not say sonarr was back on ${sonarr_tag} with its copy:"; grep -i "rolled back" "$WORK/update-b.txt" | head -5; fail=1; }
  grep -qF "! sonarr is held on ${sonarr_tag} until a release ships a fixed image" "$WORK/update-b.txt" ||
    { echo "box did not say sonarr stays on ${sonarr_tag}:"; grep -i "held" "$WORK/update-b.txt" | head -5; fail=1; }
  grep -qF "  \$ box status" "$WORK/update-b.txt" ||
    { echo "box did not name the one command that shows the hold:"; grep -i "box status" "$WORK/update-b.txt" | head -3; fail=1; }
  # The wiring receipt folds to one row; every check goes to the run log.
  grep -Eq "^✓ wiring +[0-9]+ checks · [0-9]+(h[0-9]+m[0-9]+s|m[0-9]+s|s)$" "$WORK/update-b.txt" ||
    { echo "box did not fold the wiring receipt to one row:"; grep -i "wiring" "$WORK/update-b.txt" | head -5; fail=1; }
  # The run log holds what the screen folded away, each row with a timestamp.
  update_log=$(ls -t "${BOX_LOG_DIR}"/update-[0-9]*.log 2>/dev/null | head -1)
  [ -n "$update_log" ] && [ -f "$update_log" ] ||
    { echo "box update wrote no run log under ${BOX_LOG_DIR}"; ls -l "${BOX_LOG_DIR}" 2>/dev/null | head; fail=1; }
  grep -qE "^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z  wiring " "$update_log" 2>/dev/null ||
    { echo "the run log does not carry the wiring receipt's rows with a timestamp:"; head -5 "$update_log" 2>/dev/null; fail=1; }
  grep -qE '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z  wiring Job log:$' "$update_log" 2>/dev/null ||
    { echo "the run log does not carry the Job's own log:"; grep -c "wiring" "$update_log" 2>/dev/null; fail=1; }
  if grep -qE "^  sonarr/downloadclient: " "$WORK/update-b.txt"; then
    echo "the screen still carries the wiring receipt's rows: they belong in the log"; fail=1
  fi

  # The record `box status` reads, beside the cluster record --record names.
  python3 - "$WORK/update.json" "$release_b" <<'PY' || fail=1
import json, sys
path, want = sys.argv[1], sys.argv[2]
state = json.load(open(path))
step = state.get("lastStep") or {}
if step.get("to") != want:
    sys.exit(f"{path}: the last step went to {step.get('to')!r}, want {want!r}")
if step.get("outcome") != "ok":
    sys.exit(f"{path}: the last step ended {step.get('outcome')!r}: {step.get('error')}")
if step.get("rolledBack") != ["sonarr"]:
    sys.exit(f"{path}: rolledBack = {step.get('rolledBack')!r}, want ['sonarr']")
print(f"  update.json: {step.get('from')} -> {step.get('to')} {step.get('outcome')}, rolled back {step.get('rolledBack')}")
PY

  # Sonarr is on the image release A ran and ready: the failing image's pods are gone.
  wait_image_ready sonarr-0 "$sonarr_image" ||
    { echo "sonarr-0 is not ready on ${sonarr_image} after the step (it runs $(pod_image sonarr-0 || true))"; fail=1; }

  # Its config is the copy's: the marker once, and nothing the failing image wrote.
  marks=$(grep -cF "$MARKER" "$CONFIG_PATH/sonarr/config.xml" 2>/dev/null) || true
  [ "$marks" = 1 ] ||
    { echo "sonarr's config holds the marker ${marks:-no} times, want once: $(grep -c '' "$CONFIG_PATH/sonarr/config.xml" 2>/dev/null || echo unreadable) lines"; fail=1; }
  if grep -qF "$BROKEN_WROTE" "$CONFIG_PATH/sonarr/config.xml"; then
    echo "sonarr's config still holds what the failing image wrote: $(grep -F "$BROKEN_WROTE" "$CONFIG_PATH/sonarr/config.xml")"
    fail=1
  fi

  # The other app the step moved stayed moved: only the one that kept exiting went back.
  wait_image_ready prowlarr-0 "${prowlarr_repo}:${MOVED_TAG}" ||
    { echo "prowlarr-0 is not ready on ${prowlarr_repo}:${MOVED_TAG} (it runs $(pod_image prowlarr-0 || true)): the step's other app must stay moved"; fail=1; }

  # The hold: beside the snapshots, under the config root, naming app and image.
  holds_assert "$CONFIG_PATH" sonarr held "$sonarr_tag" "$sonarr_digest" || fail=1

  # The release itself was not rolled back: Helm is on B.
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_b" ] ||
    { echo "the release is on ${release_chart}, want ${release_b}: the step moves the app, not the release"; fail=1; }

  # ---- what the step told someone who was not looking -----------------------
  # A body per thing it did, with one sentence in both fields a webhook reads
  # (Slack's text, Discord's content) and the facts a script would use.
  log "notices: the step's updated and rolled-back bodies reached the receiver"
  python3 - "$WORK/notices.log" "$CHART_VERSION" "$release_b" <<'PY' || fail=1
import json, sys
path, frm, to = sys.argv[1:4]
bodies = [json.loads(line) for line in open(path) if line.strip()]
if not bodies:
    sys.exit(f"{path} is empty: the step posted no notice")
for b in bodies:
    if not b.get("text") or b.get("text") != b.get("content"):
        sys.exit("a %s notice's text and content differ: %r vs %r"
                 % (b.get("event"), b.get("text"), b.get("content")))
updated = [b for b in bodies if b.get("event") == "updated"]
if len(updated) != 1:
    sys.exit("%s holds %d updated notices, want one: %s"
             % (path, len(updated), [b.get("event") for b in bodies]))
u = updated[0]
if (u.get("from"), u.get("to")) != (frm, to):
    sys.exit("the updated notice moved %r -> %r, want %r -> %r"
             % (u.get("from"), u.get("to"), frm, to))
back = [b for b in bodies if b.get("event") == "rolled-back"]
apps = [a.get("app") for b in back for a in (b.get("apps") or [])]
if apps != ["sonarr"]:
    sys.exit("the rolled-back notice names %r, want ['sonarr']: %s" % (apps, back))
print("  notices: %d posted; updated %s -> %s, rolled back %s"
      % (len(bodies), u["from"], u["to"], ", ".join(apps)))
PY

  # The same facts in the one line an operator reads: the step, how it ended, the hold.
  status_line=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || true
  echo "  box status: ${status_line}"
  case "$status_line" in
    *"last update ${CHART_VERSION} → ${release_b} "*) ;;
    *) echo "box status does not name the step the update made"; fail=1 ;;
  esac
  case "$status_line" in
    *"ok, sonarr rolled back"*) ;;
    *) echo "box status does not say the step ended with sonarr put back"; fail=1 ;;
  esac
  case "$status_line" in
    *"held: sonarr (rolled back from ${BROKEN_TAG})"*) ;;
    *) echo "box status does not name the hold the step wrote"; fail=1 ;;
  esac

  # ---- the address is a secret ---------------------------------------------
  # The token in root's address reaches box.yaml and nothing else, which is why that
  # file is root's and 0600.
  log "the notice address is in root's file and nowhere else"
  leaks=$(grep -rlF -e 's3cret' -e 'token=abc' "$WORK" 2>/dev/null | grep -vxF "$WORK/box.yaml" || true)
  [ -z "$leaks" ] ||
    { echo "the notice address leaked into:"; echo "${leaks}"; fail=1; }

  # A missing receiver is one warning, never a failed update, naming scheme and host alone.
  log "notices: a closed port is one warning naming the host, and nothing else"
  kill "$NOTICE_PID" 2>/dev/null || true
  wait "$NOTICE_PID" 2>/dev/null || true
  NOTICE_PID=""

  # The wiring ran once, and the run is the rollback's: the step's first apply has the
  # chart's hooks off, so the Job can only be the one its hooks-on apply made, after
  # this step began.
  job_start=$($K -n "$NS" get job s5n-wiring -o jsonpath='{.status.startTime}' 2>/dev/null) || true
  job_done=$($K -n "$NS" get job s5n-wiring -o jsonpath='{.status.completionTime}' 2>/dev/null) || true
  pod_start=$($K -n "$NS" get pod sonarr-0 -o jsonpath='{.metadata.creationTimestamp}' 2>/dev/null) || true
  [ -n "$job_start" ] && [ -n "$job_done" ] ||
    { echo "the step left no completed wiring Job (start '${job_start}', completion '${job_done}'): the hooks-on apply never ran it"; fail=1; }
  python3 - "$job_start" "$job_done" "$pod_start" "$update_b_started" <<'PY' || fail=1
import sys
from datetime import datetime
job_start, job_done, pod_start, step = sys.argv[1:5]
parse = lambda s: datetime.fromisoformat(s.replace("Z", "+00:00"))
if parse(job_start) < parse(step):
    sys.exit(f"the wiring Job started {job_start}, before this step began at {step}: it is bootstrap's run, not the step's")
print(f"  wiring Job {job_start} -> {job_done}; sonarr-0's pod was created {pod_start}")
PY

  # ---- a re-apply keeps the hold -------------------------------------------
  # The chart renders the old image for a held app, and that is what the release
  # already runs, so the apply has nothing to write: apply overlays a hold as a step does.
  log "box apply: sonarr stays where the rollback left it"
  if "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$release_b" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-held.txt" 2>&1; then
    cat "$WORK/apply-held.txt"
  else
    cat "$WORK/apply-held.txt"; fail=1; return 0
  fi
  grep -qF "nothing to change" "$WORK/apply-held.txt" ||
    { echo "the re-apply wrote the release again: the hold did not render the image sonarr runs:"; grep -v "nothing to change" "$WORK/apply-held.txt" | head -5; fail=1; }
  wait_image_ready sonarr-0 "$sonarr_image" ||
    { echo "sonarr-0 left ${sonarr_image} on a re-apply (it runs $(pod_image sonarr-0 || true))"; fail=1; }
  holds_assert "$CONFIG_PATH" sonarr held "$sonarr_tag" "$sonarr_digest" || fail=1

  # ---- release C: the hold lapses ------------------------------------------
  # C pins the bytes sonarr ran in A under another tag: what the rollback avoided is
  # no longer pinned, so the hold is over and the app moves with the release.
  log "release C: sonarr's image moves again, so the hold lapses"
  retag_pinned "$sonarr_repo" "$sonarr_digest" "$RESTORED_TAG" || { fail=1; return 0; }
  update_chart "$WORK/chart-c" "$release_c" sonarr "$RESTORED_TAG" prowlarr "$MOVED_TAG"
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-c.txt" 2>&1; then
    cat "$WORK/update-c.txt"
  else
    cat "$WORK/update-c.txt"; fail=1; return 0
  fi
  grep -qF "sonarr moves with the release again: s5n ${release_c} pins ${RESTORED_TAG}, not ${BROKEN_TAG}" "$WORK/update-c.txt" ||
    { echo "box did not say the hold lapsed when ${release_c} pinned ${RESTORED_TAG}:"; grep -i "moves with the release again" "$WORK/update-c.txt" | head -3; fail=1; }
  wait_image_ready sonarr-0 "${sonarr_repo}:${RESTORED_TAG}" ||
    { echo "sonarr-0 is not ready on ${sonarr_repo}:${RESTORED_TAG} (it runs $(pod_image sonarr-0 || true)): the app must move with the release"; fail=1; }
  holds_assert "$CONFIG_PATH" sonarr gone "" "" || fail=1
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_c" ] ||
    { echo "the release is on ${release_chart}, want ${release_c}"; fail=1; }

  # The receiver was killed, so box warns once, naming scheme and host, never the token.
  grep -qF "posting a notice: http://127.0.0.1:${NOTICE_PORT}" "$WORK/update-c.txt" ||
    { echo "box did not warn that the notice could not be delivered, naming the address by host:"; grep -i "notice" "$WORK/update-c.txt" | head -3; fail=1; }
  if grep -qF -e 's3cret' -e 'token=abc' "$WORK/update-c.txt"; then
    echo "the undelivered notice printed the address's path and query: $(grep -m1 -F -e 's3cret' -e 'token=abc' "$WORK/update-c.txt")"; fail=1
  fi
  leaks=$(grep -rlF -e 's3cret' -e 'token=abc' "$WORK" 2>/dev/null | grep -vxF "$WORK/box.yaml" || true)
  [ -z "$leaks" ] ||
    { echo "the notice address leaked into:"; echo "${leaks}"; fail=1; }

  # ---- box rollback sonarr --pin -------------------------------------------
  # The newest copy is the one the C step took before it moved sonarr. --pin writes
  # that image into the values file, so the app stays until the operator takes the
  # pin out, and no hold is left behind.
  log "box rollback sonarr --pin: the newest copy, and a pin where a hold would be"
  if "$WORK/box" rollback sonarr --pin --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/rollback.txt" 2>&1; then
    cat "$WORK/rollback.txt"
  else
    cat "$WORK/rollback.txt"; fail=1; return 0
  fi
  grep -Eq "sonarr's newest snapshot is [0-9]+ minutes? old \(taken .*, before ${release_b} -> ${release_c}\)" "$WORK/rollback.txt" ||
    { echo "box did not say how old the copy is and which step took it:"; grep -i "newest snapshot" "$WORK/rollback.txt" | head -3; fail=1; }
  grep -qF "sonarr is on ${sonarr_tag}, pinned in " "$WORK/rollback.txt" ||
    { echo "box did not report sonarr pinned:"; grep -i "pinned" "$WORK/rollback.txt" | head -3; fail=1; }
  wait_image_ready sonarr-0 "$sonarr_image" ||
    { echo "sonarr-0 is not ready on ${sonarr_image} after the rollback (it runs $(pod_image sonarr-0 || true))"; fail=1; }

  # An ordinary pin in the operator's file: the tag and digest the copy recorded.
  values_pin_assert "$WORK/values.yaml" "$sonarr_tag" "$sonarr_digest" || fail=1
  holds_assert "$CONFIG_PATH" sonarr gone "" "" || fail=1
  [ "$fail" = 0 ] || return 0

  # ---- box apply keeps the installed release -------------------------------
  # apply is not the command that moves a release: naming D is refused before the
  # chart is loaded, and nothing is written.
  log "release D is published: box apply refuses to move the release to it"
  release_d=$(next_patch "$release_c") || true
  [ -n "$release_d" ] || { echo "could not read the release after ${release_c}"; fail=1; return 0; }
  update_chart "$WORK/chart-d" "$release_d"
  revision_before=$(helm_revision "$NS") || true
  if "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$release_d" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-release-d.txt" 2>&1; then
    cat "$WORK/apply-release-d.txt"
    echo "box apply --chart-version ${release_d} succeeded: only box update may move the release"; fail=1; return 0
  fi
  cat "$WORK/apply-release-d.txt"
  grep -qF "apply keeps the installed release (${release_c}): box update moves it to ${release_d}" "$WORK/apply-release-d.txt" ||
    { echo "box did not refuse with the release it keeps and the command that moves it"; fail=1; }
  revision_after=$(helm_revision "$NS") || true
  [ "$revision_after" = "$revision_before" ] ||
    { echo "the refused apply wrote revision ${revision_after} (was ${revision_before})"; fail=1; }

  # ---- box apply: a values pin moves sonarr, and apply copies it first ------
  # A bare apply installs the release the box is on (C), not the newest (D). The image
  # is sonarr's own bytes under a new manifest, so it comes back healthy: box renders a
  # pinned tag with its digest, and a digest the app does not run is a move like any
  # other, copied first.
  log "box apply: sonarr's pin moves to ${APPLIED_TAG}, so apply takes a copy first"
  mkdir -p "$WORK/applied"
  cat >"$WORK/applied/Dockerfile" <<EOF
FROM ${sonarr_repo}@${sonarr_digest}
LABEL s5n.io/e2e="applied"
EOF
  docker pull -q "${sonarr_repo}@${sonarr_digest}" >/dev/null
  docker build -q -t "${sonarr_repo}:${APPLIED_TAG}" "$WORK/applied" >/dev/null
  $KIND load docker-image --name "$CLUSTER" "${sonarr_repo}:${APPLIED_TAG}" >/dev/null
  # awk reads every line: an early exit closes the pipe and kills the read with SIGPIPE.
  applied_digest=$(docker exec "${CLUSTER}-control-plane" ctr --namespace k8s.io images ls |
    awk -v ref="${sonarr_repo}:${APPLIED_TAG}" '$1 == ref {print $3}')
  [ -n "$applied_digest" ] ||
    { echo "the node does not say which digest ${APPLIED_TAG} names"; fail=1; return 0; }
  # A loaded image is known by its tag only, and the kubelet asks for tag@digest:
  # name the digest too, as a pull by digest would, or every pull goes to the registry.
  docker exec "${CLUSTER}-control-plane" ctr --namespace k8s.io images tag --force \
    "${sonarr_repo}:${APPLIED_TAG}" "${sonarr_repo}@${applied_digest}" >/dev/null
  python3 - "$WORK/values.yaml" "$APPLIED_TAG" "$applied_digest" <<'PY' || { fail=1; return 0; }
import re, sys
path, tag, digest = sys.argv[1:4]
lines = open(path).read().splitlines(keepends=True)
start = next((i for i, line in enumerate(lines) if line.strip() == "sonarr:"), None)
if start is None:
    sys.exit(f"{path} names no sonarr")
indent = len(lines[start]) - len(lines[start].lstrip())
out, moved = lines[:start + 1], False
for i in range(start + 1, len(lines)):
    line = lines[i]
    if line.strip() and len(line) - len(line.lstrip()) <= indent:
        out.extend(lines[i:])
        break
    m = re.match(r'^(\s+)(tag|digest):', line)
    if m and m.group(2) == "digest":
        out.append('%sdigest: "%s"\n' % (m.group(1), digest))
        continue
    if m:
        out.append('%stag: "%s"\n' % (m.group(1), tag))
        moved = True
        continue
    out.append(line)
if not moved:
    sys.exit(f"{path}: sonarr has no tag pin to move")
open(path, "w").write("".join(out))
print(f"  values: apps.sonarr.image.tag -> {tag}, digest -> {digest}")
PY
  grep -qF "$MARKER" "$CONFIG_PATH/sonarr/config.xml" ||
    { echo "sonarr's config lost the marker before the apply: the copy below would prove nothing"; fail=1; return 0; }
  if "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-pin.txt" 2>&1; then
    cat "$WORK/apply-pin.txt"
  else
    cat "$WORK/apply-pin.txt"; fail=1; return 0
  fi
  grep -qF "sonarr: stopped and snapshotted before it moves from ${sonarr_tag} to ${APPLIED_TAG}" "$WORK/apply-pin.txt" ||
    { echo "apply's plan did not say it copies sonarr before the move:"; grep -i "sonarr" "$WORK/apply-pin.txt" | head -5; fail=1; }
  grep -qF "box rollback sonarr puts it back" "$WORK/apply-pin.txt" ||
    { echo "apply did not end by saying where the copy is and how to put it back:"; grep -i "snapshot" "$WORK/apply-pin.txt" | head -5; fail=1; }
  # The same box, a plain apply: the grant names no port, and the release keeps its own.
  grep -qF "torrent port: ${old_port} (already this box's; kept)" "$WORK/apply-pin.txt" ||
    { echo "a bare apply on a box whose grant names no port did not keep ${old_port}:"; grep -i "torrent" "$WORK/apply-pin.txt" | head -3; fail=1; }
  wait_image_ready sonarr-0 "${sonarr_repo}:${APPLIED_TAG}@${applied_digest}" ||
    { echo "sonarr-0 is not ready on ${sonarr_repo}:${APPLIED_TAG}@${applied_digest} (it runs $(pod_image sonarr-0 || true))"; fail=1; }
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_c" ] ||
    { echo "the release is on ${release_chart} after a bare apply, want ${release_c}: apply moved it"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- box rollback sonarr --pin: the copy the apply took ------------------
  # The marker goes through the pod, as the new image would have; the rollback then
  # restores the apply's copy and the marker comes back.
  log "box rollback sonarr --pin: the copy apply took, back under the old pin"
  $K -n "$NS" exec sonarr-0 -c sonarr -- /bin/sh -c "
    set -eu
    sed -i '\\#$MARKER#d' /config/config.xml
    ! grep -qF '$MARKER' /config/config.xml" ||
    { echo "could not take the marker out of sonarr's config through the pod"; fail=1; return 0; }
  if "$WORK/box" rollback sonarr --pin --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/rollback-apply.txt" 2>&1; then
    cat "$WORK/rollback-apply.txt"
  else
    cat "$WORK/rollback-apply.txt"; fail=1; return 0
  fi
  grep -Eq "sonarr's newest snapshot is [0-9]+ minutes? old \(taken .*, before ${release_c} -> ${release_c}\)" "$WORK/rollback-apply.txt" ||
    { echo "the rollback did not restore the copy the apply took (a step from ${release_c} to ${release_c}):"; grep -i "newest snapshot" "$WORK/rollback-apply.txt" | head -3; fail=1; }
  wait_image_ready sonarr-0 "$sonarr_image" ||
    { echo "sonarr-0 is not ready on ${sonarr_image} after the rollback (it runs $(pod_image sonarr-0 || true))"; fail=1; }
  grep -qF "$MARKER" "$CONFIG_PATH/sonarr/config.xml" ||
    { echo "the marker is not back in ${CONFIG_PATH}/sonarr/config.xml: the rollback did not restore the apply's copy"; fail=1; }
  values_pin_assert "$WORK/values.yaml" "$sonarr_tag" "$sonarr_digest" || fail=1
  holds_assert "$CONFIG_PATH" sonarr gone "" "" || fail=1
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_c" ] ||
    { echo "the release is on ${release_chart} after the rollback, want ${release_c}"; fail=1; }

  # ---- box apply takes the Plex token out of Plex's own settings -----------
  # A claimed server keeps the account's token in Preferences.xml, and the release
  # Secret's plex-token is what Tautulli's link and Maintainerr's connection read.
  # Plex is stopped for the write: a running server rewrites the file.
  log "box apply seeds the release Secret's plex-token from Plex's Preferences.xml"
  local prefs_dir="$CONFIG_PATH/plex/Library/Application Support/Plex Media Server"
  local prefs="$prefs_dir/Preferences.xml"
  local fake="table-token-zz1234"
  $K -n "$NS" scale statefulset plex --replicas=0 >/dev/null ||
    { echo "could not stop Plex to write its settings file"; fail=1; return 0; }
  $K -n "$NS" wait --for=delete pod/plex-0 --timeout=180s >/dev/null 2>&1 || true
  # Plex's settings file is the app's, so the edit goes in as the node's root and is handed back.
  if node_root "$CLUSTER" "cat '$prefs'" >"$WORK/plex-prefs.xml" 2>/dev/null; then
    python3 - "$WORK/plex-prefs.xml" "$fake" <<'PY' || { fail=1; return 0; }
import re, sys
path, token = sys.argv[1:3]
text = open(path).read()
text, n = re.subn(r'PlexOnlineToken="[^"]*"', 'PlexOnlineToken="%s"' % token, text, count=1)
if n == 0:
    text = text.replace("/>", ' PlexOnlineToken="%s" />' % token, 1)
if token not in text:
    sys.exit("%s has no <Preferences> element to put the token in" % path)
open(path, "w").write(text)
PY
  else
    printf '<Preferences MachineIdentifier="e2e" PlexOnlineToken="%s" />\n' "$fake" >"$WORK/plex-prefs.xml"
  fi
  docker cp "$WORK/plex-prefs.xml" "${CLUSTER}-control-plane:$prefs" >/dev/null ||
    { echo "could not put a token into Plex's settings file"; fail=1; return 0; }
  node_root "$CLUSTER" "chmod 0644 '$prefs'; chown --reference='$prefs_dir' '$prefs'" ||
    { echo "could not hand Plex's settings file back to the app's user"; fail=1; return 0; }
  if "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-plex-token.txt" 2>&1; then
    cat "$WORK/apply-plex-token.txt"
  else
    cat "$WORK/apply-plex-token.txt"; fail=1; return 0
  fi
  grep -qE "^· plex-token +read from Plex's Preferences\.xml$" "$WORK/apply-plex-token.txt" ||
    { echo "box did not say it took the token from Plex's settings:"; head -20 "$WORK/apply-plex-token.txt"; fail=1; }
  # The token is never printed, in the transcript or anywhere box says anything.
  if grep -qF "$fake" "$WORK/apply-plex-token.txt"; then
    echo "box printed the Plex token it read:"
    grep -F "$fake" "$WORK/apply-plex-token.txt" | head -3
    fail=1
  fi
  plex_secret=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.plex-token}' 2>/dev/null | base64 -d || true)
  [ "$plex_secret" = "$fake" ] ||
    { echo "the release Secret's plex-token is not the one Plex holds: got '${plex_secret:+set}'"; fail=1; }
  # An unclaimed server refuses the token, so the row is pending for that reason, not a missing one.
  grep -qE '^! tautulli/plex +pending$' "$WORK/apply-plex-token.txt" ||
    { echo "the receipt has no pending row for Tautulli's Plex link:"; grep -i "plex" "$WORK/apply-plex-token.txt" | head -5; fail=1; }
  grep -qF "Plex is not claimed yet, so it refuses every server token: claim it at https://plex.tv/claim, then run box apply" \
    "$WORK/apply-plex-token.txt" ||
    { echo "the receipt's tautulli/plex row is not the unclaimed-Plex one:"; grep -i "plex" "$WORK/apply-plex-token.txt" | head -5; fail=1; }
  plex_log=$(box_log apply)
  [ -n "$plex_log" ] || { echo "box apply wrote no run log under ${BOX_LOG_DIR}"; fail=1; }
  if [ -n "$plex_log" ] && ! grep -qF "wiring tautulli/plex: pending (Plex is not claimed yet, so it refuses every server token: claim it at https://plex.tv/claim, then run box apply)" "$plex_log"; then
    echo "the run log does not carry the pending row's whole reason: ${plex_log}"; fail=1
  fi
  if grep -qF "no Plex token: set plex-token" "$WORK/apply-plex-token.txt"; then
    echo "the receipt still asks for a hand-patched plex-token with one in the Secret:"
    grep -F "set plex-token" "$WORK/apply-plex-token.txt" | head -3
    fail=1
  fi
  # A token the Secret already holds is the person's: a second apply is a no-op.
  $K -n "$NS" patch secret s5n-keys --type merge \
    -p "{\"data\":{\"plex-token\":\"$(printf 'a-token-a-person-set' | base64 -w0)\"}}" >/dev/null ||
    { echo "could not set a plex-token by hand"; fail=1; return 0; }
  if "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-plex-token-kept.txt" 2>&1; then
    cat "$WORK/apply-plex-token-kept.txt"
  else
    cat "$WORK/apply-plex-token-kept.txt"; fail=1; return 0
  fi
  grep -qE "^· s5n +nothing to change · ${NS}$" "$WORK/apply-plex-token-kept.txt" ||
    { echo "the apply over a token the Secret already holds was not a no-op:"; head -20 "$WORK/apply-plex-token-kept.txt"; fail=1; }
  plex_secret=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.plex-token}' 2>/dev/null | base64 -d || true)
  [ "$plex_secret" = "a-token-a-person-set" ] ||
    { echo "box wrote over the plex-token the Secret already held: got '${plex_secret:+$fake}'"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- box preset qbittorrent ----------------------------------------------
  # The command asks on a terminal, so script(1) gives it one. What qBittorrent holds is
  # read back through its own API: a value it wrote over on its way down would show there.
  log "box preset qbittorrent: no changes nothing, 10g+ replaces, --undo puts back"
  local qconf="$CONFIG_PATH/qbittorrent/qBittorrent/qBittorrent.conf" stock before after
  stock=$(qbit_tuning) || { echo "could not read qBittorrent's settings"; fail=1; return 0; }
  before=$($K -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' || true)
  box_preset n "$WORK/preset-no.txt" 10g+ &&
    { echo "box preset exited 0 on a no"; fail=1; }
  grep -qE "RequestQueueSize.*1500 \(stock\).*50000" "$WORK/preset-no.txt" ||
    { echo "box preset did not list old and new:"; cat "$WORK/preset-no.txt"; fail=1; }
  after=$($K -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' || true)
  [ "$before" = "$after" ] || { echo "a no restarted qBittorrent"; fail=1; }

  box_preset y "$WORK/preset-10g.txt" 10g+ ||
    { echo "box preset 10g+ failed:"; cat "$WORK/preset-10g.txt"; fail=1; return 0; }
  $K -n "$NS" rollout status statefulset/qbittorrent --timeout=300s >/dev/null || fail=1
  after=$(qbit_tuning) || true
  [ "$after" = "536870912 -1 25000 50000 1" ] ||
    { echo "after 10g+ qBittorrent holds '${after}' (it held '${stock}')"; fail=1; }
  grep -qx 'Preset=10g+' "$qconf" || { echo "the conf carries no 10g+ marker"; fail=1; }
  grep -qE 'preset: "?10g\+"?' "$WORK/values.yaml" || { echo "the values file does not say 10g+"; fail=1; }

  # Another box command is refused while one holds the lock, and runs once it is let go.
  # box runs as this run's user here, not root, so this is the seedbox user's lock and
  # the whole of a user's behaviour: root's own lock and its courtesy wait have unit tests.
  python3 - "$CONFIG_PATH/.box/lock" "$WORK/lock-held" <<'PY' &
import fcntl, sys, time
with open(sys.argv[1]) as f:
    fcntl.flock(f, fcntl.LOCK_EX)
    open(sys.argv[2], "w").close()
    time.sleep(600)
PY
  local holder=$!
  for _ in $(seq 1 50); do [ -e "$WORK/lock-held" ] && break; sleep 0.2; done
  [ -e "$WORK/lock-held" ] || { echo "the lock was never held, so nothing below proves it"; fail=1; }
  if "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-locked.txt" 2>&1; then
    echo "box apply ran while box preset's lock was held"; fail=1
  fi
  grep -qF "box preset is running: try again when it ends" "$WORK/apply-locked.txt" ||
    { echo "the refused apply did not say why:"; cat "$WORK/apply-locked.txt"; fail=1; }
  kill "$holder" 2>/dev/null || true
  wait "$holder" 2>/dev/null || true

  # The saved preset is one more thing apply has to do, and the conf keeps its values.
  if ! "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-preset.txt" 2>&1; then
    cat "$WORK/apply-preset.txt"; fail=1; return 0
  fi
  $K -n "$NS" rollout status statefulset/qbittorrent --timeout=300s >/dev/null || fail=1
  after=$(qbit_tuning) || true
  [ "$after" = "536870912 -1 25000 50000 1" ] ||
    { echo "after the apply qBittorrent holds '${after}'"; fail=1; }

  box_preset y "$WORK/preset-undo.txt" --undo ||
    { echo "box preset --undo failed:"; cat "$WORK/preset-undo.txt"; fail=1; return 0; }
  $K -n "$NS" rollout status statefulset/qbittorrent --timeout=300s >/dev/null || fail=1
  after=$(qbit_tuning) || true
  [ "$after" = "$stock" ] || { echo "after --undo qBittorrent holds '${after}', want '${stock}'"; fail=1; }
  grep -qE 'preset: "?10g\+"?' "$WORK/values.yaml" && { echo "--undo left 10g+ in the values file"; fail=1; }

  # ---- box shell -----------------------------------------------------------
  # The chart's toolbox in a throwaway pod: a command's own exit code, the data claim as
  # the only thing it can write, the clients' APIs, and no pod left when it ends. These
  # roots are host directories, so what a shell wrote is read back where a person would
  # look for it.
  log "box shell: mkbrr, a file under /data owned by the seedbox's user, qBittorrent's API, no pod left"
  local shell_args=(--chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES"
    --grant "$WORK/grant.yaml" --kubeconfig "$WORK/kubeconfig")
  if "$WORK/box" shell "${shell_args[@]}" -- mkbrr version >"$WORK/shell-version.txt" 2>&1; then
    cat "$WORK/shell-version.txt"
  else
    cat "$WORK/shell-version.txt"; fail=1; return 0
  fi
  grep -qE '[0-9]+\.[0-9]+\.[0-9]+' "$WORK/shell-version.txt" ||
    { echo "box shell -- mkbrr version printed no version:"; cat "$WORK/shell-version.txt"; fail=1; }
  if "$WORK/box" shell "${shell_args[@]}" -- sh -c 'touch /data/shell-probe' >"$WORK/shell-touch.txt" 2>&1; then
    cat "$WORK/shell-touch.txt"
  else
    cat "$WORK/shell-touch.txt"; fail=1
  fi
  owner=$(stat -c '%u:%g' "$DATA_PATH/shell-probe" 2>/dev/null || true)
  [ "$owner" = "${SEEDBOX_PUID}:${SEEDBOX_PGID}" ] ||
    { echo "/data/shell-probe is owned by '${owner:-nothing}', want the seedbox's ${SEEDBOX_PUID}:${SEEDBOX_PGID}"; fail=1; }
  qbt_port=$($K -n "$NS" get svc qbittorrent -o jsonpath='{.spec.ports[0].port}')
  api=$("$WORK/box" shell "${shell_args[@]}" -- curl -fsS "http://qbittorrent:${qbt_port}/api/v2/app/version" 2>"$WORK/shell-api.err" || true)
  case "$api" in
    v*) echo "  qBittorrent answered ${api} through the shell" ;;
    *) echo "box shell reached no qBittorrent API: '${api}'"; cat "$WORK/shell-api.err" 2>/dev/null || true; fail=1 ;;
  esac
  left=$($K -n "$NS" get pods -l s5n.io/role=shell --no-headers 2>/dev/null | grep -c . || true)
  [ "$left" = 0 ] ||
    { echo "${left} shell pods are still in ${NS}:"; $K -n "$NS" get pods -l s5n.io/role=shell; fail=1; }

  return 0
}

# box_preset <y|n> <transcript> <preset|--undo>: the command on a terminal of its own, with the answer typed.
box_preset() {
  local answer=$1 out=$2 what=$3
  printf '%s\n' "$answer" | script -qec "$(printf '%q ' "$WORK/box" preset qbittorrent "$what" --plain \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig")" /dev/null >"$out" 2>&1
}

# qbit_tuning: five of the settings a preset writes, as qBittorrent's own API reports them.
qbit_tuning() {
  local got=""
  if port_forward qbittorrent-0 8080 >&2; then
    got=$(curl -s "http://127.0.0.1:${PF_PORT}/api/v2/app/preferences" 2>/dev/null |
      python3 -c 'import json,sys; p=json.load(sys.stdin); print(*[p[k] for k in ("disk_queue_size","max_connec","file_pool_size","request_queue_size","bittorrent_protocol")])' 2>/dev/null || true)
  fi
  port_forward_stop
  [ -n "$got" ] && echo "$got"
}

# values_pin_assert <values file> <tag> <digest>: the file pins the image as `box rollback --pin` writes it.
values_pin_assert() {
  python3 - "$1" "$2" "$3" <<'PY'
import sys
path, tag, digest = sys.argv[1:4]
lines = open(path).read().splitlines()
start = next((i for i, line in enumerate(lines) if line.strip() == "sonarr:"), None)
if start is None:
    sys.exit(f"{path} names no sonarr: {lines}")
block = lines[start:start + 6]
if not any("image:" in line for line in block):
    sys.exit(f"{path}: sonarr has no image block: {block}")
for want in (tag, digest):
    if not any(want in line for line in block):
        sys.exit(f"{path}: sonarr's image block does not carry {want}: {block}")
print(f"  values: apps.sonarr.image carries {tag} and {digest}")
PY
}

# ---- scenario: upgrade ------------------------------------------------------
# A box that a *published* release installed, moved to this tree's chart -- the path
# a user's box takes. Two bugs reached a real box because nothing here started from a
# published release: 0.6.1's and 0.6.2's update listing read every chart ghcr holds
# and failed on one from before platform.yaml.
#
# The scenario mirrors every published chart and fetches box 0.6.0 from its GitHub
# release, installs with it, puts state in, publishes this tree's chart as the next
# version, and runs this tree's box update. The tree's box moves the box, never the
# published one: `box update` replaces itself first, and the signature is over the
# release page's sha256sums.txt, which this tree cannot sign. It is the only scenario
# that needs the internet.

# The oldest release box updates from (Chart.yaml's upgrade-from, docs/box.md "A minimum box version").
UPGRADE_FROM=0.6.0
# The real releases, not the mirror: the point is what a user's box pulls.
PUBLISHED_CHARTS_REPO=oci://ghcr.io/swizzin/charts/s5n
BOX_RELEASES_URL=https://github.com/swizzin/s5n/releases/download

# published_chart_versions: every chart version ghcr publishes, oldest first. Helm
# cannot list an OCI repository, so this is the registry's tag list, read with the
# anonymous pull token (the way box learns something is out, docs/box.md "The timer").
published_chart_versions() {
  local token
  token=$(curl -fsS --max-time 30 "https://ghcr.io/token?scope=repository:swizzin/charts/s5n:pull" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])') || return 1
  curl -fsS --max-time 30 -H "Authorization: Bearer ${token}" \
    "https://ghcr.io/v2/swizzin/charts/s5n/tags/list" |
    python3 -c 'import json, re, sys
tags = [t for t in json.load(sys.stdin)["tags"] if re.fullmatch(r"[0-9]+(\.[0-9]+)*", t)]
tags.sort(key=lambda t: [int(p) for p in t.split(".")])
print("\n".join(tags))'
}

# chart_annotations <chart .tgz>: a release's box.s5n annotations, which plan an update's path.
chart_annotations() {
  python3 - "$1" <<'PY'
import sys, tarfile
import yaml

with tarfile.open(sys.argv[1]) as tf:
    name = next(n for n in tf.getnames() if n.endswith("/Chart.yaml"))
    doc = yaml.safe_load(tf.extractfile(name)) or {}
ann = doc.get("annotations") or {}
for key in ("min-box", "upgrade-from"):
    print("%s=%s" % (key, ann.get("box.s5n/" + key, "")))
PY
}

# mirror_published_charts: every published chart, pulled anonymously and pushed to
# this run's registry. The old ones matter twice: a release from before platform.yaml
# cannot be read at all, and box's listing starts at the installed release. Each mirror
# is signed into this run's page as it lands, because box reads every release above the
# installed one and verifies each.
mirror_published_charts() {
  local v
  mkdir -p "$WORK/published-charts"
  for v in $(published_chart_versions); do
    helm pull "$PUBLISHED_CHARTS_REPO" --version "$v" --destination "$WORK/published-charts" >/dev/null ||
      return 1
    helm push "$WORK/published-charts/s5n-${v}.tgz" \
      "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null || return 1
    sign_chart "$v" || return 1
    echo "  mirrored s5n ${v} ($(chart_annotations "$WORK/published-charts/s5n-${v}.tgz" | tr '\n' ' '))"
  done
}

# fetch_published_box <version> <dir>: box's binary for this architecture, verified
# against the unsigned sha256sums.txt, installed under the name the README uses. The
# name is not cosmetic: Helm records each object's field manager as the base name of
# the binary that wrote it, so an install by box-linux-amd64 and a later apply by box
# are two owners of one field and the upgrade is refused with a conflict.
fetch_published_box() {
  local version=$1 dir=$2 arch name sums
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *)
      echo "no published box binary for $(uname -m)"
      return 1
      ;;
  esac
  name="box-linux-${arch}"
  sums="${dir}/sha256sums-${version}.txt"
  mkdir -p "$dir"
  curl -fsSL --retry 3 --max-time 300 -o "${dir}/${name}" \
    "${BOX_RELEASES_URL}/box-v${version}/${name}" || return 1
  curl -fsSL --retry 3 --max-time 60 -o "$sums" \
    "${BOX_RELEASES_URL}/box-v${version}/sha256sums.txt" || return 1
  grep -q " ${name}\$" "$sums" ||
    { echo "box-v${version}'s sha256sums.txt does not name ${name}"; return 1; }
  # The sums name the asset as published, which is the name it was downloaded under.
  (cd "$dir" && grep " ${name}\$" "$sums" | sha256sum -c -) ||
    { echo "${dir}/${name} does not match box-v${version}'s sha256sums.txt"; return 1; }
  install -m 0755 "${dir}/${name}" "${dir}/box" || return 1
  PUBLISHED_BOX="${dir}/box"
  echo "  ${PUBLISHED_BOX}: box-v${version} ${name}, sha256 verified, installed as box"
}

# upgrade_expected_steps <installed> <target> <box version> <dir>...: the releases an
# update has to install, in order, as internal/update plans them: the target when its
# upgrade-from floor allows the installed release, else the newest release whose floor
# and min-box the current one meets. A step box invents cannot pass this.
upgrade_expected_steps() {
  local installed=$1 target=$2 box=$3
  shift 3
  python3 - "$installed" "$target" "$box" "$@" <<'PY'
import glob, os, sys, tarfile
import yaml

installed, target, box = sys.argv[1:4]
def key(v):
    return tuple(int(p) for p in v.split("."))

charts = {}
for d in sys.argv[4:]:
    for path in glob.glob(os.path.join(d, "*.tgz")):
        version = os.path.basename(path)[len("s5n-"):-len(".tgz")]
        with tarfile.open(path) as tf:
            name = next(n for n in tf.getnames() if n.endswith("/Chart.yaml"))
            doc = yaml.safe_load(tf.extractfile(name)) or {}
        ann = doc.get("annotations") or {}
        charts[version] = (ann.get("box.s5n/min-box", ""), ann.get("box.s5n/upgrade-from", ""))

if target not in charts:
    sys.exit("the target release %s is not among the charts this run can read" % target)

def floor(v):
    f = charts.get(v, ("", ""))[1]
    return key(f) if f else None

def meets_box(v):
    m = charts.get(v, ("", ""))[0]
    return not m or not key(box) < key(m)

steps, cur = [], installed
while key(cur) < key(target):
    f = floor(target)
    if f is None or not key(cur) < f:
        nxt = target
    else:
        nxt = None
        for v in sorted((v for v in charts if key(cur) < key(v) < key(target)), key=key):
            vf = floor(v)
            if (vf is not None and key(cur) < vf) or not meets_box(v):
                continue
            nxt = v
    if nxt is None:
        sys.exit("no published release can be upgraded from %s" % cur)
    steps.append((cur, nxt))
    cur = nxt
if not steps:
    sys.exit("%s is not below %s: there is no step to assert" % (installed, target))
for a, b in steps:
    print(a + " -> " + b)
PY
}

# upgrade_qbittorrent <jar>: sign in through the tunnel; any 2xx is a sign-in.
upgrade_qbittorrent() {
  local jar=$1 password code
  password=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)
  [ -n "$password" ] || { echo "the release Secret holds no qBittorrent password"; return 1; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 30 -c "$jar" \
    --data-urlencode "username=admin" --data-urlencode "password=${password}" \
    "http://127.0.0.1:${PF_PORT}/api/v2/auth/login" 2>/dev/null || true)
  case "$code" in
    2??) return 0 ;;
    *)
      echo "qBittorrent's API answered ${code:-nothing} to its own password"
      return 1
      ;;
  esac
}

# upgrade_torrent_state <jar> <name>: one torrent as "state category bytes", or nothing.
upgrade_torrent_state() {
  local jar=$1 name=$2
  curl -sS --max-time 30 -b "$jar" "http://127.0.0.1:${PF_PORT}/api/v2/torrents/info" 2>/dev/null |
    UPG_NAME="$name" python3 -c 'import json, os, sys
try:
    torrents = json.load(sys.stdin)
except Exception:
    sys.exit(0)
mine = [t for t in torrents if t.get("name") == os.environ["UPG_NAME"]]
if len(mine) != 1:
    sys.exit(0)
t = mine[0]
print("%s %s %s" % (t.get("state", ""), t.get("category", ""), t.get("total_size", "")))' || true
}

# upgrade_sonarr_naming <set|check>: sonarr's naming settings through its own API.
# The format is one no default holds, so a value equal to it can only be there
# because the setting is, and it keeps the season and episode tokens because the app
# refuses a format without them (ValidStandardEpisodeFormatValidator). The API is
# reachable only through the tunnel, with the chart's key from the release Secret.
UPGRADE_NAMING_FORMAT='{Series Title} - S{season:00}E{episode:00} - s5n-e2e'
upgrade_sonarr_naming() {
  local mode=$1 key code
  key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.sonarr-apikey}' 2>/dev/null | base64 -d || true)
  [ -n "$key" ] || { echo "the release Secret holds no sonarr API key"; return 1; }
  port_forward sonarr-0 8989 || return 1
  if [ "$mode" = set ]; then
    # The whole resource, read, one field changed, saved back: the API validates it as the UI does.
    code=$(curl -sS -o "$WORK/upgrade-naming.json" -w '%{http_code}' --max-time 30 \
      "http://127.0.0.1:${PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" || true)
    case "$code" in
      2??) ;;
      *)
        echo "sonarr answered ${code:-nothing} to its own API key"
        port_forward_stop
        return 1
        ;;
    esac
    python3 - "$WORK/upgrade-naming.json" "$WORK/upgrade-naming-put.json" "$UPGRADE_NAMING_FORMAT" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
doc["standardEpisodeFormat"] = sys.argv[3]
json.dump(doc, open(sys.argv[2], "w"))
PY
    code=$(curl -sS -o "$WORK/upgrade-naming-put.out" -w '%{http_code}' --max-time 30 -X PUT \
      -H 'Content-Type: application/json' --data @"$WORK/upgrade-naming-put.json" \
      "http://127.0.0.1:${PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" || true)
    case "$code" in
      2??) ;;
      *)
        echo "sonarr answered ${code:-nothing} to the naming settings it was sent: $(head -c 300 "$WORK/upgrade-naming-put.out" 2>/dev/null)"
        port_forward_stop
        return 1
        ;;
    esac
  fi
  # Read back whatever this call did: a save that answered and did not stick.
  curl -sS -o "$WORK/upgrade-naming.json" --max-time 30 \
    "http://127.0.0.1:${PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" 2>/dev/null || true
  port_forward_stop
  UPG_NAMING=$(python3 -c 'import json, sys
try:
    print(json.load(open(sys.argv[1])).get("standardEpisodeFormat", ""))
except Exception:
    print("")' "$WORK/upgrade-naming.json" 2>/dev/null || true)
  echo "  sonarr naming (${mode}): standardEpisodeFormat=${UPG_NAMING:-unreadable}"
  [ "$UPG_NAMING" = "$UPGRADE_NAMING_FORMAT" ] ||
    { echo "sonarr's standardEpisodeFormat is '${UPG_NAMING}', not '${UPGRADE_NAMING_FORMAT}': the setting did not ${mode}"; fail=1; }
}

# upgrade_torrent_add <name>: one torrent into qBittorrent through its own API, in a
# category the wiring made. Added paused: the tracker does not exist, and what is
# asserted is that the client still has it afterwards, not that it downloaded.
upgrade_torrent_add() {
  local name=$1 jar="$WORK/upgrade-qbt-add.jar" code
  mkdir -p "$WORK/upgrade"
  printf 's5n e2e: a payload the upgrade has to keep\n' >"$WORK/upgrade/${name}"
  python3 hack/make-torrent.py --file "$WORK/upgrade/${name}" --name "$name" \
    --announce http://tracker.example.invalid/announce \
    --out "$WORK/upgrade/${name}.torrent" --meta "$WORK/upgrade/${name}.json" >/dev/null ||
    { echo "could not build the upgrade's test torrent"; return 1; }
  port_forward qbittorrent-0 8080 || return 1
  upgrade_qbittorrent "$jar" || { port_forward_stop; return 1; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 60 -b "$jar" \
    -F "torrents=@$WORK/upgrade/${name}.torrent" \
    -F "savepath=/data/downloads/movies" -F "category=movies" -F "paused=true" \
    "http://127.0.0.1:${PF_PORT}/api/v2/torrents/add" 2>/dev/null || true)
  port_forward_stop
  case "$code" in
    2??) return 0 ;;
    *)
      echo "qBittorrent answered ${code:-nothing} when the upgrade's torrent was added"
      return 1
      ;;
  esac
}

# upgrade_torrent_check <name> <when>: the client still holds the torrent in its category.
upgrade_torrent_check() {
  local name=$1 when=$2 jar="$WORK/upgrade-qbt-read.jar" state="" i
  port_forward qbittorrent-0 8080 || { fail=1; return 0; }
  upgrade_qbittorrent "$jar" || { port_forward_stop; fail=1; return 0; }
  for i in $(seq 1 30); do
    state=$(upgrade_torrent_state "$jar" "$name")
    [ -n "$state" ] && break
    sleep 2
  done
  port_forward_stop
  echo "  torrent ${when}: ${name}: ${state:-missing} (state category bytes)"
  [ -n "$state" ] ||
    { echo "qBittorrent does not hold ${name} ${when}"; fail=1; return 0; }
  case "$state" in
    *" movies "*) ;;
    *) echo "${name} is not in the movies category ${when}: ${state}"; fail=1 ;;
  esac
}

# upgrade_login <label> <address>: the box's one account at the edge, and an app path
# behind it -- the redirect, the portal taking the install's password, then the app.
# The certificate is the preinstalled scenario's subject, and the app's own answer is
# not either: only that it is not the portal's.
upgrade_login() {
  local label=$1 addr=$2 jar="$WORK/upgrade-login-jar.txt" hdrs="$WORK/upgrade-login-headers.txt" code location
  rm -f "$jar"
  : >"$hdrs"
  code=$(curl -sS -k -D "$hdrs" -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${addr}" "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  login ${label}: GET /sonarr/ with no cookie: ${code} -> ${location%%\?*}"
  [ "$code" = 302 ] ||
    { echo "an app path answered ${code} with no session ${label}: the login is not in front of it"; fail=1; return 0; }
  case "$location" in
    "https://${DOMAIN}/auth/"*) : ;;
    *)
      echo "an app path sent the browser to ${location} ${label}, not the portal"
      fail=1
      return 0
      ;;
  esac
  portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/sonarr/" "$addr" -
  echo "  login ${label}: POST /auth/api/firstfactor: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] ||
    { echo "the portal refused the box's own account ${label} (${PORTAL_CODE})"; fail=1; return 0; }
  : >"$hdrs"
  code=$(curl -sS -k -D "$hdrs" -o /dev/null -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  login ${label}: GET /sonarr/ with that session: ${code} -> ${location%%\?*}"
  case "$code" in
    2??) ;;
    30*)
      case "$location" in
        "https://${DOMAIN}/auth/"*)
          echo "an app path sent the signed-in browser back to the portal ${label}"
          fail=1
          ;;
      esac
      ;;
    *)
      echo "an app path answered ${code} to the session the portal issued ${label}"
      fail=1
      ;;
  esac
}

# apps_ready <tag> <when>: every app pod Ready, by the chart's own instance and app labels.
apps_ready() {
  if ! $K -n "$NS" wait --for=condition=Ready pod \
    -l 'app.kubernetes.io/instance=s5n,s5n.io/app' --timeout=420s \
    >"$WORK/upgrade-ready-$1.txt" 2>&1; then
    echo "${2}: not every app is Ready:"
    sed 's/^/    /' "$WORK/upgrade-ready-$1.txt"
    $K -n "$NS" get pods
    fail=1
    return 1
  fi
  echo "  ${2}: every app Ready"
}

upgrade_box() {
  # ---- what ghcr publishes --------------------------------------------------
  # The mirror and the binary first, so a host with no route fails in seconds naming
  # what it could not reach, not in the middle of an install.
  log "mirroring every published chart from ${PUBLISHED_CHARTS_REPO}"
  if ! published=$(published_chart_versions); then
    echo "could not list ${PUBLISHED_CHARTS_REPO}: the upgrade scenario needs a route to ghcr.io"
    fail=1
    return 0
  fi
  if ! mirror_published_charts; then
    echo "could not mirror the published charts"
    fail=1
    return 0
  fi
  if ! printf '%s\n' "$published" | grep -qxF "$UPGRADE_FROM"; then
    echo "ghcr holds no ${UPGRADE_FROM}, the release this scenario installs: updates from it cannot be tested"
    fail=1
    return 0
  fi

  log "box ${UPGRADE_FROM} from its GitHub release, verified against sha256sums.txt"
  if ! fetch_published_box "$UPGRADE_FROM" "$WORK/published-box"; then
    echo "could not fetch box-v${UPGRADE_FROM}: the upgrade scenario needs a route to github.com"
    fail=1
    return 0
  fi
  published_says=$("$PUBLISHED_BOX" version 2>&1) || true
  [ "$published_says" = "$UPGRADE_FROM" ] ||
    { echo "the published binary reports '${published_says}', want ${UPGRADE_FROM}"; fail=1; return 0; }

  # ---- this tree's chart, above everything published ------------------------
  # One patch above the newest of Chart.yaml and every published chart: an automatic
  # release publishes a patch Chart.yaml never records (release.yaml's version rule).
  if ! tree_release=$(printf '%s\n' "$published" | python3 -c 'import sys
versions = [[int(p) for p in v.split(".")] for v in [sys.argv[1]] + sys.stdin.read().split()]
tree = max(versions)
tree[2] += 1
print(".".join(str(p) for p in tree))' "$CHART_VERSION"); then
    fail=1
    return 0
  fi
  log "publishing this tree's chart as ${tree_release}, above every published release"
  update_chart "$WORK/chart-upgrade" "$tree_release" || { fail=1; return 0; }

  # The update path from the charts' own floors: none would make every assertion below vacuous.
  if ! expected_steps=$(upgrade_expected_steps "$UPGRADE_FROM" "$tree_release" "$CHART_VERSION" \
    "$WORK/published-charts" "$WORK/charts"); then
    echo "could not work out the update path from ${UPGRADE_FROM} to ${tree_release}"
    fail=1
    return 0
  fi
  echo "  the path the releases' upgrade-from floors require:"
  printf '%s\n' "$expected_steps" | sed 's/^/    /'

  # ---- the install a published release makes --------------------------------
  log "box bootstrap: the platform layer, then root's first install (box and chart ${UPGRADE_FROM})"
  # The published wiring image too, since a real box never runs a newer Job on an older chart.
  awk '/^wiring:/{skip=1; next} skip && /^[^ #]/{skip=0} !skip' "$WORK/values.yaml" >"$WORK/values.published.yaml"
  mv "$WORK/values.published.yaml" "$WORK/values.yaml"
  if grep -q '^wiring:' "$WORK/values.yaml"; then
    echo "the published install's values still override the wiring image"; fail=1; return 0
  fi
  BOX_BIN="$PUBLISHED_BOX"
  INSTALL_VERSION="$UPGRADE_FROM"
  # The published release's own catalog: every app here except lidarr, bazarr, sabnzbd and filebrowser.
  APPS="qbittorrent,sonarr,radarr,prowlarr,plex,tautulli,seerr,qui,autobrr,maintainerr,pbh"
  PUBLISHED_TRANSCRIPTS="$WORK/bootstrap1.txt"
  if bootstrap "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1; return 0
  fi
  grep -qF "chart: s5n ${UPGRADE_FROM} (${CHART_REPO}:${UPGRADE_FROM})" "$WORK/bootstrap1.txt" ||
    { echo "box did not pull ${CHART_REPO}:${UPGRADE_FROM}"; fail=1; }
  grep -q "^wiring ok" "$WORK/bootstrap1.txt" ||
    { echo "the published install did not report a healthy receipt"; fail=1; }
  # The published box prints its five-row receipt; the old output is the update's input, on purpose.
  [ "$fail" = 0 ] || return 0
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$UPGRADE_FROM" ] ||
    { echo "the release is on ${release_chart}, want the published ${UPGRADE_FROM}"; fail=1; }
  apps_ready installed "the published install" || return 0

  # ---- the state the upgrade has to keep ------------------------------------
  # Three things a user's box has and an upgrade could silently lose: an Arr setting,
  # a torrent the client keeps only because it wrote resume data, and the login.
  log "state: a sonarr setting through its API, a torrent in qBittorrent, the login"
  upgrade_sonarr_naming set || { fail=1; return 0; }
  upgrade_torrent_add s5n-e2e-upgrade.bin || { fail=1; return 0; }
  # A torrent added a second ago lives only in the running client's memory, so the pod
  # is replaced once: otherwise the check after the upgrade would prove the pod never
  # restarted, not that the torrent is the box's.
  log "restarting qBittorrent so the torrent is on disk, then reading it back"
  local old_uid new_uid="" i
  old_uid=$($K -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' 2>/dev/null) || true
  $K -n "$NS" delete pod qbittorrent-0 --wait=true --timeout=180s >/dev/null ||
    { echo "could not restart qbittorrent-0"; fail=1; return 0; }
  # The StatefulSet recreates the pod after the delete, so wait for a new uid, then Ready.
  for i in $(seq 1 60); do
    new_uid=$($K -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' 2>/dev/null) || true
    [ -n "$new_uid" ] && [ "$new_uid" != "$old_uid" ] && break
    sleep 2
  done
  if [ -z "$new_uid" ] || [ "$new_uid" = "$old_uid" ] ||
    ! $K -n "$NS" wait --for=condition=Ready pod/qbittorrent-0 --timeout=300s >/dev/null 2>&1; then
    echo "qbittorrent-0 did not come back Ready after its restart"; fail=1; return 0
  fi
  upgrade_torrent_check s5n-e2e-upgrade.bin "before the update"
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}') || true
  [ -n "$gw_addr" ] || { echo "the Gateway has no address to ask the login at"; fail=1; return 0; }
  upgrade_login "before the update" "$gw_addr"
  [ "$fail" = 0 ] || return 0

  # The platform the published release pins, for the report: where it differs from this
  # tree's, the update's platform half is what moves it, and platform_pins below is what
  # fails when it did not.
  if tar -xzOf "$WORK/published-charts/s5n-${UPGRADE_FROM}.tgz" s5n/platform.yaml >"$WORK/published-platform.yaml" 2>/dev/null; then
    if published_pins=$(go run ./hack/versions "$WORK/published-platform.yaml" 2>&1); then
      if [ "$published_pins" = "$pins" ]; then
        echo "  the published release pins the same platform as this tree"
      else
        echo "  the published release pins another platform (this tree's first):"
        diff <(printf '%s\n' "$pins") <(printf '%s\n' "$published_pins") | sed 's/^/    /' || true
      fi
    else
      echo "  could not read ${UPGRADE_FROM}'s platform pins: ${published_pins}"
    fi
  fi

  # ---- the update ----------------------------------------------------------
  log "box update: ${UPGRADE_FROM} -> ${tree_release}, the tree's box over the published install"
  update_started=$(date -u +%Y-%m-%dT%H:%M:%SZ) || true
  # This tree's chart runs this tree's wiring Job.
  cat >>"$WORK/values.yaml" <<EOF
wiring:
  image:
    tag: ${IMAGE_TAG}
EOF
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-upgrade.txt" 2>&1; then
    cat "$WORK/update-upgrade.txt"
  else
    cat "$WORK/update-upgrade.txt"; fail=1; return 0
  fi

  # The plan: from, to, and one row per step the floors require.
  step_count=$(printf '%s\n' "$expected_steps" | grep -c '')
  case "$step_count" in
    1) step_word=step ;;
    *) step_word=steps ;;
  esac
  grep -qF "s5n ${UPGRADE_FROM} → ${tree_release} · ${step_count} ${step_word}" "$WORK/update-upgrade.txt" ||
    { echo "the update did not plan ${UPGRADE_FROM} → ${tree_release} as ${step_count} ${step_word}:"; head -3 "$WORK/update-upgrade.txt"; fail=1; }
  if [ "$step_count" -gt 1 ]; then
    # One quiet row per step, in the floors' order.
    while read -r from arrow to; do
      [ -n "$from" ] || continue
      grep -qE "^· ${from//./\\.} ${arrow} ${to//./\\.}  " "$WORK/update-upgrade.txt" ||
        { echo "the plan has no row for step ${from} ${arrow} ${to}:"; sed -n '1,12p' "$WORK/update-upgrade.txt"; fail=1; }
    done <<<"$expected_steps"
  fi

  # The release is the tree's: a step stopped halfway is not the update a timer makes.
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$tree_release" ] ||
    { echo "the release is on ${release_chart}, want the tree's ${tree_release}"; fail=1; }

  # The platform is this tree's: every component box manages, the login included, runs
  # the pin the tree's charts/s5n/platform.yaml names, so an update that froze the
  # platform on the published release's versions fails here.
  log "the platform: every component box manages runs this tree's pin"
  platform_pins "after the update" updated

  # Every app healthy, and the wiring that ran is this step's, not the install's.
  apps_ready updated "after the update"
  wiring_status=$(status_field 'd["status"]') || true
  [ "$wiring_status" = ok ] ||
    { echo "the wiring receipt says ${wiring_status:-nothing}: the step's wiring did not pass"; fail=1; }
  job_start=$($K -n "$NS" get job s5n-wiring -o jsonpath='{.status.startTime}' 2>/dev/null) || true
  job_done=$($K -n "$NS" get job s5n-wiring -o jsonpath='{.status.completionTime}' 2>/dev/null) || true
  [ -n "$job_start" ] && [ -n "$job_done" ] ||
    { echo "the step left no completed wiring Job (start '${job_start}', completion '${job_done}')"; fail=1; }
  python3 - "$job_start" "$job_done" "$update_started" <<'PY' || fail=1
import sys
from datetime import datetime
job_start, job_done, step = sys.argv[1:4]
parse = lambda s: datetime.fromisoformat(s.replace("Z", "+00:00"))
if parse(job_start) < parse(step):
    sys.exit(f"the wiring Job started {job_start}, before this run began at {step}: it is the install's run, not the step's")
print(f"  wiring Job {job_start} -> {job_done}")
PY

  # The state, read through the app or the edge that owns it, never off the disk.
  upgrade_sonarr_naming check || fail=1
  upgrade_torrent_check s5n-e2e-upgrade.bin "after the update" || fail=1
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}') ||
    { echo "the Gateway has no address to ask the login at after the update"; fail=1; return 0; }
  upgrade_login "after the update" "$gw_addr"
}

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
MIGRATE_QUI_INSTANCE=home-qbit
# The source's account, deliberately not box's (s5n): the migration's job is to make it box's.
MIGRATE_SOURCE_ACCOUNT=source-login
# The one app whose version this fixture varies: a config a v7.3.0 wrote is
# config-version 27 with no `privacy:` block (PBH removes it in migration 22, writes
# it back in 41), and the release's v9.5.4 has to start on it. No renovate comment: a
# bump would stop exercising that.
MIGRATE_PBH_IMAGE=ghostchu/peerbanhelper:v7.3.0@sha256:53b3daccaa9e1dfb929540a4ad5026963a054b8af51099fa84860a8a1989e58b
# The name a v7 config keys each downloader by; migration 32 re-keys it to a UUID and
# keeps the old key as `name:`. Deliberately not the name wiring's downloader has, so
# only the endpoint the migration pointed at box's qBittorrent still ties them.
MIGRATE_PBH_DOWNLOADER=source-qbit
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
MIGRATE_PLEX_TOKEN=token-0000000000000000-synthetic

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
  # registry client is built; and the host's CA bundle (as the file the path
  # resolves to, since some hosts symlink it into a directory the container lacks).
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
  # A cutover records this host's machine-id beside the tree it leaves here, and a
  # run only copies that tree on the host that names itself the same: the container
  # is not another machine, so it reads the host's identity.
  local id_args=()
  for candidate in /etc/machine-id /var/lib/dbus/machine-id; do
    [ -f "$candidate" ] && id_args=(-v "${candidate}:${candidate}:ro") && break
  done
  docker run --rm -u 0 --network host -w "$WORK" \
    -v "${WORK}:${WORK}" ${extra_mount[@]+"${extra_mount[@]}"} --tmpfs /tmp:rw,size=1g \
    --tmpfs /tmp/box-tmp:rw,size="${BOX_ROOT_TMPFS:-1g}" \
    -v "${bundle}:/etc/ssl/certs/ca-certificates.crt:ro" \
    ${id_args[@]+"${id_args[@]}"} \
    ${log_args[@]+"${log_args[@]}"} \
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
  $K -n "$ns" port-forward "$target" "${MIGRATE_PF_PORT}:${port}" >"$log" 2>&1 &
  MIGRATE_PF_PID=$!
  for i in $(seq 1 60); do
    if curl -sS -o /dev/null --max-time 2 "http://127.0.0.1:${MIGRATE_PF_PORT}/" 2>/dev/null; then
      return 0
    fi
    # kubectl port-forward exits on the first connection the pod refuses, and an app
    # still starting behind a Ready pod kills the tunnel; polling a dead tunnel never
    # succeeds, so open it again on the same port.
    if ! kill -0 "$MIGRATE_PF_PID" 2>/dev/null; then
      $K -n "$ns" port-forward "$target" "${MIGRATE_PF_PORT}:${port}" >>"$log" 2>&1 &
      MIGRATE_PF_PID=$!
    fi
    sleep 1
  done
  echo "port-forward to ${ns}/${target}:${port} never answered"
  sed 's/^/    /' "$log" 2>/dev/null || true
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
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/qbittorrent
            type: Directory
        - name: downloads
          hostPath:
            path: ${src}/var/data/Downloads
            type: Directory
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
  local name=s5n-e2e-sample.bin
  printf 's5n e2e: a synthetic payload for the one torrent\n' >"$WORK/source/$name"
  python3 hack/make-torrent.py --file "$WORK/source/$name" --name "$name" \
    --announce http://tracker.example.invalid/announce \
    --out "$WORK/source/s5n-e2e-sample.torrent" --meta "$WORK/source/s5n-e2e-sample.json" \
    >/dev/null || { echo "could not build the source's test torrent"; return 1; }
  mkdir -p "$WORK/hostfs/legacy/var/data/Downloads/Movies"
  cp "$WORK/source/$name" "$WORK/hostfs/legacy/var/data/Downloads/Movies/$name"

  migrate_forward "$MIGRATE_LEGACY_NS" svc/qbittorrent "$MIGRATE_QBIT_PORT" || return 1
  # The port is chosen inside migrate_forward, so the base is built after it.
  base="http://127.0.0.1:${MIGRATE_PF_PORT}"
  jar="$WORK/source/qbittorrent.jar"
  code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$jar" --max-time 30 \
    -F "torrents=@$WORK/source/s5n-e2e-sample.torrent" \
    -F "savepath=/downloads/Movies" -F "category=Movies" -F "paused=false" -F "stopped=false" \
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
migrate_source_arr() { # migrate_source_arr <app> <port> <category> <folder> <config> <key out> <pw file>
  local app=$1 port=$2 category=$3 folder=$4 config=$5 keyout=$6 pwfile=$7 out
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
  printf '%s\n' "${out%% *}" >"$keyout"
  printf '%s\n' "${out##* }" >"$WORK/source/${app}.client-id"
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
  if sed -n 's/^\([^ ]*\) = .*/\1/p' "$file" | grep -q '[A-Z]'; then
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
    if mine[0].get("save_path") != "/data/downloads/Movies":
        sys.exit(f"the migrated torrent saves under {mine[0].get('save_path')!r}, want /data/downloads/Movies")
    note = "the torrent still in Movies under /data/downloads/Movies"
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
  if ! printf '%s\n' "$got" | grep -qx 'root:/data/media/movies'; then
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
  $KIND load docker-image --name "$rcluster" "$IMAGE" >/dev/null 2>&1 || {
    echo "could not load the s5n image into the rehearsal cluster"; return 1; }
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
  if kubectl --context "$ctx" -n "$NS" get networkpolicy s5n-egress -o yaml 2>/dev/null \
    | grep -q '0.0.0.0/0'; then
    echo "a second box apply unlocked the rehearsal box: its egress policy has the internet rule again"
    return 1
  fi
  echo "  a second box apply kept the lock: the release changed nothing and the egress policy has no internet rule"
  return 0
}

migrate_box() {
  local src="$WORK/hostfs/legacy" puid pgid plan report app instance folder port category
  local key secret code pin expected revision after plex_repo plex_tag plex_digest
  local i left
  local tautulli_conf tautulli_key tautulli_ready tautulli_plex tautulli_detail answer
  # The seedbox's user is this run's user, so the source's configs stay readable to
  # discover and cutover. box itself runs as root, as on any real host, so a file the
  # migration fails to hand over stays root's and the assertions catch it. It must
  # never be root, or that check proves nothing.
  puid=$(id -u)
  pgid=$(id -g)
  [ "$puid" != 0 ] && [ "$pgid" != 0 ] || {
    echo "the migration's seedbox user ${puid}:${pgid} must not be root: box runs as root here"; fail=1; return 0; }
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
  survey=$(ls "$WORK"/migrate-*-survey.tar.gz 2>/dev/null | head -1) || true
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
  if ! rehearsal_box; then fail=1; fi
  rehearsal_cleanup "$src"
  [ "$fail" = 0 ] || return 0

  # ---- a fresh cluster, with box's roots bound in --------------------------
  # box never removes a cluster it did not install: the operator's cut-over does.
  log "deleting the source cluster (the host directories stay) and creating a fresh one"
  $KIND delete cluster --name "$CLUSTER" >/dev/null
  $KIND create cluster --name "$CLUSTER" --config "$KIND_CONFIG" --wait 120s
  $KIND load docker-image --name "$CLUSTER" "$IMAGE" >/dev/null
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
  grep -qE '^ +the config is newer than the app$' "$WORK/apply-downgrade.txt" ||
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
  grep -qE '^  ! sonarr +9\.9\.9 → [0-9][0-9.]* · the config is newer than the app$' "$WORK/apply-migrate-rows.txt" ||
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
  case "$exec_start" in
    */box\ update\ --timer\ --record\ "${WORK}/cluster.yaml"\ --grant\ "${WORK}/grant.yaml"\ --values\ "${WORK}/values.yaml") : ;;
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
  grep -qE '^· torrent port +picked +[0-9]+$' "$WORK/apply-migrate.txt" ||
    { echo "the migrate install did not say it picked a torrent port:";
      grep -i 'torrent port' "$WORK/apply-migrate.txt" || true; fail=1; }
  assert_torrent_port "the migrate install"
  # The snapshot it read, and the chart it installed, are both in the run log.
  migrate_logs=$(box_logs migrate-apply)
  [ -n "$migrate_logs" ] ||
    { echo "box migrate apply wrote no run log under ${BOX_LOG_DIR}"; ls -l "${BOX_LOG_DIR}" 2>/dev/null | head; fail=1; }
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
  [ -n "$qui_source_id" ] && [ "$qui_owned" = "$qui_source_id" ] ||
    { echo "owned.json records qui instance ${qui_owned:-nothing}, want the source's ${qui_source_id:-unknown}"; fail=1; }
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
    [ -n "$want" ] && [ "$got" = "$want" ] ||
      { echo "owned.json records autobrr's ${instance} client as ${got:-nothing}, want the source's ${want:-unknown}"; fail=1; }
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
    if sed -n 's/^\([^ ]*\) = .*/\1/p' <<<"$tautulli_conf" | grep -q '[A-Z]'; then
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
      [ -n "$pbh_id" ] && [ "$pbh_id" = "$pbh_owned" ] ||
        { echo "the Job recorded ${pbh_owned:-no} downloader id, and PeerBanHelper's one downloader is ${pbh_id:-none}"; fail=1; }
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
# ---- scenario: migrate-keep ------------------------------------------------
# The same source install as `migrate`, but the source's cluster is kept: box
# installs onto it and adopts in place, the source's workloads stay at 0 replicas
# so scaling them back up is the rollback, and box never touches them.
#
# The cutover must: refuse unattended when nothing has read the source, keeping the
# read as a survey and naming `box migrate discover`; stop when an app the earlier
# read had is gone, and name it; list an app that came back as new and keep it; then
# install beside the source, rewrite configs in place, rename data rather than move
# it, keep the API keys and download-client ids, and write nothing on a second apply.
migrate_keep_box() {
  local src="$WORK/hostfs/legacy" puid pgid app instance folder port category key secret code
  local expected revision plex_repo plex_tag plex_digest pin snapshot kept started
  puid=$(id -u)
  pgid=$(id -g)
  DATA_PATH="$src/var/data"
  CONFIG_PATH="$WORK/hostfs/config"
  mkdir -p "$WORK/source"

  # The system's temporary directory this scenario gives box, empty at the end.
  BOX_TMP="$WORK/box-tmp"
  rm -rf "$BOX_TMP"
  mkdir -p "$BOX_TMP"
  chmod 700 "$BOX_TMP"

  pin=$(variant_pin plex) ||
    { echo "could not read the chart's plex pin from charts/s5n/variants.yaml"; fail=1; return 0; }
  read -r plex_repo plex_tag plex_digest <<<"$pin"
  MIGRATE_PLEX_IMAGE="${plex_repo}:${plex_tag}${plex_digest:+@${plex_digest}}"

  log "the source install's host tree under ${src}"
  # The preamble's box roots go, so the config root starts as empty as `box configure`
  # makes one, on a tree this user owns.
  docker exec "${CLUSTER}-control-plane" bash -c "
    rm -rf '$CONFIG_PATH' '$WORK/hostfs/data'
    mkdir -p '$CONFIG_PATH'
    chown -R '${puid}:${pgid}' '$WORK/hostfs'"
  mkdir -p "$src/var/data/qbittorrent" "$src/var/data/sonarr" "$src/var/data/${MIGRATE_RADARR_INSTANCE}" \
    "$src/var/data/${MIGRATE_SONARR_4K_INSTANCE}" "$src/var/data/${MIGRATE_RADARR_4K_INSTANCE}" \
    "$src/var/data/plex"
  for instance in $MIGRATE_ARRS; do
    arr_facts "$instance" || { fail=1; return 0; }
    folder=${ARR_FOLDER#/library/}
    mkdir -p "$src/var/data/Downloads/${ARR_DOWNLOAD}" "$src/var/data/library/${folder}"
    printf 's5n e2e: a downloaded file, and the import that is the same inode\n' \
      >"$src/var/data/Downloads/${ARR_DOWNLOAD}/${instance}.mkv"
    ln -f "$src/var/data/Downloads/${ARR_DOWNLOAD}/${instance}.mkv" \
      "$src/var/data/library/${folder}/${instance}.mkv"
  done
  for app in qbittorrent $MIGRATE_ARRS; do
    printf 's5n e2e: this config directory was the source install\n' >"$src/var/data/${app}/.s5n-e2e-source"
  done
  printf 's5n e2e: this config directory was the source install\n' >"$src/var/data/plex/.s5n-e2e-source"
  # An operator's script in a config directory is one that runs: its execute bit
  # is part of what the migration carries.
  migrate_seed_script "$src/var/data/qbittorrent"
  MIGRATE_QBIT_PASSWORD=$(openssl rand -hex 16)
  printf '%s' "$MIGRATE_QBIT_PASSWORD" >"$WORK/source/qbittorrent-password"
  chmod 600 "$WORK/source/qbittorrent-password"
  # A port this cluster can hold, so the install keeps it instead of picking one.
  migrate_legacy_conf "$src/var/data/qbittorrent/qBittorrent/qBittorrent.conf" "$MIGRATE_QBIT_PASSWORD" \
    "$MIGRATE_SOURCE_TORRENT_PORT" ||
    { echo "could not write the source qBittorrent's config"; fail=1; return 0; }

  grep -qF "containerPath: ${WORK}" "$KIND_CONFIG" ||
    { echo "the kind config has no mount for ${WORK}: the source's files would be inside the node only"; fail=1; return 0; }

  log "the source install: four apps over host directories, in namespace ${MIGRATE_LEGACY_NS}"
  migrate_source_manifests "$WORK/source-manifests.yaml" "$src" "$puid" "$pgid"
  if ! $K apply -f "$WORK/source-manifests.yaml" >"$WORK/source-apply.txt" 2>&1; then
    cat "$WORK/source-apply.txt"; fail=1; return 0
  fi
  for app in qbittorrent $MIGRATE_ARRS plex; do
    if ! $K -n "$MIGRATE_LEGACY_NS" rollout status "deployment/${app}" --timeout=300s; then
      echo "${app} never became ready in the source install"
      $K -n "$MIGRATE_LEGACY_NS" get pods
      fail=1; return 0
    fi
  done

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

  # The source stops with its workloads at 0: scaling them back up is the rollback.
  log "stopping the source, and keeping the cluster it runs on"
  $K -n "$MIGRATE_LEGACY_NS" scale deployment --all --replicas=0 >/dev/null
  for app in qbittorrent $MIGRATE_ARRS plex; do
    $K -n "$MIGRATE_LEGACY_NS" wait --for=delete pod -l "app=${app}" --timeout=180s >/dev/null 2>&1 || true
  done
  [ -f "$src/var/data/qbittorrent/qBittorrent/categories.json" ] ||
    { echo "the source qBittorrent wrote no categories.json: migrate would have no category paths to rewrite"; fail=1; }
  [ "$fail" = 0 ] || return 0
  migrate_source_plex_covers "$src/var/data/plex" || { fail=1; return 0; }

  # The timer's units land in a directory this run names: --unit-dir is
  # bootstrap's switch, and the keep path installs a box on this host.
  KEEP_UNITS="$WORK/keep-units"
  keep_cutover() { # keep_cutover <snapshot> <extra arg>...
    local out=$1
    shift
    box_migrate migrate cutover --yes --out "$out" \
      --kubeconfig "$WORK/kubeconfig" --namespace "$MIGRATE_LEGACY_NS" --root / \
      --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
      --values "$WORK/values.yaml" --grant "$WORK/grant.yaml" \
      --record "$WORK/cluster.yaml" \
      --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
      --config-path "$CONFIG_PATH" --box-namespace "$NS" --paths-in-node --unit-dir "$KEEP_UNITS" "$@"
  }

  # ---- the first read of a source nothing has read ------------------------
  # An app deleted before now is invisible to this read, so unattended box refuses,
  # lists what it found, keeps the read as a survey, and names discover.
  snapshot="$WORK/final-keep.tar.gz"
  log "cutover with no earlier read: refused, keeping its read and naming box migrate discover"
  if keep_cutover "$snapshot" >"$WORK/keep-first-read.txt" 2>&1; then
    echo "cutover took the final snapshot of a source nothing had read before"; fail=1; return 0
  fi
  cat "$WORK/keep-first-read.txt"
  for want in "this is the first read of this source" \
    "sonarr (from sonarr, in ${MIGRATE_LEGACY_NS})" \
    "invisible to this read" \
    "box migrate discover" \
    "--no-prior-discover"; do
    grep -qF -- "$want" "$WORK/keep-first-read.txt" ||
      { echo "the first-read refusal does not say '${want}'"; fail=1; }
  done
  [ -e "$snapshot" ] &&
    { echo "a refused cutover wrote the final snapshot ${snapshot}"; fail=1; }
  # The kept read is what the next cutover compares against.
  kept=$(ls "$WORK"/migrate-*-survey.tar.gz 2>/dev/null | head -1) || true
  [ -n "${kept:-}" ] && [ -f "${kept:-}" ] ||
    { echo "the first-read refusal kept no survey: nothing would be on record"; fail=1; return 0; }
  echo "  the read it kept: ${kept}"

  # ---- an app the read of record had, and this one cannot find -------------
  # A deleted Deployment is exactly what box cannot see, which is why a read of
  # record matters. The run stops naming it and keeps this read too.
  log "deleting the source's Radarr after a read of record: cutover stops naming it"
  $K -n "$MIGRATE_LEGACY_NS" get deployment "$MIGRATE_RADARR_INSTANCE" -o yaml >"$WORK/radarr-deployment.yaml" ||
    { echo "could not read the source's Radarr Deployment"; fail=1; return 0; }
  $K -n "$MIGRATE_LEGACY_NS" delete deployment "$MIGRATE_RADARR_INSTANCE" >/dev/null ||
    { echo "could not delete the source's Radarr Deployment"; fail=1; return 0; }
  before=$(ls "$WORK"/migrate-*-survey.tar.gz 2>/dev/null | wc -l) || true
  if keep_cutover "$snapshot" >"$WORK/keep-diff-stop.txt" 2>&1; then
    echo "cutover migrated a source that lost an app its earlier read had"; fail=1; return 0
  fi
  cat "$WORK/keep-diff-stop.txt"
  for want in "earlier read: " \
    "${MIGRATE_RADARR_INSTANCE} (it was ${MIGRATE_RADARR_INSTANCE} in ${MIGRATE_LEGACY_NS})" \
    "cutover stops rather than migrate a source that lost one"; do
    grep -qF -- "$want" "$WORK/keep-diff-stop.txt" ||
      { echo "the diff stop does not say '${want}'"; fail=1; }
  done
  [ -e "$snapshot" ] &&
    { echo "the diff stop wrote the final snapshot ${snapshot}"; fail=1; }
  after=$(ls "$WORK"/migrate-*-survey.tar.gz 2>/dev/null | wc -l) || true
  [ "${after:-0}" -gt "${before:-0}" ] ||
    { echo "the diff stop kept no read of its own (${before} then ${after} surveys)"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- the app comes back, and is new since the earlier read ---------------
  log "putting the Radarr back the way the source had it, stopped"
  $K apply -f "$WORK/radarr-deployment.yaml" >/dev/null ||
    { echo "could not put the source's Radarr Deployment back"; fail=1; return 0; }
  $K -n "$MIGRATE_LEGACY_NS" scale deployment "$MIGRATE_RADARR_INSTANCE" --replicas=0 >/dev/null
  $K -n "$MIGRATE_LEGACY_NS" wait --for=delete pod -l "app=${MIGRATE_RADARR_INSTANCE}" --timeout=180s >/dev/null 2>&1 || true
  [ "$fail" = 0 ] || return 0

  # ---- something on the cluster box will not install over -----------------
  # box needs the node's :80 and :443, and the pre-flight looks past the source's
  # namespace for whatever holds them. The run stops after the final snapshot,
  # names the Service and --replace-cluster, and changes nothing: box does not
  # repair a cluster it did not install.
  log "a Service in another namespace holding the node's port 80: the keep path stops, naming it and the other road"
  $K create namespace frontdoor --dry-run=client -o yaml | $K apply -f - >/dev/null &&
    $K -n frontdoor create service loadbalancer frontdoor --tcp=80:80 --dry-run=client -o yaml |
    $K apply -f - >/dev/null ||
    { echo "could not put a Service on the node's port 80"; fail=1; return 0; }
  # A Flux mark on a source workload is a second blocker: Flux would scale the
  # stopped source back up beside box.
  $K -n "$MIGRATE_LEGACY_NS" label deployment "$MIGRATE_RADARR_INSTANCE" \
    kustomize.toolkit.fluxcd.io/name=legacy >/dev/null ||
    { echo "could not mark the source's Radarr as Flux's"; fail=1; return 0; }
  # A stop by design is a finished run: exit 0, snapshot written, next step named.
  if ! keep_cutover "$WORK/blocked.tar.gz" --no-prior-discover >"$WORK/keep-blocked.txt" 2>&1; then
    cat "$WORK/keep-blocked.txt"
    echo "a blocker on the cluster failed the run instead of stopping it after the snapshot"
    fail=1; return 0
  fi
  cat "$WORK/keep-blocked.txt"
  for want in \
    "  frontdoor/frontdoor: this LoadBalancer Service answers on 80" \
    "check: kubectl -n frontdoor get service frontdoor -o wide" \
    "  ${MIGRATE_LEGACY_NS}/${MIGRATE_RADARR_INSTANCE}: Flux manages this workload (kustomize.toolkit.fluxcd.io/name=legacy)" \
    "box does not change a cluster it did not install" \
    "--replace-cluster is the other road" \
    "box migrate apply $WORK/blocked.tar.gz"; do
    grep -qF -- "$want" "$WORK/keep-blocked.txt" ||
      { echo "the blocker stop does not say '${want}'"; fail=1; }
  done
  # The snapshot is what --replace-cluster and the apply that follows need.
  [ -f "$WORK/blocked.tar.gz" ] ||
    { echo "the blocker stop took no final snapshot"; fail=1; }
  if $K get namespace "$NS" >/dev/null 2>&1; then
    echo "box installed into ${NS} over a blocker it said would stop it"; fail=1
  fi
  # A cutover that stopped before the install scheduled nothing.
  if [ -e "$KEEP_UNITS/box-update.service" ]; then
    echo "a cutover that stopped after the snapshot wrote the update timer"; fail=1
  fi
  # The operator clears it, because box will not.
  $K -n "$MIGRATE_LEGACY_NS" label deployment "$MIGRATE_RADARR_INSTANCE" \
    kustomize.toolkit.fluxcd.io/name- >/dev/null ||
    { echo "could not remove the Flux mark"; fail=1; return 0; }
  $K delete namespace frontdoor --wait=true >/dev/null ||
    { echo "could not remove the blocking Service"; fail=1; return 0; }
  [ "$fail" = 0 ] || return 0

  # ---- the keep path: one command, onto this cluster ----------------------
  # No --replace-cluster: box installs onto the cluster the source runs on.
  # --no-prior-discover silences the first-read question; the diff still runs.
  started=$(date +%s)
  log "box migrate cutover: the final snapshot, then box onto this cluster and the adoption"
  if ! keep_cutover "$snapshot" --no-prior-discover >"$WORK/keep-cutover.txt" 2>&1; then
    cat "$WORK/keep-cutover.txt"; fail=1; return 0
  fi
  cat "$WORK/keep-cutover.txt"
  echo "  the keep path (snapshot, platform, install, adoption): $(( $(date +%s) - started ))s"
  # The read on record was diffed, and the app that came back is named as new.
  grep -q "^new since the earlier read (kept):$" "$WORK/keep-cutover.txt" ||
    { echo "the run did not diff against the read on record:"; grep -n "earlier read" "$WORK/keep-cutover.txt" || true; fail=1; }
  grep -qF "  ${MIGRATE_RADARR_INSTANCE} (from ${MIGRATE_RADARR_INSTANCE}, in ${MIGRATE_LEGACY_NS})" "$WORK/keep-cutover.txt" ||
    { echo "the run does not name the app that is new since the earlier read"; fail=1; }
  # The source's workloads are still here at 0: scaling them up is the rollback.
  for app in qbittorrent $MIGRATE_ARRS plex; do
    replicas=$($K -n "$MIGRATE_LEGACY_NS" get deployment "$app" -o jsonpath='{.spec.replicas}' 2>/dev/null || true)
    [ "$replicas" = 0 ] ||
      { echo "the source's ${app} is at ${replicas:-gone} replicas after the cutover: box changed a workload that is not its own"; fail=1; }
  done
  has_receipt "$WORK/keep-cutover.txt" ||
    { echo "box did not report a healthy receipt for the seedbox it installed beside the source"; fail=1; }
  rows_of "$WORK/keep-cutover.txt" >"$WORK/keep-cutover-rows.txt"
  rows_of "${snapshot%.tar.gz}-report.txt" >"$WORK/keep-report-rows.txt" 2>/dev/null || true
  rows_of "${snapshot%.tar.gz}-apply-report.txt" >"$WORK/keep-apply-rows.txt" 2>/dev/null || true
  # Plex's bulk stays on this host here too, when the host can name itself, and the
  # report says where, once; a host with no machine-id carries the bytes instead.
  if [ -n "$(cat /etc/machine-id 2>/dev/null || true)" ]; then
    [ "$(grep -cF -- "stays at ${src}/var/data/plex on this host, and the run that applies this snapshot here copies it from there" "$WORK/keep-report-rows.txt")" = 1 ] ||
      { echo "the keep path does not say once where Plex's data stays"; grep -F "stays at" "$WORK/keep-report-rows.txt" || true; fail=1; }
  else
    [ "$(grep -cF -- "carried its whole data -- metadata, artwork, thumbnails and its databases" "$WORK/keep-report-rows.txt")" = 1 ] ||
      { echo "the keep path does not say once what Plex's snapshot carries"; fail=1; }
  fi
  # What the migration did, named before it did it.
  grep -qE "^  ✓ data +Downloads → downloads · library → media$" "$WORK/keep-cutover-rows.txt" ||
    { echo "the plan does not say it renames the source's two data directories:";
      grep -E "^  ✓ data" "$WORK/keep-cutover-rows.txt" || true; fail=1; }
  grep -qE "^  ✓ library +4K/Movies → movies-4k · 4K/TV → tv-4k · Movies → movies · TV → tv$" "$WORK/keep-cutover-rows.txt" ||
    { echo "the plan does not say it renames the library's own directories onto box's categories:";
      grep -E "^  ✓ library" "$WORK/keep-cutover-rows.txt" || true; fail=1; }
  for instance in $MIGRATE_ARRS; do
    grep -qE "^  ${instance} +.*keeps its API key$" "$WORK/keep-apply-rows.txt" ||
      { echo "the plan did not say it keeps ${instance}'s API key"; fail=1; }
    grep -qE "^  ${instance} +.*keeps download client \"" "$WORK/keep-apply-rows.txt" ||
      { echo "the plan did not say it adopts ${instance}'s download client by id"; fail=1; }
  done
  [ "$fail" = 0 ] || return 0

  # ---- the timer, which the install scheduled last ------------------------
  # The keep path installs a box, so it writes the update timer for this
  # cutover's record, grant and values -- bootstrap's own bytes, in --unit-dir.
  for unit in box-update.service box-update.timer; do
    [ -f "$KEEP_UNITS/$unit" ] ||
      { echo "the keep install wrote no ${unit}: the box it installed would never update itself"; fail=1; continue; }
    unit_mode=$(stat -c '%a' "$KEEP_UNITS/$unit" 2>/dev/null || true)
    [ "$unit_mode" = 644 ] ||
      { echo "the keep install's ${unit} is mode ${unit_mode}, want 644: systemd reads it, not root alone"; fail=1; }
  done
  exec_start=$(sed -n 's/^ExecStart=//p' "$KEEP_UNITS/box-update.service" 2>/dev/null | sed 's/[[:space:]]*$//' || true)
  echo "  ExecStart: ${exec_start}"
  [ "$exec_start" = "${WORK}/box update --timer --record ${WORK}/cluster.yaml --grant ${WORK}/grant.yaml --values ${WORK}/values.yaml" ] ||
    { echo "the keep install's box-update.service runs '${exec_start}', want box update --timer for this run's record, grant and values"; fail=1; }
  grep -qE "^✓ updates +on · checked every 1h$" "$WORK/keep-cutover.txt" ||
    { echo "the keep install did not say what it scheduled"; fail=1; }
  for line in TimeoutStartSec=0 OnBootSec=10min OnUnitActiveSec=15min RandomizedDelaySec=10min WantedBy=timers.target; do
    grep -qxF "$line" "$KEEP_UNITS"/box-update.* 2>/dev/null ||
      { echo "the keep install's units have no ${line}:"; cat "$KEEP_UNITS"/box-update.* 2>/dev/null | head -12; fail=1; }
  done
  # --unit-dir writes the files and starts nothing, as it does for bootstrap.
  if grep -q "systemctl" "$WORK/keep-cutover.txt"; then
    echo "--unit-dir ran systemctl: $(grep -m1 "systemctl" "$WORK/keep-cutover.txt")"; fail=1
  fi
  # The second apply adopts into this box, so both unit files stay as they are.
  keep_unit_state() {
    for unit in box-update.service box-update.timer; do
      printf '%s %s\n' "$unit" "$(stat -c '%y' "$KEEP_UNITS/$unit")"
    done
  }
  keep_units_before=$(keep_unit_state)

  # ---- assertion 1: healthy, on the chart's own images ---------------------
  log "the migrated apps are ready on the chart's images, beside the source they came from"
  for instance in qbittorrent $MIGRATE_ARRS; do
    app=${instance%%-*}
    expected=$(chart_image "$app") || { echo "could not read the chart's ${app} pin"; fail=1; return 0; }
    wait_image_ready "${instance}-0" "$expected" ||
      { echo "${instance}-0 is not ready on the chart's ${expected} (it runs $(pod_image "${instance}-0" || true))"; fail=1; }
  done
  [ "$fail" = 0 ] || return 0
  # The torrent port is the source's own, kept: it is in this cluster's NodePort
  # range, no Service held it, so peers and any forward keep working.
  log "the torrent port: the install kept the ${MIGRATE_SOURCE_TORRENT_PORT} the source announced"
  grep -qE "^· torrent port +kept +${MIGRATE_SOURCE_TORRENT_PORT} from the source$" "$WORK/keep-cutover.txt" ||
    { echo "the keep install did not keep the source's torrent port ${MIGRATE_SOURCE_TORRENT_PORT}:";
      grep -i 'torrent port' "$WORK/keep-cutover.txt" || true; fail=1; }
  assert_torrent_port "the keep install" "$MIGRATE_SOURCE_TORRENT_PORT"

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
    # The library directory was renamed onto the instance's category; the
    # download category kept its name and its torrents.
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
  for instance in qbittorrent $MIGRATE_ARRS; do
    [ -f "$CONFIG_PATH/${instance}/.s5n-e2e-source" ] ||
      { echo "${CONFIG_PATH}/${instance}/ holds no marker: migrate did not copy the whole config directory"; fail=1; }
  done
  migrate_check_script "$CONFIG_PATH/qbittorrent" || fail=1
  # Plex's config is its whole data -- preferences, databases, artwork and
  # thumbnails, copied from the directory the snapshot recorded -- but neither the
  # Cache it rebuilds nor the file beside its home. Plex serving on those files is
  # asserted below.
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
  [ "$fail" = 0 ] || return 0

  # ---- assertion 4: the login's rules follow the app set -------------------
  log "the login: each migrated Arr's API is bypassed through the Gateway, and its UI is not"
  for instance in $MIGRATE_ARRS; do
    migrate_check_login_bypass "$instance" "$WORK/source/${instance}.key" || fail=1
  done

  # ---- assertion 5: the adopted client, and the receipt --------------------
  log "ownership: the wiring record names the source's download client, and the receipt is ok"
  $K -n "$NS" get configmap s5n-wiring -o jsonpath='{.data.owned\.json}' >"$WORK/keep-owned.json" 2>/dev/null || true
  for instance in $MIGRATE_ARRS; do
    python3 - "$WORK/keep-owned.json" "$instance" "$(cat "$WORK/source/${instance}.client-id")" <<'PY' || fail=1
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
  log "a second box migrate apply of the finished plan: one apply, nothing else"
  revision=$(helm_revision "$NS") || true
  if ! box_migrate migrate apply "$snapshot" --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --kubeconfig "$WORK/kubeconfig" --record "$WORK/cluster.yaml" \
    --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
    --config-path "$CONFIG_PATH" --box-namespace "$NS" --paths-in-node \
    >"$WORK/keep-apply-again.txt" 2>&1; then
    cat "$WORK/keep-apply-again.txt"; fail=1; return 0
  fi
  cat "$WORK/keep-apply-again.txt"
  grep -qF "s5n in ${NS}: the plan is already applied" "$WORK/keep-apply-again.txt" ||
    { echo "a second run did not say the plan was already applied:"; grep -v '^$' "$WORK/keep-apply-again.txt" | head -8; fail=1; }
  grep -qF "nothing to change" "$WORK/keep-apply-again.txt" ||
    { echo "a second run wrote the release again: the apps it moved already render what it applied"; fail=1; }
  after=$(helm_revision "$NS") || true
  [ "$after" = "$revision" ] ||
    { echo "a second run of the same plan added Helm revision ${after} (was ${revision})"; fail=1; }
  echo "  the release stayed at revision ${after}"
  # A second apply adopts into a box that already exists, so it writes no units.
  [ "$(keep_unit_state)" = "$keep_units_before" ] ||
    { echo "a second apply of a finished plan rewrote the update timer"; fail=1; }
  # Every run above pointed $TMPDIR here, and none left anything of it behind.
  left=$(find "$BOX_TMP" -mindepth 1 -print 2>/dev/null | head -5) || true
  if [ -n "$left" ]; then
    echo "box left these in \$TMPDIR, and a migrate run keeps nothing there:"
    printf '%s\n' "$left" | sed 's/^/    /'
    fail=1
  else
    echo "  \$TMPDIR (${BOX_TMP}) held nothing of the snapshot"
  fi
}

# ---- scenario: migrate-apps ----------------------------------------------------
# The apps the `migrate` scenario does not run: Lidarr, Prowlarr, Bazarr, SABnzbd,
# Jellyfin, Emby, FileBrowser Quantum, Seerr, Maintainerr, Flood, Syncthing, Netronome,
# Calibre-Web, Transmission and Deluge. The source install and the flow are `migrate`'s
# (docs/box.md "migrate");
# what this adds is a seed through each app's own API and a read-back through it,
# because a rewriter that does not do what it promises is what the scenario exists to
# catch.
#
# The source's versions are the ones each rewriter reads: the chart's pins for
# Lidarr, Jackett, Bazarr, SABnzbd, Jellyfin, Emby, FileBrowser, Seerr, Maintainerr,
# Syncthing, Netronome, Calibre-Web, Transmission and Deluge, and the Sonarr and Radarr
# the `migrate` scenario pins, which Bazarr and Prowlarr read. Prowlarr is 2.7.0.5723 -- the release
# internal/migrate/arr names -- so the chart's 3.1.0.5799 runs the app's own database
# upgrade on a database a 2.7 wrote.

# The source Prowlarr: the release the rewriter's schema is taken from, older than
# the chart's. Digest-pinned with no renovate comment: a bump would stop exercising
# that upgrade.
MIGRATE_APPS_PROWLARR_IMAGE=ghcr.io/home-operations/prowlarr:2.7.0.5723@sha256:fcf7498692f97698ea8b8f7078a0f81120a16e7354e4c232b5e3810e3e783dff
# The source Jellyfin's one account, made by its own first-run wizard. Deliberately
# not box's account (s5n): a migrated server keeps the accounts it had, and that is
# what the assertions read.
MIGRATE_APPS_JF_USER=sourceuser
MIGRATE_APPS_JF_PASSWORD=jellyfin-source-password
# The source Emby's one account, made by its own first-run wizard: a migrated server
# keeps the accounts it had, so the box must not name its own account on it.
MIGRATE_APPS_EMBY_USER=sourceuser
MIGRATE_APPS_EMBY_PASSWORD=emby-source-password
# The source Navidrome's one account, made by its own first-run route: a migrated
# server keeps its users, and this one's password is how the check signs in.
MIGRATE_APPS_NAV_USER=sourceuser
MIGRATE_APPS_NAV_PASSWORD=navidrome-source-password
# The source Deluge's web login, written into web.conf before either process starts: the
# seed adds its one torrent over the JSON API, as a client does.
MIGRATE_APPS_DELUGE_PASSWORD=deluge-source-password
# The source rTorrent's first peer port, in the band box picks a node port from
# (internal/setup/port.go:50): the number its peers learned is one this cluster can hold,
# so the migration keeps it, and the daemon must answer on it.
MIGRATE_APPS_RTORRENT_PORT=30042
MIGRATE_APPS_RTORRENT_RANGE=30042-30051
# The source's library mount, as an operator's install names it, and Bazarr's own
# view of the same tree: a directory the Arr does not have, which is what makes its
# path mapping a mapping rather than a no-op.
MIGRATE_APPS_LIBRARY=/library
MIGRATE_APPS_BAZARR_MEDIA=/media

# migrate_apps_source_app <file> <name> <image> <port> <config mount> <trees> <cache> [env NAME=VALUE]...
# trees says which host tree the source mounts: library, downloads, both, media or
# none. cache adds the emptyDir the two apps that keep one need.
migrate_apps_source_app() { # migrate_apps_source_app <file> <name> <image> <port> <cfg> <trees> <cache> [env]...
  local file=$1 name=$2 image=$3 port=$4 cfg=$5 trees=$6 cache=$7
  shift 7
  local nl=$'\n' env_lines="" mount_lines="" volume_lines="" kv
  for kv in "$@"; do
    env_lines+="            - name: ${kv%%=*}${nl}              value: \"${kv#*=}\"${nl}"
  done
  mount_lines="            - name: config${nl}              mountPath: ${cfg}${nl}"
  volume_lines="        - name: config${nl}          hostPath:${nl}            path: ${MIGRATE_APPS_SRC}/var/data/${name}${nl}            type: Directory${nl}"
  case "$trees" in
    library)
      mount_lines+="            - name: library${nl}              mountPath: ${MIGRATE_APPS_LIBRARY}${nl}"
      volume_lines+="        - name: library${nl}          hostPath:${nl}            path: ${MIGRATE_APPS_SRC}/var/data/library${nl}            type: Directory${nl}"
      ;;
    downloads)
      mount_lines+="            - name: downloads${nl}              mountPath: /downloads${nl}"
      volume_lines+="        - name: downloads${nl}          hostPath:${nl}            path: ${MIGRATE_APPS_SRC}/var/data/Downloads${nl}            type: Directory${nl}"
      ;;
    both)
      # Bazarr's own view of the same library, beside the Arr's: a directory the Arr
      # does not have, which is what makes its path mapping a mapping.
      mount_lines+="            - name: library${nl}              mountPath: ${MIGRATE_APPS_LIBRARY}${nl}            - name: media${nl}              mountPath: ${MIGRATE_APPS_BAZARR_MEDIA}${nl}            - name: downloads${nl}              mountPath: /downloads${nl}"
      volume_lines+="        - name: library${nl}          hostPath:${nl}            path: ${MIGRATE_APPS_SRC}/var/data/library${nl}            type: Directory${nl}        - name: media${nl}          hostPath:${nl}            path: ${MIGRATE_APPS_SRC}/var/data/library${nl}            type: Directory${nl}        - name: downloads${nl}          hostPath:${nl}            path: ${MIGRATE_APPS_SRC}/var/data/Downloads${nl}            type: Directory${nl}"
      ;;
    trees)
      # The two trees a file manager is pointed at, each under its own name.
      mount_lines+="            - name: library${nl}              mountPath: ${MIGRATE_APPS_LIBRARY}${nl}            - name: downloads${nl}              mountPath: /downloads${nl}"
      volume_lines+="        - name: library${nl}          hostPath:${nl}            path: ${MIGRATE_APPS_SRC}/var/data/library${nl}            type: Directory${nl}        - name: downloads${nl}          hostPath:${nl}            path: ${MIGRATE_APPS_SRC}/var/data/Downloads${nl}            type: Directory${nl}"
      ;;
  esac
  if [ "$cache" = cache ]; then
    mount_lines+="            - name: cache${nl}              mountPath: /cache${nl}"
    volume_lines+="        - name: cache${nl}          emptyDir: {}${nl}"
  fi
  # Deluge's image is one entry point: the daemon is its default command and the web UI is
  # the other, over one /config. The seed drives the web API, so it gets the second
  # container and the only listening process carries the readiness probe.
  local primary_ports="" primary_probe="" extra_container="" primary_args=""
  # rTorrent has no HTTP side at all: the seed and the read-back ask its XML-RPC over
  # the SCGI socket (apps/rtorrent/README.md, "health"), so the pod gets a writable
  # directory for it and the source's own rc instead of the image's example.
  if [ "$name" = rtorrent ]; then
    primary_args="          args:${nl}            - -n${nl}            - -o${nl}            - import=/config/rtorrent.rc${nl}"
    mount_lines+="            - name: run${nl}              mountPath: /run/rtorrent${nl}"
    volume_lines+="        - name: run${nl}          emptyDir: {}${nl}"
  fi
  if [ "$name" = deluge ]; then
    extra_container="        - name: web${nl}          image: ${image}${nl}          command: [\"/usr/local/bin/deluge-web\"]${nl}          args: [\"-d\", \"-c\", \"/config\"]${nl}          ports:${nl}            - name: http${nl}              containerPort: ${port}${nl}          readinessProbe:${nl}            tcpSocket:${nl}              port: http${nl}            periodSeconds: 2${nl}            failureThreshold: 150${nl}          volumeMounts:${nl}${mount_lines}"
  else
    primary_ports="          ports:${nl}            - name: http${nl}              containerPort: ${port}${nl}"
    primary_probe="          # Ready means listening: the seed that follows asks the app through its own${nl}          # API, which a container still starting answers nothing to.${nl}          readinessProbe:${nl}            tcpSocket:${nl}              port: http${nl}            periodSeconds: 2${nl}            failureThreshold: 150${nl}"
  fi
  cat >>"$file" <<EOF
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: ${name}
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: ${name}
  template:
    metadata:
      labels:
        app: ${name}
    spec:
      terminationGracePeriodSeconds: 10
      securityContext:
        runAsUser: ${MIGRATE_APPS_UID}
        runAsGroup: ${MIGRATE_APPS_GID}
        fsGroup: ${MIGRATE_APPS_GID}
      containers:
        - name: ${name}
          image: ${image}
          env:
            - name: TZ
              value: UTC
${env_lines}${primary_args}${primary_ports}${primary_probe}          volumeMounts:
${mount_lines}${extra_container}      volumes:
${volume_lines}---
apiVersion: v1
kind: Service
metadata:
  name: ${name}
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  selector:
    app: ${name}
  ports:
    - name: http
      port: ${port}
      targetPort: ${port}
EOF
}

# migrate_apps_manifests <file> <src> <uid> <gid>: the source install, one
# Deployment and Service per app over the host directories the plan will name.
# Every pod runs as the seedbox's user, so discovery reads one owner and apply hands
# the tree back to it.
migrate_apps_manifests() { # migrate_apps_manifests <file> <src> <uid> <gid>
  local file=$1 img
  MIGRATE_APPS_SRC=$2
  MIGRATE_APPS_UID=$3
  MIGRATE_APPS_GID=$4
  cat >"$file" <<EOF
# The source install: what box finds, not what box makes, thrown away with the cluster.
apiVersion: v1
kind: Namespace
metadata:
  name: ${MIGRATE_LEGACY_NS}
  labels:
    # An install box has never seen. Nothing here is held to a seedbox's rules.
    pod-security.kubernetes.io/enforce: privileged
EOF
  # qBittorrent, Sonarr and Radarr are the three the migrate scenario already runs
  # and every rewriter names; the rest are this scenario's.
  migrate_apps_source_app "$file" qbittorrent "$MIGRATE_QBITTORRENT_IMAGE" "$MIGRATE_QBIT_PORT" /config downloads no
  migrate_apps_source_app "$file" sonarr "$MIGRATE_SONARR_IMAGE" 8989 /config library no
  migrate_apps_source_app "$file" radarr "$MIGRATE_RADARR_IMAGE" 7878 /config library no
  # Syncthing's official image declares /var/syncthing as its volume and keeps its
  # home one level down it, so the config volume is mounted where the image's own
  # Dockerfile puts it, not where the chart does.
  local syncthing_image
  syncthing_image=$(chart_image syncthing) ||
    { echo "could not read the chart's syncthing pin from charts/s5n/variants.yaml"; return 1; }
  migrate_apps_source_app "$file" syncthing "$syncthing_image" 8384 /var/syncthing library no
  # Netronome's image keeps its state under the root its Dockerfile declares, HOME
  # and both XDG roots being /data (distrib/docker/Dockerfile:88-92 at v0.17.0), so
  # the source mounts there rather than at the chart's /config.
  local netronome_image
  netronome_image=$(chart_image netronome) ||
    { echo "could not read the chart's netronome pin from charts/s5n/variants.yaml"; return 1; }
  migrate_apps_source_app "$file" netronome "$netronome_image" 7575 /data none no
  # The second torrent client, over the same downloads tree qBittorrent mounts: its
  # settings.json is the source's own, and one torrent is added through its RPC below.
  local transmission_image
  transmission_image=$(chart_image transmission) ||
    { echo "could not read the chart's transmission pin from charts/s5n/variants.yaml"; return 1; }
  migrate_apps_source_app "$file" transmission "$transmission_image" 9091 /config downloads no
  # The third torrent client: the daemon is the image's default command and the web UI is
  # a second container over the same /config, which is what the seed dials.
  local deluge_image
  deluge_image=$(chart_image deluge) ||
    { echo "could not read the chart's deluge pin from charts/s5n/variants.yaml"; return 1; }
  migrate_apps_source_app "$file" deluge "$deluge_image" 8112 /config downloads no
  # The third torrent client: no web server, so the seed and the read-back ask its
  # XML-RPC over the socket the rc names, on a peer range of its own.
  local rtorrent_image
  rtorrent_image=$(chart_image rtorrent) ||
    { echo "could not read the chart's rtorrent pin from charts/s5n/variants.yaml"; return 1; }
  migrate_apps_source_app "$file" rtorrent "$rtorrent_image" "$MIGRATE_APPS_RTORRENT_PORT" /config downloads no
  for app in lidarr prowlarr jackett nzbhydra2 bazarr sabnzbd nzbget jellyfin emby filebrowser seerr maintainerr flood calibre-web navidrome; do
    case "$app" in
      lidarr) port=8686; trees=library; cache=no; env=() ;;
      prowlarr) port=9696; trees=none; cache=no; env=() ;;
      # Jackett's state is one directory under the config mount, as the chart has it.
      jackett) port=9117; trees=none; cache=no; env=() ;;
      # NZBHydra2 keeps its whole configuration and the database beside it at the
      # data folder its image starts with.
      nzbhydra2) port=5076; trees=none; cache=no; env=() ;;
      # Bazarr reads one Sonarr and one Radarr, and sees the library at a directory
      # of its own, so its path mapping maps.
      bazarr) port=6767; trees=both; cache=no; env=() ;;
      sabnzbd) port=8080; trees=downloads; cache=no; env=() ;;
      jellyfin)
        port=8096; trees=library; cache=cache
        env=(JELLYFIN_DATA_DIR=/config JELLYFIN_CONFIG_DIR=/config/config JELLYFIN_CACHE_DIR=/cache)
        ;;
      # Emby's program data is /config, the same directory the chart mounts.
      emby) port=8096; trees=library; cache=no; env=() ;;
      filebrowser) port=8080; trees=trees; cache=cache; env=(FILEBROWSER_CONFIG=/config/config.yaml) ;;
      # Seerr's images keep their state at /app/config, its own CONFIG_DIRECTORY.
      seerr) port=5055; trees=none; cache=no; env=(PORT=5055) ;;
      maintainerr) port=6246; trees=none; cache=no; env=(UI_HOSTNAME=0.0.0.0 UI_PORT=6246 DATA_DIR=/config TELEMETRY=off) ;;
      # The chart's own shape: app.db on the config mount and the library on the data
      # mount, which the plan renames from library to media.
      calibre-web) port=8083; trees=library; cache=no; env=() ;;
      # The other usenet client: its config is /config and its downloads are the same
      # host tree, which the plan renames onto /data/downloads.
      nzbget) port=6789; trees=downloads; cache=no; env=() ;;
      # A Flood with its own login off, as the chart runs it, over the source's
      # downloads: the seed below writes one RSS rule into the account it reads.
      flood) port=3000; trees=downloads; cache=no; env=(FLOOD_OPTION_HOST=0.0.0.0 FLOOD_OPTION_PORT=3000 FLOOD_OPTION_BASEURI=/flood FLOOD_OPTION_AUTH=none FLOOD_OPTION_RUNDIR=/config FLOOD_OPTION_QBURL="http://qbittorrent.${MIGRATE_LEGACY_NS}:${MIGRATE_QBIT_PORT}" FLOOD_OPTION_QBUSER=admin FLOOD_OPTION_QBPASS="${MIGRATE_QBIT_PASSWORD}") ;;
      # Navidrome's data folder is its config mount, as in the chart, and its music is
      # the library's Music directory: the root folder Lidarr seeded.
      navidrome) port=4533; trees=library; cache=no; env=(ND_DATAFOLDER=/config ND_MUSICFOLDER=/library/Music) ;;
    esac
    if [ "$app" = prowlarr ]; then
      img=$MIGRATE_APPS_PROWLARR_IMAGE
    else
      img=$(chart_image "$app") ||
        { echo "could not read the chart's ${app} pin from charts/s5n/variants.yaml"; return 1; }
    fi
    migrate_apps_source_app "$file" "$app" "$img" "$port" \
      "$([ "$app" = seerr ] && echo /app/config || echo /config)" "$trees" "$cache" ${env[@]+"${env[@]}"}
  done
}

# migrate_apps_src_read_key <config.xml>: one Arr's API key, waiting for the app to
# write it.
migrate_apps_src_read_key() { # migrate_apps_src_read_key <config.xml>
  local i
  for i in $(seq 1 180); do
    if grep -q "<ApiKey>" "$1" 2>/dev/null; then
      sed -n 's:.*<ApiKey>\([^<]*\)</ApiKey>.*:\1:p' "$1" | head -1
      return 0
    fi
    sleep 1
  done
  return 1
}

# migrate_apps_source_key_ok <instance> <port> <api version> <key file>: the source
# Arr answers the key its config holds, through the Service the migration's
# neighbours will dial -- Prowlarr's own application test does the same call.
migrate_apps_source_key_ok() { # migrate_apps_source_key_ok <instance> <port> <v3|v1> <key file>
  local code
  migrate_forward "$MIGRATE_LEGACY_NS" "svc/$1" "$2" || return 1
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 -H "X-Api-Key: $(cat "$4")" \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/api/$3/system/status" 2>/dev/null || true)
  migrate_forward_stop
  echo "  $1 answers the key its config holds through its Service (${code:-nothing})"
  [ "$code" = 200 ]
}

# migrate_apps_source_lidarr <src> <key out> <client id out> <password file>: the
# third Arr's state through its own API -- a root folder on the source's mount and a
# qBittorrent client whose music category is the one Lidarr defaults to.
migrate_apps_source_lidarr() { # migrate_apps_source_lidarr <src> <key out> <client id out>
  local src=$1 keyout=$2 idout=$3 key out
  key=$(migrate_apps_src_read_key "$src/var/data/lidarr/config.xml") ||
    { echo "the source lidarr wrote no <ApiKey>: the app never started"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/lidarr 8686 || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/api/v1" "$key" \
    "qbittorrent.${MIGRATE_LEGACY_NS}" "$MIGRATE_QBIT_PORT" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, key, qbit_host, qbit_port = sys.argv[1:5]

def api(path, body=None, method="GET"):
    headers = {"Content-Type": "application/json", "X-Api-Key": key}
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit(f"{method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:400]}")
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/system/status")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("lidarr's API never answered")

quality = api("/qualityprofile")
metadata = api("/metadataprofile")
if not quality or not metadata:
    sys.exit("lidarr named no quality or metadata profile, and a root folder needs both")
folder = "/library/Music"
if not [f for f in api("/rootfolder") if f.get("path") == folder]:
    api("/rootfolder", {
        "name": "Music",
        "path": folder,
        "defaultQualityProfileId": quality[0]["id"],
        "defaultMetadataProfileId": metadata[0]["id"],
        "defaultMonitorOption": "all",
        "defaultNewItemMonitorOption": "all",
        "defaultTags": [],
        "isCalibreLibrary": False,
    }, "POST")

schema = api("/downloadclient/schema")
impl = next((e for e in schema if (e.get("implementation") or "").lower() == "qbittorrent"), None)
if impl is None:
    sys.exit("lidarr's download client schema has no qBittorrent")
fields = []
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
    elif name in ("username", "password"):
        # No credential, as migrate's own Arrs: the release's qBittorrent admits the
        # private ranges without a login, so a source that matches it adopts as it is.
        item["value"] = ""
    elif name == "musiccategory":
        # The one Lidarr's client defaults to (QBittorrentSettings.cs at v3.1.2.4902:
        # MusicCategory), which is the category its torrents are already in.
        item["value"] = "lidarr"
    fields.append(item)
body = {k: impl.get(k) for k in ("implementation", "implementationName", "configContract", "protocol", "priority", "enable")}
body["enable"] = True
body.update({"name": "qBT", "fields": fields, "tags": []})
created = api("/downloadclient?forceSave=true", body, "POST")
if not created or not created.get("id"):
    sys.exit(f"lidarr did not return the download client it created: {created!r}")
print(key, created["id"])
PY
  ) || { migrate_forward_stop; return 1; }
  migrate_forward_stop
  printf '%s\n' "${out%% *}" >"$keyout"
  printf '%s\n' "${out##* }" >"$idout"
}

# migrate_apps_source_prowlarr <src> <key out> <sonarr key> <radarr key> <lidarr key>:
# the source Prowlarr's applications, one per Arr at the source's own Service, each
# saved through Prowlarr's own validation -- which dials the Arr and syncs its
# indexers, so the rows the migration rewrites are real ones.
migrate_apps_source_prowlarr() { # migrate_apps_source_prowlarr <src> <key out> <sonarr> <radarr> <lidarr>
  local src=$1 keyout=$2 key out
  key=$(migrate_apps_src_read_key "$src/var/data/prowlarr/config.xml") ||
    { echo "the source prowlarr wrote no <ApiKey>: the app never started"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/prowlarr 9696 || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" "$WORK/source" \
    "prowlarr.${MIGRATE_LEGACY_NS}" "$3" "$4" "$5" <<'PY'
import json, os, sys, time, urllib.error, urllib.request

base, key, work, prowlarr_host, sonarr_key, radarr_key, lidarr_key = sys.argv[1:8]

def api(path, body=None, method="GET"):
    headers = {"Content-Type": "application/json", "X-Api-Key": key}
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit(f"{method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:400]}")
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/api/v1/system/status")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("prowlarr's API never answered")

apps = [
    ("Sonarr", "sonarr", 8989, sonarr_key, [5000, 5010, 5020, 5030, 5040, 5045, 5050, 5060]),
    ("Radarr", "radarr", 7878, radarr_key, [2000, 2010, 2020, 2030, 2040, 2045, 2050, 2060]),
    ("Lidarr", "lidarr", 8686, lidarr_key, [3000, 3010, 3020, 3030, 3040]),
]
schema = {row["implementation"]: row for row in api("/api/v1/applications/schema")}
for implementation, host, port, arr_key, categories in apps:
    if implementation not in schema:
        sys.exit(f"prowlarr has no {implementation} application schema: {sorted(schema)}")
    fields = []
    for field in schema[implementation].get("fields") or []:
        item = {"name": field["name"], "value": field.get("value")}
        if field["name"] == "prowlarrUrl":
            item["value"] = "http://%s:9696" % prowlarr_host
        elif field["name"] == "baseUrl":
            item["value"] = "http://%s:%d" % (host, port)
        elif field["name"] == "apiKey":
            item["value"] = arr_key
        elif field["name"] == "syncCategories":
            item["value"] = categories
        fields.append(item)
    body = {
        "name": implementation,
        "implementation": implementation,
        "implementationName": schema[implementation].get("implementationName"),
        "configContract": schema[implementation].get("configContract"),
        "syncLevel": "fullSync",
        "fields": fields,
        "tags": [],
    }
    created = api("/api/v1/applications?forceSave=true", body, "POST")
    if not created or not created.get("id"):
        sys.exit(f"prowlarr did not return the {implementation} application it created: {created!r}")
    with open(os.path.join(work, "prowlarr-%s.app-id" % implementation.lower()), "w") as fh:
        fh.write(str(created["id"]))
    print("  prowlarr: %s application %s at http://%s:%d" % (implementation, created["id"], host, port), file=sys.stderr)
print(key)
PY
  ) || { migrate_forward_stop; return 1; }
  migrate_forward_stop
  printf '%s\n' "$out" >"$keyout"
}

# migrate_apps_source_bazarr <src> <key out> <sonarr key> <radarr key>: the two Arrs
# Bazarr reads and the path mapping of each, through the settings page's own request
# (api/system/settings, save_settings). The app writes config.yaml itself; the sync
# the save starts is what fills its database, so the file is what the check reads.
migrate_apps_source_bazarr() { # migrate_apps_source_bazarr <src> <key out> <sonarr> <radarr>
  local src=$1 keyout=$2 sonarr=$3 radarr=$4 i key
  for i in $(seq 1 180); do
    key=$(sed -n 's/^  apikey: //p' "$src/var/data/bazarr/config/config.yaml" 2>/dev/null | head -1)
    [ -n "$key" ] && break
    sleep 1
  done
  [ -n "${key:-}" ] || { echo "the source bazarr wrote no api key: the app never started"; return 1; }
  printf '%s\n' "$key" >"$keyout"
  migrate_forward "$MIGRATE_LEGACY_NS" svc/bazarr 6767 || return 1
  # The save's own sync can outlive the request, and Bazarr writes the file before it
  # starts one, so the answer is not trusted and the file is polled for.
  curl -sS -o /dev/null --max-time 150 -H "X-API-KEY: ${key}" -X POST \
    --data-urlencode "settings-sonarr-ip=sonarr.${MIGRATE_LEGACY_NS}" \
    --data-urlencode "settings-sonarr-port=8989" \
    --data-urlencode "settings-sonarr-apikey=${sonarr}" \
    --data-urlencode "settings-sonarr-base_url=/" \
    --data-urlencode "settings-general-use_sonarr=true" \
    --data-urlencode "settings-radarr-ip=radarr.${MIGRATE_LEGACY_NS}" \
    --data-urlencode "settings-radarr-port=7878" \
    --data-urlencode "settings-radarr-apikey=${radarr}" \
    --data-urlencode "settings-radarr-base_url=/" \
    --data-urlencode "settings-general-use_radarr=true" \
    --data-urlencode "settings-general-path_mappings=${MIGRATE_APPS_LIBRARY}/TV,${MIGRATE_APPS_BAZARR_MEDIA}/TV" \
    --data-urlencode "settings-general-path_mappings_movie=${MIGRATE_APPS_LIBRARY}/Movies,${MIGRATE_APPS_BAZARR_MEDIA}/Movies" \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/api/system/settings" 2>/dev/null || true
  migrate_forward_stop
  for i in $(seq 1 60); do
    if python3 - "$src/var/data/bazarr/config/config.yaml" <<'PY'
import sys, yaml
d = yaml.safe_load(open(sys.argv[1])) or {}
sonarr, radarr = d.get("sonarr") or {}, d.get("radarr") or {}
mappings = d.get("general") or {}
ok = (sonarr.get("port") == 8989 and radarr.get("port") == 7878
      and bool(sonarr.get("apikey")) and bool(radarr.get("apikey"))
      and mappings.get("path_mappings") and mappings.get("path_mappings_movie"))
raise SystemExit(0 if ok else 1)
PY
    then
      echo "  bazarr: reads sonarr and radarr at the source's Services, with a mapping for each"
      return 0
    fi
    sleep 1
  done
  echo "the source bazarr never wrote the two Arr connections into its config.yaml"
  return 1
}

# migrate_apps_source_sabnzbd <src> <key out>: SABnzbd's folders, two categories, a
# server that is never contacted and a web login, all through its own config API,
# the only writer of sabnzbd.ini.
migrate_apps_source_sabnzbd() { # migrate_apps_source_sabnzbd <src> <key out>
  local src=$1 keyout=$2 i key base
  for i in $(seq 1 180); do
    key=$(sed -n 's/^api_key = //p' "$src/var/data/sabnzbd/sabnzbd.ini" 2>/dev/null | head -1)
    [ -n "$key" ] && break
    sleep 1
  done
  [ -n "${key:-}" ] || { echo "the source sabnzbd wrote no api_key: the app never started"; return 1; }
  printf '%s\n' "$key" >"$keyout"
  migrate_forward "$MIGRATE_LEGACY_NS" svc/sabnzbd 8080 || return 1
  base="http://127.0.0.1:${MIGRATE_PF_PORT}/api"
  sab_set() { # sab_set <section> [<key>=<value>]...
    local section=$1 arg
    shift
    local args=()
    for arg in "$@"; do args+=(--data-urlencode "$arg"); done
    curl -sS -o /dev/null --max-time 30 --get \
      --data-urlencode "mode=set_config" --data-urlencode "section=${section}" \
      --data-urlencode "apikey=${key}" ${args[@]+"${args[@]}"} "$base" || true
  }
  sab_set misc keyword=complete_dir value=/downloads/complete
  sab_set misc keyword=download_dir value=/downloads/incomplete
  sab_set misc keyword=script_dir value=/downloads/scripts
  # A web login the migration has to switch off; the chart's own box has none.
  sab_set misc keyword=username value=source
  sab_set misc keyword=password value=source-password
  # The two categories the Arrs download into, each with a directory of its own.
  sab_set categories name=TV dir=/downloads/complete/TV
  sab_set categories name=Movies dir=/downloads/complete/Movies
  # A server that is never contacted: the fixture talks no NNTP, and the migration
  # reads no server field.
  sab_set servers name=news.example.test host=news.example.test port=119 \
    connections=8 username=fake password=fake enable=1
  migrate_forward_stop
  if ! python3 - "$src/var/data/sabnzbd/sabnzbd.ini" <<'PY'
import sys
raw = open(sys.argv[1]).read()
want = ["complete_dir = /downloads/complete", "download_dir = /downloads/incomplete",
        "script_dir = /downloads/scripts", "username = source",
        "[[tv]]", "[[movies]]", "[[news.example.test]]"]
missing = [line for line in want if line not in raw]
if missing:
    sys.exit("sabnzbd.ini is missing %r" % missing)
PY
  then
    echo "the source sabnzbd never wrote its folders and categories into sabnzbd.ini"
    return 1
  fi
  echo "  sabnzbd: complete_dir /downloads/complete, two categories, one server, its own web login on"
}

# migrate_apps_source_syncthing <src> <device id out>: a running Syncthing's own
# generated identity and four folders -- one under its config, one under the
# library, and two in its home, one stored as ~/<name> and one absolute -- added
# through its REST API, and its GUI login switched on. The migration must keep the
# identity, drop that login and move the home's folders into the data root.
migrate_apps_source_syncthing() { # migrate_apps_source_syncthing <src> <id out>
  local src=$1 idout=$2 i key code
  for i in $(seq 1 180); do
    key=$(sed -n 's:.*<apikey>\([^<]*\)</apikey>.*:\1:p' \
      "$src/var/data/syncthing/config/config.xml" 2>/dev/null | head -1) || true
    [ -n "${key:-}" ] && break
    sleep 1
  done
  [ -n "${key:-}" ] ||
    { echo "the source syncthing wrote no <apikey>: the app never started"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/syncthing 8384 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" "$idout" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, key, idout = sys.argv[1:4]

def api(path, body=None, method="GET"):
    headers = {"X-API-Key": key}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        status = api("/rest/system/status")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("syncthing's API never answered")

my_id = status["myID"]
with open(idout, "w") as f:
    f.write(my_id + "\n")

# One folder under the home the official image declares and one under the data
# mount, plus the two shapes a folder in its home takes: ~/home-tilde, which is
# what the image's default folder looks like, and an absolute path under the same
# home. Both home folders hold a file the run must carry by renaming.
for folder_id, label, path in (
    ("sync", "Sync", "/var/syncthing/config/Sync"),
    ("shared", "Shared", "/library/Synced"),
    ("home-tilde", "Home tilde", "~/home-tilde"),
    ("home-abs", "Home absolute", "/var/syncthing/home-abs"),
):
    if [f for f in api("/rest/config/folders") if f.get("id") == folder_id]:
        continue
    api("/rest/config/folders", {
        "id": folder_id,
        "label": label,
        "path": path,
        "type": "sendreceive",
        "devices": [{"deviceID": my_id}],
    }, "POST")
    print(f"  syncthing: folder {folder_id} at {path}")

# A login of the source's own, which the migration must take off: the box's login
# is the login. A GUI change restarts the GUI listener, which can drop this very
# request and the port-forward with it: the shell reads the login back from the file.
try:
    api("/rest/config/gui", {"user": "sourceuser", "password": "syncthing-source-password"}, "PATCH")
except (urllib.error.URLError, ConnectionError, OSError):
    pass
print(f"  syncthing: device {my_id}")
PY
  then
    migrate_forward_stop
    return 1
  fi
  # The source stores a folder path as it was given: ~/home-tilde is what a folder
  # in the image's home looks like, and rewriting it is the migration's job.
  if ! grep -q 'path="~/home-tilde"' "$src/var/data/syncthing/config/config.xml"; then
    echo "the source syncthing did not store the folder as ~/home-tilde:"
    grep -o 'path="[^"]*"' "$src/var/data/syncthing/config/config.xml" | head -5
    migrate_forward_stop
    return 1
  fi
  for i in $(seq 1 30); do
    grep -q '<user>sourceuser</user>' "$src/var/data/syncthing/config/config.xml" 2>/dev/null &&
      grep -q '<password>.' "$src/var/data/syncthing/config/config.xml" 2>/dev/null && break
    sleep 1
  done
  if ! grep -q '<user>sourceuser</user>' "$src/var/data/syncthing/config/config.xml"; then
    echo "syncthing did not keep the GUI login the seed set:"
    sed -n '/<gui /,/<\/gui>/p' "$src/var/data/syncthing/config/config.xml"
    migrate_forward_stop
    return 1
  fi
  echo "  syncthing: its GUI login is on"
  # The listener's restart can take the tunnel with it: open it again.
  migrate_forward_stop
  migrate_forward "$MIGRATE_LEGACY_NS" svc/syncthing 8384 || return 1
  # An API with no key and no session is open when the GUI has no login and refuses
  # when it has one; the app reloads its config, so wait for the refusal.
  for i in $(seq 1 60); do
    code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
      "http://127.0.0.1:${MIGRATE_PF_PORT}/rest/system/status" 2>/dev/null || true)
    case "$code" in
      401 | 403) break ;;
    esac
    sleep 1
  done
  migrate_forward_stop
  case "${code:-}" in
    401 | 403) ;;
    *)
      echo "the source syncthing's API answered ${code:-nothing} with no key: its login is not on, so the check would prove nothing"
      return 1
      ;;
  esac
}

# migrate_apps_source_jackett <src> <key out>: the app's own API key, and one public
# indexer configured through its API. A public definition has no login section, so
# applying its configuration stores it without calling the tracker: the fixture talks
# to no site. The key is read from the settings file the app wrote it in.
migrate_apps_source_jackett() { # migrate_apps_source_jackett <src> <key out>
  local src=$1 keyout=$2 i key
  for i in $(seq 1 180); do
    key=$(python3 - "$src/var/data/jackett/Jackett/ServerConfig.json" <<'PY' 2>/dev/null || true
import json, sys
try:
    print(json.load(open(sys.argv[1])).get("APIKey") or "")
except (OSError, ValueError):
    print("")
PY
)
    [ -n "$key" ] && break
    sleep 1
  done
  [ -n "${key:-}" ] || { echo "the source jackett wrote no API key: the app never started"; return 1; }
  printf '%s\n' "$key" >"$keyout"
  migrate_forward "$MIGRATE_LEGACY_NS" svc/jackett 9117 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" <<'PY'
import http.cookiejar, json, sys, time, urllib.error, urllib.request

base = sys.argv[1]
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None, method="GET"):
    headers = {} if body is None else {"Content-Type": "application/json"}
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with opener.open(request, timeout=60) as resp:
        raw = resp.read()
        return resp.status, (json.loads(raw) if raw.strip() else None)

# Its own gate signs a session in when the settings file holds no password, which is
# the state this source runs in: one request, and the jar holds the cookie.
for _ in range(120):
    try:
        opener.open(base + "/UI/Login?cookiesChecked=1", timeout=30).read()
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("jackett's UI never answered")

code, items = api("/api/v2.0/indexers/1337x/Config")
if code != 200 or not items:
    sys.exit(f"jackett answered {code} for one indexer's configuration")
code, _ = api("/api/v2.0/indexers/1337x/Config", items, "POST")
if code != 204:
    sys.exit(f"jackett answered {code} saving the indexer")

# Saving it writes Indexers/1337x.json; the list is what the migration and the check
# read back.
for _ in range(60):
    _, rows = api("/api/v2.0/indexers?configured=true")
    if [row.get("id") for row in rows or [] if row.get("configured")] == ["1337x"]:
        print("  jackett: one configured public indexer (1337x)")
        break
    time.sleep(1)
else:
    sys.exit(f"jackett never listed the indexer it saved: {[row.get('id') for row in rows or []]}")
PY
  then
    migrate_forward_stop
    return 1
  fi
  migrate_forward_stop
}

# migrate_apps_source_nzbhydra2 <src> <key out>: the app's own API key and one
# configured indexer, written through its own config API, which is exactly what its
# UI does. The key comes from the API help the UI shows a person, because the file
# stores it obfuscated (SensitiveDataObfuscator at v9.4.0). Writing the config does
# not run a caps check, so the fixture contacts no site.
migrate_apps_source_nzbhydra2() { # migrate_apps_source_nzbhydra2 <src> <key out>
  local src=$1 keyout=$2 i
  for i in $(seq 1 180); do
    if [ -f "$src/var/data/nzbhydra2/nzbhydra.yml" ]; then break; fi
    sleep 1
  done
  migrate_forward "$MIGRATE_LEGACY_NS" svc/nzbhydra2 5076 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$keyout" <<'PY'
import http.cookiejar, json, sys, time, urllib.error, urllib.request

base, keyout = sys.argv[1:3]
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def request(path, body=None, method="GET", headers=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data=data, method=method, headers=headers or {})
    req.add_header("Accept", "application/json")
    if body is not None:
        req.add_header("Content-Type", "application/json")
    with opener.open(req, timeout=120) as resp:
        raw = resp.read()
    return resp.status, (json.loads(raw) if raw.strip() else None)

key = ""
for _ in range(120):
    try:
        _, help = request("/internalapi/config/apiHelp")
        key = (help or {}).get("apiKey") or ""
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        key = ""
    if key:
        break
    time.sleep(2)
if not key:
    sys.exit("nzbhydra2 never answered with an API key")

_, config = request("/internalapi/config")
if not isinstance(config, dict):
    sys.exit("nzbhydra2 answered its configuration with something that is not an object")
# The entry's keys are the ones v9.4.0 serializes (its own system test's
# instanceData/nzbhydra.yml), so the write is the app's own shape.
config.setdefault("indexers", []).append({
    "allCapsChecked": True,
    "apiKey": "fixture-key",
    "apiPath": None,
    "backend": "NEWZNAB",
    "binsearchOtherGroups": False,
    "categoryMapping": {"anime": 9090, "audiobook": None, "comic": None, "ebook": 7020,
                        "magazine": None, "categories": []},
    "color": None,
    "configComplete": True,
    "enabledCategories": [],
    "downloadLimit": None,
    "forbiddenWordPrefix": "DOUBLE_DASH",
    "state": "ENABLED",
    "enabledForSearchSource": "BOTH",
    "generalMinSize": None,
    "groupNames": [],
    "hitLimit": None,
    "hitLimitResetTime": None,
    "host": "http://indexer.example.test:8080",
    "lastError": None,
    "disabledUntil": None,
    "disabledLevel": 0,
    "disabledAt": None,
    "loadLimitOnRandom": None,
    "minSeeders": None,
    "name": "Mock1",
    "password": None,
    "customParameters": [],
    "preselect": True,
    "schedule": [],
    "score": 0,
    "searchModuleType": "NEWZNAB",
    "showOnSearch": True,
    "supportedSearchIds": ["IMDB"],
    "supportedSearchTypes": ["SEARCH"],
    "timeout": None,
    "username": None,
    "userAgent": None,
    "vipExpirationDate": None,
    "attributeWhitelist": [],
    "attributeWhitelistCategories": [],
})
token = next((c.value for c in jar if c.name == "HYDRA-XSRF-TOKEN"), "")
status, result = request("/internalapi/config", config, "PUT", {"X-XSRF-TOKEN": token})
if status != 200 or not isinstance(result, dict):
    sys.exit(f"nzbhydra2 answered {status} saving its configuration")
if result.get("errorMessages"):
    sys.exit(f"nzbhydra2 refused the configuration: {result.get('errorMessages')}")

for _ in range(60):
    _, saved = request("/internalapi/config")
    names = [i.get("name") for i in (saved or {}).get("indexers") or []]
    if names == ["Mock1"]:
        with open(keyout, "w") as f:
            f.write(key + "\n")
        print("  nzbhydra2: one configured indexer (Mock1) and its own key")
        break
    time.sleep(1)
else:
    sys.exit(f"nzbhydra2 never listed the indexer it saved: {names}")
PY
  then
    migrate_forward_stop
    return 1
  fi
  migrate_forward_stop
}

# migrate_apps_source_netronome <out>: one account, one saved iperf server and one
# schedule, through the app's own API and its own login. The values the check reads
# back afterwards are written to <out>.
migrate_apps_source_netronome() { # migrate_apps_source_netronome <out>
  local out=$1
  migrate_forward "$MIGRATE_LEGACY_NS" svc/netronome 7575 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$out" <<'PY'
import http.cookiejar, json, sys, time, urllib.error, urllib.request

base, out = sys.argv[1:3]
user, password = "sourceuser", "netronome-source-password"
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None, method="GET"):
    headers = {} if body is None else {"Content-Type": "application/json"}
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with opener.open(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/api/auth/status")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("netronome's API never answered")

api("/api/auth/register", {"username": user, "password": password}, "POST")
# The source's login is on (its whitelist is empty), so the rest needs a session.
api("/api/auth/login", {"username": user, "password": password}, "POST")
api("/api/iperf/servers", {"name": "source iperf", "host": "iperf.example.test", "port": 5201}, "POST")
schedule = api("/api/schedules", {
    "serverIds": [],
    "interval": "6h",
    "enabled": True,
    "options": {
        "enableDownload": True,
        "enableUpload": True,
        "enablePacketLoss": False,
        "enablePing": True,
        "enableJitter": False,
        "useIperf": True,
        "serverHost": "iperf.example.test",
        "serverName": "source iperf",
        "isPublicServer": False,
    },
}, "POST")
if not schedule or not schedule.get("id"):
    sys.exit(f"netronome did not return the schedule it created: {schedule!r}")
with open(out, "w") as fh:
    json.dump({"user": user, "schedule": schedule["id"], "interval": "6h",
               "host": "iperf.example.test"}, fh)
print(f"  netronome: account {user}, schedule {schedule['id']} every 6h against iperf.example.test")
PY
  then
    migrate_forward_stop
    return 1
  fi
  migrate_forward_stop
}

# migrate_apps_source_jellyfin <user> <password>: the first-run wizard through the
# app's own API, the two libraries an operator's server has, and one API key per app
# that dials it. GET /Startup/User is what makes the default account exist
# (UserManager.InitializeAsync at v12.4); a POST before it answers 404.
migrate_apps_source_jellyfin() { # migrate_apps_source_jellyfin <user> <password>
  local user=$1 password=$2 out jf_seerr_key jf_maintainerr_key jf_user_id
  migrate_forward "$MIGRATE_LEGACY_NS" svc/jellyfin 8096 || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$user" "$password" \
    "${MIGRATE_APPS_LIBRARY}/Movies" "${MIGRATE_APPS_LIBRARY}/TV" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, user, password, movies, tv = sys.argv[1:6]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as err:
        return err.code, err.read()

def as_json(raw):
    return json.loads(raw) if raw and raw.strip() else None

for _ in range(150):
    code, raw = call("/System/Info/Public")
    if code == 200:
        break
    time.sleep(2)
else:
    sys.exit("jellyfin never answered /System/Info/Public")

for _ in range(60):
    code, _ = call("/Startup/User")
    if code == 200:
        break
    time.sleep(2)
else:
    sys.exit("jellyfin never offered its first user (%d)" % code)

for _ in range(60):
    code, raw = call("/Startup/User", {"Name": user, "Password": password}, method="POST")
    if code in (200, 204, 403):
        break
    time.sleep(2)
else:
    sys.exit("jellyfin refused to name its first user (%d): %r" % (code, raw[:200]))
call("/Startup/RemoteAccess", {"EnableRemoteAccess": True, "EnableAutomaticPortMapping": False}, method="POST")
call("/Startup/Complete", method="POST")

code, raw = call("/Users/AuthenticateByName", {"Username": user, "Pw": password}, method="POST")
if code != 200:
    sys.exit("jellyfin refused the account its wizard made (%d): %r" % (code, raw[:200]))
account = as_json(raw)
token = account["AccessToken"]

for name, kind, path in (("Movies", "movies", movies), ("TV", "tvshows", tv)):
    code, raw = call("/Library/VirtualFolders?name=%s&collectionType=%s&paths=%s&refreshLibrary=true"
                     % (name, kind, path), token=token, method="POST")
    if code not in (200, 204):
        sys.exit("jellyfin refused the %s library (%d): %r" % (name, code, raw[:200]))

# One key per app that dials it, minted the way the chart's own Job mints one.
for app in ("seerr", "maintainerr"):
    call("/Auth/Keys?app=%s" % app, token=token, method="POST")
code, raw = call("/Auth/Keys", token=token)
items = (as_json(raw) or {}).get("Items") or []
found = {}
for item in items:
    name = (item.get("AppName") or "").lower()
    if name in ("seerr", "maintainerr") and item.get("AccessToken"):
        found[name] = item["AccessToken"]
if len(found) != 2:
    sys.exit("jellyfin minted no key for %r: %r" % (sorted({"seerr", "maintainerr"} - set(found)), items))
print(found["seerr"], found["maintainerr"], account["User"]["Id"])
PY
  ) || { migrate_forward_stop; return 1; }
  migrate_forward_stop
  read -r jf_seerr_key jf_maintainerr_key jf_user_id <<<"$out"
  printf '%s\n' "$jf_seerr_key" >"$WORK/source/jellyfin-seerr.key"
  printf '%s\n' "$jf_maintainerr_key" >"$WORK/source/jellyfin-maintainerr.key"
  printf '%s\n' "$jf_user_id" >"$WORK/source/jellyfin-user-id"
  echo "  jellyfin: the wizard is complete, ${user} is its one account, Movies and TV are libraries"
}

# migrate_apps_source_emby <user> <password>: the first-run wizard through Emby's own
# API and a Movies library over the source's media path. The scan matters: the paths
# the migration rewrites are the rows it writes, so a library nothing was scanned into
# would prove less.
migrate_apps_source_emby() { # migrate_apps_source_emby <user> <password>
  local rc
  migrate_forward "$MIGRATE_LEGACY_NS" svc/emby 8096 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$1" "$2" \
    "${MIGRATE_APPS_LIBRARY}/Movies" <<'PY'
import json, sys, time, urllib.error, urllib.parse, urllib.request

base, user, password, movies = sys.argv[1:5]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e-emby", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + "/emby" + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as err:
        return err.code, err.read()

def as_json(raw):
    return json.loads(raw) if raw and raw.strip() else None

for _ in range(150):
    code, _ = call("/System/Info/Public")
    if code == 200:
        break
    time.sleep(2)
else:
    sys.exit("emby never answered /emby/System/Info/Public")

for _ in range(60):
    code, raw = call("/Startup/Configuration")
    if code == 200:
        break
    time.sleep(2)
else:
    sys.exit("emby never offered its configuration (%d)" % code)
code, raw = call("/Startup/Configuration", as_json(raw), method="POST")
if code not in (200, 204):
    sys.exit("emby refused its configuration (%d): %r" % (code, raw[:200]))
for _ in range(60):
    code, raw = call("/Startup/User", {"Name": user, "Password": password}, method="POST")
    if code in (200, 204, 403):
        break
    time.sleep(2)
else:
    sys.exit("emby refused to name its first user (%d): %r" % (code, raw[:200]))
call("/Startup/RemoteAccess", {"EnableRemoteAccess": True, "EnableAutomaticPortMapping": False}, method="POST")
call("/Startup/Complete", method="POST")

code, raw = call("/Users/AuthenticateByName", {"Username": user, "Pw": password}, method="POST")
if code != 200:
    sys.exit("emby refused the account its wizard made (%d): %r" % (code, raw[:200]))
token = as_json(raw)["AccessToken"]

query = urllib.parse.urlencode({"name": "Movies", "collectionType": "movies",
                                "paths": movies, "refreshLibrary": "true"})
code, raw = call("/Library/VirtualFolders?" + query, token=token, method="POST")
if code not in (200, 204):
    sys.exit("emby refused the Movies library (%d): %r" % (code, raw[:200]))

for _ in range(120):
    code, raw = call("/Items?Recursive=true&IncludeItemTypes=Movie", token=token)
    if code == 200 and (as_json(raw) or {}).get("TotalRecordCount"):
        break
    time.sleep(2)
else:
    sys.exit("emby scanned no movie out of %r" % movies)
PY
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || return "$rc"
  echo "  emby: the wizard is complete, ${1} is its one account, Movies is a library over ${MIGRATE_APPS_LIBRARY}/Movies"
}

# migrate_apps_source_seerr <jellyfin key>: Seerr in Jellyfin mode, the way its setup
# page makes it -- a Jellyfin sign-in (which creates its first admin), the two Arrs,
# and an override rule over a root folder, the one row a fixture without metadata can
# make that carries a path.
migrate_apps_source_seerr() { # migrate_apps_source_seerr <jellyfin key>
  local jfkey=$1 jar="$WORK/source/seerr.jar" rc
  : >"$jar"
  migrate_forward "$MIGRATE_LEGACY_NS" svc/seerr 5055 || return 1
  MIGRATE_SEERR_JAR="$jar" python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$MIGRATE_APPS_JF_USER" \
    "$MIGRATE_APPS_JF_PASSWORD" "$jfkey" "$MIGRATE_LEGACY_NS" <<'PY'
import http.cookiejar, json, os, sys, time, urllib.error, urllib.request

base, user, password, jfkey, ns = sys.argv[1:6]
jar = http.cookiejar.MozillaCookieJar(os.environ["MIGRATE_SEERR_JAR"])
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None, method="GET"):
    data, headers = None, {}
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + "/api/v1" + path, data=data, headers=headers, method=method)
    try:
        with opener.open(request, timeout=120) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit(f"{method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:400]}")
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/settings/public")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("seerr never answered")

# The setup page's own call: it dials Jellyfin, creates the first admin and records
# mediaServerType=2 in settings.json.
owner = api("/auth/jellyfin", {
    "username": user, "password": password,
    "hostname": "jellyfin.%s" % ns, "port": 8096, "urlBase": "", "useSsl": False, "serverType": 2,
}, "POST")
if not owner or owner.get("id") != 1:
    sys.exit(f"seerr did not make the first user an admin: {owner!r}")
jar.save(ignore_discard=True, ignore_expires=True)

# The Arrs at the source's own Services. Seerr keeps these bodies as its settings and
# asks nothing of a live Arr, so the fixture needs no reachable one to save them.
api("/settings/radarr", {
    "name": "Radarr", "hostname": "radarr.%s" % ns, "port": 7878,
    "apiKey": "source-radarr-key", "useSsl": False, "baseUrl": "",
    "activeProfileId": 1, "activeProfileName": "HD", "activeDirectory": "/library/Movies",
    "is4k": False, "minimumAvailability": "released", "isDefault": True,
    "syncEnabled": True, "preventSearch": False, "tags": [],
}, "POST")
api("/settings/sonarr", {
    "name": "Sonarr", "hostname": "sonarr.%s" % ns, "port": 8989,
    "apiKey": "source-sonarr-key", "useSsl": False, "baseUrl": "",
    "activeProfileId": 1, "activeProfileName": "HD", "activeDirectory": "/library/TV",
    "is4k": False, "enableSeasonFolders": True, "isDefault": True,
    "syncEnabled": True, "preventSearch": False, "tags": [],
}, "POST")
api("/overrideRule", {"users": "1", "rootFolder": "/library/Movies", "radarrServiceId": 0}, "POST")
# The setup page's last step: a Seerr nobody finished is one the install refuses to
# treat as the person's.
api("/settings/initialize", {}, "POST")
public = api("/settings/public")
if not public or not public.get("initialized") or public.get("mediaServerType") != 2:
    sys.exit(f"seerr is not set up against Jellyfin: {public!r}")
PY
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || return 1
  echo "  seerr: set up against the source Jellyfin, both Arrs at the source's Services, one override rule"
}

# migrate_apps_source_maintainerr <jellyfin key>: the Jellyfin connection, the two
# Arrs and the download client, through the app's own settings API, each validated by
# it against the thing it names.
migrate_apps_source_maintainerr() { # migrate_apps_source_maintainerr <jellyfin key> <jellyfin user id>
  local jfkey=$1 rc
  migrate_forward "$MIGRATE_LEGACY_NS" svc/maintainerr 6246 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/api" "$jfkey" "$2" "$MIGRATE_LEGACY_NS" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, jfkey, jf_user, ns = sys.argv[1:5]

def api(path, body=None, method="GET"):
    data, headers = None, {}
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=120) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit(f"{method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:400]}")
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/settings")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(3)
else:
    sys.exit("maintainerr never answered")

steps = [
    ("/settings/jellyfin", {
        "jellyfin_url": "http://jellyfin.%s:8096" % ns,
        "jellyfin_api_key": jfkey,
        "jellyfin_user_id": jf_user,
        "jellyfin_server_name": "legacy",
    }),
    ("/settings/radarr", {"serverName": "Radarr", "url": "http://radarr.%s:7878" % ns, "apiKey": "source-radarr-key"}),
    ("/settings/sonarr", {"serverName": "Sonarr", "url": "http://sonarr.%s:8989" % ns, "apiKey": "source-sonarr-key"}),
    ("/settings/download-client", {
        "download_client_type": "qbittorrent",
        "download_client_url": "http://qbittorrent.%s:8080" % ns,
        "download_client_username": "admin",
        "download_client_password": "source",
        "download_client_delete_data": True,
        "download_client_fallback_ratio": 1,
    }),
]
for path, body in steps:
    answer = api(path, body, "POST")
    if not answer or answer.get("status") != "OK":
        sys.exit("%s answered %r" % (path, answer))
print("  maintainerr: jellyfin, radarr, sonarr and the download client are connected", file=sys.stderr)
PY
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || return 1
}

# ---- the assertions, one per app -------------------------------------------
# Each reads the app's own answer after the install: the addresses and ids the
# rewriter promised, through the same API the source was seeded with.

# migrate_apps_source_navidrome: a tagged track in the source's library, the admin its
# own first-run route makes, a scan, a star on the track and a playlist holding it. The
# users, stars and playlists are state a migration keeps; the track's path is the one
# the plan rewrites.
migrate_apps_source_navidrome() { # migrate_apps_source_navidrome <src>
  local src=$1 pod
  pod=$($K -n "$MIGRATE_LEGACY_NS" get pod -l app=navidrome \
    -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  [ -n "${pod:-}" ] || { echo "the source navidrome has no pod"; return 1; }
  # The app's own ffmpeg writes the file, tagged, because the scanner probes what it
  # reads and skips what it cannot: a file the seed wrote unprobeable would prove
  # nothing.
  if ! $K -n "$MIGRATE_LEGACY_NS" exec "$pod" -- sh -c '
      set -eu
      dir="/library/Music/Source Artist/Source Album"
      mkdir -p "$dir"
      ffmpeg -nostdin -loglevel error -f lavfi -i anullsrc=r=44100:cl=stereo -t 2 \
        -metadata title="Source Track" -metadata artist="Source Artist" \
        -metadata album="Source Album" -codec:a libmp3lame -q:a 9 "$dir/01 Source Track.mp3"
      test -s "$dir/01 Source Track.mp3"'; then
    echo "the source navidrome's pod could not write a track into its library"; return 1
  fi
  migrate_forward "$MIGRATE_LEGACY_NS" svc/navidrome 4533 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$MIGRATE_APPS_NAV_USER" "$MIGRATE_APPS_NAV_PASSWORD" <<'PYNAVSEED'
import json, sys, time, urllib.error, urllib.parse, urllib.request

base, user, password = sys.argv[1:4]

def call(path, body=None, method="GET"):
    headers = {}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=60) as resp:
        return resp.status, resp.read()

# The first-run route a person uses makes the administrator; a second attempt answers
# 403, which is the account already there.
for _ in range(120):
    try:
        call("/auth/createAdmin", {"username": user, "password": password}, "POST")
        break
    except urllib.error.HTTPError as exc:
        if exc.code == 403:
            break
        time.sleep(2)
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("navidrome never answered its first-run route")

def subsonic(endpoint, **params):
    params.update({"u": user, "p": password, "v": "1.16.1", "c": "s5n-e2e", "f": "json"})
    _, raw = call("/rest/" + endpoint + "?" + urllib.parse.urlencode(params))
    return json.loads(raw).get("subsonic-response", {})

# A full scan: the fast one skips a folder it has already seen untouched.
subsonic("startScan", fullScan=True)
for _ in range(120):
    status = subsonic("getScanStatus").get("scanStatus") or {}
    if not status.get("scanning") and int(status.get("count") or 0) > 0:
        break
    time.sleep(2)
else:
    sys.exit("navidrome never finished scanning the track it was given")

songs = ((subsonic("search3", query="Source Track", songCount=10, artistCount=0, albumCount=0)
          .get("searchResult3") or {}).get("song") or [])
if not songs:
    sys.exit("the source navidrome scanned no track")
song = songs[0]
subsonic("star", id=song["id"])
subsonic("createPlaylist", name="Source Mix", songId=song["id"])
print("  navidrome: track %r at %r, starred, one playlist" % (song.get("title"), song.get("path")))
PYNAVSEED
  then
    migrate_forward_stop
    echo "could not seed the source navidrome"
    return 1
  fi
  migrate_forward_stop
}

# migrate_apps_check_lidarr <key file> <client id file>
migrate_apps_check_lidarr() { # migrate_apps_check_lidarr <key> <client id>
  local key rc
  key=$(cat "$1")
  migrate_forward "$NS" svc/lidarr 8686 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/lidarr/api/v1" "$key" "$(cat "$2")" <<'PY'
import json, sys, urllib.request

base, key, want_id = sys.argv[1:4]

def api(path):
    request = urllib.request.Request(base + path, headers={"X-Api-Key": key})
    with urllib.request.urlopen(request, timeout=30) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

folders = [f.get("path") for f in api("/rootfolder")]
if folders != ["/data/media/music"]:
    sys.exit(f"lidarr's root folders are {folders}, want ['/data/media/music']")
# A box that also runs SABnzbd has a second client, so this is the qBittorrent one
# the migration adopted, never a count.
clients = [c for c in api("/downloadclient")
           if (c.get("implementation") or "").lower() == "qbittorrent"]
if len(clients) != 1:
    sys.exit(f"lidarr has {len(clients)} qBittorrent clients ({[c.get('name') for c in clients]}), want exactly the one it was migrated with")
client = clients[0]
if str(client.get("id")) != str(want_id):
    sys.exit(f"lidarr's download client is id {client.get('id')}, and the source's was {want_id}: wiring created a second one instead of adopting the one the migration rewrote")
fields = {f["name"]: f.get("value") for f in client.get("fields") or []}
if client.get("name") != "qBT":
    sys.exit(f"lidarr's download client is named {client.get('name')!r}, want the operator's own qBT: the name is theirs and is never rewritten")
if fields.get("host") != "qbittorrent" or str(fields.get("port")) != "8080":
    sys.exit(f"lidarr's download client dials {fields.get('host')}:{fields.get('port')}, want the release's qbittorrent:8080")
if fields.get("musicCategory") != "lidarr":
    sys.exit(f"lidarr's download client downloads into {fields.get('musicCategory')!r}, want the category its torrents are in (lidarr), not the library's (music)")
if fields.get("useSsl") not in (False, None):
    sys.exit(f"lidarr's download client still asks for TLS: {fields.get('useSsl')!r}")
print(f"  lidarr: root folder /data/media/music, the source's client (id {client.get('id')}) at qbittorrent:8080, category lidarr")
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_arr <app> <port> <category> <download category> <client id> <key file>:
# the Arr's root folder, and the qBittorrent client the migration adopted. A box that
# also runs SABnzbd has a second client, so the check is the one it migrated, never a
# count.
migrate_apps_check_arr() { # migrate_apps_check_arr <app> <port> <category> <download> <client id> <key file>
  local app=$1 port=$2 category=$3 download=$4 client=$5 keyfile=$6 rc
  migrate_forward "$NS" "svc/${app}" "$port" || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/${app}" "$(cat "$keyfile")" \
    "$category" "$download" "$client" "$app" <<'PYCHECK'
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
clients = [c for c in api("/api/v3/downloadclient")
           if (c.get("implementation") or "").lower() == "qbittorrent"]
if len(clients) != 1:
    sys.exit(f"{app} has {len(clients)} qBittorrent clients ({[c.get('name') for c in clients]}), want exactly the one it was migrated with")
client = clients[0]
if str(client.get("id")) != str(want_id):
    sys.exit(f"{app}'s qBittorrent client is id {client.get('id')}, and the source's was {want_id}: wiring created a second one instead of adopting the one the migration rewrote")
fields = {f["name"]: f.get("value") for f in client.get("fields") or []}
if fields.get("host") != "qbittorrent":
    sys.exit(f"{app}'s download client points at {fields.get('host')!r}, want the release's qbittorrent Service")
if str(fields.get("port")) != "8080":
    sys.exit(f"{app}'s download client points at port {fields.get('port')!r}, want 8080")
category_field = fields.get("musicCategory") if "musicCategory" in fields else (fields.get("tvCategory") or fields.get("movieCategory"))
if category_field != download:
    sys.exit(f"{app}'s download client downloads into {category_field!r}, want the category its torrents are in ({download!r}), not the library's ({category!r})")
print(f"  {app}: root folder {want_root}, the source's client (id {client.get('id')}) at qbittorrent:8080, category {category_field}")
PYCHECK
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_prowlarr <key file>
migrate_apps_check_prowlarr() { # migrate_apps_check_prowlarr <key>
  local key rc
  key=$(cat "$1")
  migrate_forward "$NS" svc/prowlarr 9696 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/prowlarr/api/v1" "$key" "$WORK/source" <<'PY'
import json, os, sys, urllib.request

base, key, work = sys.argv[1:4]

def api(path):
    request = urllib.request.Request(base + path, headers={"X-Api-Key": key})
    with urllib.request.urlopen(request, timeout=30) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

rows = api("/applications")
want = {"Sonarr": "http://sonarr:8989/sonarr", "Radarr": "http://radarr:7878/radarr", "Lidarr": "http://lidarr:8686/lidarr"}
if len(rows) != len(want):
    sys.exit(f"prowlarr has {len(rows)} applications ({[r.get('name') for r in rows]}), want the three it was migrated with")
problems = []
for row in rows:
    fields = {f["name"]: f.get("value") for f in row.get("fields") or []}
    name = row.get("name")
    host = want.get(name)
    if host is None:
        problems.append(f"{name!r} is an application the source did not have")
        continue
    try:
        with open(os.path.join(work, "prowlarr-%s.app-id" % name.lower())) as fh:
            source_id = fh.read().strip()
    except OSError:
        source_id = ""
    if source_id and str(row.get("id")) != source_id:
        problems.append(f"{name}: id {row.get('id')}, and the source's was {source_id}: wiring created a second application")
    if (fields.get("baseUrl") or "").rstrip("/") != host:
        problems.append(f"{name}: baseUrl {fields.get('baseUrl')!r}, want {host!r}")
    if (fields.get("prowlarrUrl") or "").rstrip("/") != "http://prowlarr:9696/prowlarr":
        problems.append(f"{name}: prowlarrUrl {fields.get('prowlarrUrl')!r}, want the release's own address")
    if row.get("syncLevel") != "fullSync":
        problems.append(f"{name}: syncLevel {row.get('syncLevel')!r}, want fullSync as the source had it")
    print(f"  prowlarr: {name} (id {row.get('id')}) -> {fields.get('baseUrl')}")
if problems:
    sys.exit("\n  ".join(["prowlarr:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_bazarr <key file>: the two Arr addresses the file holds, and the
# path mappings the rewrite collapses -- on the box both apps read one /data.
migrate_apps_check_bazarr() { # migrate_apps_check_bazarr <key>
  local key rc
  key=$(cat "$1")
  migrate_forward "$NS" svc/bazarr 6767 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/bazarr" "$key" <<'PY'
import json, sys, urllib.request

base, key = sys.argv[1:3]
request = urllib.request.Request(base + "/api/system/settings", headers={"X-API-KEY": key})
with urllib.request.urlopen(request, timeout=30) as resp:
    settings = json.loads(resp.read() or b"{}")

problems = []
for side, port, host in (("sonarr", 8989, "sonarr"), ("radarr", 7878, "radarr")):
    section = settings.get(side) or {}
    if section.get("ip") != host:
        problems.append(f"{side}.ip is {section.get('ip')!r}, want the release's {host!r}")
    if int(section.get("port") or 0) != port:
        problems.append(f"{side}.port is {section.get('port')!r}, want {port}")
    base_url = (section.get("base_url") or "/").rstrip("/") or "/"
    if base_url != "/" + side:
        problems.append(f"{side}.base_url is {section.get('base_url')!r}, want the chart's /{side}")
    if section.get("ssl") not in (False, None):
        problems.append(f"{side}.ssl is {section.get('ssl')!r}: a pod calling a pod needs no TLS")
    print(f"  bazarr: {side} -> {section.get('ip')}:{section.get('port')}{section.get('base_url')} (ssl {section.get('ssl')})")
general = settings.get("general") or {}
for key_name in ("path_mappings", "path_mappings_movie"):
    pairs = general.get(key_name) or []
    if pairs:
        problems.append(f"general.{key_name} is {pairs}, want it dropped: on the box both sides read /data")
if problems:
    sys.exit("\n  ".join(["bazarr:"] + problems))
print("  bazarr: both Arrs' path mappings are gone, because one filesystem needs no mapping")
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_sabnzbd <key file>: the folders under /data/downloads, the
# categories that follow them, and the login the migration switches off.
migrate_apps_check_sabnzbd() { # migrate_apps_check_sabnzbd <key>
  local key rc
  key=$(cat "$1")
  migrate_forward "$NS" svc/sabnzbd 8080 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/sabnzbd/api" "$key" <<'PY'
import json, sys, urllib.parse, urllib.request

base, key = sys.argv[1:3]

def api(**params):
    params.update({"apikey": key, "output": "json"})
    with urllib.request.urlopen(base + "?" + urllib.parse.urlencode(params), timeout=30) as resp:
        return json.loads(resp.read() or b"{}")

def config(section):
    # A section is read as a whole: a key/value one as a map, a list of categories
    # as rows.
    return (api(mode="get_config", section=section).get("config") or {}).get(section)

problems = []
misc = config("misc") or {}
# script_dir is the one folder the chart does not seal, so the value the app reports
# is the migration's own; complete_dir and download_dir are the chart's data
# contract, sealed before the app starts, and this proves the release is coherent.
for name, value in (("script_dir", "/data/downloads/scripts"),
                    ("complete_dir", "/data/downloads"),
                    ("download_dir", "/data/downloads/incomplete")):
    if (misc.get(name) or "").rstrip("/") != value:
        problems.append(f"misc/{name} is {misc.get(name)!r}, want {value}")
for name in ("username", "password"):
    if misc.get(name):
        problems.append(f"misc/{name} is set: the box's login is the only one")
categories = config("categories") or []
by_name = {}
for row in categories if isinstance(categories, list) else [categories]:
    by_name[row.get("name")] = row
for name in ("tv", "movies"):
    if name not in by_name:
        problems.append(f"SABnzbd lost the source's category {name!r}: {sorted(by_name)}")
servers = config("servers") or []
names = [row.get("name") for row in (servers if isinstance(servers, list) else [servers])]
if "news.example.test" not in names:
    problems.append(f"the source's news server is gone: {names}")
print(f"  sabnzbd: script_dir {misc.get('script_dir')}, complete_dir {misc.get('complete_dir')}, categories {sorted(by_name)}, server {names}, own login off")
if problems:
    sys.exit("\n  ".join(["sabnzbd:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_jackett <key file>: the settings the chart seals on the box --
# port, prefix and no dashboard password -- the API key the source had, and the one
# indexer it was migrated with. The list is read through the app's own API, so a
# file the app rejected would not pass.
migrate_apps_check_jackett() { # migrate_apps_check_jackett <key file>
  local key rc
  key=$(cat "$1")
  migrate_forward "$NS" svc/jackett 9117 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" <<'PY'
import http.cookiejar, json, sys, time, urllib.error, urllib.request

base, key = sys.argv[1:3]
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path):
    with opener.open(base + path, timeout=30) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

# The page's own gate, then the API: with the password empty the session is made
# without a form, which is the state the chart leaves the file in.
opener.open(base + "/jackett/UI/Login?cookiesChecked=1", timeout=30).read()
problems = []
config = api("/jackett/api/v2.0/server/Config") or {}
if config.get("port") != 9117:
    problems.append(f"port is {config.get('port')!r}, want the chart's 9117")
if (config.get("basepathoverride") or "") != "/jackett":
    problems.append(f"basepathoverride is {config.get('basepathoverride')!r}, want /jackett")
if config.get("password"):
    problems.append("it still asks for a dashboard password, and the box's login is the only one")
if config.get("external") is not True:
    problems.append("it does not listen on every interface")
if config.get("updatedisabled") is not True:
    problems.append("its own update check is on, and the image is pinned")
if config.get("api_key") != key:
    problems.append("its API key is not the one the source had")
rows = [row for row in api("/jackett/api/v2.0/indexers?configured=true") or [] if row.get("configured")]
if [row.get("id") for row in rows] != ["1337x"]:
    problems.append(f"its indexers are {[row.get('id') for row in rows]}, want the one the source had")
print(f"  jackett: port {config.get('port')}, base {config.get('basepathoverride')}, indexers {[row.get('id') for row in rows]}, its own login off, the source's key")
if problems:
    sys.exit("\n  ".join(["jackett:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_nzbhydra2 <key file>: the settings the chart seals on the box,
# the source's key, and the indexer the source had. Its own API is read through the
# app's URL base, which is the chart's.
migrate_apps_check_nzbhydra2() { # migrate_apps_check_nzbhydra2 <key file>
  local key=$1 rc
  migrate_forward "$NS" svc/nzbhydra2 5076 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" <<'PY'
import json, sys, urllib.request

base, keyfile = sys.argv[1], sys.argv[2]
def get(path):
    with urllib.request.urlopen(base + path, timeout=30) as resp:
        return json.loads(resp.read())

help = get("/nzbhydra2/internalapi/config/apiHelp")
config = get("/nzbhydra2/internalapi/config")
main = config.get("main") or {}
auth = config.get("auth") or {}
problems = []
if (help.get("apiKey") or "") != open(keyfile).read().strip():
    problems.append("its API key is not the one the source had")
if main.get("port") != 5076:
    problems.append(f"main.port is {main.get('port')!r}, want the chart's 5076")
if main.get("urlBase") != "/nzbhydra2":
    problems.append(f"main.urlBase is {main.get('urlBase')!r}, want /nzbhydra2")
if auth.get("authType") != "NONE":
    problems.append(f"auth.authType is {auth.get('authType')!r}, want NONE: its own login would be a second one")
if main.get("updateCheckEnabled") is not False:
    problems.append(f"main.updateCheckEnabled is {main.get('updateCheckEnabled')!r}, want off")
names = [i.get("name") for i in config.get("indexers") or []]
if names != ["Mock1"]:
    problems.append(f"its indexers are {names}, want the one the source had")
print(f"  nzbhydra2: port {main.get('port')}, base {main.get('urlBase')}, auth {auth.get('authType')}, indexers {names}, its own login off, the source's key")
if problems:
    sys.exit("\n  ".join(["nzbhydra2:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_jellyfin <box password file>: the libraries the server adopted
# by path (a second one is a rewrite that missed), and the account the source had.
migrate_apps_check_jellyfin() { # migrate_apps_check_jellyfin <user> <password>
  local rc
  # The stored paths first, from the database the rewriter edited, then the server
  # the account it kept signs in to.
  python3 - "$CONFIG_PATH/jellyfin/data/jellyfin.db" <<'PYJF'
import json, sqlite3, sys

db = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
problems = []

def paths_in(value):
    """Every string in a column: a path, or the JSON blob a library keeps."""
    if not value:
        return []
    if value.lstrip().startswith(("{", "[")):
        try:
            doc = json.loads(value)
        except ValueError:
            return []
        out = []
        stack = [doc]
        while stack:
            item = stack.pop()
            if isinstance(item, str):
                out.append(item)
            elif isinstance(item, list):
                stack.extend(item)
            elif isinstance(item, dict):
                stack.extend(item.values())
        return out
    return [value]

rows = list(db.execute("SELECT Type, Name, Path, Data FROM BaseItems"))
libraries = {}
for kind, name, path, data in rows:
    # The source kept the library at /library; /data/media is the box's.
    for stored in paths_in(path) + paths_in(data):
        if stored == "/library" or stored.startswith("/library/"):
            problems.append(f"BaseItems.{name} still names the source's {stored}")
    if (kind or "").endswith("CollectionFolder"):
        try:
            locations = (json.loads(data or "{}") or {}).get("PhysicalLocationsList") or []
        except ValueError:
            locations = []
        # The library's own row under /config is the app's state, not media.
        media = [p for p in locations if not p.startswith("/config")]
        if media:
            libraries[name] = sorted(media)
want = {"Movies": ["/data/media/movies"], "TV": ["/data/media/tv"]}
for name, locations in want.items():
    got = libraries.get(name)
    if got != locations:
        problems.append(f"the {name} library is at {got}, want {locations}")
print(f"  jellyfin: the database's libraries are {libraries}")
if problems:
    sys.exit("\n  ".join(["jellyfin:"] + problems))
PYJF
  rc=$?
  [ "$rc" = 0 ] || return "$rc"
  migrate_forward "$NS" svc/jellyfin 8096 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$1" "$2" <<'PYJFAPI'
import json, sys, urllib.request

base, source_user, password = sys.argv[1:4]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

token = call("/Users/AuthenticateByName", {"Username": source_user, "Pw": password}, method="POST")["AccessToken"]
users = [u.get("Name") for u in call("/Users", token=token)]
libraries = {l.get("Name"): sorted(l.get("Locations") or []) for l in call("/Library/VirtualFolders", token=token)}
print(f"  jellyfin: the server serves {libraries} to {users}")
problems = []
if source_user not in users:
    problems.append(f"the source's account {source_user!r} is gone: the server has {users}")
for name, want in (("Movies", ["/data/media/movies"]), ("TV", ["/data/media/tv"])):
    if libraries.get(name) != want:
        problems.append(f"the server serves {name} at {libraries.get(name)}, want {want}")
if problems:
    sys.exit("\n  ".join(["jellyfin:"] + problems))
PYJFAPI
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_emby: the library the database holds, and the server it belongs
# to -- the rewritten paths in data/library.db, then the account the source had, which
# the box's own wizard must not have replaced.
migrate_apps_check_emby() { # migrate_apps_check_emby <user> <password>
  local rc
  python3 - "$CONFIG_PATH/emby/data/library.db" <<'PYEB'
import json, sqlite3, sys

db = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
problems = []

def paths_in(value):
    """Every string in a column: a path, or the JSON blob a library keeps."""
    if not value:
        return []
    if value.lstrip().startswith(("{", "[")):
        try:
            doc = json.loads(value)
        except ValueError:
            return []
        out, stack = [], [doc]
        while stack:
            item = stack.pop()
            if isinstance(item, str):
                out.append(item)
            elif isinstance(item, list):
                stack.extend(item)
            elif isinstance(item, dict):
                stack.extend(item.values())
        return out
    return [value]

for name, path in db.execute("SELECT Name, Path FROM MediaItems WHERE Path IS NOT NULL"):
    # The source kept the library at /library; /data/media is the box's.
    for stored in paths_in(path):
        if stored == "/library" or stored.startswith("/library/"):
            problems.append(f"MediaItems.{name} still names the source's {stored}")
libraries = {}
for name, value in db.execute(
        "SELECT i.Name, e.Value FROM MediaItems i"
        " JOIN ItemExtradata e ON e.ItemId = i.Id"
        " JOIN ItemExtradataTypes t ON t.ExtradataTypeId = e.ExtradataTypeId"
        " WHERE t.Name = 'LibraryOptions'"):
    roots = sorted(p.get("Path") or "" for p in (json.loads(value).get("PathInfos") or []))
    # The library's own row under /config is the app's state, not media.
    libraries[name] = [p for p in roots if not p.startswith("/config")]
want = {"Movies": ["/data/media/movies"]}
for name, roots in want.items():
    if libraries.get(name) != roots:
        problems.append(f"the {name} library's options are at {libraries.get(name)}, want {roots}")
print(f"  emby: the database's libraries are {libraries}")
if problems:
    sys.exit("\n  ".join(["emby:"] + problems))
PYEB
  rc=$?
  [ "$rc" = 0 ] || return "$rc"
  # The chart's wizard container ran and found the source's wizard complete: the one
  # thing that could have replaced the source's accounts and libraries.
  emby_init_log=$($K -n "$NS" logs emby-0 -c startup-wizard 2>/dev/null || true)
  case "$emby_init_log" in
    *"startup wizard: already complete"*) ;;
    *) echo "Emby's startup-wizard did not find the source's wizard complete: ${emby_init_log:-no log}" ; return 1 ;;
  esac
  migrate_forward "$NS" svc/emby 8096 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$1" "$2" <<'PYEBAPI'
import json, sys, urllib.error, urllib.request

base, source_user, password = sys.argv[1:4]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e-emby", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + "/emby" + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

token = call("/Users/AuthenticateByName", {"Username": source_user, "Pw": password}, method="POST")["AccessToken"]
users = [u.get("Name") for u in call("/Users", token=token)]
libraries = {l.get("Name"): sorted(l.get("Locations") or []) for l in call("/Library/VirtualFolders", token=token)}
print(f"  emby: the server serves {libraries} to {users}")
problems = []
# The source's one account, and no account box's init container would have named: a
# reset would have taken the password this signed in with, too.
if users != [source_user]:
    problems.append(f"the accounts are {users}, want only the source's {source_user!r}")
for name, want in (("Movies", ["/data/media/movies"]),):
    if libraries.get(name) != want:
        problems.append(f"the server serves {name} at {libraries.get(name)}, want {want}")
if problems:
    sys.exit("\n  ".join(["emby:"] + problems))
PYEBAPI
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_filebrowser: the app answers on the database the migration
# rewrote, and every source path in it is the box's one /data.
migrate_apps_check_filebrowser() { # migrate_apps_check_filebrowser
  local rc
  migrate_forward "$NS" svc/filebrowser 8080 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/filebrowser" "$CONFIG_PATH/filebrowser/database.sqlite" <<'PY'
import json, sqlite3, sys, urllib.request

base, db_path = sys.argv[1:3]
with urllib.request.urlopen(base + "/api/health", timeout=30) as resp:
    health = json.loads(resp.read() or b"{}")
if health.get("message") != "ok":
    sys.exit(f"filebrowser does not answer its own health check: {health!r}")

db = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)
problems = []
rows = list(db.execute("SELECT username, user_data FROM users"))
if not rows:
    problems.append("the database holds no user row: the migration carried none")
for username, data in rows:
    try:
        doc = json.loads(data)
    except Exception:
        problems.append(f"{username}: user_data is not JSON")
        continue
    scopes = doc.get("backendScopes") or doc.get("sourcePermissions") or []
    paths = sorted({s.get("path") for s in scopes if isinstance(s, dict)})
    if paths != ["/data"]:
        problems.append(f"{username}: scopes {paths}, want the box's one source [/data]")
    for path in (doc.get("backendSourcePermissions") or {}):
        if path != "/data":
            problems.append(f"{username}: a permission still names {path}")
    for link in ((doc.get("settings") or {}).get("sidebarLinks") or []):
        if link.get("category") == "source" and link.get("sourceName") not in ("data", "/data", None):
            problems.append(f"{username}: a sidebar link still names the source {link.get('sourceName')!r}")
    print(f"  filebrowser: {username} reads the box's one source (/data)")
if problems:
    sys.exit("\n  ".join(["filebrowser:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_seerr: the app answers, its settings name the release's Services
# with the chart's bases, and its root folder followed the Arr it belongs to. Seerr's
# settings API needs a Seerr admin session and the box signs people in through its
# Jellyfin, so the state is read from the files the app itself wrote.
migrate_apps_check_seerr() { # migrate_apps_check_seerr
  local rc
  migrate_forward "$NS" svc/seerr 5055 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$CONFIG_PATH/seerr" <<'PY'
import json, sqlite3, sys, urllib.request

base, config = sys.argv[1:3]
with urllib.request.urlopen(base + "/api/v1/status", timeout=30) as resp:
    status = json.loads(resp.read() or b"{}")
if not status.get("version"):
    sys.exit(f"seerr does not answer its own status: {status!r}")

settings = json.load(open(config + "/settings.json"))
problems = []
for name, host, port in (("radarr", "radarr", 7878), ("sonarr", "sonarr", 8989)):
    rows = settings.get(name) or []
    if len(rows) != 1:
        problems.append(f"{name}: {len(rows)} entries, want the one it was migrated with")
        continue
    row = rows[0]
    if row.get("hostname") != host or int(row.get("port") or 0) != port:
        problems.append(f"{name} dials {row.get('hostname')}:{row.get('port')}, want {host}:{port}")
    if (row.get("baseUrl") or "").rstrip("/") != "/" + name:
        problems.append(f"{name} baseUrl is {row.get('baseUrl')!r}, want the chart's /{name}")
    if row.get("useSsl") not in (False, None):
        problems.append(f"{name} useSsl is {row.get('useSsl')!r}")
    print(f"  seerr: {name} -> {row.get('hostname')}:{row.get('port')}{row.get('baseUrl') or ''}")
jellyfin = settings.get("jellyfin") or {}
if jellyfin.get("ip") != "jellyfin" or int(jellyfin.get("port") or 0) != 8096:
    problems.append(f"jellyfin is {jellyfin.get('ip')}:{jellyfin.get('port')}, want the release's jellyfin:8096")
if settings.get("main", {}).get("mediaServerType") != 2:
    problems.append(f"mediaServerType is {settings.get('main', {}).get('mediaServerType')!r}, want 2 (Jellyfin)")

db = sqlite3.connect("file:%s/db/db.sqlite3?mode=ro" % config, uri=True)
rows = list(db.execute("SELECT id, rootFolder, radarrServiceId FROM override_rule"))
if len(rows) != 1:
    problems.append(f"{len(rows)} override rules, want the one the source had")
for row in rows:
    if row[1] != "/data/media/movies":
        problems.append(f"override rule {row[0]} rootFolder is {row[1]!r}, want /data/media/movies (the Arr's category)")
print(f"  seerr: mediaServerType 2 (Jellyfin), override rule {rows}")
if problems:
    sys.exit("\n  ".join(["seerr:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_maintainerr: the Arrs and the download client point at the
# release, and the media server the rewriter does not migrate is left and named.
migrate_apps_check_maintainerr() { # migrate_apps_check_maintainerr
  local rc
  migrate_forward "$NS" svc/maintainerr 6246 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/maintainerr/api" "$MIGRATE_LEGACY_NS" <<'PY'
import json, sys, urllib.request

base, ns = sys.argv[1:3]

def api(path):
    with urllib.request.urlopen(base + path, timeout=30) as resp:
        return json.loads(resp.read() or b"{}")

problems = []
settings = api("/settings")
for name, want in (("radarr", "http://radarr:7878/radarr"), ("sonarr", "http://sonarr:8989/sonarr")):
    rows = api("/settings/" + name)
    if len(rows) != 1:
        problems.append(f"{name}: {len(rows)} servers, want the one it was migrated with")
        continue
    url = (rows[0].get("url") or "").rstrip("/")
    if url != want:
        problems.append(f"{name} dials {url!r}, want {want!r}")
    print(f"  maintainerr: {name} -> {url}")
client = (settings.get("download_client_url") or "").rstrip("/")
if client != "http://qbittorrent:8080":
    problems.append(f"the download client is {client!r}, want the release's qbittorrent:8080")
# The media server is settingsExternal in the rewriter: a Jellyfin it does not
# migrate is left where it points and named on the report, never pointed at a
# release whose own server is not what the source's Maintainerr was set up against.
jellyfin = settings.get("jellyfin_url") or ""
if jellyfin != "http://jellyfin.%s:8096" % ns:
    problems.append(f"jellyfin_url is {jellyfin!r}, and the rewriter leaves a media server it does not migrate as the source had it")
print(f"  maintainerr: download client {client}, jellyfin_url left at {jellyfin}")
if problems:
    sys.exit("\n  ".join(["maintainerr:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_syncthing <device id file> <source cert>: the box is the same
# device, both folders answer at the paths the plan rewrote, and the GUI no longer
# asks for the source's login.
migrate_apps_check_syncthing() { # migrate_apps_check_syncthing <device id> <cert>
  local wanted cert=$2 key rc
  wanted=$(cat "$1")
  key=$(sed -n 's:.*<apikey>\([^<]*\)</apikey>.*:\1:p' "$CONFIG_PATH/syncthing/config.xml" 2>/dev/null | head -1) || true
  [ -n "${key:-}" ] || { echo "the migrated syncthing's config.xml holds no <apikey>"; return 1; }
  # The identity file the source generated is the one box carries: a copy, not a
  # device that merely looks similar.
  if ! cmp -s "$cert" "$CONFIG_PATH/syncthing/cert.pem"; then
    echo "the migrated syncthing's cert.pem is not the source's: every peer would see a new device"
    return 1
  fi
  migrate_forward "$NS" svc/syncthing 8384 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" "$wanted" <<'PY'
import json, sys, urllib.request

base, key, wanted = sys.argv[1:4]

def get(path, headers=None):
    request = urllib.request.Request(base + path, headers=headers or {})
    with urllib.request.urlopen(request, timeout=60) as resp:
        return resp.status, resp.read()

status, raw = get("/rest/system/status", {"X-API-Key": key})
status_doc = json.loads(raw)
problems = []
if status_doc.get("myID") != wanted:
    problems.append(f"device id is {status_doc.get('myID')!r}, want the source's {wanted!r}")
else:
    print(f"  syncthing: the same device ({wanted})")

# The GUI serves on the box (the route and the probes reach it), and it holds no
# login: no user, no password and no LDAP mode, so IsAuthEnabled is false
# (lib/config/guiconfiguration.go:40-43 at v2.1.7) and the box's login is the only
# one in front of it. The JSON spells the default authMode "static" whatever the
# file holds, and static without a user is no login.
code, _ = get("/")
if code != 200:
    problems.append(f"the GUI answers {code}, want 200")
gui = json.loads(get("/rest/config/gui", {"X-API-Key": key})[1])
if gui.get("user") or gui.get("password") or gui.get("authMode") == "ldap":
    problems.append(f"the GUI still holds a login: user={gui.get('user')!r} authMode={gui.get('authMode')!r}")
else:
    print("  syncthing: the GUI holds no login of its own")

folders = json.loads(get("/rest/config/folders", {"X-API-Key": key})[1])
paths = sorted(f["path"] for f in folders)
want = ["/config/Sync", "/data/media/Synced", "/data/sync/home-abs", "/data/sync/home-tilde"]
if paths != want:
    problems.append(f"folders are at {paths}, want {want}")
else:
    print(f"  syncthing: folders at {', '.join(paths)}")
if problems:
    sys.exit("\n  ".join(["syncthing:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_netronome <seeded>: the box answers with the source's account,
# schedule and saved server, and with no login of its own, though the accounts that
# asked for one are still in the database.
migrate_apps_check_netronome() { # migrate_apps_check_netronome <seeded.json>
  local rc
  migrate_forward "$NS" svc/netronome 7575 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$CONFIG_PATH/netronome" "$1" <<'PY'
import json, os, sqlite3, sys, urllib.request

base, config, seeded = sys.argv[1:4]
want = json.load(open(seeded))
problems = []

def get(path):
    with urllib.request.urlopen(base + "/netronome" + path, timeout=60) as resp:
        return json.loads(resp.read() or b"null")

# No session and no cookie: the box's config covers every address in its
# whitelist, which is how its own login is off (internal/server/auth.go:606).
who = get("/api/auth/user")
if (who or {}).get("user", {}).get("username") != "whitelisted":
    problems.append(f"the box asks for a login: {who!r}")

schedules = get("/api/schedules")
rows = [s for s in schedules or [] if s.get("id") == want["schedule"]]
if not rows:
    problems.append(f"schedules are {[s.get('id') for s in schedules or []]}, want the source's {want['schedule']}")
else:
    row = rows[0]
    got = (row.get("interval"), (row.get("options") or {}).get("serverHost"))
    if got != (want["interval"], want["host"]):
        problems.append(f"the schedule is {got!r}, want {(want['interval'], want['host'])!r}")
    else:
        print(f"  netronome: schedule {row['id']} every {got[0]} against {got[1]}, with no login asked")

# The chart owns config.toml, and its init container writes it as the app's user:
# the source's file is gone and the box's listen address, prefix and login are there.
conf = os.path.join(config, "config.toml")
try:
    text = open(conf).read()
except OSError as err:
    problems.append(f"the chart's config.toml is not on the config claim: {err}")
else:
    for needle in ('base_url = "/netronome"', 'path = "/config/netronome.db"',
                   'whitelist = ["0.0.0.0/0", "::/0"]'):
        if needle not in text:
            problems.append(f"the config claim's config.toml does not hold {needle!r}")
    print("  netronome: the config claim holds the chart's config.toml")

db = sqlite3.connect("file:%s?mode=ro" % os.path.join(config, "netronome.db"), uri=True)
accounts = [row[0] for row in db.execute("SELECT username FROM users")]
if accounts != [want["user"]]:
    problems.append(f"accounts are {accounts}, want the source's {want['user']!r}")
else:
    print(f"  netronome: the carried database holds {want['user']!r}")
for table, want_n in (("schedules", 1), ("saved_iperf_servers", 1)):
    n = db.execute("SELECT count(*) FROM %s" % table).fetchone()[0]
    if n != want_n:
        problems.append(f"{table} holds {n} rows, want the source's {want_n}")
if problems:
    sys.exit("\n  ".join(["netronome:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_source_flood <destination out>: one feed and one RSS rule, written
# through Flood's own API, whose destination is under the source's downloads. The
# destination is also written into the rule the box must read back.
migrate_apps_source_flood() { # migrate_apps_source_flood <destination out>
  local destout=$1
  migrate_forward "$MIGRATE_LEGACY_NS" svc/flood 3000 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/flood" "$destout" <<'PY'
import http.cookiejar, json, sys, time, urllib.error, urllib.request

base, destout = sys.argv[1:3]
destination = "/downloads/FloodFeeds"
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None, method="GET", attempts=1):
    headers = {"Content-Type": "application/json"}
    data = None if body is None else json.dumps(body).encode()
    last = None
    for _ in range(attempts):
        request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
        try:
            with opener.open(request, timeout=60) as resp:
                raw = resp.read()
            return json.loads(raw) if raw.strip() else None
        except (urllib.error.URLError, ConnectionError, TimeoutError, OSError) as err:
            last = err
            time.sleep(2)
    raise SystemExit(f"{method} {path} never answered: {last}")

for _ in range(120):
    try:
        api("/api/auth/authenticate", {}, "POST")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    raise SystemExit("flood's API never answered")

feed = api("/api/feed-monitor/feeds", {
    "label": "Feed",
    "url": "https://example.com/feed.xml",
    "interval": 15,
}, "PUT")
rule = api("/api/feed-monitor/rules", {
    "label": "A show",
    "feedIDs": [feed["_id"]],
    "field": "title",
    "match": "A.Show",
    "exclude": "",
    "destination": destination,
    "tags": ["feed"],
    "startOnLoad": True,
}, "PUT")
if rule.get("destination") != destination:
    raise SystemExit(f"the source stored the rule's destination as {rule.get('destination')!r}, want {destination}")
with open(destout, "w") as f:
    f.write(destination + "\n")
print(f"  flood: rule \"A show\" saves to {destination}, under the source's downloads")
PY
  then
    migrate_forward_stop
    return 1
  fi
  migrate_forward_stop
}

# migrate_apps_source_transmission <src>: one torrent added through Transmission's own
# RPC, from a .torrent this script makes, over the same downloads tree the Arrs import
# from. The torrent is stopped at the end so the resume file the migration rewrites is
# on the host before the source is cut over.
migrate_apps_source_transmission() { # migrate_apps_source_transmission <src>
  local src=$1 file="$src/var/data/Downloads/transmission.mkv" torrent="$src/var/data/transmission/transmission.torrent" rc
  printf 's5n e2e: a downloaded file Transmission checks the torrent against\n' >"$file"
  python3 hack/make-torrent.py --file "$file" --name transmission.mkv \
    --announce http://tracker.example.test/announce --out "$torrent" \
    --meta "$WORK/source/transmission-torrent.json" >/dev/null ||
    { echo "could not make the source Transmission's torrent"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/transmission 9091 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$torrent" <<'PY'
import base64, json, sys, time, urllib.error, urllib.request

base, torrent_file = sys.argv[1:3]
sid = None

def rpc(payload):
    global sid
    headers = {"Content-Type": "application/json"}
    if sid:
        headers["X-Transmission-Session-Id"] = sid
    request = urllib.request.Request(base + "/transmission/rpc",
                                     data=json.dumps(payload).encode(), headers=headers, method="POST")
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            return json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as err:
        if err.code != 409:
            sys.exit("Transmission RPC answered %d: %s" % (err.code, err.read().decode("utf-8", "replace")[:300]))
        sid = err.headers.get("X-Transmission-Session-Id")
        if not sid:
            sys.exit("Transmission's 409 carried no session id")
        return rpc(payload)

for _ in range(120):
    try:
        rpc({"method": "session-get"})
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("Transmission's RPC never answered")

# The torrent's bytes travel in the call: a path the daemon cannot read is answered
# "unrecognized info", the same as a file that is not a torrent.
with open(torrent_file, "rb") as fh:
    metainfo = base64.b64encode(fh.read()).decode()
added = rpc({"method": "torrent-add", "arguments": {
    "metainfo": metainfo,
    "download-dir": "/downloads",
    "paused": False,
}})
if added.get("result") != "success":
    sys.exit("Transmission refused the torrent: %r" % added)
torrent = (added.get("arguments") or {}).get("torrent-added") or {}
tid = torrent.get("id")
if tid is None:
    sys.exit("Transmission added no torrent: %r" % added)

# The file is already on disk: ask for the check rather than trust that adding one
# starts it.
rpc({"method": "torrent-verify", "arguments": {"ids": [tid]}})
for _ in range(120):
    got = rpc({"method": "torrent-get", "arguments": {"ids": [tid],
               "fields": ["id", "name", "downloadDir", "percentDone", "status",
                          "error", "errorString", "files"]}})
    rows = (got.get("arguments") or {}).get("torrents") or []
    if rows and rows[0].get("percentDone") == 1:
        break
    time.sleep(1)
else:
    sys.exit("Transmission never verified the torrent: %r" % got)
row = rows[0]
if row.get("downloadDir") != "/downloads":
    sys.exit("the source torrent's downloadDir is %r, want /downloads" % row.get("downloadDir"))
rpc({"method": "torrent-stop", "arguments": {"ids": [tid]}})
print("  transmission: added %r at %s, verified complete, stopped so its resume is saved"
      % (row.get("name"), row.get("downloadDir")), file=sys.stderr)
PY
  rc=$?
  migrate_forward_stop
  if [ "$rc" != 0 ]; then
    # What the daemon could see of the file the torrent names, from inside its pod
    # and from this host.
    echo "  the source Transmission's view of /downloads:"
    $K -n "$MIGRATE_LEGACY_NS" exec deployment/transmission -- sh -c \
      'id; ls -lan /downloads; wc -c /downloads/transmission.mkv; sha1sum /downloads/transmission.mkv' 2>&1 | sed 's/^/    /' || true
    echo "  this host's view:"
    ls -lan "$src/var/data/Downloads" 2>&1 | sed 's/^/    /' || true
    sha1sum "$file" 2>&1 | sed 's/^/    /' || true
    cat "$WORK/source/transmission-torrent.json" 2>&1 | sed 's/^/    torrent: /' || true
    echo "  the source Transmission's log:"
    $K -n "$MIGRATE_LEGACY_NS" logs deployment/transmission --tail=60 2>&1 | sed 's/^/    /' || true
    return "$rc"
  fi
  for i in $(seq 1 60); do
    if find "$src/var/data/transmission/resume" -name '*.resume' -print -quit 2>/dev/null | grep -q .; then
      break
    fi
    sleep 1
  done
  find "$src/var/data/transmission/resume" -name '*.resume' -print -quit 2>/dev/null | grep -q . ||
    { echo "the source Transmission wrote no .resume file, so the migration has no stored destination to rewrite"; return 1; }
  echo "  transmission: one torrent, its resume saved under the source's config"
}

# migrate_apps_deluge_config <config dir>: the files both of the source's processes read,
# written before either starts, because a fresh pair races two generated daemon passwords
# (apps/deluge/README.md, "A first start"). The web login is this run's own.
migrate_apps_deluge_config() { # migrate_apps_deluge_config <config dir>
  local dir=$1 salt hash
  salt=$(openssl rand -hex 20)
  hash=$(printf '%s%s' "$salt" "$MIGRATE_APPS_DELUGE_PASSWORD" | openssl sha1 | awk '{print $2}')
  printf 'localclient:%s:10\n' "$MIGRATE_APPS_DELUGE_PASSWORD" >"$dir/auth"
  cat >"$dir/core.conf" <<'EOF'
{"format": 1, "file": 1}
{"download_location": "/downloads", "move_completed": false, "allow_remote": false}
EOF
  cat >"$dir/hostlist.conf" <<EOF
{"format": 1, "file": 3}
{"hosts": [["localclient", "127.0.0.1", 58846, "localclient", "${MIGRATE_APPS_DELUGE_PASSWORD}"]]}
EOF
  cat >"$dir/web.conf" <<EOF
{"format": 1, "file": 2}
{"default_daemon": "localclient", "interface": "0.0.0.0", "port": 8112, "base": "/", "pwd_salt": "${salt}", "pwd_sha1": "${hash}"}
EOF
}

# migrate_apps_source_deluge <src>: one torrent added through the web UI's JSON API, from
# a .torrent this script makes, over the downloads tree the Arrs import from.
migrate_apps_source_deluge() { # migrate_apps_source_deluge <src>
  local src=$1 file="$src/var/data/Downloads/deluge.mkv" torrent="$src/var/data/deluge/deluge.torrent" rc
  printf 's5n e2e: a downloaded file Deluge checks the torrent against\n' >"$file"
  python3 hack/make-torrent.py --file "$file" --name deluge.mkv \
    --announce http://tracker.example.test/announce --out "$torrent" \
    --meta "$WORK/source/deluge-torrent.json" >/dev/null ||
    { echo "could not make the source Deluge's torrent"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/deluge 8112 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$torrent" "$MIGRATE_APPS_DELUGE_PASSWORD" <<'PY'
import base64, json, sys, time, urllib.error, urllib.request

base, torrent_file, password = sys.argv[1:4]
cookie = None

def call(method, params):
    global cookie
    headers = {"Content-Type": "application/json"}
    if cookie:
        headers["Cookie"] = cookie
    request = urllib.request.Request(base + "/json",
                                     data=json.dumps({"method": method, "params": params, "id": 1}).encode(),
                                     headers=headers, method="POST")
    with urllib.request.urlopen(request, timeout=60) as resp:
        for value in resp.headers.get_all("Set-Cookie") or []:
            if value.startswith("_session_id="):
                cookie = value.split(";", 1)[0]
        doc = json.loads(resp.read() or b"{}")
    if doc.get("error"):
        sys.exit("%s: %r" % (method, doc["error"]))
    return doc.get("result")

for _ in range(120):
    try:
        if call("auth.login", [password]) is True:
            break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("the source Deluge's web API never answered auth.login")

if call("web.connected", []) is not True:
    for _ in range(60):
        hosts = call("web.get_hosts", []) or []
        if hosts:
            call("web.connect", [hosts[0][0]])
            if call("web.connected", []) is True:
                break
        time.sleep(1)
    else:
        sys.exit("the source Deluge's web UI never connected to its own daemon")

with open(torrent_file, "rb") as fh:
    filedump = base64.b64encode(fh.read()).decode()
if not call("core.add_torrent_file", ["deluge.torrent", filedump, {"download_location": "/downloads"}]):
    sys.exit("the source Deluge added no torrent")

rows = {}
for _ in range(120):
    rows = call("core.get_torrents_status", [{}, ["name", "save_path", "progress"]]) or {}
    if len(rows) == 1 and list(rows.values())[0].get("progress") == 100.0:
        break
    time.sleep(1)
else:
    sys.exit("the source Deluge never verified the torrent: %r" % (rows,))
row = list(rows.values())[0]
if row.get("save_path") != "/downloads":
    sys.exit("the source torrent's save_path is %r, want /downloads" % (row.get("save_path"),))
print("  deluge: added %r at %s, verified complete"
      % (row.get("name"), row.get("save_path")), file=sys.stderr)
PY
  rc=$?
  migrate_forward_stop
  if [ "$rc" != 0 ]; then
    echo "  the source Deluge's view of /downloads:"
    $K -n "$MIGRATE_LEGACY_NS" exec deployment/deluge -c deluge -- sh -c \
      'id; ls -lan /downloads; wc -c /downloads/deluge.mkv' 2>&1 | sed 's/^/    /' || true
    echo "  the source Deluge's logs:"
    $K -n "$MIGRATE_LEGACY_NS" logs deployment/deluge -c deluge --tail=80 2>&1 | sed 's/^/    /' || true
    return "$rc"
  fi
  [ -s "$src/var/data/deluge/state/torrents.state" ] ||
    { echo "the source Deluge wrote no state/torrents.state, so the migration has no stored save path to rewrite"; return 1; }
  echo "  deluge: one torrent, its state saved under the source's config"
}

# migrate_apps_deluge_json <url> <password> <python statements>: one signed-in session
# against Deluge's JSON API, with the cookie auth.login hands back.
migrate_apps_deluge_json() { # migrate_apps_deluge_json <url> <password> <statements>
  python3 - "$1" "$2" "$3" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, password, script = sys.argv[1:4]
cookie = None

def call(method, params):
    global cookie
    headers = {"Content-Type": "application/json"}
    if cookie:
        headers["Cookie"] = cookie
    request = urllib.request.Request(base + "/json",
                                     data=json.dumps({"method": method, "params": params, "id": 1}).encode(),
                                     headers=headers, method="POST")
    with urllib.request.urlopen(request, timeout=60) as resp:
        for value in resp.headers.get_all("Set-Cookie") or []:
            if value.startswith("_session_id="):
                cookie = value.split(";", 1)[0]
        doc = json.loads(resp.read() or b"{}")
    if doc.get("error"):
        sys.exit("%s: %r" % (method, doc["error"]))
    return doc.get("result")

for _ in range(120):
    try:
        if call("auth.login", [password]) is True:
            break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("the migrated Deluge's web API never accepted the release Secret's password")

exec(script)
PY
}

# migrate_apps_check_deluge: the torrent the source added is still there, its save path is
# the box's, and the daemon found its file, so the torrent is seeding.
migrate_apps_check_deluge() {
  local rc password
  password=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.deluge-web-password}' | base64 -d)
  migrate_forward "$NS" svc/deluge 8112 || return 1
  migrate_apps_deluge_json "http://127.0.0.1:${MIGRATE_PF_PORT}" "$password" '
rows = {}
for _ in range(120):
    try:
        if call("web.connected", []) is not True:
            hosts = call("web.get_hosts", []) or []
            if hosts:
                call("web.connect", [hosts[0][0]])
        rows = call("core.get_torrents_status", [{}, ["name", "save_path", "progress", "state"]]) or {}
    except SystemExit:
        # The web UI may still be waiting for its daemon: the next round dials again.
        time.sleep(2)
        continue
    if len(rows) == 1:
        row = list(rows.values())[0]
        if row.get("progress") == 100.0 and row.get("state") == "Seeding":
            break
    time.sleep(1)
else:
    sys.exit("the migrated torrent never seeded: %r" % (rows,))
row = list(rows.values())[0]
if row.get("save_path") != "/data/downloads":
    sys.exit("the migrated torrent saves into %r, want /data/downloads" % (row.get("save_path"),))
print("  deluge: the torrent saves into /data/downloads and is seeding")
'
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# MIGRATE_APPS_RTORRENT_RPC is the XML-RPC client both of rTorrent's steps run from
# inside the pod, over the SCGI socket its rc names (src/rpc/scgi_task.cc:120-175 at
# v0.16.29): the daemon has no HTTP server of its own, and the filter in front of its
# socket answers only the methods a client sends, so d.hashing and the peer range are
# asked at the socket, as the image's PHP does for ruTorrent's plugins.
MIGRATE_APPS_RTORRENT_RPC=$(cat <<'PHP'
$socket = "/run/rtorrent/rpc.sock";

function rpc_call($method, $params = array()) {
    global $socket;
    $body = '<?xml version="1.0"?><methodCall><methodName>' . $method . '</methodName><params>';
    foreach ($params as $param) {
        $body .= '<param><value><string>' . htmlspecialchars($param, ENT_XML1) . '</string></value></param>';
    }
    $body .= '</params></methodCall>';
    $head = "CONTENT_LENGTH\0" . strlen($body) . "\0"
        . "SCGI\0" . "1\0"
        . "REQUEST_METHOD\0" . "POST\0"
        . "REQUEST_URI\0" . "/RPC2\0"
        . "CONTENT_TYPE\0" . "text/xml\0";
    $handle = @stream_socket_client("unix://" . $socket, $errno, $errstr, 5);
    if ($handle === false) {
        return null;
    }
    fwrite($handle, strlen($head) . ":" . $head . "," . $body);
    stream_set_timeout($handle, 60);
    $raw = "";
    while (!feof($handle)) {
        $chunk = fread($handle, 8192);
        if ($chunk === false || $chunk === "") {
            break;
        }
        $raw .= $chunk;
    }
    fclose($handle);
    $at = strpos($raw, "\r\n\r\n");
    $reply = $at === false ? $raw : substr($raw, $at + 4);
    if (preg_match('#<fault>(.*?)</fault>#s', $reply, $match)) {
        return "fault: " . trim(preg_replace('#\s+#', " ", strip_tags($match[1])));
    }
    if (!preg_match('#<param>\s*<value>(.*?)</value>\s*</param>#s', $reply, $match)) {
        return "unreadable: " . trim(preg_replace('#\s+#', " ", strip_tags($reply)));
    }
    return html_entity_decode(trim(strip_tags($match[1])), ENT_QUOTES | ENT_XML1);
}

function answered() {
    $last = null;
    for ($i = 0; $i < 120; $i++) {
        $last = rpc_call("system.client_version");
        if ($last !== null && strpos($last, "fault:") !== 0 && strpos($last, "unreadable:") !== 0) {
            return $last;
        }
        sleep(2);
    }
    fwrite(STDERR, "rTorrent never answered its XML-RPC socket: " . var_export($last, true) . "\n");
    exit(1);
}

$mode = isset($argv[1]) ? $argv[1] : "";
$version = answered();

if ($mode === "seed") {
    $hash = strtoupper($argv[2]);
    $torrent = $argv[3];
    $directory = $argv[4];
    $loaded = rpc_call("load.start", array("", $torrent, "d.directory.set=" . $directory));
    if ($loaded === null || strpos($loaded, "fault:") === 0) {
        fwrite(STDERR, "load.start " . $torrent . ": " . var_export($loaded, true) . "\n");
        exit(1);
    }
    $state = array();
    for ($i = 0; $i < 180; $i++) {
        $state["directory"] = rpc_call("d.directory", array($hash));
        $state["complete"] = rpc_call("d.complete", array($hash));
        $state["hashing"] = rpc_call("d.hashing", array($hash));
        $state["bytes_done"] = rpc_call("d.bytes_done", array($hash));
        $state["size_bytes"] = rpc_call("d.size_bytes", array($hash));
        if ($state["complete"] === "1" && $state["hashing"] === "0") {
            break;
        }
        sleep(1);
    }
    if (rpc_call("d.hash", array($hash)) !== $hash) {
        fwrite(STDERR, "the source holds no torrent " . $hash . "\n");
        exit(1);
    }
    if (rtrim((string) $state["directory"], "/") !== rtrim($directory, "/")) {
        fwrite(STDERR, "the source torrent loads from " . var_export($state["directory"], true) . ", want " . $directory . "\n");
        exit(1);
    }
    if ($state["complete"] !== "1" || $state["hashing"] !== "0") {
        fwrite(STDERR, "the source torrent never completed: " . json_encode($state) . "\n");
        exit(1);
    }
    if ($state["bytes_done"] !== $state["size_bytes"]) {
        fwrite(STDERR, "the source torrent is " . $state["bytes_done"] . " of " . $state["size_bytes"] . " bytes\n");
        exit(1);
    }
    $saved = rpc_call("d.save_full_session", array($hash));
    if ($saved === null || strpos($saved, "fault:") === 0) {
        fwrite(STDERR, "d.save_full_session: " . var_export($saved, true) . "\n");
        exit(1);
    }
    fwrite(STDERR, "  rtorrent: added " . $hash . " at " . $directory . ", complete and seeding, its session saved\n");
    exit(0);
}

if ($mode === "check") {
    $hash = strtoupper($argv[2]);
    $directory = $argv[3];
    $range = $argv[4];
    $port = $argv[5];
    // The pod is Ready when the daemon's peer port is listening, which the rc sets
    // before it loads its session: the torrent appears a moment later.
    $present = null;
    for ($i = 0; $i < 120; $i++) {
        $present = rpc_call("d.hash", array($hash));
        if ($present === $hash) {
            break;
        }
        sleep(1);
    }
    if ($present !== $hash) {
        fwrite(STDERR, "the migrated daemon holds no torrent " . $hash . ": " . var_export($present, true) . "\n");
        exit(1);
    }
    $now = rpc_call("d.directory", array($hash));
    if (rtrim((string) $now, "/") !== rtrim($directory, "/")) {
        fwrite(STDERR, "the migrated torrent loads from " . var_export($now, true) . ", want " . $directory . "\n");
        exit(1);
    }
    // The resume a migration carries can claim completion from the source's numbers:
    // a full hash check is what proves the files are where the rewritten path says.
    $checked = rpc_call("d.check_hash", array($hash));
    if ($checked === null || strpos($checked, "fault:") === 0) {
        fwrite(STDERR, "d.check_hash: " . var_export($checked, true) . "\n");
        exit(1);
    }
    $state = array();
    for ($i = 0; $i < 180; $i++) {
        $state["complete"] = rpc_call("d.complete", array($hash));
        $state["hashing"] = rpc_call("d.hashing", array($hash));
        $state["bytes_done"] = rpc_call("d.bytes_done", array($hash));
        $state["size_bytes"] = rpc_call("d.size_bytes", array($hash));
        $state["left_bytes"] = rpc_call("d.left_bytes", array($hash));
        if ($state["complete"] === "1" && $state["hashing"] === "0") {
            break;
        }
        sleep(1);
    }
    if ($state["complete"] !== "1" || $state["hashing"] !== "0") {
        fwrite(STDERR, "the migrated torrent does not verify complete: " . json_encode($state) . "\n");
        exit(1);
    }
    if ($state["bytes_done"] !== $state["size_bytes"] || $state["left_bytes"] !== "0") {
        fwrite(STDERR, "the migrated torrent is " . $state["bytes_done"] . " of " . $state["size_bytes"] . " bytes, " . $state["left_bytes"] . " left\n");
        exit(1);
    }
    $listening = rpc_call("network.listen.port.range");
    if ($listening !== $range) {
        fwrite(STDERR, "the migrated daemon listens on " . var_export($listening, true) . ", want the grant range " . $range . "\n");
        exit(1);
    }
    $bound = rpc_call("network.listen.port");
    if ($bound !== $port) {
        fwrite(STDERR, "the migrated daemon bound port " . var_export($bound, true) . ", want the grant's " . $port . "\n");
        exit(1);
    }
    fwrite(STDERR, "  rtorrent: " . $hash . " loads from " . $directory . ", verifies complete, listens on " . $bound . "\n");
    exit(0);
}

fwrite(STDERR, "unknown mode " . $mode . "\n");
exit(2);
PHP
)

# migrate_apps_rtorrent_rpc <namespace> <target> <mode> [args...]: one of the two
# conversations above, from inside the pod whose files it reads.
migrate_apps_rtorrent_rpc() { # migrate_apps_rtorrent_rpc <namespace> <target> <mode> [args...]
  local ns=$1 target=$2
  shift 2
  $K -n "$ns" exec "$target" -c rtorrent -- php -r "$MIGRATE_APPS_RTORRENT_RPC" "$@"
}

# migrate_apps_source_rtorrent <src>: one torrent added to the source daemon over its
# own XML-RPC, from a .torrent this script makes over a file under the source's
# downloads. load.start with d.directory.set is the call the Arrs send
# (RTorrentProxy.cs:166-186 at 5.0.0.3041); d.save_full_session is what writes the
# merged <hash>.torrent a restart loads (src/session/download_storer.cc:85-95 at
# v0.16.29), so the session the migration carries holds the source's directory.
migrate_apps_source_rtorrent() { # migrate_apps_source_rtorrent <src>
  local src=$1 file="$src/var/data/Downloads/rtorrent.mkv" torrent="$src/var/data/rtorrent/rtorrent.torrent" hash
  printf 's5n e2e: a downloaded file rTorrent checks the torrent against\n' >"$file"
  python3 hack/make-torrent.py --file "$file" --name rtorrent.mkv \
    --announce http://tracker.example.test/announce --out "$torrent" \
    --meta "$WORK/source/rtorrent-torrent.json" >/dev/null ||
    { echo "could not make the source rTorrent's torrent"; return 1; }
  hash=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["infohash"])' \
    "$WORK/source/rtorrent-torrent.json") ||
    { echo "could not read the source rTorrent's torrent hash"; return 1; }
  migrate_apps_rtorrent_rpc "$MIGRATE_LEGACY_NS" deployment/rtorrent seed \
    "$hash" /config/rtorrent.torrent /downloads ||
    {
      echo "  the source rTorrent's view of /downloads:"
      $K -n "$MIGRATE_LEGACY_NS" exec deployment/rtorrent -- sh -c \
        'id; ls -lan /downloads; wc -c /downloads/rtorrent.mkv' 2>&1 | sed 's/^/    /' || true
      echo "  the source rTorrent's log:"
      $K -n "$MIGRATE_LEGACY_NS" logs deployment/rtorrent --tail=60 2>&1 | sed 's/^/    /' || true
      return 1
    }
  # A full save runs on the session thread: the file appearing under the source's
  # session directory is the flush, not the daemon's exit.
  for i in $(seq 1 60); do
    [ -s "$src/var/data/rtorrent/.sessions/${hash^^}.torrent" ] && break
    sleep 1
  done
  [ -s "$src/var/data/rtorrent/.sessions/${hash^^}.torrent" ] ||
    { echo "the source rTorrent wrote no .sessions/${hash^^}.torrent, so the migration has no stored directory to rewrite"; return 1; }
  echo "  rtorrent: one torrent, its session under the source's own .sessions: $(ls "$src/var/data/rtorrent/.sessions" | tr '\n' ' ')"
}

# migrate_apps_check_rtorrent: the torrent the source added is still there, its
# directory is the box's, a full hash check passes against the files at that path, the
# daemon answers on the peer port the source announced, the rc keeps box's lines, and the
# session tree is the chart's alone.
migrate_apps_check_rtorrent() {
  local hash port range
  hash=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["infohash"])' \
    "$WORK/source/rtorrent-torrent.json") || { echo "could not read the seeded torrent's hash"; return 1; }
  port=$(python3 - "$WORK/grant.yaml" <<'PY'
import sys, yaml
grant = yaml.safe_load(open(sys.argv[1])) or {}
print(((grant.get("apps") or {}).get("rtorrent") or {}).get("torrent", {}).get("port", ""))
PY
  ) || true
  case "$port" in
    ''|*[!0-9]*) echo "the grant records no rtorrent torrent port"; return 1 ;;
  esac
  # The source's number, kept rather than picked: the grant, the install's own row
  # and the daemon all have to say so.
  if [ "$port" != "$MIGRATE_APPS_RTORRENT_PORT" ]; then
    echo "the grant's rtorrent torrent port ${port} is not the ${MIGRATE_APPS_RTORRENT_PORT} the source announced"
    return 1
  fi
  grep -qE "^· rtorrent torrent port +kept +${MIGRATE_APPS_RTORRENT_PORT} from the source$" "$WORK/apply-migrate.txt" ||
    { echo "the install did not keep the source's rtorrent torrent port ${MIGRATE_APPS_RTORRENT_PORT}:";
      grep -i 'rtorrent torrent port' "$WORK/apply-migrate.txt" || true; return 1; }
  range="${port}-${port}"
  migrate_apps_rtorrent_rpc "$NS" pod/rtorrent-0 check "$hash" /data/downloads "$range" "$port" ||
    {
      echo "  the migration's rows for rtorrent:"
      grep -E "^  rtorrent " "$WORK/apply-report-rows.txt" 2>/dev/null | sed 's/^/    /' || true
      echo "  the snapshot's rtorrent entries:"
      tar -tzf "$snapshot" 2>/dev/null | grep -E '^config/rtorrent/' | sed 's/^/    /' || true
      echo "  the migrated rtorrent config on the host:"
      ls -lanR "$CONFIG_PATH/rtorrent" 2>&1 | sed 's/^/    /' | head -60 || true
      echo "  the box's view of the torrent and its sessions:"
      $K -n "$NS" exec rtorrent-0 -c rtorrent -- sh -c \
        'id; ls -lan /data/downloads; ls -lan /config/sessions; ls -lan /config/.sessions' 2>&1 | sed 's/^/    /' || true
      echo "  the migrated rTorrent's log:"
      $K -n "$NS" logs rtorrent-0 -c rtorrent --tail=60 2>&1 | sed 's/^/    /' || true
      return 1
    }
  # The rc the migration left: box's own lines are gone, the source's paths are gone,
  # and a line the person kept names the box's tree.
  [ -f "$CONFIG_PATH/rtorrent/rtorrent.rc" ] ||
    { echo "${CONFIG_PATH}/rtorrent/rtorrent.rc is not there"; return 1; }
  grep -qF 'execute.nothrow = mkdir,-p,/data/downloads/watch' "$CONFIG_PATH/rtorrent/rtorrent.rc" ||
    { echo "the migrated rtorrent.rc does not rewrite the person's /downloads/watch line:";
      sed 's/^/    /' "$CONFIG_PATH/rtorrent/rtorrent.rc"; return 1; }
  if grep -qF "$MIGRATE_APPS_RTORRENT_PORT" "$CONFIG_PATH/rtorrent/rtorrent.rc" ||
    grep -qF '/config/.sessions' "$CONFIG_PATH/rtorrent/rtorrent.rc"; then
    echo "the migrated rtorrent.rc still names the source's peer port or session directory:"
    sed 's/^/    /' "$CONFIG_PATH/rtorrent/rtorrent.rc"
    return 1
  fi
  [ -s "$CONFIG_PATH/rtorrent/sessions/${hash^^}.torrent" ] ||
    { echo "${CONFIG_PATH}/rtorrent/sessions/${hash^^}.torrent is not there: the session was not moved to the chart's directory"; return 1; }
  [ ! -e "$CONFIG_PATH/rtorrent/.sessions" ] ||
    { echo "${CONFIG_PATH}/rtorrent/.sessions is still there: the source's session tree is a copy the daemon never reads"; return 1; }
  echo "  rtorrent: the daemon listens on ${port}, and the rc keeps the person's line with the box's path"
}

# migrate_apps_source_nzbget <src>: the source's roots on its data mount, a category
# with a directory of its own, and its own control login, all through the app's
# JSON-RPC saveconfig (daemon/remote/XmlRpc.cpp:3227-3247 at v26.3). The category is
# one no Arr carries, so the chart's own categories cannot be what the read-back sees.
migrate_apps_source_nzbget() { # migrate_apps_source_nzbget <src>
  local src=$1 i code base
  migrate_forward "$MIGRATE_LEGACY_NS" svc/nzbget 6789 || return 1
  base="http://127.0.0.1:${MIGRATE_PF_PORT}/jsonrpc"
  nzb_rpc() { # nzb_rpc <json>
    curl -sS -o /dev/null -w '%{http_code}' --max-time 20 -X POST \
      -H 'Content-Type: application/json' --data-raw "$1" "$base" || true
  }
  for i in $(seq 1 180); do
    code=$(nzb_rpc '{"method":"version","params":[],"id":1}')
    [ "$code" = 200 ] && break
    sleep 1
  done
  if [ "${code:-}" != 200 ]; then
    echo "the source nzbget never answered its JSON-RPC API"
    migrate_forward_stop
    return 1
  fi
  # saveconfig replaces the whole option set with what it is sent: the image's four
  # categories are dropped, so Manual is Category1. At any other number it would sit past
  # a gap, where the app's own scan never reads it (daemon/main/Options.cpp at v26.3).
  code=$(nzb_rpc '{"method":"saveconfig","params":["","MainDir","","/downloads","","DestDir","","/downloads/complete","","InterDir","","/downloads/incomplete","","Category1.Name","","Manual","","Category1.DestDir","","/downloads/complete/Manual","","ControlUsername","","source","","ControlPassword","","source-password"],"id":2}')
  if [ "$code" != 200 ]; then
    echo "the source nzbget refused the settings (${code:-nothing})"
    migrate_forward_stop
    return 1
  fi
  # Reload applies them to the running app; the file is already written.
  nzb_rpc '{"method":"reload","params":[],"id":3}' >/dev/null
  migrate_forward_stop
  if ! python3 - "$src/var/data/nzbget/nzbget.conf" <<'PY'
import sys
raw = open(sys.argv[1]).read()
want = ["MainDir=/downloads", "DestDir=/downloads/complete", "InterDir=/downloads/incomplete",
        "Category1.Name=Manual", "Category1.DestDir=/downloads/complete/Manual",
        "ControlUsername=source"]
missing = [line for line in want if line not in raw]
if missing:
    sys.exit("nzbget.conf is missing %r" % missing)
PY
  then
    echo "the source nzbget never wrote its roots and category into nzbget.conf"
    return 1
  fi
  echo "  nzbget: MainDir /downloads, category Manual on its own directory, its own control login on"
}

# migrate_apps_source_calibreweb <uuid out>: the source's library and its one
# account, written after the app made its own app.db. The library is under the
# source's mount at /library, which the plan renames onto /data/media; the account
# is deliberately not box's login, because a migration keeps the users it had.
migrate_apps_source_calibreweb() { # migrate_apps_source_calibreweb <uuid out>
  local uuidout=$1 i uuid
  for i in $(seq 1 180); do
    if $K -n "$MIGRATE_LEGACY_NS" exec deployment/calibre-web -- test -f /config/app.db 2>/dev/null; then
      break
    fi
    sleep 1
  done
  uuid=$($K -n "$MIGRATE_LEGACY_NS" exec deployment/calibre-web -- python3 -c '
import os, shutil, sqlite3, uuid

library = "/library/ebooks"
os.makedirs(library, exist_ok=True)
metadata = os.path.join(library, "metadata.db")
fresh = not os.path.exists(metadata)
if fresh:
    shutil.copyfile("/usr/share/calibre-web/empty-library/metadata.db", metadata)
con = sqlite3.connect(metadata)
if fresh:
    uid = str(uuid.uuid4())
    if con.execute("SELECT count(*) FROM library_id").fetchone()[0]:
        con.execute("UPDATE library_id SET uuid = ?", (uid,))
    else:
        con.execute("INSERT INTO library_id (uuid) VALUES (?)", (uid,))
    con.commit()
else:
    uid = con.execute("SELECT uuid FROM library_id").fetchone()[0]
con.close()

con = sqlite3.connect("/config/app.db")
con.execute("UPDATE settings SET config_calibre_dir = ?", (library,))
con.execute("INSERT INTO \"user\" (name, email, role, password) VALUES"
            " (?, ?, 1, ?) ON CONFLICT(name) DO NOTHING",
            ("sourceuser", "source@example.com", "hash-of-source-password"))
con.commit()
con.close()
print(uid)' 2>/dev/null) || true
  [ -n "${uuid:-}" ] ||
    { echo "the source calibre-web kept no library or its database"; return 1; }
  printf '%s\n' "$uuid" >"$uuidout"
  echo "  calibre-web: library at /library/ebooks (${uuid}), one source account"
}

# migrate_apps_check_flood <destination file>: the box's Flood reads the rule the
# source had, with its destination on the box's data root, and drives the release's
# qBittorrent. Its own login is off, so the cookie comes from its authenticate route.
migrate_apps_check_flood() { # migrate_apps_check_flood <destination file>
  local rc
  migrate_forward "$NS" svc/flood 3000 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/flood" "$1" <<'PY'
import http.cookiejar, json, sys, urllib.request

base, destfile = sys.argv[1:3]
# The source saved under its /downloads; the plan renames that onto the box's
# /data/downloads, so the migrated rule must name the box's path.
source = open(destfile).read().strip()
if not source.startswith("/downloads/"):
    raise SystemExit(f"the seeded destination {source!r} is not under the source's /downloads")
want = "/data/downloads/" + source[len("/downloads/"):]
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None, method="GET"):
    request = urllib.request.Request(
        base + path,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
        method=method,
    )
    with opener.open(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

auth = api("/api/auth/authenticate", {}, "POST")
if not auth.get("success"):
    raise SystemExit(f"flood refused its own authenticate route: {auth!r}")

rules = api("/api/feed-monitor/rules") or []
destinations = [r.get("destination") for r in rules if r.get("type") == "rule"]
if destinations != [want]:
    raise SystemExit(f"flood's migrated rule saves to {destinations}, want [{want!r}]")

try:
    connected = api("/api/client/connection-test")
except urllib.error.HTTPError as err:
    raise SystemExit(f"flood's connection test answered {err.code}: {err.read().decode('utf-8', 'replace')[:200]}")
if connected.get("isConnected") is not True:
    raise SystemExit(f"flood is not connected to the box's qBittorrent: {connected!r}")
print(f"  flood: the migrated rule saves to {want}, and it drives the release's qBittorrent")
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_transmission: the torrent the source added is still there, its
# download directory is the box's, and the same bytes verify complete through the
# release's own client.
migrate_apps_check_transmission() {
  local rc
  migrate_forward "$NS" svc/transmission 9091 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" <<'PY'
import json, sys, time, urllib.error, urllib.request

base = sys.argv[1]
sid = None

def rpc(payload):
    global sid
    headers = {"Content-Type": "application/json"}
    if sid:
        headers["X-Transmission-Session-Id"] = sid
    request = urllib.request.Request(base + "/transmission/rpc",
                                     data=json.dumps(payload).encode(), headers=headers, method="POST")
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            return json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as err:
        if err.code != 409:
            sys.exit("Transmission RPC answered %d: %s" % (err.code, err.read().decode("utf-8", "replace")[:300]))
        sid = err.headers.get("X-Transmission-Session-Id")
        if not sid:
            sys.exit("Transmission's 409 carried no session id")
        return rpc(payload)

for _ in range(120):
    try:
        settings = rpc({"method": "session-get"})
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("the migrated Transmission's RPC never answered")

args = settings.get("arguments") or {}
if args.get("download-dir") != "/data/downloads":
    sys.exit("the migrated Transmission downloads into %r, want /data/downloads" % args.get("download-dir"))

got = rpc({"method": "torrent-get", "arguments": {
    "fields": ["id", "name", "downloadDir", "percentDone", "status", "error"]}})
rows = (got.get("arguments") or {}).get("torrents") or []
if len(rows) != 1:
    sys.exit("the migrated Transmission holds %d torrents, want the one it was seeded with" % len(rows))
row = rows[0]
if row.get("downloadDir") != "/data/downloads":
    sys.exit("the torrent's downloadDir is %r, want the box's /data/downloads" % row.get("downloadDir"))
# The resume the migration rewrote names the box's paths, so the files are found where
# they are: a full check either passes at once or is asked for and polled.
rpc({"method": "torrent-verify", "arguments": {"ids": [row["id"]]}})
for _ in range(120):
    got = rpc({"method": "torrent-get", "arguments": {
        "ids": [row["id"]], "fields": ["id", "percentDone", "status", "error"]}})
    live = ((got.get("arguments") or {}).get("torrents") or [{}])[0]
    if live.get("percentDone") == 1 and live.get("status") == 0:
        break
    time.sleep(1)
else:
    sys.exit("the migrated torrent did not verify complete: %r" % live)
if live.get("error"):
    sys.exit("the migrated torrent reports error %r" % live.get("error"))
print("  transmission: the torrent's downloadDir is /data/downloads and it verifies complete")
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_nzbget: the roots the chart seals on every start, the source's
# category with the directory the plan mapped, and the login off.
migrate_apps_check_nzbget() {
  local rc
  migrate_forward "$NS" svc/nzbget 6789 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/jsonrpc" <<'PY'
import json, sys, urllib.request

url = sys.argv[1]

def rpc(method):
    body = json.dumps({"method": method, "params": [], "id": 1}).encode()
    req = urllib.request.Request(url, data=body, headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=30) as resp:
        return json.loads(resp.read())

options = {o["Name"]: o["Value"] for o in rpc("config")["result"]}
problems = []
for key, want in (("MainDir", "/config"), ("DestDir", "/data/downloads"),
                  ("InterDir", "/data/downloads/incomplete"),
                  ("ControlUsername", ""), ("ControlPassword", "")):
    if options.get(key) != want:
        problems.append(f"{key} is {options.get(key)!r}, want {want!r}")
categories = {}
n = 1
while f"Category{n}.Name" in options:
    categories[options[f"Category{n}.Name"]] = options.get(f"Category{n}.DestDir")
    n += 1
if categories.get("Manual") != "/data/downloads/complete/Manual":
    problems.append(f"category Manual is {categories.get('Manual')!r}, want /data/downloads/complete/Manual")
print(f"  nzbget: MainDir {options.get('MainDir')}, category Manual {categories.get('Manual')}, own login off")
if problems:
    sys.exit("\n  ".join(["nzbget:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# migrate_apps_check_calibreweb <uuid>: the library the plan placed is the one the
# app now uses, the source's user is still there, and the box's login is an
# administrator the chart's init made.
migrate_apps_check_calibreweb() { # migrate_apps_check_calibreweb <uuid>
  local wanted=$1 settings user lib admin
  settings=$($K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3
print(sqlite3.connect("/config/app.db").execute("SELECT config_calibre_dir FROM settings").fetchone()[0])' 2>/dev/null) || true
  user=$($K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3
print(sqlite3.connect("/config/app.db").execute("SELECT password FROM \"user\" WHERE name = ?", ("sourceuser",)).fetchone()[0])' 2>/dev/null) || true
  admin=$($K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3, sys
print(sqlite3.connect("/config/app.db").execute("SELECT count(*) FROM \"user\" WHERE name = ? AND (role & 1) = 1", (sys.argv[1],)).fetchone()[0])' "$LOGIN" 2>/dev/null) || true
  lib=$($K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3
print(sqlite3.connect("/data/media/ebooks/metadata.db").execute("SELECT uuid FROM library_id").fetchone()[0])' 2>/dev/null) || true
  echo "  calibre-web: library ${settings}, source user password ${user:-(missing)}, user ${LOGIN} admin ${admin:-0}, library id ${lib:-(missing)}"
  [ "$settings" = "/data/media/ebooks" ] ||
    { echo "the migrated calibre-web reads its library at ${settings}, not the box's /data/media/ebooks"; return 1; }
  [ "$user" = "hash-of-source-password" ] ||
    { echo "the source's user did not survive the migration"; return 1; }
  [ "$admin" = 1 ] ||
    { echo "the box's login ${LOGIN} is not an administrator of the migrated calibre-web"; return 1; }
  [ "$lib" = "$wanted" ] ||
    { echo "the library at /data/media/ebooks is ${lib:-(none)}, not the source's ${wanted}: the init reseeded it"; return 1; }
  # The chart's own empty library is not the migrated one: the init must not make it beside
  # a library the plan placed elsewhere.
  if $K -n "$NS" exec calibre-web-0 -- test -e /data/media/books/metadata.db 2>/dev/null; then
    echo "the init seeded /data/media/books beside the migrated library: it overrode the plan"
    return 1
  fi
}

# migrate_apps_check_navidrome: the account the source had signs in, the track and its
# playlist are the ones it had, and the database on the config claim holds the box's
# music folder. The track's own path is read from the database: the Subsonic API
# answers a made-up path unless the player asks for the real one.
migrate_apps_check_navidrome() { # migrate_apps_check_navidrome
  local rc
  migrate_forward "$NS" svc/navidrome 4533 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/navidrome" "$CONFIG_PATH/navidrome" \
    "$MIGRATE_APPS_NAV_USER" "$MIGRATE_APPS_NAV_PASSWORD" <<'PYNAVCHECK'
import json, os, sqlite3, sys, urllib.parse, urllib.request

base, config, user, password = sys.argv[1:5]

def subsonic(endpoint, **params):
    params.update({"u": user, "p": password, "v": "1.16.1", "c": "s5n-e2e", "f": "json"})
    url = base + "/rest/" + endpoint + "?" + urllib.parse.urlencode(params)
    with urllib.request.urlopen(url, timeout=60) as resp:
        return json.loads(resp.read()).get("subsonic-response", {})

problems = []
ping = subsonic("ping")
if ping.get("status") != "ok":
    problems.append("the account the source had cannot sign in: %r" % ping)
songs = ((subsonic("search3", query="Source Track", songCount=10, artistCount=0, albumCount=0)
          .get("searchResult3") or {}).get("song") or [])
if not songs:
    problems.append("the migrated library holds no track")
for song in songs:
    if song.get("starred") in (None, ""):
        problems.append("track %r lost its star" % song.get("title"))
    print("  navidrome: %r, starred %r, played %r"
          % (song.get("title"), song.get("starred"), song.get("playCount")))
playlists = (subsonic("getPlaylists").get("playlists") or {}).get("playlist") or []
by_name = {p.get("name"): p for p in playlists}
if "Source Mix" not in by_name:
    problems.append("the playlist the source had is gone: %r" % sorted(by_name))
elif int(by_name["Source Mix"].get("songCount") or 0) != 1:
    problems.append("the playlist holds %r songs, want the one it had" % by_name["Source Mix"].get("songCount"))
else:
    print("  navidrome: playlist %r holds 1 song" % "Source Mix")

db = sqlite3.connect("file:%s?mode=ro" % os.path.join(config, "navidrome.db"), uri=True)
libraries = [row[0] for row in db.execute("SELECT path FROM library ORDER BY id")]
if libraries != ["/data/media/music"]:
    problems.append("the libraries are at %r, want the box's music folder" % libraries)
tracks = [row[0] for row in db.execute("SELECT path FROM media_file ORDER BY path")]
# A track is stored relative to its library, which 0.65.0 keeps equal to the root the
# row above names: the box's folder is the root, and the track keeps its own path.
want = ["Source Artist/Source Album/01 Source Track.mp3"]
if tracks != want:
    problems.append("tracks are stored as %r, want %r under the box's music folder" % (tracks, want))
else:
    print("  navidrome: the library is /data/media/music and its track is under it")
users = [row[0] for row in db.execute("SELECT user_name FROM user ORDER BY user_name")]
if user not in users:
    problems.append("the accounts are %r, and the source's %r is not among them" % (users, user))
if problems:
    sys.exit("\n  ".join(["navidrome:"] + problems))
PYNAVCHECK
  rc=$?
  migrate_forward_stop
  return "$rc"
}

# ---- scenario: migrate-apps, the flow -------------------------------------
migrate_apps_box() {
  local src="$WORK/hostfs/legacy" puid pgid instance folder app expected key snapshot revision
  local report apply_report rc
  # The seedbox's user is this run's user, so the source's configs stay readable to
  # discover and cutover. box itself runs as root, as on a real host, so a file the
  # migration fails to hand over stays root's and the assertions catch it.
  puid=$(id -u)
  pgid=$(id -g)
  [ "$puid" != 0 ] && [ "$pgid" != 0 ] || {
    echo "the migration's seedbox user ${puid}:${pgid} must not be root: box runs as root here"; fail=1; return 0; }
  mkdir -p "$WORK/boxroot"
  cp "$WORK/box" "$WORK/boxroot/box" || { echo "could not stage box for the root runs"; fail=1; return 0; }
  printf 'FROM scratch\nCOPY box /box\n' >"$WORK/boxroot/Dockerfile"
  docker build -q -t "$BOX_ROOT_IMAGE" "$WORK/boxroot" >/dev/null || {
    echo "could not build the image box runs in as root"; fail=1; return 0; }
  DATA_PATH="$src/var/data"
  CONFIG_PATH="$WORK/hostfs/config"
  mkdir -p "$WORK/source"
  # The temporary directory box gets: a size that holds every config and one chart, so a
  # run that kept a snapshot there would still fail on the larger tree and this one is not
  # the fixture.
  BOX_TMP="$WORK/box-tmp"
  rm -rf "$BOX_TMP"
  mkdir -p "$BOX_TMP"
  chmod 700 "$BOX_TMP"
  BOX_ROOT_TMPFS=64m

  log "the source install's host tree under ${src}"
  docker exec "${CLUSTER}-control-plane" bash -c "
    rm -rf '$CONFIG_PATH' '$WORK/hostfs/data'
    mkdir -p '$CONFIG_PATH'
    chown -R '${puid}:${pgid}' '$WORK/hostfs'"
  mkdir -p "$src/var/data/qbittorrent" "$src/var/data/Downloads" "$src/var/data/library" \
    "$src/var/data/sonarr" "$src/var/data/radarr" "$src/var/data/lidarr" "$src/var/data/prowlarr" \
    "$src/var/data/bazarr" "$src/var/data/sabnzbd" "$src/var/data/nzbget" "$src/var/data/jellyfin" "$src/var/data/emby" \
    "$src/var/data/filebrowser" "$src/var/data/seerr" "$src/var/data/maintainerr" "$src/var/data/flood" \
    "$src/var/data/jackett" "$src/var/data/nzbhydra2" \
    "$src/var/data/calibre-web" "$src/var/data/library/books" \
    "$src/var/data/navidrome" \
    "$src/var/data/syncthing/config" "$src/var/data/library/Synced" \
    "$src/var/data/syncthing/home-tilde" "$src/var/data/syncthing/home-abs" \
    "$src/var/data/netronome/.config/netronome" \
    "$src/var/data/transmission" "$src/var/data/deluge" "$src/var/data/rtorrent"
  # Neither tree is box's layout: the downloads keep their capital, the library is
  # `library`, and one hardlinked pair per Arr proves the data was adopted in place.
  for instance in sonarr radarr lidarr; do
    arr_facts "$instance" || { fail=1; return 0; }
    folder=${ARR_FOLDER#/library/}
    mkdir -p "$src/var/data/Downloads/${ARR_DOWNLOAD}" "$src/var/data/library/${folder}"
    printf 's5n e2e: a downloaded file, and the import that is the same inode\n' \
      >"$src/var/data/Downloads/${ARR_DOWNLOAD}/${instance}.mkv"
    ln -f "$src/var/data/Downloads/${ARR_DOWNLOAD}/${instance}.mkv" \
      "$src/var/data/library/${folder}/${instance}.mkv"
  done
  # A marker per config tree the migration carries whole.
  for app in qbittorrent sonarr radarr lidarr prowlarr jackett nzbhydra2 bazarr sabnzbd nzbget jellyfin emby filebrowser seerr maintainerr flood calibre-web navidrome transmission deluge rtorrent; do
    printf 's5n e2e: this config directory was the source install\n' >"$src/var/data/${app}/.s5n-e2e-source"
  done
  # The source Transmission's session: its RPC reachable from this run and its own
  # login off, downloads on the mount its torrent is added over, and the stock peer
  # port. The chart's init container writes these on the box; the source needs them to
  # answer the seed at all.
  cat >"$src/var/data/transmission/settings.json" <<'EOF'
{
    "download-dir": "/downloads",
    "peer-port": 51413,
    "rpc-authentication-required": false,
    "rpc-bind-address": "0.0.0.0",
    "rpc-enabled": true,
    "rpc-host-whitelist-enabled": false,
    "rpc-port": 9091,
    "rpc-url": "/transmission/",
    "rpc-whitelist-enabled": false
}
EOF
  # The source Deluge: neither file may be missing when both processes start, and its
  # web login is this run's own, so the seed can sign in.
  migrate_apps_deluge_config "$src/var/data/deluge"
  # The source rTorrent's own rc: the session and download directories are the
  # source's, its peer range is the source's, and the one line the chart does not own
  # names a path the migration has to rewrite. box's own keys come from the chart's
  # rc, so the migration drops the rest rather than leave dead settings behind.
  cat >"$src/var/data/rtorrent/rtorrent.rc" <<EOF
# The source install's rc, at the paths it keeps: /config and /downloads.
system.daemon.set = true
network.scgi.open_local = /run/rtorrent/rpc.sock
execute.nothrow = chmod,0660,/run/rtorrent/rpc.sock
execute.nothrow = mkdir,-p,/config/.sessions
execute.nothrow = mkdir,-p,/downloads/watch
session.path.set = /config/.sessions
directory.default.set = /downloads
network.listen.port.range.set = ${MIGRATE_APPS_RTORRENT_RANGE}
network.listen.port.random.set = no
log.open_file = "rtorrent", /proc/self/fd/1
log.add_output = "errors", "rtorrent"
EOF
printf 's5n e2e: this config directory was the source install\n' \
    >"$src/var/data/syncthing/config/.s5n-e2e-source"
  # A file per folder in the source's home, which the run must carry by renaming
  # the folder: a copy into the config claim is the failure this proves against.
  printf 's5n e2e: a folder stored as ~/home-tilde\n' \
    >"$src/var/data/syncthing/home-tilde/tilde.txt"
  printf 's5n e2e: a folder stored under the home by its absolute path\n' \
    >"$src/var/data/syncthing/home-abs/abs.txt"
  # Netronome's own config.toml, at the path its image looks in first, with its login
  # on: the migration carries the database beside it and the chart writes the file.
  cat >"$src/var/data/netronome/.config/netronome/config.toml" <<'EOF'
check_for_updates = false

[database]
type = "sqlite"
path = "netronome.db"

[server]
host = "0.0.0.0"
port = 7575
base_url = "/"

[auth]
whitelist = []
trusted_proxies = []
EOF
  printf 's5n e2e: this config directory was the source install\n' \
    >"$src/var/data/netronome/.config/netronome/.s5n-e2e-source"
  # An operator's script is one that runs: its execute bit travels.
  migrate_seed_script "$src/var/data/qbittorrent"
  MIGRATE_QBIT_PASSWORD=$(openssl rand -hex 16)
  printf '%s' "$MIGRATE_QBIT_PASSWORD" >"$WORK/source/qbittorrent-password"
  chmod 600 "$WORK/source/qbittorrent-password"
  migrate_legacy_conf "$src/var/data/qbittorrent/qBittorrent/qBittorrent.conf" "$MIGRATE_QBIT_PASSWORD" ||
    { echo "could not write the source qBittorrent's config"; fail=1; return 0; }
  # The categories this source's downloads are in: two Arrs' and Lidarr's own, which
  # is the one its client defaults to.
  MIGRATE_DOWNLOAD_CATEGORIES="TV Movies lidarr"
  # FileBrowser Quantum's config is its installer's, not the app's: the chart writes
  # it from a ConfigMap in box's install, so the source's is written here the same
  # way. The app makes its admin and its scopes per source from it.
  cat >"$src/var/data/filebrowser/config.yaml" <<'EOF'
http:
  port: 8080
server:
  cacheDir: /cache
  database:
    path: /config/database.sqlite
  sources:
    - path: /library
      name: media
      config:
        defaultEnabled: true
    - path: /downloads
      config:
        defaultEnabled: true
auth:
  methods:
    password:
      enabled: true
EOF

  # The source cluster is the one this run made, and its volumes are this host's
  # tree: the only way a migration can read what a pod wrote.
  grep -qF "containerPath: ${WORK}" "$KIND_CONFIG" ||
    { echo "the kind config has no mount for ${WORK}: the source's files would be inside the node only"; fail=1; return 0; }
  # From here the apps own the tree, as on a host where the source created it.
  node_root "$CLUSTER" "chown -R '$puid:$pgid' '$WORK/hostfs/legacy'
    find '$WORK/hostfs/legacy' -type d -exec chmod a+rwx {} +
    find '$WORK/hostfs/legacy' -type f -exec chmod a+r {} +" || {
    echo "could not give the source tree to ${puid}:${pgid}"; fail=1; return 0; }

  log "the source install: its apps over host directories, in namespace ${MIGRATE_LEGACY_NS}"
  migrate_apps_manifests "$WORK/source-manifests.yaml" "$src" "$puid" "$pgid" ||
    { fail=1; return 0; }
  if ! $K apply -f "$WORK/source-manifests.yaml" >"$WORK/source-apply.txt" 2>&1; then
    cat "$WORK/source-apply.txt"; fail=1; return 0
  fi
  for app in qbittorrent sonarr radarr lidarr prowlarr jackett nzbhydra2 bazarr sabnzbd nzbget jellyfin emby filebrowser seerr maintainerr flood syncthing netronome calibre-web navidrome transmission deluge rtorrent; do
    if ! $K -n "$MIGRATE_LEGACY_NS" rollout status "deployment/${app}" --timeout=600s; then
      echo "${app} never became ready in the source install"
      $K -n "$MIGRATE_LEGACY_NS" get pods
      fail=1; return 0
    fi
  done

  # ---- the seed, each through the app's own API ---------------------------
  log "seeding the source: qBittorrent, three Arrs and their root folders and clients"
  if ! migrate_source_qbittorrent "$WORK/source/qbittorrent-password"; then
    fail=1; return 0
  fi
  for instance in sonarr radarr; do
    arr_facts "$instance" || { fail=1; return 0; }
    if ! migrate_source_arr "$instance" "$ARR_PORT" "$ARR_DOWNLOAD" "$ARR_FOLDER" \
      "$src/var/data/${instance}/config.xml" "$WORK/source/${instance}.key" \
      "$WORK/source/qbittorrent-password"; then
      echo "could not seed the source ${instance}"
      fail=1; return 0
    fi
    echo "  ${instance}: root folder ${ARR_FOLDER}, download category ${ARR_DOWNLOAD}, download client $(cat "$WORK/source/${instance}.client-id")"
  done
  if ! migrate_apps_source_lidarr "$src" "$WORK/source/lidarr.key" "$WORK/source/lidarr.client-id"; then
    echo "could not seed the source lidarr"; fail=1; return 0
  fi
  echo "  lidarr: root folder /library/Music, download category lidarr, download client $(cat "$WORK/source/lidarr.client-id")"
  # The three Arrs answer their own keys before anything dials them: Prowlarr's
  # application test is this call, and a key that only looks right fails there.
  for instance in sonarr radarr; do
    arr_facts "$instance" || { fail=1; return 0; }
    migrate_apps_source_key_ok "$instance" "$ARR_PORT" v3 "$WORK/source/${instance}.key" ||
      { echo "the source ${instance} does not answer the key its config holds"; fail=1; return 0; }
  done
  migrate_apps_source_key_ok lidarr 8686 v1 "$WORK/source/lidarr.key" ||
    { echo "the source lidarr does not answer the key its config holds"; fail=1; return 0; }
  if ! migrate_apps_source_prowlarr "$src" "$WORK/source/prowlarr.key" \
    "$(cat "$WORK/source/sonarr.key")" "$(cat "$WORK/source/radarr.key")" "$(cat "$WORK/source/lidarr.key")"; then
    echo "could not seed the source prowlarr"; fail=1; return 0
  fi
  if ! migrate_apps_source_bazarr "$src" "$WORK/source/bazarr.key" \
    "$(cat "$WORK/source/sonarr.key")" "$(cat "$WORK/source/radarr.key")"; then
    echo "could not seed the source bazarr"; fail=1; return 0
  fi
  if ! migrate_apps_source_sabnzbd "$src" "$WORK/source/sabnzbd.key"; then
    echo "could not seed the source sabnzbd"; fail=1; return 0
  fi
  if ! migrate_apps_source_jackett "$src" "$WORK/source/jackett.key"; then
    echo "could not seed the source jackett"; fail=1; return 0
  fi
  if ! migrate_apps_source_nzbhydra2 "$src" "$WORK/source/nzbhydra2.key"; then
    echo "could not seed the source nzbhydra2"; fail=1; return 0
  fi
  if ! migrate_apps_source_jellyfin "$MIGRATE_APPS_JF_USER" "$MIGRATE_APPS_JF_PASSWORD"; then
    echo "could not seed the source jellyfin"; fail=1; return 0
  fi
  if ! migrate_apps_source_emby "$MIGRATE_APPS_EMBY_USER" "$MIGRATE_APPS_EMBY_PASSWORD"; then
    echo "could not seed the source emby"; fail=1; return 0
  fi
  if ! migrate_apps_source_seerr "$(cat "$WORK/source/jellyfin-seerr.key")"; then
    echo "could not seed the source seerr"; fail=1; return 0
  fi
  if ! migrate_apps_source_maintainerr "$(cat "$WORK/source/jellyfin-maintainerr.key")" \
    "$(cat "$WORK/source/jellyfin-user-id")"; then
    echo "could not seed the source maintainerr"; fail=1; return 0
  fi
  if ! migrate_apps_source_syncthing "$src" "$WORK/source/syncthing.id"; then
    echo "could not seed the source syncthing"; fail=1; return 0
  fi
  if ! migrate_apps_source_netronome "$WORK/source/netronome.json"; then
    echo "could not seed the source netronome"; fail=1; return 0
  fi
  if ! migrate_apps_source_flood "$WORK/source/flood.destination"; then
    echo "could not seed the source flood"; fail=1; return 0
  fi
  if ! migrate_apps_source_transmission "$src"; then
    echo "could not seed the source transmission"; fail=1; return 0
  fi
  if ! migrate_apps_source_deluge "$src"; then
    echo "could not seed the source deluge"; fail=1; return 0
  fi
  if ! migrate_apps_source_rtorrent "$src"; then
    echo "could not seed the source rtorrent"; fail=1; return 0
  fi
  if ! migrate_apps_source_nzbget "$src"; then
    echo "could not seed the source nzbget"; fail=1; return 0
  fi
  if ! migrate_apps_source_calibreweb "$WORK/source/calibre-web.uuid"; then
    echo "could not seed the source calibre-web"; fail=1; return 0
  fi
  if ! migrate_apps_source_navidrome "$src"; then
    echo "could not seed the source navidrome"; fail=1; return 0
  fi
  [ "$fail" = 0 ] || return 0
  # The apps write their databases as they run, and the snapshot copies them live.
  sleep 10

  # ---- stopping the source, the way an operator cuts over ------------------
  log "stopping the source, and taking the plan and the final snapshot"
  $K -n "$MIGRATE_LEGACY_NS" scale deployment --all --replicas=0 >/dev/null
  for app in qbittorrent sonarr radarr lidarr prowlarr jackett nzbhydra2 bazarr sabnzbd nzbget jellyfin emby filebrowser seerr maintainerr flood syncthing netronome calibre-web navidrome transmission deluge rtorrent; do
    $K -n "$MIGRATE_LEGACY_NS" wait --for=delete pod -l "app=${app}" --timeout=180s >/dev/null 2>&1 || true
  done
  # Deluge writes each torrent's resume data when the daemon stops, and the migration
  # moves the save path in it: a source that never wrote one has no destination to move.
  for _ in $(seq 1 60); do
    [ -s "$src/var/data/deluge/state/torrents.fastresume" ] && break
    sleep 1
  done
  [ -s "$src/var/data/deluge/state/torrents.fastresume" ] ||
    { echo "the source Deluge wrote no state/torrents.fastresume, so the migration has no stored save path to rewrite"; fail=1; }
  [ "$fail" = 0 ] || return 0
  snapshot="$WORK/final.tar.gz"
  log "box migrate cutover --replace-cluster: the final snapshot, the reset recipe, the next command"
  # --no-prior-discover: this scenario reads a source it built a minute ago, and the
  # diff against an earlier read is migrate-keep's subject.
  if ! box_migrate migrate cutover --replace-cluster --yes --no-prior-discover --out "$snapshot" \
    --kubeconfig "$WORK/kubeconfig" --namespace "$MIGRATE_LEGACY_NS" --root / \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --values "$WORK/values.yaml" --grant "$WORK/grant.yaml" \
    --record "$WORK/cluster.yaml" >"$WORK/cutover.txt" 2>&1; then
    cat "$WORK/cutover.txt"; fail=1; return 0
  fi
  cat "$WORK/cutover.txt"
  [ -f "$snapshot" ] || { echo "cutover took no final snapshot at ${snapshot}"; fail=1; return 0; }
  tar -xzOf "$snapshot" plan.yaml >"$WORK/plan.yaml" 2>/dev/null ||
    { echo "the snapshot holds no plan.yaml"; fail=1; return 0; }
  tar -xzOf "$snapshot" report.txt >"$WORK/report.txt" 2>/dev/null ||
    { echo "the snapshot holds no report.txt"; fail=1; return 0; }
  report="$WORK/report.txt"
  rows_of "$report" >"$WORK/report-rows.txt"
  for app in qbittorrent sonarr radarr lidarr prowlarr jackett nzbhydra2 bazarr sabnzbd nzbget jellyfin emby filebrowser seerr maintainerr flood syncthing netronome calibre-web navidrome transmission deluge rtorrent; do
    grep -qE "^  ${app} +from ${app} .*config " "$WORK/report-rows.txt" ||
      { echo "the report does not name ${app}, and the source runs it:";
        grep -E "^  ${app} " "$WORK/report-rows.txt" || true; fail=1; }
    tar -tzf "$snapshot" "config/${app}/" >/dev/null 2>&1 ||
      { echo "the snapshot carries no config tree for ${app}"; fail=1; }
  done
  grep -qE '^  renames +Downloads → downloads · library → media$' "$WORK/report-rows.txt" ||
    { echo "the report does not name the two directories the run renames:";
      sed -n '/^data$/,/^$/p' "$report"; fail=1; }
  # A media server's snapshot is its state: an install with no database has
  # nothing to rewrite, so a snapshot missing it is refused here.
  tar -tzf "$snapshot" >"$WORK/snapshot-entries.txt" 2>/dev/null ||
    { echo "the snapshot's entries cannot be listed"; fail=1; return 0; }
  grep -qxF "config/jellyfin/data/jellyfin.db" "$WORK/snapshot-entries.txt" ||
    { echo "the snapshot carries no jellyfin database:";
      grep jellyfin "$WORK/snapshot-entries.txt" | head -20; fail=1; }
  grep -qxF "config/emby/data/library.db" "$WORK/snapshot-entries.txt" ||
    { echo "the snapshot carries no emby database:";
      grep emby "$WORK/snapshot-entries.txt" | head -20; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- a fresh cluster, with box's roots bound in --------------------------
  log "deleting the source cluster (the host directories stay) and creating a fresh one"
  $KIND delete cluster --name "$CLUSTER" >/dev/null
  $KIND create cluster --name "$CLUSTER" --config "$KIND_CONFIG" --wait 120s
  $KIND load docker-image --name "$CLUSTER" "$IMAGE" >/dev/null
  $KIND get kubeconfig --name "$CLUSTER" >"$WORK/kubeconfig"
  # The login's state directory is on this node's filesystem, new a minute ago.
  docker exec -i "${CLUSTER}-control-plane" bash -c '
    mkdir -p /var/lib/s5n/authelia
    cat >/var/lib/s5n/authelia/users_database.yml
    chown -R 65532:65532 /var/lib/s5n/authelia
    chmod 700 /var/lib/s5n/authelia
    chmod 600 /var/lib/s5n/authelia/users_database.yml
  ' <"$WORK/users_database.yml"
  # What `box configure` creates: the config root, owned by the seedbox's user. It
  # creates no app directory -- migrate moves those in.
  node_root "$CLUSTER" "chown '$puid:$pgid' '$CONFIG_PATH'" || {
    echo "could not give the config root to ${puid}:${pgid}"; fail=1; return 0; }
  for d in "$DATA_PATH/downloads" "$DATA_PATH/media"; do
    if [ -e "$d" ]; then
      echo "${d} exists before the install: the source is not in the layout migrate expects"; fail=1
    fi
  done
  [ "$fail" = 0 ] || return 0

  # ---- the installer: one command on a host with no box -------------------
  log "box migrate apply: the installer on a host with no box, then the adoption"
  MIGRATE_UNITS="$WORK/migrate-units"
  apply_migrate() { # apply_migrate <transcript> [extra flags...]
    local transcript=$1
    shift
    box_root "$CLUSTER" migrate apply "$snapshot" --yes --host-guard-plan-only \
      --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
      --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
      --kubeconfig "$WORK/kubeconfig" --record "$WORK/cluster.yaml" \
      --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
      --config-path "$CONFIG_PATH" --box-namespace "$NS" --paths-in-node --unit-dir "$MIGRATE_UNITS" \
      "$@" >"$transcript" 2>&1
  }
  if ! apply_migrate "$WORK/apply-migrate.txt"; then
    cat "$WORK/apply-migrate.txt"
    $K -n "$NS" get pods >&2 || true
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.summary\.txt}' >&2 2>/dev/null || true
    fail=1; return 0
  fi
  cat "$WORK/apply-migrate.txt"
  # The run's own page, beside the snapshot: every row in full, 0600 like its
  # neighbours, and no secret in it.
  apply_report="${snapshot%.tar.gz}-apply-report.txt"
  [ -f "$apply_report" ] || { echo "migrate apply wrote no report beside the snapshot"; fail=1; }
  config_read "$CLUSTER" "$apply_report" >"$WORK/apply-page.txt" 2>/dev/null ||
    { echo "could not read the run's report"; fail=1; }
  rows_of "$WORK/apply-page.txt" >"$WORK/apply-report-rows.txt" 2>/dev/null || true
  rows_of "$WORK/apply-migrate.txt" >"$WORK/apply-migrate-rows.txt" 2>/dev/null || true
  for app in sonarr radarr lidarr prowlarr sabnzbd; do
    grep -qE "^  ${app} +.*keeps its API key$" "$WORK/apply-report-rows.txt" ||
      { echo "the plan did not say it keeps ${app}'s API key";
        grep -E "^  ${app} " "$WORK/apply-report-rows.txt" | head -3; fail=1; }
  done
  for app in sonarr radarr lidarr; do
    grep -qE "^  ${app} +.*keeps download client \"qBT\"" "$WORK/apply-report-rows.txt" ||
      { echo "the plan did not say it adopts ${app}'s download client by id";
        grep -E "^  ${app} " "$WORK/apply-report-rows.txt" | head -3; fail=1; }
  done
  for app in Sonarr Radarr Lidarr; do
    grep -qE "^  prowlarr +.*keeps Prowlarr application \"${app}\"" "$WORK/apply-report-rows.txt" ||
      { echo "the plan did not say it adopts Prowlarr's ${app} application";
        grep -E "^  prowlarr " "$WORK/apply-report-rows.txt" | head -3; fail=1; }
  done
  # The thing Maintainerr's rewriter will not migrate: the media server it was set
  # up against, named once on the page rather than pointed somewhere else.
  grep -qE "^  maintainerr +.*store media servers box does not migrate; they are left as stored$" \
    "$WORK/apply-report-rows.txt" ||
    { echo "the plan does not name Maintainerr's media server as one box does not migrate:";
      sed -n '/^notes$/,/^$/p' "$WORK/apply-page.txt" | head -6; fail=1; }
  has_receipt "$WORK/apply-migrate.txt" ||
    { echo "the apply the migration handed over to did not report a healthy receipt"; fail=1; }
  # Every path the migration left in the config root belongs to the seedbox's user.
  migrate_assert_ownership "$CLUSTER" "$CONFIG_PATH" "$puid" "$pgid" || { fail=1; return 0; }
  migrate_assert_ready "$CTX" qbittorrent sonarr radarr lidarr prowlarr jackett nzbhydra2 bazarr sabnzbd nzbget jellyfin emby filebrowser seerr maintainerr flood syncthing netronome calibre-web navidrome transmission deluge rtorrent ||
    { fail=1; return 0; }
  box_files_back "$CLUSTER" "$CONFIG_PATH"
  # The timer, which a real migrated box needs: bootstrap's own bytes.
  for unit in box-update.service box-update.timer; do
    [ -f "$MIGRATE_UNITS/$unit" ] ||
      { echo "migrate apply wrote no ${unit}: the box it installed would never update itself"; fail=1; }
  done
  # The install picked the port, and qBittorrent's own preferences must report it.
  assert_torrent_port "the migrate-apps install"
  [ "$fail" = 0 ] || return 0

  # ---- each app, on the chart's own image, answers what its rewriter promised
  log "the migrated apps, on the chart's images"
  for instance in qbittorrent sonarr radarr lidarr prowlarr jackett nzbhydra2 bazarr sabnzbd nzbget jellyfin emby filebrowser seerr maintainerr flood syncthing netronome calibre-web navidrome transmission deluge rtorrent; do
    # One instance per app here, and an app's own name may hold a hyphen.
    app=$instance
    expected=$(chart_image "$app") || { echo "could not read the chart's ${app} pin"; fail=1; return 0; }
    wait_image_ready "${instance}-0" "$expected" ||
      { echo "${instance}-0 is not ready on the chart's ${expected} (it runs $(pod_image "${instance}-0" || true))"; fail=1; }
  done
  [ "$fail" = 0 ] || return 0

  # The keys the source had, for the five apps whose key is the chart's from the
  # Secret.
  log "keys: the Arrs and SABnzbd answer the key they had before the migration"
  for app in sonarr radarr lidarr prowlarr sabnzbd; do
    key=$(cat "$WORK/source/${app}.key")
    secret=$($K -n "$NS" get secret s5n-keys -o jsonpath="{.data.${app}-apikey}" 2>/dev/null | base64 -d || true)
    [ "$secret" = "$key" ] ||
      { echo "the release Secret's ${app}-apikey is not the key the source had"; fail=1; }
  done
  # Bazarr's key is the chart's own (its init container seals it), so the proof is
  # that the app answers it under the chart's prefix.
  bazarr_secret=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.bazarr-apikey}' 2>/dev/null | base64 -d || true)
  [ -n "$bazarr_secret" ] ||
    { echo "the release Secret holds no bazarr-apikey"; fail=1; }
  if [ -n "$bazarr_secret" ]; then
    printf '%s\n' "$bazarr_secret" >"$WORK/source/bazarr.secret"
  fi
  [ "$fail" = 0 ] || return 0

  log "sonarr and radarr: root folders, the adopted download client, the category"
  for instance in sonarr radarr; do
    arr_facts "$instance" || { fail=1; return 0; }
    migrate_apps_check_arr "$instance" "$(release_port "$instance")" "$ARR_CATEGORY" "$ARR_DOWNLOAD" \
      "$(cat "$WORK/source/${instance}.client-id")" "$WORK/source/${instance}.key" || fail=1
  done
  migrate_apps_check_lidarr "$WORK/source/lidarr.key" "$WORK/source/lidarr.client-id" || fail=1
  migrate_apps_check_prowlarr "$WORK/source/prowlarr.key" || fail=1
  migrate_apps_check_bazarr "$WORK/source/bazarr.secret" || fail=1
  migrate_apps_check_sabnzbd "$WORK/source/sabnzbd.key" || fail=1
  migrate_apps_check_jackett "$WORK/source/jackett.key" || fail=1
  migrate_apps_check_nzbhydra2 "$WORK/source/nzbhydra2.key" || fail=1
  migrate_apps_check_jellyfin "$MIGRATE_APPS_JF_USER" "$MIGRATE_APPS_JF_PASSWORD" || fail=1
  migrate_apps_check_emby "$MIGRATE_APPS_EMBY_USER" "$MIGRATE_APPS_EMBY_PASSWORD" || fail=1
  migrate_apps_check_filebrowser || fail=1
  migrate_apps_check_seerr || fail=1
  migrate_apps_check_maintainerr || fail=1
  migrate_apps_check_syncthing "$WORK/source/syncthing.id" \
    "$src/var/data/syncthing/config/cert.pem" || fail=1
  migrate_apps_check_netronome "$WORK/source/netronome.json" || fail=1
  migrate_apps_check_calibreweb "$(cat "$WORK/source/calibre-web.uuid")" || fail=1
  migrate_apps_check_nzbget || fail=1
  migrate_apps_check_transmission || fail=1
  migrate_apps_check_deluge || fail=1
  migrate_apps_check_rtorrent || fail=1
  migrate_apps_check_flood "$WORK/source/flood.destination" || fail=1
  migrate_apps_check_navidrome || fail=1
  [ "$fail" = 0 ] || return 0

  # The two apps whose first conversation is the Job's. A migrated Seerr is the
  # person's, so it is left alone; a migrated Jellyfin keeps its own accounts, so the
  # Job holds no password for it and says so once instead of inventing one -- the
  # libraries the rewriter moved are the ones the server serves, which the check
  # above read back with the account the source had.
  seerr_setup=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='seerr/setup'][0]" 2>/dev/null || true)
  case "$seerr_setup" in
    "already initialized"*) ;;
    *) echo "the receipt's seerr/setup says ${seerr_setup:-nothing}, want the migrated Seerr left as it is"; fail=1 ;;
  esac
  jellyfin_login=$(status_field "[s['result'] for s in d['steps'] if s['name']=='jellyfin/login'][0]" 2>/dev/null || true)
  jellyfin_login_detail=$(status_field "[s['detail'] for s in d['steps'] if s['name']=='jellyfin/login'][0]" 2>/dev/null || true)
  echo "  receipt: jellyfin/login ${jellyfin_login:-missing}"
  [ "$jellyfin_login" = pending ] ||
    { echo "the receipt's jellyfin/login is ${jellyfin_login:-missing}, want pending: this server's accounts are its own, and box holds no password for one"; fail=1; }
  case "$jellyfin_login_detail" in
    *"jellyfin-box-password"*) ;;
    *) echo "the receipt's jellyfin/login does not name the way forward: ${jellyfin_login_detail:-nothing}"; fail=1 ;;
  esac
  [ "$(status_field 'd["status"]')" = ok ] ||
    { echo "the wiring receipt is not ok: $(status_field 'd.get("error")')"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- jfa-go: the admin login Jellyfin's migration never gave box ---------
  # jfa-go keeps no accounts of its own: its admin page signs in to Jellyfin's, and a
  # migrated server keeps the accounts it had. box does not start an app whose sign-in
  # no run has proved -- it would fail its start and Helm would wait out the release --
  # so it holds jfa-go off, prints the Job's own steps, and the wiring Job runs anyway.
  # Giving the account those steps name the Secret's password is what the run after it
  # proves; the apply after that switches the app on.
  log "jfa-go: held off while Jellyfin's login is pending, then switched on once one works"
  python3 - "$WORK/values.yaml" <<'PYVALUES' || { echo "could not turn jfa-go on in the values"; fail=1; return 0; }
import re, sys
path = sys.argv[1]
text = open(path).read()
updated, count = re.subn(r"(?m)^(  jfa-go:\n    enabled: )false$", r"\1true", text)
if count != 1:
    sys.exit("the values do not say apps.jfa-go.enabled: false (%d matches)" % count)
open(path, "w").write(updated)
PYVALUES
  apply_jfa() { # apply_jfa <transcript>
    box_root "$CLUSTER" apply --yes --paths-in-node \
      --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
      --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
      --kubeconfig "$WORK/kubeconfig" --record "$WORK/cluster.yaml" >"$1" 2>&1
  }
  if apply_jfa "$WORK/apply-jfa-waiting.txt"; then
    cat "$WORK/apply-jfa-waiting.txt"
  else
    cat "$WORK/apply-jfa-waiting.txt"; fail=1; return 0
  fi
  box_files_back "$CLUSTER" "$CONFIG_PATH"
  for want in "! jfa-go" "waiting" "jellyfin/login is pending" "jellyfin-box-password"; do
    grep -qF "$want" "$WORK/apply-jfa-waiting.txt" ||
      { echo "the plan does not say jfa-go waits for Jellyfin's login (${want}):";
        grep -v '^$' "$WORK/apply-jfa-waiting.txt" | head -10; fail=1; }
  done
  if grep -qF "apps.jfa-go.enabled: true" "$WORK/apply-jfa-waiting.txt"; then
    echo "the plan showed jfa-go as switched on and did not switch it on"
    fail=1
  fi
  if $K -n "$NS" get statefulset jfa-go >/dev/null 2>&1; then
    echo "jfa-go was started although no run had proved Jellyfin's login"
    fail=1
  fi
  [ "$fail" = 0 ] || return 0
  # The receipt's pending row and the values' switched-on app are what status reads: one
  # row says the app waits, with the steps that fix it.
  status_waiting=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || true
  grep -qF "jellyfin/login is pending" <<<"$status_waiting" ||
    { echo "box status does not say jfa-go waits for Jellyfin's login:";
      grep -v '^$' <<<"$status_waiting" | head -12; fail=1; }
  grep -qF "jellyfin-box-password" <<<"$status_waiting" ||
    { echo "box status does not carry the steps that fix it:";
      grep -v '^$' <<<"$status_waiting" | head -12; fail=1; }
  [ "$fail" = 0 ] || return 0

  # The steps, followed the way a person follows them: sign in as an administrator of
  # the migrated server and give the account jfa-go uses the Secret's password.
  jfa_password=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-box-password}' 2>/dev/null | base64 -d || true)
  [ -n "$jfa_password" ] ||
    { echo "the release Secret holds no jellyfin-box-password to give Jellyfin's account"; fail=1; return 0; }
  migrate_forward "$NS" svc/jellyfin 8096 || { fail=1; return 0; }
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$MIGRATE_APPS_JF_USER" "$MIGRATE_APPS_JF_PASSWORD" "$jfa_password" <<'PYLOGIN'
import json, sys, urllib.error, urllib.request

base, source_user, password, box_password = sys.argv[1:5]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit("jellyfin refused %s (%d): %r" % (path, err.code, err.read()[:200]))
    return json.loads(raw) if raw.strip() else None

token = call("/Users/AuthenticateByName", {"Username": source_user, "Pw": password}, method="POST")["AccessToken"]
users = {u.get("Name"): u.get("Id") for u in call("/Users", token=token)}
box_user = "s5n"
if box_user in users:
    # An administrator sets another account's password without the old one.
    call("/Users/%s/Password" % users[box_user], {"CurrentPw": "", "NewPw": box_password, "ResetPassword": False},
         token=token, method="POST")
else:
    made = call("/Users/New", {"Name": box_user, "Password": box_password}, token=token, method="POST")
    users[box_user] = made["Id"]
    print(f"  jellyfin: made the account {box_user!r} with the release Secret's password")
# The wiring Job mints an API key with this account, and Jellyfin answers only an
# administrator that request: the account a person makes in the UI is one too.
policy = call("/Users/%s" % users[box_user], token=token)["Policy"]
policy["IsAdministrator"] = True
call("/Users/%s/Policy" % users[box_user], policy, token=token, method="POST")
print(f"  jellyfin: {box_user!r} is an administrator")
PYLOGIN
  jfa_rc=$?
  migrate_forward_stop
  [ "$jfa_rc" = 0 ] || { echo "could not give Jellyfin's box account the Secret's password"; fail=1; return 0; }

  # The run after the steps: this run's wiring signs in, so it is the one that says the
  # next apply switches jfa-go on.
  log "jfa-go: the run after the login works proves the sign-in"
  if apply_jfa "$WORK/apply-jfa-proved.txt"; then
    cat "$WORK/apply-jfa-proved.txt"
  else
    cat "$WORK/apply-jfa-proved.txt"; fail=1; return 0
  fi
  box_files_back "$CLUSTER" "$CONFIG_PATH"
  jfa_login_after=$(status_field "[s['result'] for s in d['steps'] if s['name']=='jellyfin/login'][0]" 2>/dev/null || true)
  [ "$jfa_login_after" = ok ] ||
    { echo "the receipt's jellyfin/login is ${jfa_login_after:-missing} after the password was given, want ok"; fail=1; }
  grep -qF "ready to switch on: jellyfin/login is ok" "$WORK/apply-jfa-proved.txt" ||
    { echo "the run that proved the sign-in did not say the next apply switches jfa-go on:";
      grep -v '^$' "$WORK/apply-jfa-proved.txt" | head -10; fail=1; }
  [ "$fail" = 0 ] || return 0

  log "jfa-go: the apply after the proof switches it on"
  # The settings directory box makes on a real host for an app the migration did not
  # carry; --paths-in-node skips that, so the run's owner makes it here.
  node_root "$CLUSTER" "mkdir -p '$CONFIG_PATH/jfa-go' && chown '${puid}:${pgid}' '$CONFIG_PATH/jfa-go'" ||
    { echo "could not make jfa-go's settings directory"; fail=1; return 0; }
  if apply_jfa "$WORK/apply-jfa-enabled.txt"; then
    cat "$WORK/apply-jfa-enabled.txt"
  else
    cat "$WORK/apply-jfa-enabled.txt"; fail=1; return 0
  fi
  box_files_back "$CLUSTER" "$CONFIG_PATH"
  wait_image_ready jfa-go-0 "$(chart_image jfa-go)" ||
    { echo "jfa-go-0 is not ready on its chart image after the login worked"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- paths on disk: the renames, and the hardlinks that survived them ----
  log "paths: the two renames on disk, and one inode per Arr's pair"
  for pair in "Downloads downloads" "library media"; do
    read -r from to <<<"$pair"
    [ -d "$DATA_PATH/${to}" ] ||
      { echo "the data root has no ${to} directory: the rename of ${from} did not happen"; fail=1; }
    if [ -e "$DATA_PATH/${from}" ]; then
      echo "${DATA_PATH}/${from} is still there: the rename left the source's directory behind"; fail=1
    fi
  done
  for instance in sonarr radarr lidarr; do
    arr_facts "$instance" || { fail=1; return 0; }
    links=$(stat -c '%h' "$DATA_PATH/downloads/${ARR_DOWNLOAD}/${instance}.mkv" 2>/dev/null | head -1) || true
    [ "${links:-0}" -eq 2 ] ||
      { echo "${DATA_PATH}/downloads/${ARR_DOWNLOAD}/${instance}.mkv: link count is ${links:-none}, want 2 -- the download and the import it was hardlinked to are not one file any more"; fail=1; }
    [ -f "$DATA_PATH/media/${ARR_CATEGORY}/${instance}.mkv" ] ||
      { echo "${DATA_PATH}/media/${ARR_CATEGORY}/${instance}.mkv is not there: the library directory ${ARR_FOLDER#/library/} was not renamed onto the instance's category"; fail=1; }
  done
  for app in qbittorrent sonarr radarr lidarr prowlarr jackett nzbhydra2 bazarr sabnzbd nzbget jellyfin emby filebrowser seerr maintainerr flood syncthing netronome navidrome transmission deluge rtorrent; do
    [ -f "$CONFIG_PATH/${app}/.s5n-e2e-source" ] ||
      { echo "${CONFIG_PATH}/${app}/ holds no marker: migrate did not copy the whole config directory"; fail=1; }
  done
  # Syncthing's folders lived in its home, not in its config directory: the run
  # renamed each into the data root, and the source's own directory is gone. A
  # copy into the config claim is the failure this proves against.
  for pair in "home-tilde tilde.txt" "home-abs abs.txt"; do
    read -r folder file <<<"$pair"
    [ -f "$DATA_PATH/sync/${folder}/${file}" ] ||
      { echo "${DATA_PATH}/sync/${folder}/${file} is not there: the folder in the source's home was not renamed into the data root"; fail=1; }
    if [ -e "$src/var/data/syncthing/${folder}" ]; then
      echo "${src}/var/data/syncthing/${folder} is still there: the rename left the source's directory behind"; fail=1
    fi
    if [ -e "$CONFIG_PATH/syncthing/${folder}" ]; then
      echo "${CONFIG_PATH}/syncthing/${folder} exists: the config the snapshot carries took the home's folders with it"; fail=1
    fi
  done
  owner=$(stat -c '%u:%g' "$DATA_PATH/sync/home-tilde" 2>/dev/null) || true
  [ "$owner" = "${puid}:${pgid}" ] ||
    { echo "${DATA_PATH}/sync/home-tilde is owned by ${owner:-nobody}, want the source's ${puid}:${pgid}"; fail=1; }
  echo "  syncthing: folders renamed out of the home, still owned by their source user ${owner:-none}"
  for folder in home-tilde home-abs; do
    grep -qF "path=\"/data/sync/${folder}\"" "$CONFIG_PATH/syncthing/config.xml" ||
      { echo "${CONFIG_PATH}/syncthing/config.xml does not move ${folder} to /data/sync/${folder}"; fail=1; }
  done
  if grep -qF 'path="~' "$CONFIG_PATH/syncthing/config.xml"; then
    echo "${CONFIG_PATH}/syncthing/config.xml still stores a ~ path: the box's own home is not the source's"
    grep -o 'path="~[^"]*"' "$CONFIG_PATH/syncthing/config.xml" | head -5 | sed 's/^/    /'
    fail=1
  fi
  grep -qF "~/home-tilde → /data/sync/home-tilde" "$WORK/apply-report-rows.txt" ||
    { echo "the run's page does not name the folder it renamed out of the source's home";
      grep -E '^  folders ' "$WORK/apply-report-rows.txt" | head -3; fail=1; }
  # The run records each rename, so a second apply finds the folders done instead
  # of refusing a source directory it has already moved.
  state=$(node_root "$CLUSTER" "cat $CONFIG_PATH/.box/migrate/*/state.json" 2>/dev/null) || true
  for key in '"sync/home-abs"' '"sync/home-tilde"'; do
    case "$state" in
      *"$key"*) ;;
      *) echo "the state record does not hold the rename ${key}:"; printf '%s\n' "$state" | head -20; fail=1 ;;
    esac
  done
  sync_before=$(node_root "$CLUSTER" "stat -c '%i %Y' '$DATA_PATH/sync' '$DATA_PATH/sync/home-tilde' '$DATA_PATH/sync/home-abs'") || true
  migrate_check_script "$CONFIG_PATH/qbittorrent" || fail=1

  # ---- the login: each Arr's API through the Gateway, its UI through the portal
  log "the login: each migrated Arr's API is bypassed through the Gateway, and its UI is not"
  for instance in sonarr radarr; do
    migrate_check_login_bypass "$instance" "$WORK/source/${instance}.key" || fail=1
  done
  migrate_check_login_bypass lidarr "$WORK/source/lidarr.key" v1 || fail=1
  migrate_check_login_bypass prowlarr "$WORK/source/prowlarr.key" v1 || fail=1
  [ "$fail" = 0 ] || return 0

  # ---- a second apply of the finished plan does nothing -------------------
  log "a second box migrate apply of the finished plan: one apply, nothing else"
  revision=$(helm_revision "$NS") || true
  if ! apply_migrate "$WORK/apply-migrate-again.txt"; then
    cat "$WORK/apply-migrate-again.txt"; fail=1; return 0
  fi
  box_files_back "$CLUSTER" "$CONFIG_PATH"
  grep -qF "s5n in ${NS}: the plan is already applied" "$WORK/apply-migrate-again.txt" ||
    { echo "a second run did not say the plan was already applied:"; grep -v '^$' "$WORK/apply-migrate-again.txt" | head -8; fail=1; }
  grep -qF "nothing to change" "$WORK/apply-migrate-again.txt" ||
    { echo "a second run wrote the release again: the apps it moved already render what it applied"; fail=1; }
  after=$(helm_revision "$NS") || true
  [ "$after" = "$revision" ] ||
    { echo "a second run of the same plan added Helm revision ${after} (was ${revision})"; fail=1; }
  echo "  the release stayed at revision ${after}"
  sync_after=$(node_root "$CLUSTER" "stat -c '%i %Y' '$DATA_PATH/sync' '$DATA_PATH/sync/home-tilde' '$DATA_PATH/sync/home-abs'") || true
  [ "$sync_before" = "$sync_after" ] ||
    { echo "a second apply touched the folders the first one renamed out of the source's home"; fail=1; }
  # Nothing of the snapshot was made in the system's temporary directory.
  left=$(find "$BOX_TMP" -mindepth 1 -print 2>/dev/null | head -5) || true
  if [ -n "$left" ]; then
    echo "box left these in \$TMPDIR, and a migrate run keeps nothing there:"
    printf '%s\n' "$left" | sed 's/^/    /'
    fail=1
  else
    echo "  \$TMPDIR (${BOX_TMP}) held nothing of the snapshot"
  fi
}

# ---- scenario: migrate-home ------------------------------------------------
# A Syncthing whose folders live in its home, with that home on another filesystem
# from the data root. A folder moves only by a rename, so apply refuses before it
# moves anything and prints the mkdir and mv that do it; the run after the operator
# follows them finishes and the box serves the folder. The home is a directory on
# this host's tmpfs, mounted into box's container at the same path, so the scenario
# needs no mount of root's. The source runs at 0 replicas and its configs are
# written by hand: what a stopped source leaves is all discovery reads.
migrate_home_box() {
  local src="$WORK/hostfs/legacy" puid pgid folder file command snapshot revision state
  local sync_home before after
  puid=$(id -u)
  pgid=$(id -g)
  DATA_PATH="$src/var/data"
  CONFIG_PATH="$WORK/hostfs/config"
  # /dev/shm is a tmpfs on the host and on every Linux runner, and a filesystem the
  # data root is not.
  MIGRATE_HOME_TMP=$(mktemp -d /dev/shm/s5n-e2e-home-XXXXXX)
  sync_home="$MIGRATE_HOME_TMP/syncthing"
  BOX_ROOT_EXTRA_MOUNT=$MIGRATE_HOME_TMP

  BOX_TMP="$WORK/box-tmp"
  rm -rf "$BOX_TMP"
  mkdir -p "$BOX_TMP"
  chmod 700 "$BOX_TMP"
  BOX_ROOT_TMPFS=64m
  mkdir -p "$WORK/boxroot"
  cp "$WORK/box" "$WORK/boxroot/box" || { echo "could not stage box for the root runs"; fail=1; return 0; }
  printf 'FROM scratch\nCOPY box /box\n' >"$WORK/boxroot/Dockerfile"
  docker build -q -t "$BOX_ROOT_IMAGE" "$WORK/boxroot" >/dev/null || {
    echo "could not build the image box runs in as root"; fail=1; return 0; }

  log "the source install's host tree: the configs on the data root, the Syncthing home on a tmpfs"
  docker exec "${CLUSTER}-control-plane" bash -c "
    rm -rf '$CONFIG_PATH' '$WORK/hostfs/data'
    mkdir -p '$CONFIG_PATH'
    chown -R '${puid}:${pgid}' '$WORK/hostfs'"
  mkdir -p "$src/var/data/qbittorrent/qBittorrent" "$src/var/data/Downloads" \
    "$src/var/data/library/Synced" "$sync_home/config" "$sync_home/Ace" "$sync_home/Switch Games"
  cat >"$src/var/data/qbittorrent/qBittorrent/qBittorrent.conf" <<'EOF'
[BitTorrent]
Session\DefaultSavePath=/downloads

[WebUI]
Port=8080
EOF
  # A folder in the home, stored the way the image writes one, and a second whose
  # name holds a space: the refusal's mv has to quote it.
  cat >"$sync_home/config/config.xml" <<'EOF'
<?xml version="1.0" encoding="utf-8"?>
<configuration version="52">
    <gui enabled="true" tls="false">
        <address>0.0.0.0:8384</address>
        <apikey>0123456789abcdef0123456789abcdef</apikey>
    </gui>
    <folder id="ace" label="Ace" path="~/Ace" type="sendreceive"></folder>
    <folder id="switch" label="Switch Games" path="/var/syncthing/Switch Games" type="sendreceive"></folder>
</configuration>
EOF
  printf 'the device certificate\n' >"$sync_home/config/cert.pem"
  printf 'the device key\n' >"$sync_home/config/key.pem"
  printf 'a folder kept in the source home\n' >"$sync_home/Ace/ace.txt"
  printf 'a folder whose name holds a space\n' >"$sync_home/Switch Games/switch.txt"
  printf 'the source library\n' >"$src/var/data/library/Synced/synced.txt"
  chown -R "${puid}:${pgid}" "$MIGRATE_HOME_TMP"

  # The source install: the objects discovery reads, at 0 replicas, so no image of
  # the source's is pulled. qBittorrent's mount beside the downloads names the
  # library, and the Syncthing home is the tmpfs.
  cat >"$WORK/source-manifests.yaml" <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: ${MIGRATE_LEGACY_NS}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: qbittorrent
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 0
  selector:
    matchLabels:
      app: qbittorrent
  template:
    metadata:
      labels:
        app: qbittorrent
    spec:
      securityContext:
        runAsUser: ${puid}
        runAsGroup: ${pgid}
        fsGroup: ${pgid}
      containers:
        - name: qbittorrent
          image: $(chart_image qbittorrent)
          ports:
            - name: http
              containerPort: 8080
          volumeMounts:
            - name: config
              mountPath: /config
            - name: downloads
              mountPath: /downloads
            - name: library
              mountPath: /library
      volumes:
        - name: config
          hostPath:
            path: ${src}/var/data/qbittorrent
            type: Directory
        - name: downloads
          hostPath:
            path: ${src}/var/data/Downloads
            type: Directory
        - name: library
          hostPath:
            path: ${src}/var/data/library
            type: Directory
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: syncthing
  namespace: ${MIGRATE_LEGACY_NS}
spec:
  replicas: 0
  selector:
    matchLabels:
      app: syncthing
  template:
    metadata:
      labels:
        app: syncthing
    spec:
      securityContext:
        runAsUser: ${puid}
        runAsGroup: ${pgid}
        fsGroup: ${pgid}
      containers:
        - name: syncthing
          image: $(chart_image syncthing)
          ports:
            - name: http
              containerPort: 8384
          volumeMounts:
            - name: config
              mountPath: /var/syncthing
      volumes:
        - name: config
          hostPath:
            path: ${sync_home}
            type: Directory
EOF
  log "the source install: two workloads at 0 replicas, in namespace ${MIGRATE_LEGACY_NS}"
  if ! $K apply -f "$WORK/source-manifests.yaml" >"$WORK/source-apply.txt" 2>&1; then
    cat "$WORK/source-apply.txt"; fail=1; return 0
  fi

  snapshot="$WORK/final.tar.gz"
  log "box migrate cutover --replace-cluster: the final snapshot with the home on the tmpfs"
  if ! box_migrate migrate cutover --replace-cluster --yes --no-prior-discover --out "$snapshot" \
    --kubeconfig "$WORK/kubeconfig" --namespace "$MIGRATE_LEGACY_NS" --root / \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --values "$WORK/values.yaml" --grant "$WORK/grant.yaml" \
    --record "$WORK/cluster.yaml" >"$WORK/cutover.txt" 2>&1; then
    cat "$WORK/cutover.txt"; fail=1; return 0
  fi
  cat "$WORK/cutover.txt"
  [ -f "$snapshot" ] || { echo "cutover took no final snapshot at ${snapshot}"; fail=1; return 0; }
  tar -xzOf "$snapshot" plan.yaml >"$WORK/plan.yaml" 2>/dev/null ||
    { echo "the snapshot holds no plan.yaml"; fail=1; return 0; }
  grep -qF "homeHost: ${sync_home}" "$WORK/plan.yaml" ||
    { echo "the plan does not name the source's home on the tmpfs"; grep -n "home" "$WORK/plan.yaml" | head -5; fail=1; }
  grep -qF -- "- from: /var/syncthing/Switch Games" "$WORK/plan.yaml" ||
    { echo "the plan has no rule for the folder stored under the home"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- a fresh cluster, with box's roots bound in --------------------------
  log "deleting the source cluster (the host directories stay) and creating a fresh one"
  $KIND delete cluster --name "$CLUSTER" >/dev/null
  $KIND create cluster --name "$CLUSTER" --config "$KIND_CONFIG" --wait 120s
  $KIND load docker-image --name "$CLUSTER" "$IMAGE" >/dev/null
  $KIND get kubeconfig --name "$CLUSTER" >"$WORK/kubeconfig"
  # The login's state directory is on this node's filesystem, new a minute ago.
  docker exec -i "${CLUSTER}-control-plane" bash -c '
    mkdir -p /var/lib/s5n/authelia
    cat >/var/lib/s5n/authelia/users_database.yml
    chown -R 65532:65532 /var/lib/s5n/authelia
    chmod 700 /var/lib/s5n/authelia
    chmod 600 /var/lib/s5n/authelia/users_database.yml
  ' <"$WORK/users_database.yml"
  # What `box configure` creates: the config root, owned by the seedbox's user.
  node_root "$CLUSTER" "chown '$puid:$pgid' '$CONFIG_PATH'" || {
    echo "could not give the config root to ${puid}:${pgid}"; fail=1; return 0; }
  for d in "$DATA_PATH/downloads" "$DATA_PATH/media"; do
    if [ -e "$d" ]; then
      echo "${d} exists before the install: the source is not in the layout migrate expects"; fail=1
    fi
  done
  [ "$fail" = 0 ] || return 0

  MIGRATE_UNITS="$WORK/migrate-units"
  apply_home() { # apply_home <transcript>
    box_root "$CLUSTER" migrate apply "$snapshot" --yes --host-guard-plan-only \
      --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
      --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
      --kubeconfig "$WORK/kubeconfig" --record "$WORK/cluster.yaml" \
      --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
      --config-path "$CONFIG_PATH" --box-namespace "$NS" --paths-in-node --unit-dir "$MIGRATE_UNITS" \
      >"$1" 2>&1
  }

  # ---- the refusal: a folder on another filesystem than the data root -----
  log "box migrate apply with the home on another filesystem: it stops before moving anything"
  if apply_home "$WORK/apply-refused.txt"; then
    cat "$WORK/apply-refused.txt"
    echo "the migration moved a folder across filesystems instead of refusing"
    fail=1; return 0
  fi
  cat "$WORK/apply-refused.txt"
  for want in 'different filesystems' \
              "mkdir -p '${DATA_PATH}/sync'" \
              "mv '${sync_home}/Switch Games' '${DATA_PATH}/sync/Switch Games'"; do
    grep -qF "$want" "$WORK/apply-refused.txt" ||
      { echo "the refusal does not print ${want}:"; grep -n 'mv \|mkdir' "$WORK/apply-refused.txt" | head -5; fail=1; }
  done
  for pair in "Ace|ace.txt" "Switch Games|switch.txt"; do
    IFS='|' read -r folder file <<<"$pair"
    [ -f "${sync_home}/${folder}/${file}" ] ||
      { echo "the refused run moved ${sync_home}/${folder}: its file is not there"; fail=1; }
  done
  if [ -e "${DATA_PATH}/sync" ]; then
    echo "${DATA_PATH}/sync exists after a refused run: it moved something"; fail=1
  fi
  [ "$(helm_revision "$NS")" = 0 ] ||
    { echo "the refused run installed a release: it stopped after the install, not before"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- the operator's move, then the run that finishes --------------------
  log "the operator runs the commands the refusal printed, then the migration again"
  grep -E '^ *\$ (mkdir -p|mv) ' "$WORK/apply-refused.txt" | sed 's/^ *\$ //' >"$WORK/apply-commands.sh"
  cat "$WORK/apply-commands.sh"
  while IFS= read -r command; do eval "$command"; done <"$WORK/apply-commands.sh"
  for folder in Ace "Switch Games"; do
    [ -d "${DATA_PATH}/sync/${folder}" ] ||
      { echo "the printed commands did not put ${folder} at ${DATA_PATH}/sync/${folder}"; fail=1; }
    [ ! -e "${sync_home}/${folder}" ] ||
      { echo "${sync_home}/${folder} is still there: the operator's mv left the source's directory"; fail=1; }
  done
  [ "$fail" = 0 ] || return 0

  if ! apply_home "$WORK/apply-home.txt"; then
    cat "$WORK/apply-home.txt"
    $K -n "$NS" get pods >&2 || true
    fail=1; return 0
  fi
  cat "$WORK/apply-home.txt"
  has_receipt "$WORK/apply-home.txt" ||
    { echo "the run after the operator's mv reported no healthy receipt"; fail=1; }
  migrate_assert_ready "$CTX" qbittorrent syncthing || { fail=1; return 0; }

  log "the box serves the folders the operator moved, and a second apply renames nothing"
  for pair in "Ace|ace.txt" "Switch Games|switch.txt"; do
    IFS='|' read -r folder file <<<"$pair"
    [ -f "${DATA_PATH}/sync/${folder}/${file}" ] ||
      { echo "${DATA_PATH}/sync/${folder}/${file} is not there: the box does not have the folder"; fail=1; }
    grep -qF "path=\"/data/sync/${folder}\"" "$CONFIG_PATH/syncthing/config.xml" ||
      { echo "${CONFIG_PATH}/syncthing/config.xml does not name /data/sync/${folder}"; fail=1; }
  done
  if grep -qF 'path="~' "$CONFIG_PATH/syncthing/config.xml"; then
    echo "${CONFIG_PATH}/syncthing/config.xml still stores a ~ path"; fail=1
  fi
  state=$(node_root "$CLUSTER" "cat $CONFIG_PATH/.box/migrate/*/state.json") || true
  for key in '"sync/Ace"' '"sync/Switch Games"'; do
    case "$state" in
      *"$key"*) ;;
      *) echo "the state record does not hold the rename ${key}:"; printf '%s\n' "$state" | head -20; fail=1 ;;
    esac
  done
  revision=$(helm_revision "$NS") || true
  before=$(node_root "$CLUSTER" "stat -c '%i %Y' '$DATA_PATH/sync' '$DATA_PATH/sync/Ace' '$DATA_PATH/sync/Switch Games'") || true
  if ! apply_home "$WORK/apply-again.txt"; then
    cat "$WORK/apply-again.txt"; fail=1; return 0
  fi
  grep -qF "s5n in ${NS}: the plan is already applied" "$WORK/apply-again.txt" ||
    { echo "a second run did not say the plan was already applied:"; grep -v '^$' "$WORK/apply-again.txt" | head -8; fail=1; }
  grep -qF "nothing to change" "$WORK/apply-again.txt" ||
    { echo "a second run wrote the release again"; fail=1; }
  [ "$(helm_revision "$NS")" = "$revision" ] ||
    { echo "a second run added Helm revision $(helm_revision "$NS")"; fail=1; }
  after=$(node_root "$CLUSTER" "stat -c '%i %Y' '$DATA_PATH/sync' '$DATA_PATH/sync/Ace' '$DATA_PATH/sync/Switch Games'") || true
  [ "$before" = "$after" ] ||
    { echo "a second run touched the folders the first one put in place"; fail=1; }
  echo "  syncthing: folders at ${DATA_PATH}/sync, and a second apply renamed nothing"
}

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
elif [ "$SCENARIO" = migrate-apps ]; then
  migrate_apps_box
elif [ "$SCENARIO" = migrate-home ]; then
  migrate_home_box
else
  foreign_gateway
fi
no_klog
no_dev_notice

if [ "$fail" != 0 ]; then
  log "wiring Job logs"
  $K -n "$NS" logs job/s5n-wiring --tail=80 || true
  log "box bootstrap"
  cat "$WORK/bootstrap1.txt" 2>/dev/null || true
fi

elapsed=$SECONDS
if [ "$fail" = 0 ]; then log "PASS (${SCENARIO})"; else log "FAIL (${SCENARIO})"; fi
echo "wall time (${SCENARIO}): ${elapsed}s"
# The update and migrate scenarios' volume roots are host directories the
# seedbox's user writes into, and migrate's config root is 0600 in places, so
# the tree goes as the node's root, before the node does.
if { [ "$SCENARIO" = update ] || [ "$SCENARIO" = upgrade ] || [ "$SCENARIO" = migrate ] || [ "$SCENARIO" = migrate-apps ]; } && [ "$KEEP" != --keep ]; then
  docker exec "${CLUSTER}-control-plane" rm -rf "$WORK/hostfs" >/dev/null 2>&1 || true
fi
[ "$KEEP" = --keep ] || $KIND delete cluster --name "$CLUSTER"
exit "$fail"
