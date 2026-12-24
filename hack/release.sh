#!/usr/bin/env bash
# The s5n release's steps that are not pushes, which release.yaml runs between the tag
# and `gh release create`. They live here so test.yaml's rehearsal runs the same code: a
# copy of this logic in a test job passes while the release fails, which is how two bugs
# reached the 0.3.0 tag.
#
# Usage: hack/release.sh <step> [argument]
#   route <output>            (IN_VERSION, IN_REF, REF_NAME, REF) family, version, ref,
#                             whether this is the automatic release and whether the
#                             version is a prerelease
#   verify-version            (VERSION, AUTOMATED) the chart's version, or one patch
#                             above the last stable s5n-v* tag
#   image-inputs              the hash of everything the s5n image is built from
#   image-plan <output>       (VERSION, PREV_TAG, PREV_DIGEST, PREV_INPUTS) build or reuse
#                             the previous image, and which tag and digest it names
#   previous-image <chart>    the s5n image an unpacked published chart names, as
#                             tag= and digest= lines
#   stamp-digest <workdir>    (TAG, DIGEST) copy charts/s5n and stamp s5n.default's tag
#                             and digest
#   package-chart <workdir>   (VERSION, TAG, DIGEST, AUTOMATED, IMAGE) validate, package,
#                             lint and render
#   chart-digest <output>     (VERSION, CHART_REPO) the digest an already-published
#                             chart's tag points at now
#   sign-chart <dist-dir>     (BOX_SIGNING_KEY, VERSION, CHART_DIGEST) write the chart's
#                             signature over that digest
#   sign-sums <dist-dir>      (BOX_SIGNING_KEY, VERSION) sign sha256sums.txt
#   notes <body>              (VERSION, IMAGE_TAG, IMAGE_BUILD, IMAGE_PREVIOUS) write the
#                             release body and print it
#
# Inputs are the variables release.yaml's steps already set. Paths must be absolute. The
# pushes -- helm registry login, helm push, docker push, gh release create, gh release
# upload, git tag -- stay in the workflow: a script that could publish is a script that can
# publish by accident.
set -euo pipefail

usage() {
  cat >&2 <<'USAGE'
usage: hack/release.sh route <output>
       hack/release.sh verify-version
       hack/release.sh image-inputs
       hack/release.sh image-plan <output>
       hack/release.sh previous-image <chart-dir>
       hack/release.sh stamp-digest <workdir>
       hack/release.sh package-chart <workdir>
       hack/release.sh chart-digest <output>
       hack/release.sh sign-chart <dist-dir>
       hack/release.sh sign-sums <dist-dir>
       hack/release.sh notes <body.md>
USAGE
  exit 2
}

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"

# need_path <what> <path>: every path a step writes is absolute.
need_path() {
  case "${2:-}" in
  /*) ;;
  *) echo "release: $1 needs an absolute path (got '${2:-}')" >&2; exit 2 ;;
  esac
}

# version_is_prerelease reports whether a release version has a semver prerelease
# part; build metadata (after +) is not a prerelease.
version_is_prerelease() {
  [[ "${1%%+*}" =~ ^[0-9]+\.[0-9]+\.[0-9]+- ]]
}

# step_route is release.yaml's first question: a tag push or a call from the push to a release branch,
# then which family, version and ref. It reads the version input, never github.event_name:
# a called workflow's `github` context is the caller's, so event_name there is `push` and
# ref_name the branch, and a test for workflow_call is false forever -- route once took the
# tag-push branch on that push and refused. inputs exist only under workflow_call, so a set
# version input is the only signal that survives, and it is what makes a step automatic.
step_route() {
  local out=${1:-}
  need_path output "$out"
  local family version ref automated=false
  if [[ -n "${IN_VERSION:-}" ]]; then
    # Only the chart family is ever called.
    family=s5n
    version="$IN_VERSION"
    ref="$IN_REF"
    automated=true
  else
    # A tag push: the family is the prefix, the version what follows it.
    case "$REF_NAME" in
      s5n-v*) family=s5n; version="${REF_NAME#s5n-v}" ;;
      box-v*) family=box; version="${REF_NAME#box-v}" ;;
      *) echo "tag ${REF_NAME} is neither s5n-v* nor box-v*" >&2; exit 1 ;;
    esac
    ref="$REF"
  fi
  case "$family" in
    s5n|box) ;;
    *) echo "family '${family}': only s5n or box" >&2; exit 1 ;;
  esac
  if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$ ]]; then
    echo "version '${version}': a release version is <major>.<minor>.<patch>" >&2
    exit 1
  fi
  local prerelease=false
  # Semver prerelease: a hyphen after the patch, before any build metadata.
  if version_is_prerelease "$version"; then
    prerelease=true
  fi
  if [[ "$automated" = true && "$prerelease" = true ]]; then
    echo "version '${version}': a prerelease is a tag push, not a called workflow release" >&2
    exit 1
  fi
  echo "family=${family} version=${version} ref=${ref}"
  echo "prerelease=${prerelease}"
  {
    echo "family=${family}"
    echo "version=${version}"
    echo "ref=${ref}"
    echo "automated=${automated}"
    echo "prerelease=${prerelease}"
  } >> "$out"
}

# step_verify_version: a maintainer's tag equals Chart.yaml's version and appVersion; an
# automatic release is the chart's major.minor, one patch above the previous tag.
step_verify_version() {
  : "${VERSION:?VERSION is unset}"
  local automated=${AUTOMATED:-false}
  # Only top-level keys: annotations and kubeVersion are not this question.
  local chart_version app_version
  chart_version=$(awk '/^version:/ { print $2; exit }' charts/s5n/Chart.yaml)
  app_version=$(awk '/^appVersion:/ { print $2; exit }' charts/s5n/Chart.yaml | tr -d '"')
  if [[ "$automated" = true ]]; then
    if version_is_prerelease "$VERSION"; then
      echo "the automatic version ${VERSION} is a prerelease: an rc is a maintainer's tag push, never an automatic release" >&2
      exit 1
    fi
    # The workflow never commits the bump, so Chart.yaml carries the previous patch.
    local want_major_minor prev prev_tag want
    want_major_minor="${chart_version%.*}"
    if [[ "${VERSION%.*}" != "$want_major_minor" ]]; then
      echo "the automatic version ${VERSION} is not ${want_major_minor}.x, charts/s5n/Chart.yaml's major.minor" >&2
      exit 1
    fi
    git fetch --tags --force --quiet
    prev_tag=$(go run ./hack/release previous-tag --family s5n --exclude "s5n-v${VERSION}")
    if [[ -z "$prev_tag" ]]; then
      echo "no previous s5n-v* tag for ${VERSION} to be one patch above" >&2
      exit 1
    fi
    prev="${prev_tag#s5n-v}"
    # Build metadata is not part of the patch component; 0.8.35+build.1 is
    # one patch below 0.8.36.
    prev_version="${prev%%+*}"
    want="${prev_version%.*}.$(( ${prev_version##*.} + 1 ))"
    if [[ "$VERSION" != "$want" ]]; then
      echo "the automatic version ${VERSION} is not one patch above ${prev} (want ${want})" >&2
      exit 1
    fi
  else
    if [[ "$chart_version" != "$VERSION" ]]; then
      echo "charts/s5n/Chart.yaml version is ${chart_version}, but the tag is s5n-v${VERSION}: bump the chart in the commit you tag" >&2
      exit 1
    fi
    if [[ "$app_version" != "$VERSION" ]]; then
      echo "charts/s5n/Chart.yaml appVersion is ${app_version}, but the tag is s5n-v${VERSION}: the image tag and the chart's appVersion are the same version" >&2
      exit 1
    fi
    git fetch --tags --force --quiet
    go run ./hack/release older --exclude "s5n-v${VERSION}"
  fi
  echo "releasing s5n ${VERSION}"
}

# step_image_inputs: one sha256 over everything the s5n image is built from, so a release
# whose inputs did not move keeps the image it already published. It covers the module's own
# packages cmd/s5n reaches -- their non-test sources and what they embed -- go.mod's go and
# toolchain lines, and the Dockerfile. The whole go.mod is not in it: box's dependency bumps
# change no byte of this image (docs/box.md, "Where a release lives").
step_image_inputs() {
  local work
  work=$(mktemp -d)
  # shellcheck disable=SC2064 # expanded now: $work is local and gone by EXIT
  trap "rm -rf '$work'" EXIT

  # Each package's directory and embedded files, from the one list go itself resolves. The
  # paths are made relative below, so a checkout in another directory hashes the same.
  go list -deps -f '{{with .Module}}{{if eq .Path "github.com/swizzin/s5n"}}dir {{$.Dir}}{{"\n"}}{{range $.EmbedFiles}}file {{$.Dir}}/{{.}}{{"\n"}}{{end}}{{end}}{{end}}' ./cmd/s5n |
    while read -r kind path; do
      case "$kind" in
      dir) find "$path" -maxdepth 1 -type f -name '*.go' ! -name '*_test.go' ;;
      file) printf '%s\n' "$path" ;;
      esac
    done | sort -u > "$work/files"

  awk '/^(go|toolchain) /' go.mod > "$work/manifest"
  while IFS= read -r file; do
    printf '%s  %s\n' "$(sha256sum -- "$file" | cut -d' ' -f1)" "${file#"$root"/}" >> "$work/manifest"
  done < "$work/files"
  printf '%s  Dockerfile\n' "$(sha256sum Dockerfile | cut -d' ' -f1)" >> "$work/manifest"

  sha256sum "$work/manifest" | cut -d' ' -f1
}

# step_image_plan: the image this release names. Equal inputs with a previous release's image
# digest and its label reuse that image; anything else builds, including a chart, digest or
# label the workflow could not read.
step_image_plan() {
  local out=${1:-}
  need_path output "$out"
  : "${VERSION:?VERSION is unset}"
  local inputs build=true tag="$VERSION" digest=""
  inputs=$(step_image_inputs)
  if [[ -n "${PREV_TAG:-}" && -n "${PREV_INPUTS:-}" && "${PREV_INPUTS}" == "$inputs" &&
    "${PREV_DIGEST:-}" =~ ^sha256:[a-f0-9]{64}$ ]]; then
    build=false
    tag="$PREV_TAG"
    digest="$PREV_DIGEST"
  fi
  {
    echo "build=${build}"
    echo "tag=${tag}"
    echo "digest=${digest}"
    echo "inputs=${inputs}"
  } | tee -a "$out"
}

# step_previous_image: the s5n image a published chart names, read from the chart as
# `helm pull --untar` leaves it. The committed variants.yaml keeps its ""s, so a released
# chart is the only place a release's tag and digest are. A chart from before tags were
# stamped prints an empty tag, which image-plan reads as build.
step_previous_image() {
  local chart=${1:-}
  need_path chart "$chart"
  test -f "$chart/variants.yaml" || { echo "${chart}: no variants.yaml" >&2; exit 1; }
  python3 - "$chart/variants.yaml" <<'PY'
import sys
out, in_s5n, in_default = {}, False, False
for line in open(sys.argv[1]).read().splitlines():
    s = line.strip()
    if s and not line[:1].isspace() and not s.startswith("#"):
        in_s5n, in_default = s == "s5n:", False
    elif in_s5n and line.startswith("  ") and not line.startswith("    ") and s:
        in_default = s == "default:"
    elif in_s5n and in_default and s.split(":")[0] in ("tag", "digest"):
        out[s.split(":")[0]] = s.split(":", 1)[1].strip().strip('"')
print("tag=" + out.get("tag", ""))
print("digest=" + out.get("digest", ""))
PY
}

# step_stamp_digest: the tree as it ships, with this run's image tag and digest in
# s5n.default. The committed variants.yaml keeps its ""s and a checkout stays reproducible.
step_stamp_digest() {
  local work=${1:-}
  need_path workdir "$work"
  : "${TAG:?TAG is unset}"
  : "${DIGEST:?DIGEST is unset}"
  rm -rf "$work"
  mkdir -p "$work/charts" "$work/hack" "$work/dist"
  cp -a charts/s5n "$work/charts/s5n"
  cp hack/validate-chart.sh "$work/hack/validate-chart.sh"

  # values.schema.json owns what a digest looks like: a tightened pattern fails this step
  # instead of quietly accepting something the chart would refuse.
  local pattern
  pattern=$(jq -r '.definitions.digest.pattern' charts/s5n/values.schema.json)
  if [[ "$pattern" != '^(|sha256:[a-f0-9]{64})$' ]]; then
    echo "values.schema.json's digest pattern is '${pattern}'; this workflow stamps a sha256 digest" >&2
    exit 1
  fi
  if [[ ! "$DIGEST" =~ ^sha256:[a-f0-9]{64}$ ]]; then
    echo "digest '${DIGEST}' is not a sha256 digest" >&2
    exit 1
  fi
  if [[ ! "$TAG" =~ ^[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$ ]]; then
    echo "tag '${TAG}': an image tag a chart names is a release version" >&2
    exit 1
  fi

  # Only s5n.default's tag and digest; every other variant keeps what it shipped with.
  python3 - "$work/charts/s5n/variants.yaml" "$TAG" "$DIGEST" <<'PY'
import sys
path, tag, digest = sys.argv[1], sys.argv[2], sys.argv[3]
lines = open(path).read().splitlines(keepends=True)
out, in_s5n, in_default, stamped = [], False, False, set()
for line in lines:
    stripped = line.strip()
    if stripped and not line[:1].isspace() and not stripped.startswith("#"):
        in_s5n = stripped == "s5n:"
        in_default = False
    elif in_s5n and line.startswith("  ") and not line.startswith("    ") and stripped:
        in_default = stripped == "default:"
    elif in_s5n and in_default and stripped.split(":")[0] in ("tag", "digest"):
        key = stripped.split(":")[0]
        value = tag if key == "tag" else digest
        indent = line[: len(line) - len(line.lstrip())]
        line = f'{indent}{key}: "{value}"\n'
        stamped.add(key)
    out.append(line)
for key in ("tag", "digest"):
    if key not in stamped:
        sys.exit(f"variants.yaml: no s5n.default.{key} line to stamp")
open(path, "w").write("".join(out))
PY
}

# step_package_chart validates the stamped copy, packages it and renders the archive:
# the tree is not what ships, this copy is. An automated release takes its version from
# the input, because the workflow never commits; a maintainer's tag already
# matches Chart.yaml.
step_package_chart() {
  local work=${1:-}
  need_path workdir "$work"
  : "${VERSION:?VERSION is unset}"
  : "${TAG:?TAG is unset}"
  : "${DIGEST:?DIGEST is unset}"
  local automated=${AUTOMATED:-false}
  # release.yaml sets IMAGE at the workflow level; the default is the same value.
  local image=${IMAGE:-ghcr.io/swizzin/s5n}

  "$work/hack/validate-chart.sh" 1.37.0
  if [[ "$automated" = true ]]; then
    helm package "$work/charts/s5n" --destination "$work/dist" \
      --version "$VERSION" --app-version "$VERSION"
  else
    helm package "$work/charts/s5n" --destination "$work/dist"
  fi
  local tgz="$work/dist/s5n-${VERSION}.tgz"
  test -f "$tgz" || { echo "helm package did not produce $(basename "$tgz")" >&2; exit 1; }
  # The package lints, reads back and renders the image this run names, by tag and
  # digest: the release's own tag, or the one an unchanged image kept. The chart refuses
  # to render without a login, so the render says there is one (as box does) and gives the
  # host its apps are served at; it ships no torrent port, since a helm install sets one
  # from the band Kubernetes does not assign itself.
  helm lint "$tgz" --set auth.edge=true --set gateway.host=box.example.com \
    --set apps.qbittorrent.torrent.port=30080
  helm show values "$tgz" >/dev/null
  local rendered want
  rendered=$(helm template release "$tgz" -n seedbox \
    --set auth.edge=true --set gateway.host=box.example.com \
    --set apps.qbittorrent.torrent.port=30080)
  want="${image}:${TAG}@${DIGEST}"
  if ! grep -q "$want" <<<"$rendered"; then
    echo "the packaged chart does not render ${want}" >&2
    exit 1
  fi
  echo "packaged $(basename "$tgz") naming ${want}"
}

# step_chart_digest asks a registry what an already-published s5n-v<version> tag points
# at now. It exists to sign a chart published before box checked signatures, so it reads
# the digest from the registry: a manifest digest cannot be computed from a local archive.
step_chart_digest() {
  local out=${1:-}
  need_path output "$out"
  : "${VERSION:?VERSION is unset}"
  local ref=${CHART_REPO:-oci://ghcr.io/swizzin/charts}
  ref="${ref#oci://}"
  local host=${ref%%/*}
  local path="${ref#*/}/s5n"
  # A loopback registry is the rehearsal's own and speaks plain HTTP; a remote one is
  # never asked for a token without TLS, because that token can push.
  local scheme=https
  case "$host" in
  localhost|localhost:*|127.*|'[::1]'|'[::1]':*) scheme=http ;;
  esac
  local token digest
  # ghcr answers an unauthenticated pull token for a public package; an empty one is
  # what a registry that needs no token returns.
  token=$(curl -fsSL "${scheme}://${host}/token?scope=repository:${path}:pull" |
    jq -r '.token // empty')
  digest=$(curl -fsSL -o /dev/null -D - ${token:+-H "Authorization: Bearer ${token}"} \
    -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
    "${scheme}://${host}/v2/${path}/manifests/${VERSION}" | tr -d '\r' |
    sed -n 's/^[Dd]ocker-[Cc]ontent-[Dd]igest:[[:space:]]*//p' | head -1)
  if [[ ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    echo "release: ${host}/${path}:${VERSION} answered no manifest digest (got '${digest}')" >&2
    exit 1
  fi
  echo "digest=${digest}"
  echo "digest=${digest}" >> "$out"
}

# step_sign_chart writes the signature a chart release publishes over its manifest digest.
# box resolves the tag, checks this signature and pulls that digest, and refuses a chart it
# cannot verify, so a chart release without this asset is one no box installs. It runs
# here, not in the workflow, so the rehearsal signs with a throwaway key through the same
# code.
step_sign_chart() {
  local dir=${1:-}
  need_path dist-dir "$dir"
  : "${VERSION:?VERSION is unset}"
  : "${CHART_DIGEST:?CHART_DIGEST is unset}"
  mkdir -p "$dir"
  go run ./hack/sign sign-chart "$VERSION" "$CHART_DIGEST" "$dir"
}

# step_sign_sums signs the checksums the box release publishes. box refuses a release
# whose signature it cannot verify and never trusts the checksums alone, so the step fails
# here rather than publishing one nobody can install. It runs here, not in the workflow, so
# the rehearsal signs with a throwaway key through the same code.
#
# The version is part of what is signed: a signature over the checksums alone could be
# reused by any release publishing the same binaries, and an older release's validly
# signed sums under this tag would be a downgrade.
step_sign_sums() {
  local dist=${1:-}
  need_path dist-dir "$dist"
  : "${VERSION:?VERSION is unset}"
  if [[ -z "${BOX_SIGNING_KEY:-}" ]]; then
    echo "release: BOX_SIGNING_KEY is empty; a box release is signed, so this one must not publish" >&2
    exit 1
  fi
  local sums="$dist/sha256sums.txt"
  if [[ ! -f "$sums" ]]; then
    echo "release: ${sums} is not there to sign: build the binaries before signing" >&2
    exit 1
  fi
  go run ./hack/sign sign "$VERSION" "$sums"
}

# step_notes: the app images and platform pins that moved since the previous s5n-v* tag,
# or everything a first tag ships -- through the same parser the release decision uses.
# The s5n image leads the body: it is the one fact about every app that runs it.
step_notes() {
  local out=${1:-}
  need_path body "$out"
  : "${VERSION:?VERSION is unset}"
  : "${IMAGE_TAG:?IMAGE_TAG is unset}"
  git fetch --tags --force --quiet
  local tag prev
  tag="s5n-v${VERSION}"
  # The helper prints nothing when no earlier stable tag exists, so a first release
  # takes the --all branch.
  prev=$(go run ./hack/release previous-tag --family s5n --exclude "$tag")
  local image_line
  if [[ "${IMAGE_BUILD:-true}" = false ]]; then
    : "${IMAGE_PREVIOUS:?IMAGE_PREVIOUS is unset}"
    image_line="s5n image: ${IMAGE_TAG}, unchanged since ${IMAGE_PREVIOUS}"
  else
    image_line="s5n image: ${IMAGE_TAG} (rebuilt)"
  fi
  local rc_warning=""
  if version_is_prerelease "$VERSION"; then
    rc_warning="> **Warning:** this release candidate is prerelease software for testing, not a stable release; stable boxes do not select it automatically.
>
> Install the signed \`box-linux-amd64\` from https://github.com/swizzin/s5n/releases/download/box-v${VERSION}/box-linux-amd64 as \`/usr/local/bin/box\` after verifying \`sha256sums.txt\` with \`sha256sums.txt.sig\` and \`signing.pub\`, then run:
>
>     sudo box update

"
  fi
  local notes
  notes=$(mktemp)
  # shellcheck disable=SC2064 # expanded now: $notes is local and gone by EXIT
  trap "rm -f '$notes'" EXIT
  mkdir -p "$(dirname "$out")"
  if [[ -n "$prev" ]]; then
    go run ./hack/release notes "$prev" "$tag" > "$notes"
  else
    go run ./hack/release notes --all "$tag" > "$notes"
  fi
  { printf '%s' "$rc_warning"; printf '%s\n\n' "$image_line"; cat "$notes"; } > "$out"
  cat "$out"
}

case "${1:-}" in
  route) step_route "${2:-}" ;;
  verify-version) step_verify_version ;;
  image-inputs) step_image_inputs ;;
  image-plan) step_image_plan "${2:-}" ;;
  previous-image) step_previous_image "${2:-}" ;;
  stamp-digest) step_stamp_digest "${2:-}" ;;
  package-chart) step_package_chart "${2:-}" ;;
  chart-digest) step_chart_digest "${2:-}" ;;
  sign-chart) step_sign_chart "${2:-}" ;;
  sign-sums) step_sign_sums "${2:-}" ;;
  notes) step_notes "${2:-}" ;;
  *) usage ;;
esac
