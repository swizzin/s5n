#!/usr/bin/env bash
# The release rehearsal: release.yaml's s5n steps and cut.yaml's checks, run through the
# scripts the workflows themselves call (hack/release.sh) against the cases the path has
# met and the cases the guards exist for. Two bugs lived in that path until the 0.3.0 tag --
# a packaged chart rendered with no auth.edge, and a first-tag grep that ended the step
# under pipefail -- so this runs the same code, never a copy: a copy passes while the
# release fails.
#
# Every release starts from a tag push; route decides the family, version and ref from the
# pushed tag and asks origin whether it is lightweight (automatic) or annotated (a
# maintainer's), and this feeds route's own answers into the steps after it.
#
# CI runs it as test.yaml's release-rehearsal job. It needs git, go, helm, kubeconform, jq
# and python3, builds no image and touches no cluster. Tags are made and deleted only in a
# scratch clone under $TMPDIR, which has its own origin: nothing is pushed.
#
# Usage: hack/release-rehearsal.sh
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in git go helm kubeconform jq python3; do
  command -v "$tool" >/dev/null || { echo "release-rehearsal: ${tool} is not on PATH" >&2; exit 2; }
done

release="$(pwd)/hack/release.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0

# The digest a release stamps is its image build's; here it is fixed, so the render check
# has something exact to look for.
digest="sha256:$(printf 'a%.0s' {1..64})"
chart_version=$(awk '/^version:/ { print $2; exit }' charts/s5n/Chart.yaml)
auto_version="${chart_version%.*}.$(( ${chart_version##*.} + 1 ))"
# The tag fixtures name a stable release a couple of patches past the chart, and rc tags
# for its next minor, so the same cases hold as Chart.yaml moves from 0.8.x to 0.9.x.
fixture_minor="${chart_version%.*}"
fixture_patch=$(( ${chart_version##*.} + 2 ))
fixture_stable="${fixture_minor}.${fixture_patch}"
fixture_auto="${fixture_minor}.$(( fixture_patch + 1 ))"
next_minor="${fixture_minor%%.*}.$(( ${fixture_minor##*.} + 1 ))"
rc_version="${next_minor}.0-rc.1"
rc_version2="${next_minor}.0-rc.2"
stable_after_rc="${next_minor}.0"
fixture_stable_tag="s5n-v${fixture_stable}"
fixture_box_tag="box-v${fixture_stable}"

ok() { echo "== $*"; }
bad() { echo "FAIL: $*" >&2; fail=1; }

# run keeps a command's exit status ours to read: under `set -e` the assignment alone would
# end the script. Leaves $out and $rc.
run() {
  if out=$("$@" 2>&1); then rc=0; else rc=$?; fi
}

expect_ok() { # expect_ok <name> <substring of stdout> <command...>
  local name=$1 want=$2
  shift 2
  run "$@"
  if [ "$rc" -ne 0 ]; then
    printf '%s\n' "$out" >&2
    bad "$name: exit ${rc}, wanted 0"
  elif [[ "$out" != *"$want"* ]]; then
    printf '%s\n' "$out" >&2
    bad "$name: exit 0, but its output does not say '${want}'"
  else
    ok "$name"
  fi
}

expect_fail() { # expect_fail <name> <the message it must refuse with> <command...>
  local name=$1 want=$2
  shift 2
  run "$@"
  if [ "$rc" -eq 0 ]; then
    bad "$name: exit 0, wanted a refusal"
  elif [[ "$out" != *"$want"* ]]; then
    printf '%s\n' "$out" >&2
    bad "$name: exit ${rc} without the message '${want}'"
  else
    ok "$name: refused, exit ${rc}: ${want}"
  fi
}

has() { # has <name> <file> <text>
  if [ ! -f "$2" ]; then
    bad "$1: $(basename "$2") was not written"
  elif grep -qF -- "$3" "$2"; then
    ok "$1"
  else
    sed -n '1,20p' "$2" >&2 || true
    bad "$1: $(basename "$2") does not contain '${3}'"
  fi
}

hasnt() { # hasnt <name> <file> <text>
  if [ ! -f "$2" ]; then
    bad "$1: $(basename "$2") was not written"
  elif grep -qF -- "$3" "$2"; then
    bad "$1: $(basename "$2") contains '${3}'"
  else
    ok "$1"
  fi
}

has_line() { # has_line <name> <file> <the whole line>
  if [ ! -f "$2" ]; then
    bad "$1: $(basename "$2") was not written"
  elif grep -qxF -- "$3" "$2"; then
    ok "$1"
  else
    sed -n '1,20p' "$2" >&2 || true
    bad "$1: $(basename "$2") has no line '${3}'"
  fi
}

# stage_release <clone>: copy the release scripts, Go helper and Chart.yaml from this checkout,
# so a rehearsed edit is what runs in the scratch clone.
stage_release() {
  cp -p "$release" "$1/hack/release.sh"
  cp -p hack/release/*.go "$1/hack/release/"
  cp -p hack/final-version.sh "$1/hack/final-version.sh"
  cp -p charts/s5n/Chart.yaml "$1/charts/s5n/Chart.yaml"
}

# scratch_clone <dir>: a clone of this checkout with released tags cleared, ready
# for scratch tags, and this checkout's release code staged into it.
scratch_clone() {
  git clone --no-local --quiet . "$1"
  git -C "$1" remote set-url origin "$1"
  git -C "$1" tag -l 's5n-v*' | xargs -r git -C "$1" tag -d >/dev/null
  git -C "$1" tag -l 'box-v*' | xargs -r git -C "$1" tag -d >/dev/null
  git -C "$1" config user.name rehearsal
  git -C "$1" config user.email rehearsal@example.com
  stage_release "$1"
  if ! git -C "$1" diff --quiet -- charts/s5n/Chart.yaml; then
    git -C "$1" commit --quiet -m "rehearsal: this checkout's Chart.yaml" -- charts/s5n/Chart.yaml
  fi
}

# ---- a. the packaged chart ---------------------------------------------------
# Bug 1: the render check passed no values and the chart refuses to render without
# auth.edge=true, so the step died after a successful package. Stamping before packaging is
# the release's order, so the render sees the stamped copy.
echo "== a. the packaged chart"
work="$tmp/chart"
run env VERSION="$chart_version" TAG="$chart_version" DIGEST="$digest" AUTOMATED=false "$release" stamp-digest "$work"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "stamp-digest: exit ${rc}"
fi

expect_ok "a maintainer's chart version (${chart_version}) packages and renders its image by digest" \
  "packaged s5n-${chart_version}.tgz naming ghcr.io/swizzin/s5n:${chart_version}@${digest}" \
  env VERSION="$chart_version" TAG="$chart_version" DIGEST="$digest" AUTOMATED=false "$release" package-chart "$work"

# A built image is tagged with the release's own version, which is what the chart names.
run env VERSION="$auto_version" TAG="$auto_version" DIGEST="$digest" AUTOMATED=true "$release" stamp-digest "$work"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "stamp-digest (automatic): exit ${rc}"
fi
expect_ok "an automatic patch (${auto_version}) packages with --version/--app-version and renders it" \
  "packaged s5n-${auto_version}.tgz naming ghcr.io/swizzin/s5n:${auto_version}@${digest}" \
  env VERSION="$auto_version" TAG="$auto_version" DIGEST="$digest" AUTOMATED=true "$release" package-chart "$work"

# ---- b and c. the tag states, in a scratch clone -----------------------------
# The scripts ask git what the tags are, so the cases are made where the tags are: a clone
# of this checkout whose origin is itself, so a fetch cannot pull a released tag back in.
echo "== b, c. tag states in a scratch clone"
clone="$tmp/clone"
scratch_clone "$clone"

# b.1: no s5n-v* tag at all -- the --all branch, the first release's body. No workflow run
# reaches this state (ci.yaml creates the tag before it calls), so the empty body here is
# recorded, not fixed; b.2 proves the lists when the tag is there.
body="$tmp/body-none.md"
expect_ok "notes: no s5n-v* tag at all takes the --all branch" \
  "The first s5n release: every image and platform pin it ships." \
  env VERSION="$chart_version" IMAGE_TAG="$chart_version" IMAGE_BUILD=true "$clone/hack/release.sh" notes "$body"
hasnt "notes: no tag -- not the diff body" "$body" "that moved since"

# b.2: only the tag being released (bug 2 for notes): grep prints nothing, and with the fix
# the step reaches the --all branch instead of ending.
git -C "$clone" tag "s5n-v${chart_version}"
body="$tmp/body-first.md"
expect_ok "notes: the tag being released is the only s5n-v* tag" "The first s5n release:" \
  env VERSION="$chart_version" IMAGE_TAG="$chart_version" IMAGE_BUILD=true "$clone/hack/release.sh" notes "$body"
has "notes: first tag -- the --all body, not an empty diff" "$body" "- qbittorrent: ghcr.io/swizzin/qbittorrent:"
has "notes: first tag -- the platform pins are listed too" "$body" "### Platform pins"

# b.3: a previous tag present -- the diff body. One variant's digest moves in the clone, so
# the body has something specific to name and everything else has to stay out.
python3 - "$clone/charts/s5n/variants.yaml" <<'PY'
import sys

path = sys.argv[1]
text = open(path).read()
start = text.index("qbittorrent:")
digest_at = text.index("digest: ", start)
line_end = text.index("\n", digest_at)
open(path, "w").write(text[:digest_at] + 'digest: sha256:' + "b" * 64 + text[line_end:])
PY
git -C "$clone" commit --quiet -am "rehearsal: one variant's digest moves"
git -C "$clone" tag "s5n-v${auto_version}"
body="$tmp/body-diff.md"
expect_ok "notes: a previous tag gives the diff body" "### App images that moved since s5n-v${chart_version}" \
  env VERSION="$auto_version" IMAGE_TAG="$auto_version" IMAGE_BUILD=true "$clone/hack/release.sh" notes "$body"
has "notes: the diff body names the app that moved" "$body" "- qbittorrent: "
hasnt "notes: the diff body is not the first-release body" "$body" "The first s5n release"
hasnt "notes: the diff body lists only what moved" "$body" "- sonarr: "

# c. the version check. Back to one previous tag by this point, so the automatic cases have
# exactly one tag to be one patch above.
git -C "$clone" tag -d "s5n-v${auto_version}" >/dev/null

expect_ok "version check: a maintainer's tag equal to Chart.yaml passes" "releasing s5n ${chart_version}" \
  env VERSION="$chart_version" AUTOMATED=false "$clone/hack/release.sh" verify-version

expect_fail "version check: a maintainer's tag that is not Chart.yaml's is refused" \
  "charts/s5n/Chart.yaml version is ${chart_version}, but the tag is s5n-v9.9.9: bump the chart in the commit you tag" \
  env VERSION=9.9.9 AUTOMATED=false "$clone/hack/release.sh" verify-version

expect_ok "version check: one patch above the previous tag passes" "releasing s5n ${auto_version}" \
  env VERSION="$auto_version" AUTOMATED=true "$clone/hack/release.sh" verify-version

two_patch="${chart_version%.*}.$(( ${chart_version##*.} + 2 ))"
expect_fail "version check: two patches above the previous tag is refused" \
  "the automatic version ${two_patch} is not one patch above ${chart_version} (want ${auto_version})" \
  env VERSION="$two_patch" AUTOMATED=true "$clone/hack/release.sh" verify-version

expect_fail "version check: another major.minor than the chart's is refused" \
  "the automatic version 9.9.0 is not ${chart_version%.*}.x, charts/s5n/Chart.yaml's major.minor" \
  env VERSION=9.9.0 AUTOMATED=true "$clone/hack/release.sh" verify-version

older="$tmp/clone-older"
scratch_clone "$older"
git -C "$older" tag --list 's5n-v*' | xargs -r git -C "$older" tag -d >/dev/null
sed -i 's/^metallb: *"\{0,1\}[^" #]*"\{0,1\}/metallb: "99.0.0"/' "$older/charts/s5n/platform.yaml"
git -C "$older" commit --quiet -am "rehearsal: stable has a newer MetalLB"
git -C "$older" tag s5n-v0.0.1
git -C "$older" revert --no-edit HEAD >/dev/null
expect_fail "version check: a maintainer's tag with an older pin than stable is refused" \
  "older than s5n-v0.0.1, so updating would downgrade them: metallb 99.0.0" \
  env VERSION="$chart_version" AUTOMATED=false "$older/hack/release.sh" verify-version

# c.6: the automatic release whose tag is the only s5n-v* tag (bug 2 for the version check):
# without the fix it ended at the assignment, silently.
git -C "$clone" tag -d "s5n-v${chart_version}" >/dev/null
git -C "$clone" tag "s5n-v${auto_version}"
expect_fail "version check: the tag being released is the only one -- says why" \
  "no previous s5n-v* tag for ${auto_version} to be one patch above" \
  env VERSION="$auto_version" AUTOMATED=true "$clone/hack/release.sh" verify-version

# c.7: no s5n-v* tag at all: the same message, said out loud rather than dying on grep.
git -C "$clone" tag -d "s5n-v${auto_version}" >/dev/null
expect_fail "version check: no s5n-v* tag at all -- says why" \
  "no previous s5n-v* tag for ${auto_version} to be one patch above" \
  env VERSION="$auto_version" AUTOMATED=true "$clone/hack/release.sh" verify-version

# c.8: the version matches and appVersion has drifted, which would tag an image the chart
# does not name.
python3 - "$clone/charts/s5n/Chart.yaml" <<'PY'
import sys

path = sys.argv[1]
lines = open(path).read().splitlines(keepends=True)
for i, line in enumerate(lines):
    if line.startswith("appVersion:"):
        lines[i] = 'appVersion: "9.9.9"\n'
open(path, "w").write("".join(lines))
PY
git -C "$clone" commit --quiet -am "rehearsal: appVersion drifts from version"
expect_fail "version check: a maintainer's tag equal to the version but not appVersion is refused" \
  "charts/s5n/Chart.yaml appVersion is 9.9.9, but the tag is s5n-v${chart_version}: the image tag and the chart's appVersion are the same version" \
  env VERSION="$chart_version" AUTOMATED=false "$clone/hack/release.sh" verify-version

# ---- d. route: a lightweight automatic tag or a maintainer's annotated one ----------
# route asks origin whether the pushed tag is lightweight (automatic) or annotated (the
# maintainer's); actions/checkout can hand the job a commit for an annotated tag, so the
# local ref is not the answer. route's own answer then drives the next two steps, so the
# automatic path is not hand-set.
echo "== d. route"
rclone="$tmp/clone-route"
scratch_clone "$rclone"
# The previous release, so the automatic version route reports has a tag above it, and
# one annotated maintainer tag for the maintainer cases.
git -C "$rclone" tag -a "s5n-v${chart_version}" -m "s5n ${chart_version}"
git -C "$rclone" tag "s5n-v${auto_version}"
git -C "$rclone" tag -a "box-v${chart_version}" -m "box ${chart_version}"
git -C "$rclone" tag "box-v${auto_version}"
route_dir="$tmp/route"
mkdir -p "$route_dir"

tag_out="$route_dir/annotated.out"
expect_ok "route: a maintainer's annotated s5n tag is not automated" \
  "family=s5n version=${chart_version} ref=refs/tags/s5n-v${chart_version}" \
  env REF_NAME="s5n-v${chart_version}" REF="refs/tags/s5n-v${chart_version}" \
  "$rclone/hack/release.sh" route "$tag_out"
has_line "route: an annotated tag is a maintainer's release" "$tag_out" "automated=false"
has_line "route: an annotated stable tag is not a prerelease" "$tag_out" "prerelease=false"

auto_out="$route_dir/auto.out"
expect_ok "route: a lightweight s5n tag is the automatic release at the pushed tag" \
  "family=s5n version=${auto_version} ref=refs/tags/s5n-v${auto_version}" \
  env REF_NAME="s5n-v${auto_version}" REF="refs/tags/s5n-v${auto_version}" \
  "$rclone/hack/release.sh" route "$auto_out"
has_line "route: a lightweight tag is automated" "$auto_out" "automated=true"
has_line "route: an automatic stable tag is not a prerelease" "$auto_out" "prerelease=false"

box_out="$route_dir/box.out"
expect_ok "route: a box tag is the box family at the pushed tag" \
  "family=box version=${chart_version} ref=refs/tags/box-v${chart_version}" \
  env REF_NAME="box-v${chart_version}" REF="refs/tags/box-v${chart_version}" "$rclone/hack/release.sh" route "$box_out"
has "route: an annotated box tag is not automated" "$box_out" "automated=false"
has_line "route: a stable box tag is not a prerelease" "$box_out" "prerelease=false"

expect_fail "route: a lightweight box-v* tag is refused" \
  "a lightweight box-v* tag is refused" \
  env REF_NAME="box-v${auto_version}" REF="refs/tags/box-v${auto_version}" \
  "$rclone/hack/release.sh" route "$route_dir/box-auto.out"

expect_fail "route: a tag that is neither family is refused" \
  "tag v0.2.0 is neither s5n-v* nor box-v*" \
  env REF_NAME=v0.2.0 REF=refs/tags/v0.2.0 "$rclone/hack/release.sh" route "$route_dir/neither.out"

expect_fail "route: a version that is not <major>.<minor>.<patch> is refused" \
  "version '0.3': a release version is <major>.<minor>.<patch>" \
  env REF_NAME=s5n-v0.3 REF=refs/tags/s5n-v0.3 "$rclone/hack/release.sh" route "$route_dir/badversion.out"

expect_fail "route: a tag not on origin is refused" \
  "tag s5n-v9.9.9 is not on origin" \
  env REF_NAME=s5n-v9.9.9 REF=refs/tags/s5n-v9.9.9 "$rclone/hack/release.sh" route "$route_dir/missing.out"

# route's answer, read the way the workflow reads its outputs, drives the two steps the
# automatic path runs after it.
called_version=$(sed -n 's/^version=//p' "$auto_out" || true)
called_automated=$(sed -n 's/^automated=//p' "$auto_out" || true)
expect_ok "route -> verify-version: the automatic version route reported (${called_version}) is one patch above ${chart_version}" \
  "releasing s5n ${called_version}" \
  env VERSION="$called_version" AUTOMATED="$called_automated" "$rclone/hack/release.sh" verify-version

work="$tmp/route-chart"
run env VERSION="$called_version" TAG="$called_version" DIGEST="$digest" AUTOMATED="$called_automated" "$rclone/hack/release.sh" stamp-digest "$work"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "route -> stamp-digest: exit ${rc}"
fi
expect_ok "route -> package-chart: the automatic chart is packaged at ${called_version} and renders it" \
  "packaged s5n-${called_version}.tgz naming ghcr.io/swizzin/s5n:${called_version}@${digest}" \
  env VERSION="$called_version" TAG="$called_version" DIGEST="$digest" AUTOMATED="$called_automated" \
  "$rclone/hack/release.sh" package-chart "$work"

# A wrong tag type stops: an annotated tag (maintainer's) carrying the automatic version
# reaches verify-version's maintainer rule, which refuses it because Chart.yaml differs.
git -C "$rclone" tag -a "s5n-v${fixture_auto}" -m "s5n ${fixture_auto}"
wrong_out="$route_dir/wrong-type.out"
expect_ok "route: an annotated tag with a Chart.yaml-different version is a maintainer's tag" \
  "family=s5n version=${fixture_auto} ref=refs/tags/s5n-v${fixture_auto}" \
  env REF_NAME="s5n-v${fixture_auto}" REF="refs/tags/s5n-v${fixture_auto}" \
  "$rclone/hack/release.sh" route "$wrong_out"
wrong_automated=$(sed -n 's/^automated=//p' "$wrong_out" || true)
expect_fail "route -> verify-version: a maintainer's tag that is not Chart.yaml's version is refused" \
  "charts/s5n/Chart.yaml version is ${chart_version}, but the tag is s5n-v${fixture_auto}: bump the chart in the commit you tag" \
  env VERSION="${fixture_auto}" AUTOMATED="$wrong_automated" "$rclone/hack/release.sh" verify-version

# ---- e. the signed checksums -------------------------------------------------
# box verifies the signature over sha256sums.txt before it replaces itself and refuses a
# release it cannot verify, so a box release without one reaches no host. The step is
# rehearsed through hack/release.sh with a throwaway key, verified by the code box runs
# (hack/sign verify imports internal/selfupdate).
#
# It signs in a clone, because sign refuses a seed whose public half is not the committed
# key and that file is empty on purpose. The clone gets this checkout's release.sh, hack/sign
# and internal/selfupdate, so an edit is what is rehearsed.
echo "== e. the signed checksums"
sclone="$tmp/clone-sign"
scratch_clone "$sclone"
cp -p hack/sign/main.go "$sclone/hack/sign/main.go"
cp -p internal/selfupdate/*.go "$sclone/internal/selfupdate/"
cp -p internal/release/signature.go "$sclone/internal/release/"

# signcmd runs hack/sign where the release runs it: from the replica's root, so the
# signing.pub it reads is the one a box built there would embed. Built once rather than run
# with `go run`, whose "go: downloading" lines would land in keygen's output.
signbin="$tmp/sign"
( cd "$sclone" && go build -o "$signbin" ./hack/sign ) || { echo "building hack/sign failed" >&2; exit 1; }
signcmd() {
  ( cd "$sclone" && "$signbin" "$@" )
}

dist="$tmp/dist"
mkdir -p "$dist"
sums_digest=$(printf 'a%.0s' {1..64})
printf '%s  box-linux-amd64\n' "$sums_digest" > "$dist/sha256sums.txt"
box_version=0.5.0
box_version_next=0.5.1
published="$sclone/internal/selfupdate/signing.pub"
key="$tmp/signing.key"
run signcmd keygen "$key"
if [ "$rc" -ne 0 ]; then
  bad "keygen: exit ${rc}: ${out}"
else
# What keygen prints is what the maintainer commits; here it is the release's key for the
# length of this run.
  printf '%s\n' "$out" > "$tmp/signing.pub"
  cp "$tmp/signing.pub" "$published"
  ok "keygen: the throwaway public key is committed in the replica's signing.pub"
fi
seed=$(cat "$key" 2>/dev/null || true)

expect_ok "sign-sums signs the checksums the release publishes" "signed sha256sums.txt for box-v${box_version}" \
  env BOX_SIGNING_KEY="$seed" VERSION="$box_version" "$sclone/hack/release.sh" sign-sums "$dist"
expect_ok "the signature is one box accepts" "sha256sums.txt: signature ok for box-v${box_version}" \
  signcmd verify "$box_version" "$dist/sha256sums.txt" "$published"
expect_fail "sign-sums refuses an empty key instead of publishing an unsigned release" \
  "BOX_SIGNING_KEY is empty" \
  env BOX_SIGNING_KEY= VERSION="$box_version" "$sclone/hack/release.sh" sign-sums "$dist"

# F1: the signed message names the release, so an older release's signature cannot ride
# under a newer tag even with identical bytes.
expect_fail "a signature made for box-v${box_version} does not verify as box-v${box_version_next}" \
  "does not verify" \
  signcmd verify "$box_version_next" "$dist/sha256sums.txt" "$published"

# F2: a seed whose public half is not the committed key makes boxes that can never verify
# another release, so signing refuses and names both keys.
other_key="$tmp/other.key"
run signcmd keygen "$other_key"
if [ "$rc" -ne 0 ]; then
  bad "keygen for the mismatched case: exit ${rc}: ${out}"
fi
other_seed=$(cat "$other_key" 2>/dev/null || true)
expect_fail "sign-sums refuses a seed that is not the committed key's" \
  "BOX_SIGNING_KEY signs as" \
  env BOX_SIGNING_KEY="$other_seed" VERSION="$box_version" "$sclone/hack/release.sh" sign-sums "$dist"

# An empty committed key is its own sentence: it is a step not taken, not a wrong key.
: > "$published"
expect_fail "sign-sums refuses to sign while signing.pub is empty" \
  "commit the public key first" \
  env BOX_SIGNING_KEY="$seed" VERSION="$box_version" "$sclone/hack/release.sh" sign-sums "$dist"
cp "$tmp/signing.pub" "$published"

# A checksum changed after signing is a different release, and the verifier says so.
cp "$dist/sha256sums.txt" "$tmp/tampered.txt"
cp "$dist/sha256sums.txt.sig" "$tmp/tampered.txt.sig"
sed -i 's/^a/b/' "$tmp/tampered.txt"
expect_fail "a checksum edited after signing does not verify" "does not verify" \
  signcmd verify "$box_version" "$tmp/tampered.txt" "$published"

# The committed file is empty until the maintainer fills it in, and box's build must not
# need it to be a key: that box refuses to update itself and says so, not a compile error.
expect_ok "box builds with the committed signing.pub still empty" "" \
  go build -o "$tmp/box" ./cmd/box

# Signing is only half of it: the asset has to be uploaded, the secret wired up, and the
# step given the version it signs for, or every box built from this release cannot update.
has "release.yaml uploads the signature with the release's other assets" \
  .github/workflows/release.yaml "dist/sha256sums.txt.sig"
has "release.yaml gives the signing step the release's secret" \
  .github/workflows/release.yaml "secrets.BOX_SIGNING_KEY"
run python3 -c 'import sys
text = open(sys.argv[1]).read()
step = text.split("secrets.BOX_SIGNING_KEY", 1)[1].split("hack/release.sh sign-sums", 1)[0]
sys.exit(0 if "needs.route.outputs.version" in step else 1)' .github/workflows/release.yaml
if [ "$rc" -eq 0 ]; then
  ok "release.yaml gives the signing step the version it signs for"
else
  bad "release.yaml does not give the signing step needs.route.outputs.version: sign-sums refuses without one"
fi

# ---- f. the chart's signature ------------------------------------------------
# box resolves a chart's tag to a digest, checks the signature the chart's s5n-v<version>
# release publishes over that digest, and pulls by it: a spec naming only a tag installs
# whatever the tag points at when the pull runs.
echo "== f. the chart's signature"
signed="$tmp/signed"
chart_digest="sha256:$(printf 'c%.0s' {1..64})"
expect_ok "sign-chart signs the chart's digest for its release" "signed chart.sig for s5n-v${chart_version}" \
  env BOX_SIGNING_KEY="$seed" VERSION="$chart_version" CHART_DIGEST="$chart_digest" \
  "$sclone/hack/release.sh" sign-chart "$signed"
expect_ok "the chart's signature is one box accepts" "chart.sig: signature ok for s5n-v${chart_version}" \
  signcmd verify-chart "$chart_version" "$chart_digest" "$signed/chart.sig" "$published"
expect_fail "the chart's signature does not verify as another release's" "does not verify" \
  signcmd verify-chart "$auto_version" "$chart_digest" "$signed/chart.sig" "$published"
expect_fail "sign-chart refuses something that is not a digest instead of signing it" \
  "not a chart's manifest digest" \
  env BOX_SIGNING_KEY="$seed" VERSION="$chart_version" CHART_DIGEST="$chart_version" \
  "$sclone/hack/release.sh" sign-chart "$tmp/signed-bad"

# Signing a chart that is already published reads its digest from the registry: a manifest
# digest cannot be computed from a local archive, and the tag is the only thing that says
# which bytes a host would pull now.
portfile="$tmp/registry.port"
python3 - "$portfile" "$chart_digest" <<'PY' &
import http.server
import json
import sys

portfile, digest = sys.argv[1], sys.argv[2]


class Registry(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = b"{}"
        if self.path.startswith("/token"):
            body = json.dumps({"token": "rehearsal"}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
        elif self.path.startswith("/v2/") and "/manifests/" in self.path:
            self.send_response(200)
            self.send_header("Docker-Content-Digest", digest)
        else:
            body = b""
            self.send_response(404)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


server = http.server.HTTPServer(("127.0.0.1", 0), Registry)
open(portfile, "w").write(str(server.server_address[1]))
server.serve_forever()
PY
fake_pid=$!
for _ in $(seq 1 100); do
  [ -s "$portfile" ] && break
  sleep 0.05
done
if [ ! -s "$portfile" ]; then
  bad "the rehearsal's registry never started"
fi
digest_out="$tmp/digest.txt"
expect_ok "chart-digest reads the digest a published tag points at now" "digest=${chart_digest}" \
  env VERSION="$chart_version" CHART_REPO="oci://127.0.0.1:$(cat "$portfile")/charts" \
  "$release" chart-digest "$digest_out"
has "chart-digest writes the line the workflow reads back" "$digest_out" "digest=${chart_digest}"
kill "$fake_pid" 2>/dev/null || true

# The release has to sign the chart and upload the asset, or every box refuses the chart it
# publishes: the asset's name is box's, so it is read out of the code box is built from.
chart_asset=$(sed -n 's/^const ChartSignatureAsset = "\(.*\)"$/\1/p' internal/release/signature.go)
has "release.yaml uploads the chart's signature the release job signs" \
  .github/workflows/release.yaml "hack/release.sh sign-chart"
has "release.yaml uploads the asset name box fetches" \
  .github/workflows/release.yaml "${chart_asset}"
has "release.yaml gives the chart's signing step the release's secret" \
  .github/workflows/release.yaml "secrets.BOX_SIGNING_KEY"
run python3 -c 'import sys
text = open(sys.argv[1]).read()
at = text.index("hack/release.sh sign-chart")
window = text[max(0, at - 1500):at]
sys.exit(0 if "CHART_DIGEST" in window else 1)' .github/workflows/release.yaml
if [ "$rc" -eq 0 ]; then
  ok "release.yaml gives the chart's signing step the digest to sign"
else
  bad "release.yaml does not give the chart's signing step a CHART_DIGEST: sign-chart refuses without one"
fi

# The call path is gone: every release starts from a tag push. ci.yaml's release job tags
# with the tagger app's token at the pin k0s-sums uses, from the release-signing
# environment's secrets, and GITHUB_TOKEN stays read-only.
hasnt "release.yaml has no workflow_call trigger" .github/workflows/release.yaml "workflow_call:"
hasnt "ci.yaml does not call release.yaml" .github/workflows/ci.yaml "uses: ./.github/workflows/release.yaml"
app_pin=$(sed -n 's/.*actions\/create-github-app-token@\([0-9a-f]\{40\}\).*/\1/p' .github/workflows/k0s-sums.yaml | head -1)
if [[ -n "$app_pin" ]]; then
  has "ci.yaml mints the tagger's token at k0s-sums's action pin" \
    .github/workflows/ci.yaml "actions/create-github-app-token@${app_pin}"
  has "cut.yaml mints the tagger's token at k0s-sums's action pin" \
    .github/workflows/cut.yaml "actions/create-github-app-token@${app_pin}"
else
  bad "k0s-sums.yaml has no create-github-app-token pin to match"
fi
has "ci.yaml reads the tagger's client id from secrets" .github/workflows/ci.yaml "client-id: \${{ secrets.TAGGER_CLIENT_ID }}"
has "ci.yaml reads the tagger's private key from secrets" .github/workflows/ci.yaml "private-key: \${{ secrets.TAGGER_PRIVATE_KEY }}"
has "ci.yaml asks the tagger token only for contents write" .github/workflows/ci.yaml "permission-contents: write"
awk '/^  release:/ { on = 1; next } on && /^  [^ #]/ { exit } on' .github/workflows/ci.yaml >"$tmp/ci-release.yaml"
has_line "ci.yaml's release job uses the release-signing environment" \
  "$tmp/ci-release.yaml" "    environment: release-signing"
has_line "ci.yaml's release job leaves GITHUB_TOKEN contents read-only" \
  "$tmp/ci-release.yaml" "      contents: read"
hasnt "ci.yaml's release job grants GITHUB_TOKEN no write" \
  "$tmp/ci-release.yaml" "      contents: write"

awk '/^  ci-passed:/ { on = 1; next } on && /^  [^ #]/ { exit } on' .github/workflows/ci.yaml >"$tmp/ci-passed.yaml"
has_line "ci-passed reads the test workflow" "$tmp/ci-passed.yaml" "    needs: [test]"
has_line "ci-passed runs when the tests fail or are cancelled" "$tmp/ci-passed.yaml" "    if: always()"
sed -n '/^        run: |$/,$ { /^        run: |$/d; s/^          //p; }' "$tmp/ci-passed.yaml" >"$tmp/ci-passed.sh"
for result in success failure cancelled skipped ''; do
  rc=0
  RESULT=$result bash -e "$tmp/ci-passed.sh" >/dev/null 2>&1 || rc=$?
  if { [ "$result" = success ] && [ "$rc" = 0 ]; } || { [ "$result" != success ] && [ "$rc" != 0 ]; }; then
    ok "ci-passed on '${result}': exit ${rc}"
  else
    bad "ci-passed on '${result}': exit ${rc}"
  fi
done

# ---- g. an image that did not change is not rebuilt ---------------------------
# The image runs as an init container in most apps, so a release that rebuilt one with no
# changed input restarted all of them. The inputs are one hash; the plan names the previous
# release's tag and digest while that hash holds, and builds otherwise.
echo "== g. the s5n image is built only when its inputs changed"
inputs=$("$release" image-inputs)
if [[ "$inputs" =~ ^[0-9a-f]{64}$ ]]; then
  ok "image-inputs: one sha256"
else
  bad "image-inputs: '${inputs}' is not a sha256"
fi
again=$("$release" image-inputs)
if [ "$inputs" = "$again" ]; then
  ok "image-inputs: two runs agree"
else
  bad "image-inputs: two runs disagree (${inputs} and ${again})"
fi

# The file cases are made in a clone: what moves there is a checkout's content, never the
# tree this rehearsal runs in. Its hashes are compared with each other, so an edit this
# checkout has not committed yet is still the baseline.
iclone="$tmp/clone-image"
scratch_clone "$iclone"
base=$("$iclone/hack/release.sh" image-inputs)

# The same bytes at another path hash the same: no absolute path is in the hash.
elsewhere="$tmp/clone-image-elsewhere"
cp -a "$iclone" "$elsewhere"
moved_hash=$("$elsewhere/hack/release.sh" image-inputs)
if [ "$base" = "$moved_hash" ]; then
  ok "image-inputs: a checkout in another directory hashes the same"
else
  bad "image-inputs: the same tree at another path hashed ${moved_hash}, not ${base}"
fi

# moved <name> <expect: changes|holds> <path>: hash the clone, then put that file back. Only
# the file, so the clone keeps this checkout's release.sh.
moved() {
  local name=$1 expect=$2 path=$3 hash
  hash=$("$iclone/hack/release.sh" image-inputs)
  if { [ "$expect" = changes ] && [ "$hash" != "$base" ]; } ||
    { [ "$expect" = holds ] && [ "$hash" = "$base" ]; }; then
    ok "$name"
  else
    bad "$name: image-inputs ${hash}, and the case expected it to ${expect}"
  fi
  git -C "$iclone" checkout -- "$path"
}

dep=$(cd "$iclone" && go list -f '{{.Dir}}/{{index .GoFiles 0}}' ./internal/wiring)
printf '\n// rehearsal: a dependency of cmd/s5n moves\n' >> "$dep"
moved "image-inputs: a cmd/s5n dependency's .go file changes it" changes "$dep"

printf '\n# rehearsal: the Dockerfile moves\n' >> "$iclone/Dockerfile"
moved "image-inputs: the Dockerfile changes it" changes "$iclone/Dockerfile"

# A go line the toolchain already satisfies: raising it would need a download this
# rehearsal has no reason to make.
python3 - "$iclone/go.mod" <<'PY'
import re
import sys

path = sys.argv[1]
text = open(path).read()
m = re.search(r"^go (\d+)\.(\d+)(\.\d+)?$", text, re.M)
if not m or int(m.group(2)) < 1:
    sys.exit("go.mod: no go line this rehearsal can lower")
text = text[: m.start()] + "go %s.%d.0" % (m.group(1), int(m.group(2)) - 1) + text[m.end() :]
open(path, "w").write(text)
PY
moved "image-inputs: go.mod's go line changes it" changes "$iclone/go.mod"

boxonly=$(cd "$iclone" && go list -f '{{.Dir}}/{{index .GoFiles 0}}' ./internal/update)
printf '\n// rehearsal: a package box alone links moves\n' >> "$boxonly"
moved "image-inputs: a box-only package does not change it" holds "$boxonly"

# A module nothing in cmd/s5n imports: the require list moves, no download happens.
python3 - "$iclone/go.mod" <<'PY'
import sys

path = sys.argv[1]
text = open(path).read()
text = text.replace("require (\n", "require (\n\texample.com/unused v0.0.1 // indirect\n", 1)
open(path, "w").write(text)
PY
moved "image-inputs: a go.mod require does not change it" holds "$iclone/go.mod"

# image-plan: the reuse decision. PREV_* are the workflow's registry reads; one that is
# missing or unreadable builds, which is always a correct release.
plan="$tmp/plan-reuse.txt"
run env VERSION="$auto_version" PREV_TAG="$chart_version" PREV_DIGEST="$digest" PREV_INPUTS="$inputs" \
  "$release" image-plan "$plan"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "image-plan: exit ${rc}"
fi
has_line "image-plan: equal inputs do not build" "$plan" "build=false"
has_line "image-plan: the image it names is the previous release's tag" "$plan" "tag=${chart_version}"
has_line "image-plan: the digest it names is the previous image's" "$plan" "digest=${digest}"
has_line "image-plan: it reports the inputs it decided on" "$plan" "inputs=${inputs}"

plan="$tmp/plan-changed.txt"
run env VERSION="$auto_version" PREV_TAG="$chart_version" PREV_DIGEST="$digest" \
  PREV_INPUTS="$(printf 'f%.0s' {1..64})" "$release" image-plan "$plan"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "image-plan (moved inputs): exit ${rc}"
fi
has_line "image-plan: inputs that moved build" "$plan" "build=true"
has_line "image-plan: a built image takes this release's version" "$plan" "tag=${auto_version}"
has_line "image-plan: a built image names no digest" "$plan" "digest="

plan="$tmp/plan-nolabel.txt"
run env VERSION="$auto_version" PREV_TAG="$chart_version" PREV_DIGEST="$digest" PREV_INPUTS= \
  "$release" image-plan "$plan"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "image-plan (no label): exit ${rc}"
fi
has_line "image-plan: an image from before this change has no label and builds" "$plan" "build=true"

plan="$tmp/plan-baddigest.txt"
run env VERSION="$auto_version" PREV_TAG="$chart_version" PREV_DIGEST="$chart_version" PREV_INPUTS="$inputs" \
  "$release" image-plan "$plan"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "image-plan (bad digest): exit ${rc}"
fi
has_line "image-plan: a digest that is not a sha256 builds" "$plan" "build=true"

plan="$tmp/plan-notag.txt"
run env VERSION="$auto_version" PREV_TAG= PREV_DIGEST="$digest" PREV_INPUTS="$inputs" \
  "$release" image-plan "$plan"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "image-plan (no previous tag): exit ${rc}"
fi
has_line "image-plan: with no previous release it builds" "$plan" "build=true"

# The chart of a reused release names the image it did not build: the tag and digest the
# previous release published.
reuse="$tmp/reuse-chart"
run env VERSION="$auto_version" TAG="$chart_version" DIGEST="$digest" AUTOMATED=true "$release" stamp-digest "$reuse"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "stamp-digest (reused image): exit ${rc}"
fi
expect_ok "the chart of a reused release names the previous image's tag and digest" \
  "packaged s5n-${auto_version}.tgz naming ghcr.io/swizzin/s5n:${chart_version}@${digest}" \
  env VERSION="$auto_version" TAG="$chart_version" DIGEST="$digest" AUTOMATED=true \
  "$release" package-chart "$reuse"

# The next release reads that chart back as `helm pull --untar` leaves it.
unpacked="$tmp/reuse-unpacked"
mkdir -p "$unpacked"
tar -xzf "$reuse/dist/s5n-${auto_version}.tgz" -C "$unpacked"
expect_ok "previous-image: a published chart's tag" "tag=${chart_version}" \
  "$release" previous-image "$unpacked/s5n"
expect_ok "previous-image: a published chart's digest" "digest=${digest}" \
  "$release" previous-image "$unpacked/s5n"
# shellcheck disable=SC2016 # a literal to find in the workflow, not an expansion
has "release.yaml reads the previous image where helm pull --untar leaves the chart" \
  .github/workflows/release.yaml 'hack/release.sh previous-image "$dir/s5n"'

body="$tmp/body-image.md"
expect_ok "notes: a built image leads the body" "s5n image: ${chart_version} (rebuilt)" \
  env VERSION="$chart_version" IMAGE_TAG="$chart_version" IMAGE_BUILD=true "$clone/hack/release.sh" notes "$body"
body="$tmp/body-image-since.md"
expect_ok "notes: a reused image names the release it is unchanged since" \
  "s5n image: ${chart_version}, unchanged since 0.1.0" \
  env VERSION="$auto_version" IMAGE_TAG="$chart_version" IMAGE_PREVIOUS=0.1.0 IMAGE_BUILD=false \
  "$clone/hack/release.sh" notes "$body"

# The workflow is the only place the registry reads happen, so what it must pass on is
# checked here: a release that lost one of these names the wrong image in its chart.
has "release.yaml labels the image with its inputs" \
  .github/workflows/release.yaml "org.swizzin.s5n.inputs="
# shellcheck disable=SC2016 # a literal to find in the workflow, not an expansion
has "release.yaml gives the plan the previous release's tag, digest and inputs" \
  .github/workflows/release.yaml 'PREV_INPUTS: ${{ steps.previous.outputs.inputs }}'
has "release.yaml stamps the chart with the tag the plan named" \
  .github/workflows/release.yaml "          TAG: \${{ needs.s5n-image.outputs.tag }}"
# shellcheck disable=SC2016 # a literal to find in the workflow, not an expansion
has "release.yaml gives the release body the image it names" \
  .github/workflows/release.yaml 'IMAGE_TAG: ${{ needs.s5n-image.outputs.tag }}'

# The chart's two floors are checked, not remembered (Chart.yaml's annotations, docs/box.md
# "A minimum box version"): upgrade-from against the release the e2e's upgrade scenario
# installs, and min-box by running the box it names against this release's catalog. This is
# hack/release floors, the command a maintainer runs at a cut.
echo "== h. the chart's version floors"
upgrade_from=$(sed -n 's/^  box\.s5n\/upgrade-from: "\(.*\)"$/\1/p' charts/s5n/Chart.yaml)
expect_ok "floors: the chart's upgrade-from (${upgrade_from}) is the e2e's UPGRADE_FROM" \
  "upgrade-from ${upgrade_from} is the e2e's UPGRADE_FROM" go run ./hack/release floors

# ---- i. prerelease tags, routing and publishing -----------------------------
echo "== i. prerelease tags"

# route: an annotated rc is a maintainer's prerelease, and a lightweight prerelease is an
# automatic release and is refused.
git -C "$rclone" tag -a "s5n-v${rc_version}" -m "s5n ${rc_version}"
rc_route_out="$route_dir/rc.out"
expect_ok "route: a maintainer's annotated s5n rc tag is a prerelease at the pushed tag" \
  "family=s5n version=${rc_version} ref=refs/tags/s5n-v${rc_version}" \
  env REF_NAME="s5n-v${rc_version}" REF="refs/tags/s5n-v${rc_version}" "$rclone/hack/release.sh" route "$rc_route_out"
has_line "route: an annotated s5n rc tag is not automated" "$rc_route_out" "automated=false"
has_line "route: an annotated s5n rc tag is a prerelease" "$rc_route_out" "prerelease=true"

git -C "$rclone" tag -a "box-v${rc_version}" -m "box ${rc_version}"
box_rc_out="$route_dir/box-rc.out"
expect_ok "route: a maintainer's annotated box rc tag is a prerelease at the pushed tag" \
  "family=box version=${rc_version} ref=refs/tags/box-v${rc_version}" \
  env REF_NAME="box-v${rc_version}" REF="refs/tags/box-v${rc_version}" "$rclone/hack/release.sh" route "$box_rc_out"
has_line "route: an annotated box rc tag is not automated" "$box_rc_out" "automated=false"
has_line "route: an annotated box rc tag is a prerelease" "$box_rc_out" "prerelease=true"

git -C "$rclone" tag -a "s5n-v0.9.0+build" -m "s5n 0.9.0+build"
build_out="$route_dir/build.out"
expect_ok "route: build metadata is not a prerelease" \
  "family=s5n version=0.9.0+build ref=refs/tags/s5n-v0.9.0+build" \
  env REF_NAME="s5n-v0.9.0+build" REF="refs/tags/s5n-v0.9.0+build" "$rclone/hack/release.sh" route "$build_out"
has_line "route: build metadata on an annotated tag is automated=false" "$build_out" "automated=false"
has_line "route: build metadata is not a prerelease output" "$build_out" "prerelease=false"

git -C "$rclone" tag -a "s5n-v${rc_version}+build" -m "s5n ${rc_version}+build"
rc_build="${rc_version}+build"
rc_build_out="$route_dir/rc-build.out"
expect_ok "route: an annotated rc tag with build metadata is a prerelease at the pushed tag" \
  "family=s5n version=${rc_build} ref=refs/tags/s5n-v${rc_build}" \
  env REF_NAME="s5n-v${rc_build}" REF="refs/tags/s5n-v${rc_build}" "$rclone/hack/release.sh" route "$rc_build_out"
has_line "route: an rc tag with build metadata is a prerelease" "$rc_build_out" "prerelease=true"
has_line "route: an annotated rc tag is not automated" "$rc_build_out" "automated=false"

git -C "$rclone" tag "s5n-v${rc_version}-lt"
expect_fail "route: an automatic lightweight rc is refused" \
  "version '${rc_version}-lt': a prerelease is a maintainer's annotated tag, never an automatic lightweight one" \
  env REF_NAME="s5n-v${rc_version}-lt" REF="refs/tags/s5n-v${rc_version}-lt" "$rclone/hack/release.sh" route "$route_dir/auto-rc.out"

# The rc chart's own tree: Chart.yaml and the e2e floor agree at the cut.
rcclone="$tmp/clone-rc"
scratch_clone "$rcclone"
sed -i \
  -e "s/^version: .*/version: ${rc_version}/" \
  -e "s/^appVersion: .*/appVersion: \"${rc_version}\"/" \
  -e "s/^  box\.s5n\/min-box: .*/  box.s5n\/min-box: \"${rc_version}\"/" \
  -e "s/^  box\.s5n\/upgrade-from: .*/  box.s5n\/upgrade-from: \"0.8.32\"/" \
  "$rcclone/charts/s5n/Chart.yaml"
sed -i 's/^UPGRADE_FROM=.*/UPGRADE_FROM=0.8.32/' "$rcclone/hack/e2e/scenarios/upgrade.sh"
git -C "$rcclone" commit --quiet -am "rehearsal: the rc chart"
git -C "$rcclone" tag "$fixture_stable_tag"

expect_ok "version check: a maintainer's rc tag equal to Chart.yaml passes" \
  "releasing s5n ${rc_version}" \
  env VERSION="$rc_version" AUTOMATED=false "$rcclone/hack/release.sh" verify-version

work="$tmp/rc-chart"
run env VERSION="$rc_version" TAG="$rc_version" DIGEST="$digest" AUTOMATED=false \
  "$rcclone/hack/release.sh" stamp-digest "$work"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "stamp-digest (rc): exit ${rc}"
fi
expect_ok "a prerelease chart (${rc_version}) packages, lints and renders its image by digest" \
  "packaged s5n-${rc_version}.tgz naming ghcr.io/swizzin/s5n:${rc_version}@${digest}" \
  env VERSION="$rc_version" TAG="$rc_version" DIGEST="$digest" AUTOMATED=false \
  "$rcclone/hack/release.sh" package-chart "$work"

rcfloors() { ( cd "$rcclone" && go run ./hack/release floors ); }
expect_ok "floors: the rc cut passes without a box-v${rc_version} stone tag" \
  "min-box ${rc_version} is this release's own box" rcfloors
expect_ok "floors: the rc cut's previous release is stable ${fixture_stable_tag}" \
  "within one minor of ${fixture_stable_tag}'s" rcfloors

expect_ok "final-version: the rc chart is tested as its final version" \
  "testing ${rc_version} as ${stable_after_rc}" "$rcclone/hack/final-version.sh"
has_line "final-version: the chart's version" "$rcclone/charts/s5n/Chart.yaml" "version: ${stable_after_rc}"
has_line "final-version: the chart's appVersion" "$rcclone/charts/s5n/Chart.yaml" "appVersion: \"${stable_after_rc}\""
has_line "final-version: the chart's min-box" "$rcclone/charts/s5n/Chart.yaml" "  box.s5n/min-box: \"${stable_after_rc}\""
expect_ok "final-version: a stable chart is left alone" \
  "${stable_after_rc} is not a release candidate" "$rcclone/hack/final-version.sh"

stablefloor="$tmp/clone-floor-stable"
scratch_clone "$stablefloor"
sed -i \
  -e "s/^version: .*/version: ${stable_after_rc}/" \
  -e "s/^appVersion: .*/appVersion: \"${stable_after_rc}\"/" \
  -e "s/^  box\.s5n\/min-box: .*/  box.s5n\/min-box: \"${stable_after_rc}\"/" \
  -e 's/^  box\.s5n\/upgrade-from: .*/  box.s5n\/upgrade-from: "0.8.32"/' \
  "$stablefloor/charts/s5n/Chart.yaml"
sed -i 's/^UPGRADE_FROM=.*/UPGRADE_FROM=0.8.32/' "$stablefloor/hack/e2e/scenarios/upgrade.sh"
if ! git -C "$stablefloor" diff --quiet; then
  git -C "$stablefloor" commit --quiet -am "rehearsal: the stable chart after rc tags"
fi
git -C "$stablefloor" tag "$fixture_stable_tag"
git -C "$stablefloor" tag "s5n-v${rc_version}"
git -C "$stablefloor" tag "s5n-v${rc_version2}"
git -C "$stablefloor" tag "box-v${rc_version}"
stablefloors() { ( cd "$stablefloor" && go run ./hack/release floors ); }
expect_ok "floors: the stable ${stable_after_rc} cut passes with rc tags present" \
  "min-box ${stable_after_rc} is this release's own box" stablefloors
expect_ok "floors: the stable cut's previous release is stable ${fixture_stable_tag}" \
  "within one minor of ${fixture_stable_tag}'s" stablefloors

# Signing an rc uses the same throwaway key, and signatures are bound to the version.
expect_ok "sign-chart signs the rc chart's digest for its release" \
  "signed chart.sig for s5n-v${rc_version}" \
  env BOX_SIGNING_KEY="$seed" VERSION="$rc_version" CHART_DIGEST="$chart_digest" \
  "$sclone/hack/release.sh" sign-chart "$tmp/signed-rc"
expect_ok "the rc chart's signature is one box accepts" \
  "chart.sig: signature ok for s5n-v${rc_version}" \
  signcmd verify-chart "$rc_version" "$chart_digest" "$tmp/signed-rc/chart.sig" "$published"
expect_fail "a stable chart's signature does not verify as the rc release" "does not verify" \
  signcmd verify-chart "$rc_version" "$chart_digest" "$signed/chart.sig" "$published"
expect_fail "the rc chart's signature does not verify as a stable release" "does not verify" \
  signcmd verify-chart "$chart_version" "$chart_digest" "$tmp/signed-rc/chart.sig" "$published"

rc_dist="$tmp/dist-rc"
mkdir -p "$rc_dist"
printf '%s  box-linux-amd64\n' "$sums_digest" > "$rc_dist/sha256sums.txt"
expect_ok "sign-sums signs the rc checksums under the rc tag" \
  "signed sha256sums.txt for box-v${rc_version}" \
  env BOX_SIGNING_KEY="$seed" VERSION="$rc_version" "$sclone/hack/release.sh" sign-sums "$rc_dist"
expect_ok "the rc checksums' signature is one box accepts" \
  "sha256sums.txt: signature ok for box-v${rc_version}" \
  signcmd verify "$rc_version" "$rc_dist/sha256sums.txt" "$published"
expect_fail "an rc box checksums' signature does not verify as a stable release" "does not verify" \
  signcmd verify "$box_version" "$rc_dist/sha256sums.txt" "$published"
expect_fail "a stable box checksums' signature does not verify as the rc release" "does not verify" \
  signcmd verify "$rc_version" "$dist/sha256sums.txt" "$published"

# Previous stable tag lookups with stable and rc tags present.
tagclone="$tmp/clone-tag"
scratch_clone "$tagclone"
git -C "$tagclone" tag "$fixture_stable_tag"
git -C "$tagclone" tag "$fixture_box_tag"
python3 - "$tagclone/charts/s5n/variants.yaml" <<'PY'
import sys

path = sys.argv[1]
text = open(path).read()
start = text.index("qbittorrent:")
digest_at = text.index("digest: ", start)
line_end = text.index("\n", digest_at)
open(path, "w").write(text[:digest_at] + 'digest: sha256:' + "b" * 64 + text[line_end:])
PY
git -C "$tagclone" commit --quiet -am "rehearsal: rc.1 moves qbittorrent"
git -C "$tagclone" tag "s5n-v${rc_version}"
git -C "$tagclone" tag "box-v${rc_version}"
python3 - "$tagclone/charts/s5n/variants.yaml" <<'PY'
import sys

path = sys.argv[1]
text = open(path).read()
start = text.index("sonarr:")
digest_at = text.index("digest: ", start)
line_end = text.index("\n", digest_at)
open(path, "w").write(text[:digest_at] + 'digest: sha256:' + "e" * 64 + text[line_end:])
PY
git -C "$tagclone" commit --quiet -am "rehearsal: rc.2 moves sonarr"
git -C "$tagclone" tag "s5n-v${rc_version2}"
git -C "$tagclone" tag "s5n-v-not-a-version"

prevtag() { ( cd "$tagclone" && go run ./hack/release previous-tag "$@" ); }
run prevtag --family s5n --exclude "s5n-v${rc_version2}"
if [ "$rc" -eq 0 ] && [ "$out" = "$fixture_stable_tag" ]; then
  ok "previous-tag: the sort -V trap picks stable ${fixture_stable_tag} over rc tags"
else
  bad "previous-tag: exit ${rc}, output '${out}', want ${fixture_stable_tag}"
fi
run prevtag --family box --exclude "box-v${rc_version}"
if [ "$rc" -eq 0 ] && [ "$out" = "$fixture_box_tag" ]; then
  ok "previous-tag: the box family picks stable ${fixture_box_tag} over its rc tag"
else
  bad "previous-tag(box): exit ${rc}, output '${out}', want ${fixture_box_tag}"
fi

body="$tmp/rc-notes.md"
expect_ok "notes: an rc release diffs from the last stable tag, never the previous rc" \
  "### App images that moved since ${fixture_stable_tag}" \
  env VERSION="$rc_version2" IMAGE_TAG="$rc_version2" IMAGE_BUILD=true \
  "$tagclone/hack/release.sh" notes "$body"
hasnt "notes: the rc body does not use the previous rc as its base" "$body" "since s5n-v${rc_version}"
has "notes: the rc body warns this is a release candidate" "$body" "this release candidate is prerelease software"
has "notes: the rc body names the signed binary path" "$body" "box-v${rc_version2}/box-linux-amd64"
has "notes: the rc body gives the update command" "$body" ">     sudo box update"

expect_ok "version check: an automatic release computes its patch from the stable tag, not rc tags" \
  "releasing s5n ${fixture_auto}" \
  env VERSION="$fixture_auto" AUTOMATED=true "$tagclone/hack/release.sh" verify-version
buildtag="$tmp/clone-buildtag"
scratch_clone "$buildtag"
git -C "$buildtag" tag "${fixture_stable_tag}+build.1"
expect_ok "version check: an automatic release ignores build metadata on the previous stable tag" \
  "releasing s5n ${fixture_auto}" \
  env VERSION="$fixture_auto" AUTOMATED=true "$buildtag/hack/release.sh" verify-version
expect_fail "version check: the automatic path refuses an rc version" \
  "the automatic version ${rc_version2} is a prerelease: an rc is a maintainer's tag push" \
  env VERSION="$rc_version2" AUTOMATED=true "$tagclone/hack/release.sh" verify-version

decide_tag() { ( cd "$tagclone" && go run ./hack/release decide ) 2>/dev/null; }
run decide_tag
if [ "$rc" -eq 0 ] && [[ "$out" == *$'release=true\nversion='"${fixture_auto}"$'\nsince='"${fixture_stable_tag}"$'\n'* ]] && [[ "$out" != *"rc."* ]]; then
  ok "decide: after rc tags it releases ${fixture_auto} since the stable ${fixture_stable_tag}"
else
  bad "decide after rc tags: exit ${rc}, output '${out}'"
fi

inputs=$("$tagclone/hack/release.sh" image-inputs)
prev_stable=$(prevtag --family s5n --exclude "s5n-v${rc_version2}")
plan="$tmp/rc-image-plan.txt"
run env VERSION="$rc_version2" PREV_TAG="${prev_stable#s5n-v}" PREV_DIGEST="$digest" PREV_INPUTS="$inputs" \
  "$tagclone/hack/release.sh" image-plan "$plan"
if [ "$rc" -ne 0 ]; then
  printf '%s\n' "$out" >&2
  bad "image-plan (rc with stable previous): exit ${rc}"
fi
has_line "image-plan: with rc tags present the previous image is stable ${fixture_stable}" "$plan" "tag=${fixture_stable}"
has_line "image-plan: equal inputs reuse that stable image" "$plan" "build=false"
hasnt "image-plan: the plan names no rc version" "$plan" "rc."

git -C "$tagclone" tag "s5n-v${stable_after_rc}"
body="$tmp/stable-notes.md"
expect_ok "notes: a stable release after rc tags still diffs from the last stable tag" \
  "### App images that moved since ${fixture_stable_tag}" \
  env VERSION="$stable_after_rc" IMAGE_TAG="$stable_after_rc" IMAGE_BUILD=true \
  "$tagclone/hack/release.sh" notes "$body"
hasnt "notes: stable after rc tags does not use an rc as its base" "$body" "since s5n-v${rc_version2}"
hasnt "notes: a stable body has no release-candidate warning" "$body" "this release candidate is prerelease software"
hasnt "notes: a stable body has no update command" "$body" ">     sudo box update"

pickclone="$tmp/clone-pick"
scratch_clone "$pickclone"
git -C "$pickclone" tag s5n-v0.9.0
git -C "$pickclone" tag s5n-v0.10.0
git -C "$pickclone" tag s5n-v0.9.1-rc.1
pick_prev() { ( cd "$pickclone" && go run ./hack/release previous-tag "$@" ) 2>/dev/null; }
run pick_prev --family s5n
if [ "$rc" -eq 0 ] && [ "$out" = "s5n-v0.10.0" ]; then
  ok "previous-tag: semver orders 0.10.0 above 0.9.0"
else
  bad "previous-tag ordering: exit ${rc}, output '${out}', want s5n-v0.10.0"
fi
git -C "$pickclone" tag -l 's5n-v*' | xargs -r git -C "$pickclone" tag -d >/dev/null
git -C "$pickclone" tag s5n-v0.9.0-rc.1
run pick_prev --family s5n
if [ "$rc" -eq 0 ] && [ -z "$out" ]; then
  ok "previous-tag: only prereleases prints nothing and succeeds"
else
  bad "previous-tag(prereleases only): exit ${rc}, output '${out}', want empty"
fi
no_prev_note() { ( cd "$pickclone" && go run ./hack/release previous-tag --family s5n ); }
run no_prev_note
if [ "$rc" -eq 0 ] && [[ "$out" == *"no previous stable s5n-v* tag"* ]]; then
  ok "previous-tag: no stable tag prints nothing with a clear note"
else
  bad "previous-tag(no stable tag): exit ${rc}, output '${out}'"
fi

# shellcheck disable=SC2016 # the Python checks literal GitHub expressions
run python3 -c 'import re, sys
text = open(sys.argv[1]).read()
def job(name):
    m = re.search(r"(?ms)^  " + re.escape(name) + r":\n(.*?)(?=^  [A-Za-z0-9_-]+:\n|\Z)", text)
    if not m:
        sys.exit("release.yaml has no " + name + " job")
    return m.group(1)
route = job("route")
if "prerelease: ${{ steps.route.outputs.prerelease }}" not in route:
    sys.exit("route job does not export prerelease")
s5n = job("s5n-release")
box = job("box-release")
for name, section in (("s5n-release", s5n), ("box-release", box)):
    if "PRERELEASE: ${{ needs.route.outputs.prerelease }}" not in section:
        sys.exit(name + " does not receive route prerelease")
    if "--prerelease" not in section:
        sys.exit(name + " has no --prerelease flag")
if "--latest=false" not in s5n or "args+=(--prerelease)" not in s5n:
    sys.exit("s5n-release rc publish flags are missing")
if "--latest=false" not in box or "--latest=true" not in box or "args=(--prerelease --latest=false)" not in box:
    sys.exit("box-release stable/rc latest flags are missing")
if text.count("environment: release-signing") != 3:
    sys.exit("release-signing environment changed")
if "environment: release-signing" not in s5n or "environment: release-signing" not in box:
    sys.exit("a release job lost the release-signing environment")
image = job("s5n-image")
if "go run ./hack/release previous-tag --family s5n --exclude \"s5n-v${VERSION}\"" not in image:
    sys.exit("s5n-image does not use the previous-tag helper")' .github/workflows/release.yaml
if [ "$rc" -eq 0 ]; then
  ok "release.yaml route prerelease reaches both release jobs with the rc flags and unchanged signing environment"
else
  printf '%s\n' "$out" >&2
  bad "release.yaml prerelease workflow checks"
fi

# ---- j. the release button ---------------------------------------------------
# cut.yaml's checks and plan are hack/release.sh's; only the Git push and the summary stay
# in the workflow. The GitHub API answers are the rehearsal's fake `gh`, and every guard
# case below is one the button must refuse.
echo "== j. the release button"
fake_bin="$tmp/fake-bin"
fake_dir="$tmp/fake-gh"
mkdir -p "$fake_bin" "$fake_dir"
cat > "$fake_bin/gh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ "${1:-}" == api ]] || { echo "fake gh: only api is stubbed (got $*)" >&2; exit 2; }
endpoint=${2:-}
case "$endpoint" in
  */actions/workflows/ci.yaml/runs*) cat "${FAKE_GH_DIR:?}/ci.json" ;;
  */actions/workflows/release.yaml/runs*)
    n=$(cat "$FAKE_GH_DIR/release.count" 2>/dev/null || echo 0)
    n=$((n + 1))
    printf '%s\n' "$n" > "$FAKE_GH_DIR/release.count"
    if [[ -f "$FAKE_GH_DIR/release.${n}.json" ]]; then
      cat "$FAKE_GH_DIR/release.${n}.json"
    else
      cat "$FAKE_GH_DIR/release.json"
    fi
    ;;
  *) echo "fake gh: unexpected endpoint $endpoint" >&2; exit 1 ;;
esac
SH
chmod +x "$fake_bin/gh"
cut_state="$tmp/cut.state"
cut_gh_reset() {
  rm -f "$fake_dir/release.count" "$fake_dir"/release.[0-9]*.json
  printf '{"workflow_runs":[]}\n' > "$fake_dir/ci.json"
  printf '{"workflow_runs":[]}\n' > "$fake_dir/release.json"
  rm -f "$cut_state"
}
cut_gh_reset

ccut="$tmp/clone-cut"
scratch_clone "$ccut"
cut_xy="${chart_version%.*}"
cut_branch="release/${cut_xy}"
git -C "$ccut" checkout --quiet -b "$cut_branch"
cut_commit=$(git -C "$ccut" rev-parse HEAD)
cut_out="$tmp/cut-check.out"
cut_run() {
  env PATH="$fake_bin:$PATH" FAKE_GH_DIR="$fake_dir" CUT_STATE="$cut_state" \
    REPO=swizzin/s5n SHA="$cut_commit" BRANCH="$cut_branch" "$@"
}

expect_ok "cut-check: a release branch at its Chart.yaml version and tip passes" \
  "cut: ${chart_version} on ${cut_branch}" \
  cut_run env REF="refs/heads/${cut_branch}" WHAT="chart and box" "$ccut/hack/release.sh" cut-check "$cut_out"
has_line "cut-check: reports the version" "$cut_out" "version=${chart_version}"
has_line "cut-check: reports the branch" "$cut_out" "branch=${cut_branch}"
has_line "cut-check: reports the dispatched commit" "$cut_out" "commit=${cut_commit}"
has_line "cut-check: starts the state with the version" "$cut_state" "version=${chart_version}"

expect_fail "cut-check refuses a branch that is not release/x.y" \
  "the cut runs on a release/x.y branch, not refs/heads/main" \
  cut_run env REF=refs/heads/main WHAT="chart and box" "$ccut/hack/release.sh" cut-check "$cut_out"

expect_fail "cut-check refuses a release branch whose name is not x.y" \
  "the cut runs on a release/x.y branch, not release/foo" \
  cut_run env REF=refs/heads/release/foo WHAT="chart and box" "$ccut/hack/release.sh" cut-check "$cut_out"

expect_fail "cut-check refuses a version that does not belong to the branch" \
  "charts/s5n/Chart.yaml version ${chart_version} does not belong to release/0.8" \
  cut_run env REF=refs/heads/release/0.8 WHAT="chart and box" "$ccut/hack/release.sh" cut-check "$cut_out"

expect_fail "cut-check refuses a cut input it does not know" \
  "the cut input 'both' is not 'chart and box', 'chart only' or 'box only'" \
  cut_run env REF="refs/heads/${cut_branch}" WHAT=both "$ccut/hack/release.sh" cut-check "$cut_out"

cp "$ccut/charts/s5n/Chart.yaml" "$tmp/cut-chart.bak"
python3 - "$ccut/charts/s5n/Chart.yaml" <<'PY'
import sys

path = sys.argv[1]
lines = open(path).read().splitlines(keepends=True)
for i, line in enumerate(lines):
    if line.startswith("appVersion:"):
        lines[i] = 'appVersion: "9.9.9"\n'
open(path, "w").write("".join(lines))
PY
expect_fail "cut-check refuses a version and appVersion that disagree" \
  "charts/s5n/Chart.yaml version ${chart_version} and appVersion 9.9.9 disagree" \
  cut_run env REF="refs/heads/${cut_branch}" WHAT="chart and box" "$ccut/hack/release.sh" cut-check "$cut_out"
cp "$tmp/cut-chart.bak" "$ccut/charts/s5n/Chart.yaml"

git -C "$ccut" commit --quiet --allow-empty -m "rehearsal: the branch moves ahead"
git -C "$ccut" checkout --quiet --detach HEAD~1
expect_fail "cut-check refuses a dispatched commit that is not the branch tip" \
  "is not the tip of ${cut_branch}" \
  cut_run env REF="refs/heads/${cut_branch}" WHAT="chart and box" "$ccut/hack/release.sh" cut-check "$cut_out"
git -C "$ccut" tag -a "s5n-v${chart_version}" -m "rehearsal"
expect_ok "cut-check: a cut whose chart is out finishes after the branch has moved" \
  "cut: ${chart_version} on ${cut_branch}" \
  cut_run env REF="refs/heads/${cut_branch}" WHAT="chart and box" "$ccut/hack/release.sh" cut-check "$cut_out"
git -C "$ccut" tag -d "s5n-v${chart_version}" >/dev/null
git -C "$ccut" checkout --quiet "$cut_branch"
cut_commit=$(git -C "$ccut" rev-parse HEAD)

cut_gh_reset
cat > "$fake_dir/ci.json" <<EOF
{"workflow_runs":[{"id":1,"event":"push","head_sha":"${cut_commit}","head_branch":"${cut_branch}","status":"completed","conclusion":"failure","created_at":"2026-01-01T00:00:00Z"}]}
EOF
expect_fail "cut-ci refuses a commit whose own CI push run failed" \
  "ci.yaml's push run for ${cut_commit:0:12} on ${cut_branch} is failure, not finished green" \
  cut_run env REF="refs/heads/${cut_branch}" "$ccut/hack/release.sh" cut-ci

cat > "$fake_dir/ci.json" <<EOF
{"workflow_runs":[{"id":2,"event":"push","head_sha":"${cut_commit}","head_branch":"${cut_branch}","status":"in_progress","conclusion":null,"created_at":"2026-01-01T00:00:00Z"}]}
EOF
expect_fail "cut-ci refuses a commit whose CI push run is still going" \
  "is in_progress, not finished green" \
  cut_run env REF="refs/heads/${cut_branch}" "$ccut/hack/release.sh" cut-ci

cat > "$fake_dir/ci.json" <<EOF
{"workflow_runs":[{"id":3,"event":"push","head_sha":"${cut_commit}","head_branch":"main","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z"}]}
EOF
expect_fail "cut-ci refuses a green run on another branch" \
  "has no ci.yaml push run on ${cut_branch}" \
  cut_run env REF="refs/heads/${cut_branch}" "$ccut/hack/release.sh" cut-ci

cat > "$fake_dir/ci.json" <<EOF
{"workflow_runs":[{"id":4,"event":"push","head_sha":"${cut_commit}","head_branch":"${cut_branch}","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z"}]}
EOF
expect_ok "cut-ci passes when the commit's own ci.yaml push run is green" \
  "is green" \
  cut_run env REF="refs/heads/${cut_branch}" "$ccut/hack/release.sh" cut-ci

# plan: missing tags create, existing green tags are done, and a tag from another commit
# stops before anything is tagged.
cut_gh_reset
plan_out="$tmp/cut-plan.out"
expect_ok "cut-plan: an untagged version creates both tags" \
  "cut: plan s5n=create box=create for ${chart_version}" \
  cut_run env REF="refs/heads/${cut_branch}" VERSION="${chart_version}" WHAT="chart and box" \
  "$ccut/hack/release.sh" cut-plan "$plan_out"
has_line "cut-plan: s5n is create" "$plan_out" "s5n=create"
has_line "cut-plan: box is create" "$plan_out" "box=create"

git -C "$ccut" tag -a "s5n-v${chart_version}" -m "s5n ${chart_version}" HEAD~1
expect_fail "cut-plan refuses a tag that already exists on another commit" \
  "already exists on" \
  cut_run env REF="refs/heads/${cut_branch}" VERSION="${chart_version}" WHAT="chart and box" \
  "$ccut/hack/release.sh" cut-plan "$plan_out"
git -C "$ccut" tag -d "s5n-v${chart_version}" >/dev/null

# Both tags on this commit with green release runs: the version is already released.
git -C "$ccut" tag -a "s5n-v${chart_version}" -m "s5n ${chart_version}"
git -C "$ccut" tag -a "box-v${chart_version}" -m "box ${chart_version}"
cut_gh_reset
cat > "$fake_dir/release.json" <<EOF
{"workflow_runs":[
 {"id":11,"event":"push","head_sha":"${cut_commit}","head_branch":"s5n-v${chart_version}","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/11"},
 {"id":12,"event":"push","head_sha":"${cut_commit}","head_branch":"box-v${chart_version}","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/12"}]}
EOF
expect_fail "cut-plan stops a version whose chart and box tags are already released" \
  "s5n-v${chart_version} and box-v${chart_version} are already released: raise Chart.yaml's version on the branch to cut the next release" \
  cut_run env REF="refs/heads/${cut_branch}" VERSION="${chart_version}" WHAT="chart and box" \
  "$ccut/hack/release.sh" cut-plan "$plan_out"

expect_fail "cut-plan stops a box-only cut whose box tag is already released" \
  "box-v${chart_version} is already released: raise Chart.yaml's version on the branch to cut the next release" \
  cut_run env REF="refs/heads/${cut_branch}" VERSION="${chart_version}" WHAT="box only" \
  "$ccut/hack/release.sh" cut-plan "$plan_out"

# Rerun after a failure half way: s5n is already released on this commit, box is not, so
# the plan carries on to the box tag and never moves the s5n tag.
git -C "$ccut" tag -d "box-v${chart_version}" >/dev/null
cut_gh_reset
cat > "$fake_dir/release.json" <<EOF
{"workflow_runs":[
 {"id":11,"event":"push","head_sha":"${cut_commit}","head_branch":"s5n-v${chart_version}","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/11"}]}
EOF
expect_ok "cut-plan: a rerun after the chart half carries on to the box tag" \
  "cut: plan s5n=done box=create for ${chart_version}" \
  cut_run env REF="refs/heads/${cut_branch}" VERSION="${chart_version}" WHAT="chart and box" \
  "$ccut/hack/release.sh" cut-plan "$plan_out"
has_line "cut-plan: the existing s5n tag is done, not recreated" "$plan_out" "s5n=done"
has_line "cut-plan: the box tag is still create" "$plan_out" "box=create"
has_line "cut-plan: the summary knows the chart half is released" "$cut_state" "released=s5n-v${chart_version}"

# An existing tag whose run is still going is waited for, not moved.
cut_gh_reset
cat > "$fake_dir/release.json" <<EOF
{"workflow_runs":[
 {"id":13,"event":"push","head_sha":"${cut_commit}","head_branch":"s5n-v${chart_version}","status":"in_progress","conclusion":null,"created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/13"}]}
EOF
expect_ok "cut-plan: an existing tag with a run in progress is waited for" \
  "cut: plan s5n=wait box=create for ${chart_version}" \
  cut_run env REF="refs/heads/${cut_branch}" VERSION="${chart_version}" WHAT="chart and box" \
  "$ccut/hack/release.sh" cut-plan "$plan_out"
has_line "cut-plan: s5n is wait" "$plan_out" "s5n=wait"
git -C "$ccut" tag -d "s5n-v${chart_version}" >/dev/null

# Chart only: tags the chart, never box, and needs a released box that can install it.
cut_chart_only() {
  cut_run env VERSION="${1:-$chart_version}" WHAT="chart only" "$ccut/hack/release.sh" cut-plan "$plan_out"
}
min_box=$(awk '$1 == "box.s5n/min-box:" { gsub(/"/, "", $2); print $2; exit }' "$ccut/charts/s5n/Chart.yaml")
cut_gh_reset
git -C "$ccut" tag -f -a "box-v${min_box}" -m "box ${min_box}" >/dev/null
: > "$plan_out"
expect_ok "cut-plan: chart only creates the chart tag and skips box" \
  "cut: plan s5n=create box=skip for ${chart_version}" cut_chart_only
has_line "cut-plan: chart only never tags box" "$plan_out" "box=skip"
expect_fail "cut-plan refuses a release candidate's chart on its own" \
  "is a release candidate and its notes link to its box" cut_chart_only "${chart_version}-rc.1"

cp "$ccut/charts/s5n/Chart.yaml" "$tmp/cut-chart.bak"
sed -i 's|^\( *box.s5n/min-box:\).*|\1 "99.0.0"|' "$ccut/charts/s5n/Chart.yaml"
expect_fail "cut-plan refuses a chart on its own when its min-box isn't released" \
  "the chart needs box 99.0.0, which isn't released" cut_chart_only
cp "$tmp/cut-chart.bak" "$ccut/charts/s5n/Chart.yaml"

git -C "$ccut" tag -a "s5n-v${chart_version}" -m "s5n ${chart_version}"
cut_gh_reset
cat > "$fake_dir/release.json" <<EOF
{"workflow_runs":[
 {"id":14,"event":"push","head_sha":"${cut_commit}","head_branch":"s5n-v${chart_version}","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/14"}]}
EOF
expect_fail "cut-plan stops a chart-only cut whose chart is already released" \
  "s5n-v${chart_version} is already released: raise Chart.yaml's version on the branch to cut the next release" \
  cut_chart_only
git -C "$ccut" tag -d "s5n-v${chart_version}" "box-v${min_box}" >/dev/null
has_line "cut.yaml offers chart only" .github/workflows/cut.yaml '          - "chart only"'
if python3 - .github/workflows/cut.yaml <<'PY'
import sys
import yaml

steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["cut"]["steps"]
box = [s for s in steps if "box-v" in str(s) or s.get("id") == "app_box"]
allowed = {
    "steps.plan.outputs.box == 'create'",
    "steps.plan.outputs.box == 'create' || steps.plan.outputs.box == 'wait'",
}
sys.exit(not (len(box) == 3 and all(s.get("if") in allowed for s in box)))
PY
then
  ok "cut.yaml: a skipped box gets no token, tag or wait"
else
  bad "cut.yaml: a box step runs when the plan skips box"
fi

# An annotated tag is made as liaralabs at HEAD and never moved.
cut_tag_version="${fixture_auto}"
expect_ok "annotated-tag: creates the maintainer's annotated s5n tag as liaralabs" \
  "tagged s5n-v${cut_tag_version} (annotated)" \
  "$ccut/hack/release.sh" annotated-tag "s5n-v${cut_tag_version}" "s5n ${cut_tag_version}"
tag_type=$(git -C "$ccut" cat-file -t "s5n-v${cut_tag_version}")
tag_who=$(git -C "$ccut" for-each-ref "refs/tags/s5n-v${cut_tag_version}" --format='%(taggername) %(taggeremail) %(contents:subject)')
if [ "$tag_type" = tag ] && [ "$tag_who" = "liaralabs <liara@swizzin.ltd> s5n ${cut_tag_version}" ]; then
  ok "annotated-tag: the tag is annotated as liaralabs with the release message"
else
  bad "annotated-tag: got type '${tag_type}' and '${tag_who}'"
fi
expect_fail "annotated-tag: refuses to move an existing tag" \
  "tag s5n-v${cut_tag_version} already exists; a release tag is never moved" \
  "$ccut/hack/release.sh" annotated-tag "s5n-v${cut_tag_version}" "s5n ${cut_tag_version}"
expect_ok "annotated-tag: creates the maintainer's annotated box tag as liaralabs" \
  "tagged box-v${cut_tag_version} (annotated)" \
  "$ccut/hack/release.sh" annotated-tag "box-v${cut_tag_version}" "box ${cut_tag_version}"
box_type=$(git -C "$ccut" cat-file -t "box-v${cut_tag_version}")
box_who=$(git -C "$ccut" for-each-ref "refs/tags/box-v${cut_tag_version}" --format='%(taggername) %(taggeremail) %(contents:subject)')
if [ "$box_type" = tag ] && [ "$box_who" = "liaralabs <liara@swizzin.ltd> box ${cut_tag_version}" ]; then
  ok "annotated-tag: the box tag is annotated as liaralabs with the box message"
else
  bad "annotated-tag(box): got type '${box_type}' and '${box_who}'"
fi

# wait-run: green succeeds, failed stops with the run's link, pending waits and times out.
wait_tag="s5n-v${fixture_auto}"
cut_gh_reset
cat > "$fake_dir/release.json" <<EOF
{"workflow_runs":[{"id":77,"event":"push","head_sha":"${cut_commit}","head_branch":"${wait_tag}","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/77"}]}
EOF
expect_ok "cut-wait-run: a green release run succeeds" \
  "release run 77 finished green" \
  cut_run env CUT_WAIT_INTERVAL=0 CUT_WAIT_ATTEMPTS=1 "$ccut/hack/release.sh" cut-wait-run "$wait_tag"
has_line "cut-wait-run: the summary knows the tag was released" "$cut_state" "released=${wait_tag}"

cut_gh_reset
cat > "$fake_dir/release.1.json" <<EOF
{"workflow_runs":[{"id":78,"event":"push","head_sha":"${cut_commit}","head_branch":"${wait_tag}","status":"in_progress","conclusion":null,"created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/78"}]}
EOF
cat > "$fake_dir/release.2.json" <<EOF
{"workflow_runs":[{"id":78,"event":"push","head_sha":"${cut_commit}","head_branch":"${wait_tag}","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/78"}]}
EOF
expect_ok "cut-wait-run: a pending run is waited on until it finishes green" \
  "release run 78 finished green" \
  cut_run env CUT_WAIT_INTERVAL=0 CUT_WAIT_ATTEMPTS=2 "$ccut/hack/release.sh" cut-wait-run "$wait_tag"

cut_gh_reset
cat > "$fake_dir/release.json" <<EOF
{"workflow_runs":[{"id":79,"event":"push","head_sha":"${cut_commit}","head_branch":"${wait_tag}","status":"completed","conclusion":"failure","created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/79"}]}
EOF
expect_fail "cut-wait-run: a failed release run stops with its link" \
  "${wait_tag}'s release run 79 failure: https://example.com/79" \
  cut_run env CUT_WAIT_INTERVAL=0 CUT_WAIT_ATTEMPTS=2 "$ccut/hack/release.sh" cut-wait-run "$wait_tag"

cut_gh_reset
echo unreadable > "$fake_dir/release.1.json"
cat > "$fake_dir/release.json" <<EOF
{"workflow_runs":[{"id":80,"event":"push","head_sha":"${cut_commit}","head_branch":"${wait_tag}","status":"completed","conclusion":"success","created_at":"2026-01-01T00:00:00Z","html_url":"https://example.com/80"}]}
EOF
expect_ok "cut-wait-run: one unreadable answer is asked again" \
  "release run 80 finished green" \
  cut_run env CUT_WAIT_INTERVAL=0 CUT_WAIT_ATTEMPTS=2 "$ccut/hack/release.sh" cut-wait-run "$wait_tag"
hasnt "cut-wait-run: an answer asked again leaves no reason to stop" "$cut_state" "reason="

cut_gh_reset
expect_fail "cut-wait-run: an absent release run times out instead of hanging" \
  "no green release run for ${wait_tag} after 2 checks" \
  cut_run env CUT_WAIT_INTERVAL=0 CUT_WAIT_ATTEMPTS=2 "$ccut/hack/release.sh" cut-wait-run "$wait_tag"

# The job summary: one reason when stopped, the release links when it completed.
summary_out="$tmp/cut-summary.md"
cut_gh_reset
{
  echo "version=${chart_version}"
  echo "branch=${cut_branch}"
  echo "what=chart and box"
  echo "reason=the tag s5n-v${chart_version} already exists on 0123456789ab: raise Chart.yaml's version on the branch to cut the next release"
} > "$cut_state"
expect_ok "cut-summary: a stop is its one reason" \
  "# s5n ${chart_version} cut stopped" \
  cut_run "$ccut/hack/release.sh" cut-summary "$summary_out"
has_line "cut-summary: the stop reason is the line on a phone" "$summary_out" \
  "the tag s5n-v${chart_version} already exists on 0123456789ab: raise Chart.yaml's version on the branch to cut the next release"

{
  echo "version=${chart_version}"
  echo "released=s5n-v${chart_version}"
  echo "released=box-v${chart_version}"
} > "$cut_state"
expect_ok "cut-summary: a completed cut lists the chart and box release links" \
  "# s5n ${chart_version} released" \
  cut_run "$ccut/hack/release.sh" cut-summary "$summary_out"
has "cut-summary: the chart link" "$summary_out" \
  "- chart: [s5n-v${chart_version}](https://github.com/swizzin/s5n/releases/tag/s5n-v${chart_version})"
has "cut-summary: the box link" "$summary_out" \
  "- box: [box-v${chart_version}](https://github.com/swizzin/s5n/releases/tag/box-v${chart_version})"

{
  echo "version=${chart_version}"
  echo "released=box-v${chart_version}"
} > "$cut_state"
expect_ok "cut-summary: a box-only cut names box, not the chart" \
  "# box ${chart_version} released" \
  cut_run "$ccut/hack/release.sh" cut-summary "$summary_out"
hasnt "cut-summary: box only has no chart bullet" "$summary_out" "- chart:"
has "cut-summary: box only has the box link" "$summary_out" \
  "- box: [box-v${chart_version}](https://github.com/swizzin/s5n/releases/tag/box-v${chart_version})"

rm -f "$cut_state"
expect_ok "cut-summary: an early failure still says why on the phone" "# Cut stopped" \
  cut_run "$ccut/hack/release.sh" cut-summary "$summary_out"
has "cut-summary: the fallback names the log" "$summary_out" "without recording a reason: open the run's log"

# cut.yaml itself: read-only GITHUB_TOKEN, the release-signing environment, the shared
# concurrency group, the tagger app's secrets and pin, and the summary that always runs.
has_line "cut.yaml runs in the release-signing environment" \
  .github/workflows/cut.yaml "    environment: release-signing"
has_line "cut.yaml leaves GITHUB_TOKEN contents read" \
  .github/workflows/cut.yaml "  contents: read"
has_line "cut.yaml leaves GITHUB_TOKEN actions read" \
  .github/workflows/cut.yaml "  actions: read"
hasnt "cut.yaml grants GITHUB_TOKEN no contents write" \
  .github/workflows/cut.yaml "  contents: write"
has_line "cut.yaml shares ci.yaml's s5n-release concurrency group" \
  .github/workflows/cut.yaml "  group: s5n-release"
has_line "ci.yaml uses the same s5n-release concurrency group" \
  .github/workflows/ci.yaml "      group: s5n-release"
has "cut.yaml has the chart-and-box default choice" .github/workflows/cut.yaml 'default: "chart and box"'
has "cut.yaml has the box-only choice" .github/workflows/cut.yaml '- "box only"'
has "cut.yaml reads the tagger's client id" .github/workflows/cut.yaml "client-id: \${{ secrets.TAGGER_CLIENT_ID }}"
has "cut.yaml reads the tagger's private key" .github/workflows/cut.yaml "private-key: \${{ secrets.TAGGER_PRIVATE_KEY }}"
has "cut.yaml asks the tagger token only for contents write" \
  .github/workflows/cut.yaml "permission-contents: write"
has "cut.yaml writes the summary even when a check stops" .github/workflows/cut.yaml "if: always()"
has "cut.yaml writes the summary to the job summary" \
  .github/workflows/cut.yaml "cut-summary \"\$GITHUB_STEP_SUMMARY\""
has "cut.yaml checks out the dispatched commit, not whatever the branch tip became" \
  .github/workflows/cut.yaml "ref: \${{ github.sha }}" 

# Every checkout before a push with the app's token, or git pushes as GITHUB_TOKEN.
if python3 - <<'PY'
import sys

for path, job in ((".github/workflows/cut.yaml", "\n  cut:\n"), (".github/workflows/ci.yaml", "\n  release:\n")):
    checkouts = open(path).read().split(job)[1].split("- uses: actions/checkout@")[1:]
    if not checkouts or any("persist-credentials: false" not in c.split("\n      - ")[0] for c in checkouts):
        sys.exit(1)
PY
then
  ok "the jobs that push a tag keep no GITHUB_TOKEN in git's config"
else
  bad "a job that pushes a tag persists GITHUB_TOKEN, which git sends instead of the app's token"
fi

# ---- k. kubeconform schema-download retry -----------------------------------
# hack/validate-chart.sh's conform helper against a fake kubeconform on PATH: a failed
# schema download then success passes, an exhausted download fails with its output
# printed, and an invalid object fails on the first call with no retry.
echo "== k. kubeconform schema-download retry"
kbin="$tmp/fake-kubeconform"
mkdir -p "$kbin"
cat >"$kbin/kubeconform" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${FAKE_KC_ARGS:?}"
cat >/dev/null # the render comes on stdin
count=$(cat "$FAKE_KC_COUNT" 2>/dev/null || echo 0)
count=$((count + 1))
printf '%s\n' "$count" >"$FAKE_KC_COUNT"
case "${FAKE_KC_MODE:?}" in
  once)
    if [ "$count" = 1 ]; then
      echo 'stdin - Foo x failed validation: failed downloading schema at https://example.com/foo.json: 503 Service Unavailable giving up after 3 attempt(s)'
      exit 1
    fi
    ;;
  exhausted)
    echo 'stdin - Foo x failed validation: failed downloading schema at https://example.com/foo.json: 503 Service Unavailable giving up after 3 attempt(s)'
    exit 1
    ;;
  invalid)
    echo 'stdin - ConfigMap x is invalid: problem validating schema: got number, want string'
    exit 1
    ;;
  *)
    echo "fake kubeconform: unknown FAKE_KC_MODE=${FAKE_KC_MODE}" >&2
    exit 2
    ;;
esac
echo 'Summary: 1 resource found parsing stdin - Valid: 1, Invalid: 0, Errors: 0, Skipped: 0'
SH
chmod +x "$kbin/kubeconform"
kc_input="$tmp/kc-input.yaml"
printf 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n' >"$kc_input"

kc_case() { # kc_case <name> <mode> <exit> <calls> <output substring> [output absent]
  local name=$1 mode=$2 want_rc=$3 want_count=$4 want_out=$5 absent=${6:-}
  local count_file="$tmp/kc-$mode.count" args_file="$tmp/kc-$mode.args" rc=0 output count
  rm -f "$count_file" "$args_file"
  # validate-chart.sh sources for conform and returns before helm.
  output=$(PATH="$kbin:$PATH" FAKE_KC_MODE="$mode" FAKE_KC_COUNT="$count_file" \
    FAKE_KC_ARGS="$args_file" KC_INPUT="$kc_input" XDG_CACHE_HOME="$tmp/kc-cache" \
    S5N_CONFORM_PAUSE=0 S5N_CONFORM_TRIES=3 \
    bash -c '. hack/validate-chart.sh; conform "$KC_INPUT"' 2>&1) || rc=$?
  count=$(cat "$count_file" 2>/dev/null || echo 0)
  if [ "$rc" != "$want_rc" ]; then
    printf '%s\n' "$output" >&2
    bad "$name: exit ${rc}, want ${want_rc}"
  elif [ "$count" != "$want_count" ]; then
    bad "$name: kubeconform ran ${count} times, want ${want_count}"
  elif [[ "$output" != *"$want_out"* ]]; then
    printf '%s\n' "$output" >&2
    bad "$name: output does not contain '${want_out}'"
  elif [ -n "$absent" ] && [[ "$output" == *"$absent"* ]]; then
    printf '%s\n' "$output" >&2
    bad "$name: output contains '${absent}'"
  elif ! grep -qF -- ' -cache ' "$args_file"; then
    bad "$name: kubeconform was not called with -cache"
  else
    ok "$name: exit ${rc} after ${count} call(s)"
  fi
}

kc_case "kubeconform: a failed schema download then success passes" \
  once 0 2 'Summary: 1 resource found parsing stdin - Valid: 1'
kc_case "kubeconform: a download that never succeeds fails with its output" \
  exhausted 1 3 'failed downloading schema'
kc_case "kubeconform: an invalid object fails at once, no retry" \
  invalid 1 1 'is invalid' 'trying again'
# The first answer stops halfway; the second is whole.
cat >"$tmp/half.py" <<'PY'
import http.server
import sys

class Half(http.server.BaseHTTPRequestHandler):
    calls = 0

    def do_GET(self):
        Half.calls += 1
        self.send_response(200)
        self.send_header("Content-Length", "12")
        self.end_headers()
        self.wfile.write(b"first\n" if Half.calls == 1 else b"first\nlast.\n")

    def log_message(self, *args):
        pass

server = http.server.HTTPServer(("127.0.0.1", 0), Half)
with open(sys.argv[1], "w") as f:
    f.write(str(server.server_port))
server.handle_request()
server.handle_request()
PY
python3 "$tmp/half.py" "$tmp/half.port" &
for _ in $(seq 50); do [ -s "$tmp/half.port" ] && break; sleep 0.1; done
fetched=$(bash -c '. hack/e2e/lib/fetch.sh; fetch_url "$1"' _ "http://127.0.0.1:$(cat "$tmp/half.port")/" 2>/dev/null) || true
if [ "$fetched" = $'first\nlast.' ]; then
  ok "fetch_url: a download that broke halfway is only the whole one"
else
  bad "fetch_url: a download that broke halfway came out as: ${fetched}"
fi
if grep -q -- '-ignore-missing-schemas' hack/validate-chart.sh; then
  bad "validate-chart.sh uses -ignore-missing-schemas"
else
  ok "validate-chart.sh never ignores a missing schema"
fi

if [ "$fail" -ne 0 ]; then
  echo "release-rehearsal: FAILED" >&2
  exit 1
fi
echo "release-rehearsal: PASS"
