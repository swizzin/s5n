#!/usr/bin/env bash
# The release rehearsal: release.yaml's s5n steps, run through the scripts the release
# itself calls (hack/release.sh) against the cases the path has met. Two bugs lived in that
# path until the 0.3.0 tag -- a packaged chart rendered with no auth.edge, and a first-tag
# grep that ended the step under pipefail -- so this runs the same code, never a copy: a
# copy passes while the release fails.
#
# The decision in front of those steps is the same: release.yaml is called by ci.yaml,
# whose `github` context is a push to a release branch, so route decides called-or-tag from the version
# input and this runs it for both, feeding route's own answer into the next steps.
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

# ---- d. route: a call from ci.yaml, or a tag push ---------------------------
# A called workflow's `github` context is the caller's, so nothing may ask the event name
# which branch it is on: route asks whether the version input is set, which only exists
# under workflow_call. The four cases route has met are decided here, and route's own answer
# then drives the next two steps, so the automatic path is not hand-set.
echo "== d. route"
rclone="$tmp/clone-route"
scratch_clone "$rclone"
# The previous release, so the automatic version route reports has a tag above it.
git -C "$rclone" tag "s5n-v${chart_version}"
route_dir="$tmp/route"
mkdir -p "$route_dir"

called_out="$route_dir/called.out"
expect_ok "route: the call from ci.yaml is the s5n tag it was told to build" \
  "family=s5n version=${auto_version} ref=s5n-v${auto_version}" \
  env IN_VERSION="$auto_version" IN_REF="s5n-v${auto_version}" REF_NAME=release/0.9 REF=refs/heads/release/0.9 \
  "$release" route "$called_out"
has "route: the call is automated" "$called_out" "automated=true"
has_line "route: a called stable release is not a prerelease" "$called_out" "prerelease=false"
hasnt "route: the call builds the input's ref, not the caller's branch" "$called_out" "refs/heads/release/0.9"

# The reverse: no version input, so a tag push, even with EVENT saying workflow_call. A
# step reading the event name takes the called branch and finds no version.
tag_out="$route_dir/tag.out"
expect_ok "route: a maintainer's tag push is s5n at the pushed tag" \
  "family=s5n version=${chart_version} ref=refs/tags/s5n-v${chart_version}" \
  env EVENT=workflow_call REF_NAME="s5n-v${chart_version}" REF="refs/tags/s5n-v${chart_version}" \
  "$release" route "$tag_out"
has "route: a tag push is not automated" "$tag_out" "automated=false"
has_line "route: a stable tag push is not a prerelease" "$tag_out" "prerelease=false"

box_out="$route_dir/box.out"
expect_ok "route: a box tag is the box family at the pushed tag" \
  "family=box version=${chart_version} ref=refs/tags/box-v${chart_version}" \
  env REF_NAME="box-v${chart_version}" REF="refs/tags/box-v${chart_version}" "$release" route "$box_out"
has "route: a box tag is not automated" "$box_out" "automated=false"
has_line "route: a stable box tag is not a prerelease" "$box_out" "prerelease=false"

expect_fail "route: a tag that is neither family is refused" \
  "tag v0.2.0 is neither s5n-v* nor box-v*" \
  env REF_NAME=v0.2.0 REF=refs/tags/v0.2.0 "$release" route "$route_dir/neither.out"

expect_fail "route: a version that is not <major>.<minor>.<patch> is refused" \
  "version '0.3': a release version is <major>.<minor>.<patch>" \
  env IN_VERSION=0.3 IN_REF=s5n-v0.3 REF_NAME=release/0.9 REF=refs/heads/release/0.9 \
  "$release" route "$route_dir/badversion.out"

# route's answer, read the way the workflow reads its outputs, drives the two steps that
# used to build AUTOMATED from the event name: if route refused, they fail with their own
# message, and the rehearsal reports that rather than stopping.
called_version=$(sed -n 's/^version=//p' "$called_out" || true)
called_automated=$(sed -n 's/^automated=//p' "$called_out" || true)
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

# The automatic release reaches the signing key only through ci.yaml's call: release.yaml's
# signing jobs name the release-signing environment, and a called workflow reads that
# environment's secret only when the caller inherits secrets. Without the line the key is
# empty on the automatic path alone, which nothing here can run, so the line is checked.
awk '/^  s5n-release:/ { on = 1; next } on && /^  [^ #]/ { exit } on' .github/workflows/ci.yaml >"$tmp/ci-s5n-release.yaml"
has_line "ci.yaml's call to release.yaml inherits secrets, so the automatic release can sign" \
  "$tmp/ci-s5n-release.yaml" "    secrets: inherit"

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

# route: an rc is a tag push and a prerelease; a called workflow refuses it.
rc_route_out="$route_dir/rc.out"
expect_ok "route: an s5n rc tag push is a prerelease at the pushed tag" \
  "family=s5n version=${rc_version} ref=refs/tags/s5n-v${rc_version}" \
  env REF_NAME="s5n-v${rc_version}" REF="refs/tags/s5n-v${rc_version}" "$release" route "$rc_route_out"
has_line "route: an s5n rc tag push is not automated" "$rc_route_out" "automated=false"
has_line "route: an s5n rc tag push is a prerelease" "$rc_route_out" "prerelease=true"

box_rc_out="$route_dir/box-rc.out"
expect_ok "route: a box rc tag push is a prerelease at the pushed tag" \
  "family=box version=${rc_version} ref=refs/tags/box-v${rc_version}" \
  env REF_NAME="box-v${rc_version}" REF="refs/tags/box-v${rc_version}" "$release" route "$box_rc_out"
has_line "route: a box rc tag push is not automated" "$box_rc_out" "automated=false"
has_line "route: a box rc tag push is a prerelease" "$box_rc_out" "prerelease=true"

build_out="$route_dir/build.out"
expect_ok "route: build metadata is not a prerelease" \
  "family=s5n version=0.9.0+build ref=refs/tags/s5n-v0.9.0+build" \
  env REF_NAME="s5n-v0.9.0+build" REF="refs/tags/s5n-v0.9.0+build" "$release" route "$build_out"
has_line "route: build metadata is automated=false" "$build_out" "automated=false"
has_line "route: build metadata is not a prerelease output" "$build_out" "prerelease=false"

expect_fail "route: a called workflow refuses an rc version" \
  "version '${rc_version}': a prerelease is a tag push, not a called workflow release" \
  env IN_VERSION="$rc_version" IN_REF="refs/heads/release/0.9" REF_NAME=release/0.9 REF=refs/heads/release/0.9 \
  "$release" route "$route_dir/called-rc.out"

rc_build="${rc_version}+build"
rc_build_out="$route_dir/rc-build.out"
expect_ok "route: an rc tag push with build metadata is a prerelease at the pushed tag" \
  "family=s5n version=${rc_build} ref=refs/tags/s5n-v${rc_build}" \
  env REF_NAME="s5n-v${rc_build}" REF="refs/tags/s5n-v${rc_build}" "$release" route "$rc_build_out"
has_line "route: an rc tag with build metadata is a prerelease" "$rc_build_out" "prerelease=true"
expect_fail "route: a called workflow refuses an rc with build metadata" \
  "version '${rc_build}': a prerelease is a tag push, not a called workflow release" \
  env IN_VERSION="$rc_build" IN_REF="refs/heads/release/0.9" REF_NAME=release/0.9 REF=refs/heads/release/0.9 \
  "$release" route "$route_dir/called-rc-build.out"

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

if [ "$fail" -ne 0 ]; then
  echo "release-rehearsal: FAILED" >&2
  exit 1
fi
echo "release-rehearsal: PASS"
