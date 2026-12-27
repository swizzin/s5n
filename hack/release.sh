#!/usr/bin/env bash
# The s5n release's steps that are not pushes, which release.yaml runs between the tag
# and `gh release create`. They live here so test.yaml's rehearsal runs the same code: a
# copy of this logic in a test job passes while the release fails, which is how two bugs
# reached the 0.3.0 tag.
#
# Usage: hack/release.sh <step> [argument]
#   route <output>            (REF_NAME, REF) family, version, ref, whether the tag is a
#                             lightweight automatic release and whether the version is a
#                             prerelease
#   verify-version            (VERSION, AUTOMATED) the chart's version, or one patch
#                             above the last stable s5n-v* tag
#   annotated-tag <tag> <message>
#                             create an annotated release tag as liaralabs at HEAD
#   cut-check <output>        (REF, WHAT) the branch, Chart.yaml and branch tip a cut starts
#                             from; writes version, branch and commit
#   cut-ci                    (REPO, SHA, BRANCH) the dispatched commit's own ci.yaml push
#                             run finished green
#   cut-plan <output>         (VERSION, WHAT, REPO, SHA) what is left to tag or wait for
#   cut-wait-run <tag>        (REPO, SHA) wait for the tag's release run to finish green
#   cut-summary <output>      (REPO, CUT_STATE) write the job summary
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
# Inputs are the variables the workflows' steps already set. Paths must be absolute. The
# pushes -- helm registry login, helm push, docker push, gh release create, gh release
# upload, git push -- stay in the workflow: a script that could publish is a script that
# can publish by accident.
set -euo pipefail

usage() {
  cat >&2 <<'USAGE'
usage: hack/release.sh route <output>
       hack/release.sh verify-version
       hack/release.sh annotated-tag <tag> <message>
       hack/release.sh cut-check <output>
       hack/release.sh cut-ci
       hack/release.sh cut-plan <output>
       hack/release.sh cut-wait-run <tag>
       hack/release.sh cut-summary <output>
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

# step_route is release.yaml's first question: every release starts from a tag push, so it
# asks which family, version and ref, and whether the pushed tag is a lightweight automatic
# release or a maintainer's annotated tag. The tag object is asked of the remote: an
# annotated tag has a peeled ^{} ref there and a lightweight tag has none, and
# actions/checkout can hand the job a commit for an annotated tag so the local ref is not
# trustworthy for this question.
step_route() {
  local out=${1:-}
  need_path output "$out"
  local family version ref automated=false
  case "$REF_NAME" in
    s5n-v*) family=s5n; version="${REF_NAME#s5n-v}" ;;
    box-v*) family=box; version="${REF_NAME#box-v}" ;;
    *) echo "tag ${REF_NAME} is neither s5n-v* nor box-v*" >&2; exit 1 ;;
  esac
  ref="$REF"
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
  local tag_ref peeled
  if ! tag_ref=$(git ls-remote --tags origin "refs/tags/${REF_NAME}"); then
    echo "tag ${REF_NAME}: cannot read it from origin" >&2
    exit 1
  fi
  if [[ -z "$tag_ref" ]]; then
    echo "tag ${REF_NAME} is not on origin" >&2
    exit 1
  fi
  if ! peeled=$(git ls-remote origin "refs/tags/${REF_NAME}^{}"); then
    echo "tag ${REF_NAME}: cannot read its peeled ref from origin" >&2
    exit 1
  fi
  if [[ -z "$peeled" ]]; then
    automated=true
  fi
  if [[ "$automated" = true && "$prerelease" = true ]]; then
    echo "version '${version}': a prerelease is a maintainer's annotated tag, never an automatic lightweight one" >&2
    exit 1
  fi
  if [[ "$family" = box && "$automated" = true ]]; then
    echo "tag ${REF_NAME}: a lightweight box-v* tag is refused; box releases are a maintainer's annotated tag" >&2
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

# cut_fail <reason>: record the one sentence why a cut stopped in CUT_STATE (the job
# summary's input), print it, and end the step non-zero.
cut_fail() {
  local reason=$1
  echo "cut: ${reason}" >&2
  if [[ -n "${CUT_STATE:-}" ]]; then
    printf 'reason=%s\n' "${reason}" >> "$CUT_STATE"
  fi
  exit 1
}

# step_annotated_tag: a maintainer's release tag, annotated as liaralabs at HEAD. A tag is
# never moved once it exists; the push stays in the workflow.
step_annotated_tag() {
  local tag=${1:-} message=${2:-}
  case "$tag" in
    s5n-v*|box-v*) ;;
    *) echo "tag ${tag}: only a s5n-v* or box-v* release tag is cut" >&2; exit 2 ;;
  esac
  if [[ -z "$message" ]]; then
    echo "annotated-tag: a message is required for ${tag}" >&2
    exit 2
  fi
  if git rev-parse -q --verify "refs/tags/${tag}" >/dev/null; then
    echo "tag ${tag} already exists; a release tag is never moved" >&2
    exit 1
  fi
  git -c user.name=liaralabs -c user.email=liara@swizzin.ltd tag -a "$tag" -m "$message"
  echo "tagged ${tag} (annotated) at $(git rev-parse --short HEAD)"
}

# cut_what <what>: stop on a choice the button doesn't have.
cut_what() {
  case "$1" in
    "chart and box"|"chart only"|"box only") ;;
    *) cut_fail "the cut input '$1' is not 'chart and box', 'chart only' or 'box only'" ;;
  esac
}

# cut_chart_alone <version>: a chart cut without its box needs a box that can install it
# already out. A candidate's notes link to its own box, and min-box may name this version.
cut_chart_alone() {
  local version=$1 min_box remote
  if version_is_prerelease "$version"; then
    cut_fail "${version} is a release candidate and its notes link to its box; run the cut again with 'chart and box'"
  fi
  min_box=$(awk '$1 == "box.s5n/min-box:" { gsub(/"/, "", $2); print $2; exit }' charts/s5n/Chart.yaml)
  if [[ -z "$min_box" ]]; then
    cut_fail "charts/s5n/Chart.yaml has no box.s5n/min-box"
  fi
  if ! remote=$(git ls-remote --tags origin "refs/tags/box-v${min_box}"); then
    cut_fail "could not read box-v${min_box} from origin"
  fi
  if [[ -z "$remote" ]]; then
    cut_fail "the chart needs box ${min_box}, which isn't released; run the cut again with 'chart and box'"
  fi
}

# step_cut_check: what the button is allowed to cut. The ref is release/x.y, Chart.yaml's
# version and appVersion agree and belong to x.y, and the dispatched commit is still that
# branch's tip on origin. It clears CUT_STATE and starts it with version, branch and what.
step_cut_check() {
  local out=${1:-}
  need_path output "$out"
  if [[ -n "${CUT_STATE:-}" ]]; then
    : > "$CUT_STATE"
  fi
  local ref=${REF:-} what=${WHAT:-chart and box}
  cut_what "$what"
  case "$ref" in
    refs/heads/release/*) ;;
    *) cut_fail "the cut runs on a release/x.y branch, not ${ref:-an empty ref}" ;;
  esac
  local branch="${ref#refs/heads/}"
  local xy="${branch#release/}"
  if [[ ! "$xy" =~ ^[0-9]+\.[0-9]+$ ]]; then
    cut_fail "the cut runs on a release/x.y branch, not ${branch}"
  fi
  local version app_version version_xy
  version=$(awk '/^version:/ { print $2; exit }' charts/s5n/Chart.yaml)
  app_version=$(awk '/^appVersion:/ { print $2; exit }' charts/s5n/Chart.yaml | tr -d '"')
  if [[ ! "$version" =~ ^([0-9]+)\.([0-9]+)\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$ ]]; then
    cut_fail "charts/s5n/Chart.yaml version '${version}' is not a release version"
  fi
  version_xy="${BASH_REMATCH[1]}.${BASH_REMATCH[2]}"
  if [[ "$version_xy" != "$xy" ]]; then
    cut_fail "charts/s5n/Chart.yaml version ${version} does not belong to ${branch}; raise it on the branch that owns it"
  fi
  if [[ "$app_version" != "$version" ]]; then
    cut_fail "charts/s5n/Chart.yaml version ${version} and appVersion ${app_version} disagree; make them equal before cutting"
  fi
  local commit tip
  commit=$(git rev-parse HEAD)
  if ! tip=$(git ls-remote origin "refs/heads/${branch}" | awk '{ print $1; exit }') || [[ -z "$tip" ]]; then
    cut_fail "origin has no ${branch} branch to check the dispatched commit against"
  fi
  # A cut whose chart is out finishes on its own commit, wherever the branch has moved to.
  local cut_at
  if ! cut_at=$(git ls-remote origin "refs/tags/s5n-v${version}^{}" | awk '{ print $1; exit }'); then
    cut_fail "could not read s5n-v${version} from origin"
  fi
  if [[ "$commit" != "$tip" && "$commit" != "$cut_at" ]]; then
    cut_fail "the dispatched commit ${commit:0:12} is not the tip of ${branch} (${tip:0:12}); dispatch the cut again on the branch's tip"
  fi
  echo "cut: ${version} on ${branch} at ${commit:0:12}"
  {
    echo "version=${version}"
    echo "branch=${branch}"
    echo "commit=${commit}"
  } >> "$out"
  if [[ -n "${CUT_STATE:-}" ]]; then
    {
      echo "version=${version}"
      echo "branch=${branch}"
      echo "what=${what}"
    } >> "$CUT_STATE"
  fi
}

# step_cut_ci: the dispatched commit's own ci.yaml push run on its release branch finished
# green. The run is matched by event, head_sha and head_branch, because a rerun or another
# push's run is not this commit's proof.
step_cut_ci() {
  local repo=${REPO:?REPO is unset} sha=${SHA:?SHA is unset} branch=${BRANCH:?BRANCH is unset}
  local body success latest
  if ! body=$(gh api "repos/${repo}/actions/workflows/ci.yaml/runs?event=push&head_sha=${sha}&per_page=100"); then
    cut_fail "could not read ci.yaml's runs for ${sha:0:12} from GitHub"
  fi
  success=$(jq -r --arg sha "$sha" --arg branch "$branch" '
    [.workflow_runs[]? | select(.event == "push" and .head_sha == $sha and .head_branch == $branch
      and .status == "completed" and .conclusion == "success")] | length' <<<"$body") ||
    cut_fail "ci.yaml's runs for ${sha:0:12} were not readable JSON from GitHub"
  if [[ "$success" =~ ^[0-9]+$ ]] && (( success > 0 )); then
    echo "cut: ci.yaml's push run for ${sha:0:12} on ${branch} is green"
    return 0
  fi
  latest=$(jq -r --arg sha "$sha" --arg branch "$branch" '
    [.workflow_runs[]? | select(.event == "push" and .head_sha == $sha and .head_branch == $branch)]
    | sort_by(.created_at // "") | last
    | if . == null then "" else (if .status == "completed" then (.conclusion // "no conclusion") else .status end) end' <<<"$body") ||
    latest=""
  if [[ -z "$latest" ]]; then
    cut_fail "the dispatched commit ${sha:0:12} has no ci.yaml push run on ${branch}; cut only a commit whose own CI finished green"
  fi
  cut_fail "ci.yaml's push run for ${sha:0:12} on ${branch} is ${latest}, not finished green; wait for it and dispatch the cut again"
}

# cut_release_runs <tag>: the newest release.yaml run for that pushed tag on this commit,
# as one JSON object on stdout, or empty when no run has appeared yet. GitHub reports a tag
# push's run with head_branch set to the tag name. Fails when GitHub cannot be read; what
# that means is the caller's to say.
cut_release_runs() {
  local tag=$1 sha=${SHA:?SHA is unset} repo=${REPO:?REPO is unset}
  local body latest
  if ! body=$(gh api "repos/${repo}/actions/workflows/release.yaml/runs?event=push&head_sha=${sha}&per_page=100"); then
    return 1
  fi
  latest=$(jq -c --arg tag "$tag" --arg sha "$sha" '
    [.workflow_runs[]? | select(.event == "push" and .head_sha == $sha and .head_branch == $tag)]
    | sort_by(.created_at // "") | last' <<<"$body") ||
    return 1
  if [[ "$latest" == null ]]; then
    printf ''
  else
    printf '%s\n' "$latest"
  fi
}

# cut_tag_plan <tag>: create when the tag is not on origin; done when it is on this commit
# and its release run finished green; wait when it is on this commit and its run is not yet
# green; a tag on another commit stops the cut, because a tag is never moved.
cut_tag_plan() {
  local tag=$1 sha=${SHA:?SHA is unset}
  local remote peeled tag_commit latest status conclusion
  if ! remote=$(git ls-remote --tags origin "refs/tags/${tag}"); then
    cut_fail "could not read ${tag} from origin"
  fi
  if [[ -z "$remote" ]]; then
    echo create
    return 0
  fi
  if ! peeled=$(git ls-remote origin "refs/tags/${tag}^{}"); then
    cut_fail "could not read ${tag}'s peeled ref from origin"
  fi
  if [[ -n "$peeled" ]]; then
    tag_commit=${peeled%%[[:space:]]*}
  else
    tag_commit=${remote%%[[:space:]]*}
  fi
  if [[ "$tag_commit" != "$sha" ]]; then
    cut_fail "the tag ${tag} already exists on ${tag_commit:0:12}: raise Chart.yaml's version on the branch to cut the next release"
  fi
  latest=$(cut_release_runs "$tag") || cut_fail "could not read ${tag}'s release run from GitHub; run the cut again"
  if [[ -z "$latest" ]]; then
    echo wait
    return 0
  fi
  status=$(jq -r '.status // ""' <<<"$latest") || cut_fail "could not read ${tag}'s release run state"
  conclusion=$(jq -r '.conclusion // ""' <<<"$latest") || cut_fail "could not read ${tag}'s release run conclusion"
  if [[ "$status" == completed && "$conclusion" == success ]]; then
    echo "done"
  else
    echo wait
  fi
}

# step_cut_plan: what remains of this version for the requested cut. A lightweight known
# done is kept in CUT_STATE as released so the summary lists it and a rerun after a failure
# half way carries on to the missing tag.
step_cut_plan() {
  local out=${1:-}
  need_path output "$out"
  local version=${VERSION:?VERSION is unset} what=${WHAT:-chart and box}
  local s5n=skip box=skip
  cut_what "$what"
  if [[ "$what" == "chart only" ]]; then
    cut_chart_alone "$version"
  fi
  if [[ "$what" != "box only" ]]; then
    s5n=$(cut_tag_plan "s5n-v${version}")
  fi
  if [[ "$what" != "chart only" ]]; then
    box=$(cut_tag_plan "box-v${version}")
  fi
  if [[ "$what" == "chart and box" && "$s5n" == "done" && "$box" == "done" ]]; then
    cut_fail "s5n-v${version} and box-v${version} are already released: raise Chart.yaml's version on the branch to cut the next release"
  fi
  if [[ "$what" == "chart only" && "$s5n" == "done" ]]; then
    cut_fail "s5n-v${version} is already released: raise Chart.yaml's version on the branch to cut the next release"
  fi
  if [[ "$what" == "box only" && "$box" == "done" ]]; then
    cut_fail "box-v${version} is already released: raise Chart.yaml's version on the branch to cut the next release"
  fi
  {
    echo "s5n=${s5n}"
    echo "box=${box}"
  } >> "$out"
  if [[ -n "${CUT_STATE:-}" ]]; then
    if [[ "$s5n" == "done" ]]; then
      printf 'released=s5n-v%s\n' "$version" >> "$CUT_STATE"
    fi
    if [[ "$box" == "done" ]]; then
      printf 'released=box-v%s\n' "$version" >> "$CUT_STATE"
    fi
  fi
  echo "cut: plan s5n=${s5n} box=${box} for ${version}"
}

# step_cut_wait_run <tag>: wait for the tag's release.yaml run to finish green. A failed or
# cancelled run stops at once with its link; an absent run is waited for, because GitHub can
# take a moment to list a run a fresh tag push started. CUT_WAIT_INTERVAL and
# CUT_WAIT_ATTEMPTS are the rehearsal's seam; the workflow uses 10s and 180 checks (30m).
step_cut_wait_run() {
  local tag=${1:-}
  : "${tag:?tag is unset}"
  local repo=${REPO:?REPO is unset}
  local interval=${CUT_WAIT_INTERVAL:-10} attempts=${CUT_WAIT_ATTEMPTS:-180}
  if [[ ! "$interval" =~ ^[0-9]+$ || ! "$attempts" =~ ^[0-9]+$ || "$attempts" -lt 1 ]]; then
    echo "cut-wait-run: CUT_WAIT_INTERVAL (${interval}) and CUT_WAIT_ATTEMPTS (${attempts}) must be non-negative integers, attempts at least 1" >&2
    exit 2
  fi
  local i=0 latest status conclusion url id
  while :; do
    i=$((i + 1))
    # One failed read in half an hour of asking is asked again.
    latest=$(cut_release_runs "$tag") || latest=""
    if [[ -n "$latest" ]]; then
      status=$(jq -r '.status // ""' <<<"$latest")
      if [[ "$status" == completed ]]; then
        conclusion=$(jq -r '.conclusion // "no conclusion"' <<<"$latest")
        id=$(jq -r '.id // ""' <<<"$latest")
        url=$(jq -r '.html_url // ""' <<<"$latest")
        if [[ "$conclusion" == success ]]; then
          echo "cut: ${tag} release run ${id} finished green"
          if [[ -n "${CUT_STATE:-}" ]]; then
            printf 'released=%s\n' "$tag" >> "$CUT_STATE"
          fi
          return 0
        fi
        cut_fail "${tag}'s release run ${id} ${conclusion}: ${url}"
      fi
    fi
    if (( i >= attempts )); then
      cut_fail "no green release run for ${tag} after ${attempts} checks: open https://github.com/${repo}/actions/workflows/release.yaml and check its runs"
    fi
    sleep "$interval"
  done
}

# step_cut_summary: the phone-readable job summary. A stop is its one reason; a completed
# cut lists the release links for what it tagged.
step_cut_summary() {
  local out=${1:-}
  need_path output "$out"
  local repo=${REPO:-swizzin/s5n} version="" reason="" tag
  local released=()
  if [[ -n "${CUT_STATE:-}" && -f "$CUT_STATE" ]]; then
    while IFS='=' read -r key value; do
      case "$key" in
        version) version=$value ;;
        reason) reason=$value ;;
        released) released+=("$value") ;;
      esac
    done < "$CUT_STATE"
  fi
  mkdir -p "$(dirname "$out")"
  {
    if [[ -n "$reason" ]]; then
      if [[ -n "$version" ]]; then
        echo "# s5n ${version} cut stopped"
      else
        echo "# Cut stopped"
      fi
      echo
      echo "$reason"
    elif (( ${#released[@]} > 0 )); then
      if [[ " ${released[*]} " == *" s5n-v"* ]]; then
        echo "# s5n ${version} released"
      else
        echo "# box ${version} released"
      fi
      echo
      for tag in "${released[@]}"; do
        case "$tag" in
          s5n-v*) echo "- chart: [${tag}](https://github.com/${repo}/releases/tag/${tag})" ;;
          box-v*) echo "- box: [${tag}](https://github.com/${repo}/releases/tag/${tag})" ;;
        esac
      done
    else
      echo "# Cut stopped"
      echo
      echo "the cut stopped without recording a reason: open the run's log"
    fi
  } > "$out"
  cat "$out"
}

case "${1:-}" in
  route) step_route "${2:-}" ;;
  verify-version) step_verify_version ;;
  annotated-tag) step_annotated_tag "${2:-}" "${3:-}" ;;
  cut-check) step_cut_check "${2:-}" ;;
  cut-ci) step_cut_ci ;;
  cut-plan) step_cut_plan "${2:-}" ;;
  cut-wait-run) step_cut_wait_run "${2:-}" ;;
  cut-summary) step_cut_summary "${2:-}" ;;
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
