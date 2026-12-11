#!/usr/bin/env bash
# One dev build of box, the chart and the s5n image, carried to a real machine.
#
# `box bootstrap` and `box migrate apply` are what a user runs, and the e2e runs them on
# kind: no k0s, no disks, no operator. So before a release, a build goes onto a machine
# with a fresh OS and is installed there the way a user installs one, publishing nothing.
#
# Three artifacts share one version, `<next patch>-dev.<short sha>`:
#   box                  built with -X main.version, so the chart's min-box check is real
#   s5n-<dev>.tgz        the chart at that version and appVersion, naming the dev image
#   s5n-image-<dev>.tar  that image, for the test machine's node's containerd
#
# The *next patch*, because min-box is the last release's version (0.5.0) and semver puts
# 0.5.0-dev.x below it: a dev build of the released version would be refused by the chart
# it just built. `<next patch>-dev.<sha>` is above that floor and below the next release; the
# patch counts from the newest published chart too (chart_version).
#
# box pulls charts over OCI only and speaks plain HTTP only to a loopback registry
# (internal/release's plainHTTPFor), so `serve` runs a distribution container on this
# machine's 127.0.0.1 and the test machine reaches it through `ssh -R`. The unpublished
# image is imported into the node by an import loop NEXT.txt starts before the install.
#
# A chart installs only after its digest verifies against the key compiled into box, so a
# dev build carries a throwaway key and `serve` publishes the signature beside the chart
# (docs/box.md, "Testing a build on a real machine").
set -euo pipefail
cd "$(dirname "$0")/.."

usage() {
  cat >&2 <<'USAGE'
usage: hack/dev-box.sh build [--out <dir>] [--dirty]
       hack/dev-box.sh serve <dir> [--port N] [--releases-port N] [--also <chart.tgz>]

build  writes box, the chart and the s5n image, all at one dev version, into
       <dir> (default: dist/dev-box), with VERSION and NEXT.txt: the commands
       to run on the test machine, in order. A tree with uncommitted changes is
       refused unless --dirty, which tags the version `.dirty`. A throwaway
       signing key, which this box and no other trusts, sits in <dir>/signing.
serve  serves <dir>'s chart from a registry container on 127.0.0.1:<port>
       (default: 5001) and its signature from a second container on
       127.0.0.1:<releases-port> (default: 5002). --also publishes and signs
       another chart package, such as the release a machine under test is
       already on. It prints the oci:// reference, the release page, the
       `ssh -R` line and how to stop it. The registry is fresh every run: a tag
       another build pushed is a chart this box cannot verify.
USAGE
  exit 2
}

need() { # need <tool>...
  local tool
  for tool in "$@"; do
    command -v "$tool" >/dev/null || { echo "dev-box: ${tool} is not on PATH" >&2; exit 2; }
  done
}

# The default --out directory, and the two containers serve owns. serve reads the version
# from the VERSION a build writes, so it names the build it was pointed at.
DEFAULT_OUT="dist/dev-box"
CONTAINER="dev-box-registry"
RELEASES_CONTAINER="dev-box-releases"

# chart_version: the newest of the tree's Chart.yaml and every published chart -- one patch
# below the dev build, never its name. An automatic release publishes a patch Chart.yaml never
# records (release.yaml's version rule), so Chart.yaml alone can name a published version.
chart_version() {
  local tree token published
  tree=$(awk '/^version:/ { print $2; exit }' charts/s5n/Chart.yaml | tr -d '"')
  token=$(curl -fsS --max-time 30 "https://ghcr.io/token?scope=repository:swizzin/charts/s5n:pull" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])') || {
    echo "dev-box: cannot list the published charts on ghcr.io" >&2; return 1; }
  published=$(curl -fsS --max-time 30 -H "Authorization: Bearer ${token}" \
    "https://ghcr.io/v2/swizzin/charts/s5n/tags/list") || {
    echo "dev-box: cannot list the published charts on ghcr.io" >&2; return 1; }
  printf '%s' "$published" | python3 -c 'import json, re, sys
tags = [t for t in json.load(sys.stdin)["tags"] if re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", t)]
tree = sys.argv[1]
if re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", tree):
    tags.append(tree)
else:
    print(tree); sys.exit(0)
print(max(tags, key=lambda t: [int(p) for p in t.split(".")]))' "$tree"
}

# ---- build ------------------------------------------------------------------
cmd_build() {
  local out=$DEFAULT_OUT dirty=false
  while [ $# -gt 0 ]; do
    case "$1" in
      --out) out=${2:?--out needs a directory}; shift 2 ;;
      --out=*) out=${1#--out=}; shift
               [ -n "$out" ] || { echo "dev-box: --out needs a directory" >&2; usage; } ;;
      --dirty) dirty=true; shift ;;
      *) echo "dev-box: build takes no argument '$1'" >&2; usage ;;
    esac
  done
  need git go helm docker awk base64 sha256sum curl python3

  local base dev
  base=$(chart_version) || exit 1
  # The version is a release's: the next patch has to be counted from a real one.
  if ! grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' <<<"$base"; then
    echo "dev-box: charts/s5n/Chart.yaml version '${base}' is not <major>.<minor>.<patch>" >&2
    exit 1
  fi
  # The next patch, not this one: see the header.
  dev="${base%.*}.$(( ${base##*.} + 1 ))-dev.$(git rev-parse --short HEAD)"
  if [ -n "$(git status --porcelain)" ]; then
    $dirty || {
      echo "dev-box: the tree has uncommitted changes, and a dev build names the commit it came from:" >&2
      git status --short >&2
      echo "dev-box: commit them, or pass --dirty to build what is here as ${dev}.dirty" >&2
      exit 1
    }
    dev="${dev}.dirty"
  fi

  mkdir -p "$out"
  # Absolute, because the build overlay below is JSON and go reads its paths as written.
  out=$(cd "$out" && pwd)
  case "$out" in
    *[\"\\]*)
      echo "dev-box: --out must not contain a quote or a backslash: it is written into the build's JSON overlay" >&2
      exit 1
      ;;
  esac
  local box="$out/box" tgz="$out/s5n-${dev}.tgz" image="ghcr.io/swizzin/s5n:${dev}" tar="$out/s5n-image-${dev}.tar"

  # The key this build's chart is signed with: kept across builds in one output directory,
  # compiled into this box, and never committed (dist/ is ignored).
  local sign="$out/signing" pub="$out/signing/internal/selfupdate/signing.pub" keyfp
  local sign_overlay="$out/signing/overlay.json"
  mkdir -p "$sign/internal/selfupdate"
  if [ -f "$sign/box-signing.key" ]; then
    echo "== signing key (kept from an earlier build: ${sign}/box-signing.key)"
  else
    echo "== signing key (new: ${sign}/box-signing.key, 0600)"
    go run ./hack/sign keygen "$sign/box-signing.key" >/dev/null
  fi
  go run ./hack/sign public "$sign/box-signing.key" >"$pub"
  go build -o "$sign/sign" ./hack/sign
  printf '{"Replace":{"%s":"%s"}}\n' "$PWD/internal/selfupdate/signing.pub" "$pub" >"$sign_overlay"
  keyfp=$(base64 -d <"$pub" | sha256sum | cut -d' ' -f1)
  echo "   sha256:${keyfp} is the one key the box below trusts"

  echo "== box ${dev}"
  # The release's own flags (release.yaml), so what is tested is the shipped binary. The
  # overlay swaps the committed public key for this build's, without writing the tree.
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -overlay "$sign_overlay" -ldflags "-s -w -X main.version=${dev}" -o "$box" ./cmd/box
  # A box built without -X main.version says "dev" and skips the chart's min-box check.
  # The binary only runs here when the host is the architecture it was built for.
  if [ "$(go env GOOS)/$(go env GOARCH)" = linux/amd64 ]; then
    local built
    built=$("$box" version)
    [ "$built" = "$dev" ] || { echo "dev-box: the box that was built reports '${built}', not '${dev}'" >&2; exit 1; }
  else
    echo "   (not run: this host is $(go env GOOS)/$(go env GOARCH), and the binary is linux/amd64)"
  fi

  echo "== chart ${dev}"
  # A copy, as the release's own packaging step does: nothing may write in charts/.
  build_work=$(mktemp -d "${TMPDIR:-/tmp}/dev-box.XXXXXX")
  trap 'rm -rf "$build_work"' EXIT
  mkdir -p "$build_work/charts"
  cp -a charts/s5n "$build_work/charts/s5n"
  helm package "$build_work/charts/s5n" --destination "$out" --version "$dev" --app-version "$dev" >/dev/null
  [ -f "$tgz" ] || { echo "dev-box: helm package did not produce $(basename "$tgz")" >&2; exit 1; }
  # The archive's version and appVersion are read back: they are what the min-box check
  # compares and what the image is tagged.
  local field want
  for field in version appVersion; do
    want=$dev
    local got
    got=$(helm show chart "$tgz" | awk -v k="${field}:" '$1 == k { print $2; exit }' | tr -d '"')
    [ "$got" = "$want" ] || {
      echo "dev-box: $(basename "$tgz") declares ${field} '${got}', not '${want}'" >&2
      exit 1
    }
  done
  local rendered
  if ! rendered=$(helm template dev-box "$tgz" -n seedbox -f "$build_work/charts/s5n/ci/no-apps-values.yaml") ||
    ! grep -qF "image: ${image}" <<<"$rendered"; then
    echo "dev-box: $(basename "$tgz") does not render ${image}: the chart does not name the image this build makes" >&2
    exit 1
  fi

  echo "== image ${image}"
  # VERSION is the Dockerfile's ARG for the s5n binary's version, which a release passes
  # too: `s5n version` in the node then says which build the imported image is.
  docker build -q --build-arg "VERSION=${dev}" -t "$image" . >/dev/null
  docker save "$image" -o "$tar"
  # docker save writes 0600, and the file is copied by an operator, then imported by root.
  chmod 0644 "$tar"
  local arch
  arch=$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$image")
  # box is linux/amd64 and the image is the host's architecture: a mismatch is worth
  # saying before both are carried to a machine only one of them runs on.
  [ "$arch" = linux/amd64 ] ||
    echo "   warning: the image is ${arch} and box is linux/amd64: build on the architecture of the test machine" >&2

  printf '%s\n' "$dev" >"$out/VERSION"
  write_next "$out" "$dev" "$arch" "$keyfp"
  echo "== wrote ${out}: box, $(basename "$tgz"), $(basename "$tar"), VERSION, NEXT.txt, signing/"
  echo "   next: hack/dev-box.sh serve ${out}   (then follow ${out}/NEXT.txt)"
}

# write_next is the test machine's order of operations. The two ports stay variables: the
# tunnel, the serve command and every box command name the same ones.
write_next() {
  local out=$1 dev=$2 arch=$3 keyfp=$4
  cat >"$out/NEXT.txt" <<'NEXT'
dev-box build @DEV@

Run the commands below from the checkout this directory was built in.

  box                    box @DEV@, linux/amd64
  chart                  s5n-@DEV@.tgz, version and appVersion @DEV@
  image                  s5n-image-@DEV@.tar, ghcr.io/swizzin/s5n:@DEV@ (@ARCH@)
  VERSION                @DEV@
  signing key            sha256:@KEYFP@, the one key this box trusts

Nothing here is published. The chart and its signature are served from the
build machine over loopback and reach the test machine through a tunnel; the
image is imported into the test machine's node by hand. Every command below
names this release.

  PORT=5001
  RELEASES_PORT=5002
  CHART_VERSION=@DEV@
  CHART_REPO=oci://127.0.0.1:${PORT}/charts/s5n
  CHART_RELEASES=http://127.0.0.1:${RELEASES_PORT}

`PORT` and `RELEASES_PORT` must be the ports `serve` uses (its defaults, 5001
and 5002, unless --port or --releases-port say otherwise), neither may be 5000,
which is the e2e's registry, and they must differ.

box installs a chart only after the chart's manifest digest verifies against
the key compiled into it, and this build carries a throwaway key of its own. So
the chart below is signed with that key and the signature is served from
`CHART_RELEASES`; no released box can install it. `serve` signs the digest the
push returned, so the chart a box pulls is the one that was signed.

1. On the build machine, serve the chart and its signature. This starts a
   registry container on 127.0.0.1:${PORT}, pushes the chart to it, and starts a
   second container on 127.0.0.1:${RELEASES_PORT} serving
   releases/download/s5n-v${CHART_VERSION}/chart.sig. The registry is fresh on
   every run, so no chart from another build is left behind:

     hack/dev-box.sh serve @OUT@ --port ${PORT} --releases-port ${RELEASES_PORT}

2. On the build machine, open the tunnel to the test machine and leave it
   running for every box command. Both ports go in one command; connections to
   them on the test machine then arrive at this machine, so box pulls over
   loopback -- the only host box speaks plain HTTP to. The test machine's sshd
   has to allow remote forwarding, which is its default:

     ssh -N -R ${PORT}:127.0.0.1:${PORT} -R ${RELEASES_PORT}:127.0.0.1:${RELEASES_PORT} <user>@<test-host>

3. Copy the three files over:

     scp @OUT@/box @OUT@/s5n-@DEV@.tgz @OUT@/s5n-image-@DEV@.tar <user>@<test-host>:

4. On the test machine, as root. This one changes nothing and is the cheap
   check that the tunnel, the chart, its signature and the box version agree
   before a host is touched:

     sudo ./box bootstrap --dry-run --chart-repo "${CHART_REPO}" \
       --chart-version "${CHART_VERSION}" --chart-releases "${CHART_RELEASES}"

   The release runs ghcr.io/swizzin/s5n:@DEV@ (the wiring Job, qBittorrent's
   init container, a rehearsal's gate and lock probes), and nothing publishes
   that image, so it goes into the node's containerd. There is no containerd
   until box has installed k0s, and box installs the release right after, so
   start this loop in a second shell BEFORE the install: it retries until k0s's
   containerd answers and imports the image as soon as it does, ahead of
   anything that needs it. Leave it running; it exits once the image is in.

     until sudo /usr/local/bin/k0s ctr -n k8s.io images import s5n-image-@DEV@.tar >/dev/null 2>&1; do sleep 5; done; echo "s5n image imported"

   Then install, one of:

     # a fresh box
     sudo ./box bootstrap --chart-repo "${CHART_REPO}" \
       --chart-version "${CHART_VERSION}" --chart-releases "${CHART_RELEASES}"

     # a migration onto this clean host: apply is the installer here (it runs
     # bootstrap and configure itself), so there is no separate bootstrap. Copy the
     # snapshot over with the other files; it is root-only, keep it 0600.
     sudo ./box migrate apply <snapshot> --chart-repo "${CHART_REPO}" \
       --chart-version "${CHART_VERSION}" --chart-releases "${CHART_RELEASES}"

   A pod that starts before the import waits in ImagePullBackOff and retries,
   so a late import still lands while box waits; one that never comes leaves
   the release failed, and a failed release refuses the next apply.

5. Every later command on the test machine names the same release, with the
   tunnel open:

     sudo ./box apply --chart-repo "${CHART_REPO}" \
       --chart-version "${CHART_VERSION}" --chart-releases "${CHART_RELEASES}"
     sudo ./box status
     sudo ./box update --hold-box --chart-repo "${CHART_REPO}" \
       --chart-version "${CHART_VERSION}" --chart-releases "${CHART_RELEASES}"

   A changed answer is `box configure` again, which reads the chart too:

     sudo ./box configure --chart-repo "${CHART_REPO}" \
       --chart-version "${CHART_VERSION}" --chart-releases "${CHART_RELEASES}"

   A newer build is a new version: `box update` is the command that moves an
   installed box to it (and that build's image goes into the node first, the
   same way). `--hold-box` keeps the binary this build put there: box still
   moves the chart, and a newer released box would otherwise replace it.

6. A machine already running a released box (0.6.4, say) needs the dev binary
   put there by hand: a released box trusts only the release key, so its own
   `box update` refuses both this chart and this binary. box update reads the
   chart it is already on as well, so publish that release from the build
   machine too. Pull it first, then name it in `serve` (step 1) with --also:

     helm pull oci://ghcr.io/swizzin/charts/s5n --version <installed> -d @OUT@
     hack/dev-box.sh serve @OUT@ --port ${PORT} --releases-port ${RELEASES_PORT} \
       --also @OUT@/s5n-<installed>.tgz

   Then, on the test machine, with the tunnel from step 2 open and the import
   loop from step 4 running, replace the binary the way `box update` keeps the
   one it replaces (a copy at /usr/local/bin/box.previous, 0755), and update
   the release with it:

     sudo install -m 0755 /usr/local/bin/box /usr/local/bin/box.previous
     sudo install -m 0755 ./box /usr/local/bin/.box.new
     sudo mv /usr/local/bin/.box.new /usr/local/bin/box
     box version    # @DEV@
     sudo box update --hold-box --chart-repo "${CHART_REPO}" \
       --chart-version "${CHART_VERSION}" --chart-releases "${CHART_RELEASES}"

   `box update --rollback-box` still has /usr/local/bin/box.previous to put back,
   which is the released box again.

7. When you are done here: stop both containers with
   `docker rm -fv dev-box-registry dev-box-releases` and close the tunnel. On the
   test machine nothing is left behind but the box you installed.
NEXT
  # The key and the build's facts are this build's; the ports are serve's.
  sed -i -e "s|@DEV@|${dev}|g" -e "s|@OUT@|${out}|g" -e "s|@ARCH@|${arch}|g" \
    -e "s|@KEYFP@|${keyfp}|g" "$out/NEXT.txt"
}

# ---- serve ------------------------------------------------------------------
# check_port <flag> <value>: one loopback port, not the e2e's 5000.
check_port() {
  case "$2" in
    ''|*[!0-9]*) echo "dev-box: $1 '$2' is not a number" >&2; exit 2 ;;
  esac
  if [ "$2" -lt 1 ] || [ "$2" -gt 65535 ]; then
    echo "dev-box: $1 $2 is not a port" >&2
    exit 2
  fi
  [ "$2" -ne 5000 ] || { echo "dev-box: 5000 is the e2e's registry; pass $1 with another one" >&2; exit 2; }
}

# publish_chart <tgz> <registry-port> <sign-dir> <served-dir>: push one chart and sign the
# digest the push returned, where box reads it. Every version box may pull has to be here,
# the release a machine is already on included.
publish_chart() { # publish_chart <tgz> <port> <sign> <served>
  local tgz=$1 port=$2 sign=$3 served=$4 version digest pushed sigdir
  version=$(helm show chart "$tgz" | awk '$1 == "version:" { print $2; exit }' | tr -d '"')
  [ -n "$version" ] || { echo "dev-box: $(basename "$tgz") declares no version" >&2; return 1; }
  echo "== pushing $(basename "$tgz") (${version}) to 127.0.0.1:${port}"
  pushed=$(helm push "$tgz" "oci://127.0.0.1:${port}/charts" --plain-http)
  # box checks the signature over the digest the tag resolved to, so that is what is signed.
  digest=$(printf '%s\n' "$pushed" | sed -n 's/^Digest:[[:space:]]*//p' | head -1)
  [ -n "$digest" ] || {
    echo "dev-box: helm push printed no digest for ${version}, so there is nothing to sign: box pulls by digest, never by tag" >&2
    return 1
  }
  sigdir="$served/releases/download/s5n-v${version}"
  mkdir -p "$sigdir"
  ( cd "$sign" && BOX_SIGNING_KEY=$(cat "$sign/box-signing.key") ./sign sign-chart "$version" "$digest" "$sigdir" >/dev/null ) ||
    { echo "dev-box: could not sign s5n ${version} (${digest})" >&2; return 1; }
  echo "   signed s5n-v${version} (${digest})"
}

cmd_serve() {
  local dir=${1:-}
  case "$dir" in
    ""|-*) echo "dev-box: serve needs the directory a build wrote" >&2; usage ;;
    *) shift ;;
  esac
  local port=5001 releases_port=5002
  local -a also=()
  while [ $# -gt 0 ]; do
    case "$1" in
      --port) port=${2:?--port needs a number}; shift 2 ;;
      --port=*) port=${1#--port=}; shift ;;
      --releases-port) releases_port=${2:?--releases-port needs a number}; shift 2 ;;
      --releases-port=*) releases_port=${1#--releases-port=}; shift ;;
      --also) also+=("${2:?--also needs a chart package}"); shift 2 ;;
      --also=*) also+=("${1#--also=}"); shift ;;
      *) echo "dev-box: serve takes no argument '$1'" >&2; usage ;;
    esac
  done
  need docker helm sed curl
  check_port --port "$port"
  check_port --releases-port "$releases_port"
  [ "$port" -ne "$releases_port" ] ||
    { echo "dev-box: --port and --releases-port must be two ports: one container each" >&2; exit 2; }

  local version tgz
  [ -d "$dir" ] || { echo "dev-box: ${dir} is not a directory: run 'hack/dev-box.sh build' first" >&2; exit 1; }
  # Absolute: the release page's container mounts this directory.
  dir=$(cd "$dir" && pwd)
  [ -f "$dir/VERSION" ] || { echo "dev-box: ${dir}/VERSION is missing: run 'hack/dev-box.sh build' first" >&2; exit 1; }
  version=$(tr -d '[:space:]' <"$dir/VERSION")
  tgz="$dir/s5n-${version}.tgz"
  [ -f "$tgz" ] || { echo "dev-box: ${tgz} is missing: run 'hack/dev-box.sh build' again" >&2; exit 1; }

  local sign="$dir/signing" served="$dir/served"
  if [ ! -x "$sign/sign" ] || [ ! -f "$sign/box-signing.key" ] ||
    [ ! -f "$sign/internal/selfupdate/signing.pub" ]; then
    echo "dev-box: ${sign} has no signing key and signer: run 'hack/dev-box.sh build' again" >&2
    exit 1
  fi

  # The registry image is the e2e's pin, the one place Renovate watches.
  local image
  image=$(sed -n 's/^REGISTRY_IMAGE=\([^[:space:]]*\).*/\1/p' hack/e2e-box.sh)
  [ -n "$image" ] || { echo "dev-box: hack/e2e-box.sh no longer declares REGISTRY_IMAGE, so there is no pinned registry to serve from" >&2; exit 1; }
  local releases_image
  releases_image=$(sed -n 's/^BUSYBOX_IMAGE=.*:-\([^}]*\)}.*/\1/p' hack/e2e-kind.sh)
  [ -n "$releases_image" ] || { echo "dev-box: hack/e2e-kind.sh no longer declares BUSYBOX_IMAGE, so there is no pinned file server to serve the signature from" >&2; exit 1; }

  # A run replaces the registry. A tag from an earlier build is a chart signed with a key
  # this box does not have, and box update reads every release at or above the installed
  # one, so leaving one behind makes a later update fail.
  if docker inspect "$CONTAINER" >/dev/null 2>&1; then
    docker rm -fv "$CONTAINER" >/dev/null
  fi
  echo "== starting the registry container ${CONTAINER} on 127.0.0.1:${port}"
  docker run -d --rm --name "$CONTAINER" -p "127.0.0.1:${port}:5000" "$image" >/dev/null ||
    { echo "dev-box: could not bind 127.0.0.1:${port}; pass --port with a free one" >&2; exit 1; }
  local i
  for i in $(seq 1 30); do
    curl -fsS "http://127.0.0.1:${port}/v2/" >/dev/null 2>&1 && break
    if [ "$i" = 30 ]; then
      echo "dev-box: the registry never answered on 127.0.0.1:${port}; the container's logs are 'docker logs ${CONTAINER}'" >&2
      exit 1
    fi
    sleep 1
  done

  # The release page: box reads <base>/releases/download/s5n-v<version>/chart.sig. Its own
  # container, so it stops the way the registry does. The canary names this directory, so a
  # page another build started is replaced rather than answering for the wrong files.
  mkdir -p "$served/releases/download"
  printf 'dev-box release page %s\n' "$dir" >"$served/serve-check"
  local page_running="" page_mapped="" page_body=""
  if docker inspect "$RELEASES_CONTAINER" >/dev/null 2>&1; then
    page_running=$(docker inspect --format '{{.State.Running}}' "$RELEASES_CONTAINER")
    page_mapped=$(docker port "$RELEASES_CONTAINER" 8000/tcp 2>/dev/null | head -1 | sed 's/.*://' || true)
  fi
  if [ "$page_running" = true ] && [ "$page_mapped" = "$releases_port" ] &&
    page_body=$(curl -fsS "http://127.0.0.1:${releases_port}/serve-check" 2>/dev/null) &&
    grep -qxF "dev-box release page ${dir}" <<<"$page_body"; then
    echo "== reusing the release page ${RELEASES_CONTAINER} on 127.0.0.1:${releases_port}"
  else
    if docker inspect "$RELEASES_CONTAINER" >/dev/null 2>&1; then
      echo "== replacing the release page ${RELEASES_CONTAINER} (it was not serving ${served} on 127.0.0.1:${releases_port})"
      docker rm -fv "$RELEASES_CONTAINER" >/dev/null
    else
      echo "== starting the release page ${RELEASES_CONTAINER} on 127.0.0.1:${releases_port}"
    fi
    docker run -d --rm --name "$RELEASES_CONTAINER" -p "127.0.0.1:${releases_port}:8000" \
      -v "${served}:/www:ro" "$releases_image" httpd -f -p 8000 -h /www >/dev/null ||
      { echo "dev-box: could not bind 127.0.0.1:${releases_port}; pass --releases-port with a free one" >&2; exit 1; }
    local j
    for j in $(seq 1 30); do
      page_body=$(curl -fsS "http://127.0.0.1:${releases_port}/serve-check" 2>/dev/null) &&
        grep -qxF "dev-box release page ${dir}" <<<"$page_body" && break
      if [ "$j" = 30 ]; then
        echo "dev-box: the release page never answered on 127.0.0.1:${releases_port}; the container's logs are 'docker logs ${RELEASES_CONTAINER}'" >&2
        exit 1
      fi
      sleep 1
    done
  fi

  publish_chart "$tgz" "$port" "$sign" "$served" || exit 1
  local extra
  for extra in ${also[@]+"${also[@]}"}; do
    [ -f "$extra" ] || { echo "dev-box: --also ${extra} is not a file" >&2; exit 1; }
    publish_chart "$extra" "$port" "$sign" "$served" || exit 1
  done

  cat <<EOF

chart    oci://127.0.0.1:${port}/charts/s5n   version ${version}   (plain HTTP, loopback only)
releases http://127.0.0.1:${releases_port}   releases/download/s5n-v<version>/chart.sig
tunnel   ssh -N -R ${port}:127.0.0.1:${port} -R ${releases_port}:127.0.0.1:${releases_port} <user>@<test-host>     (run on this machine)
box      --chart-repo oci://127.0.0.1:${port}/charts/s5n --chart-version ${version} --chart-releases http://127.0.0.1:${releases_port}
stop     docker rm -fv ${CONTAINER} ${RELEASES_CONTAINER}

${dir}/NEXT.txt has the same commands in the order the test machine runs them.
EOF
}

case "${1:-}" in
  build) shift; cmd_build "$@" ;;
  serve) shift; cmd_serve "$@" ;;
  *) usage ;;
esac
