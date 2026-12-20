# shellcheck shell=bash
# Shared released-chart and release-asset helpers for the e2e scripts. Callers
# set WORK, PUBLISHED_CHARTS_REPO, CHART_REPO, REGISTRY_PORT, OCIMIRROR,
# RELEASES, SIGN_DIR and BOX_RELEASES_URL before calling the functions that
# need them.

# published_chart_versions: every chart version ghcr publishes, oldest first.
# Helm cannot list an OCI repository, so this is the registry's tag list, read
# with the anonymous pull token (the way box learns something is out).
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

# chart_annotations <chart .tgz>: a release's box.s5n annotations, which plan an
# update's path.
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

# chart_digest <version>: the manifest digest the run's registry serves for a
# tag now, which is the digest a signature covers and box pulls by.
chart_digest() { # chart_digest <version>
  curl -fsSI -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
    "http://127.0.0.1:${REGISTRY_PORT}/v2/charts/s5n/manifests/$1" 2>/dev/null | tr -d '\r' |
    sed -n 's/^[Dd]ocker-[Cc]ontent-[Dd]igest:[[:space:]]*//p' | head -1
}

# sign_chart <version>: publish the signature over the digest that version's
# tag points at now, where box reads it. Every version this run pushes is
# signed, or box refuses it.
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

# mirror_published_charts: every published chart, pulled locally for
# annotations and copied to this run's registry without rewriting its manifest.
# The manifest digest is what GitHub's chart.sig covers: a published box
# verifies that original signature over the mirror, while the run's page is
# signed for this tree's box only.
mirror_published_charts() {
  local v versions
  local -a tags=()
  versions=$(published_chart_versions) || return 1
  while IFS= read -r v; do
    if [ -n "$v" ]; then tags+=("$v"); fi
  done <<<"$versions"
  mkdir -p "$WORK/published-charts"
  for v in "${tags[@]}"; do
    helm pull "$PUBLISHED_CHARTS_REPO" --version "$v" --destination "$WORK/published-charts" >/dev/null ||
      { echo "could not pull published chart ${v}"; return 1; }
  done
  "$OCIMIRROR" "$PUBLISHED_CHARTS_REPO" "$CHART_REPO" "${tags[@]}" >"$WORK/mirrored.txt" || return 1
  for v in "${tags[@]}"; do
    sign_chart "$v" || return 1
    echo "  mirrored s5n ${v} ($(chart_annotations "$WORK/published-charts/s5n-${v}.tgz" | tr '\n' ' '))"
  done
}

# fetch_published_box <version> <dir> [--verify-signature]: box's binary for
# this architecture, verified against sha256sums.txt. With --verify-signature
# also verify sha256sums.txt.sig against the committed key (old-box's path),
# leaving <dir>/box-linux-<arch> and <dir>/sha256sums.txt to stage. Without it,
# install as <dir>/box and set PUBLISHED_BOX, the name the README uses: Helm
# records each object's field manager as the base name of the binary that wrote
# it, so an install by box-linux-amd64 and a later apply by box are two owners
# of one field and the upgrade is refused with a conflict.
fetch_published_box() {
  local version=$1 dir=$2 verify=false arch name sums
  if [ "${3:-}" = "--verify-signature" ]; then verify=true; fi
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *)
      echo "no published box binary for $(uname -m)"
      return 1
      ;;
  esac
  name="box-linux-${arch}"
  sums="${dir}/sha256sums.txt"
  mkdir -p "$dir"
  curl -fsSL --retry 3 --max-time 300 -o "${dir}/${name}" \
    "${BOX_RELEASES_URL}/box-v${version}/${name}" ||
    { echo "could not fetch box-v${version} ${name}"; return 1; }
  curl -fsSL --retry 3 --max-time 60 -o "$sums" \
    "${BOX_RELEASES_URL}/box-v${version}/sha256sums.txt" ||
    { echo "could not fetch box-v${version} sha256sums.txt"; return 1; }
  if [ "$verify" = true ]; then
    curl -fsSL --retry 3 --max-time 60 -o "${dir}/sha256sums.txt.sig" \
      "${BOX_RELEASES_URL}/box-v${version}/sha256sums.txt.sig" ||
      { echo "could not fetch box-v${version} sha256sums.txt.sig"; return 1; }
    go run ./hack/sign verify "$version" "$sums" internal/selfupdate/signing.pub ||
      { echo "box-v${version} sha256sums.txt does not verify against the committed key"; return 1; }
  fi
  grep -q " ${name}\$" "$sums" ||
    { echo "box-v${version}'s sha256sums.txt does not name ${name}"; return 1; }
  # The sums name the asset as published, which is the name it was downloaded under.
  (cd "$dir" && grep " ${name}\$" "$sums" | sha256sum -c -) ||
    { echo "${dir}/${name} does not match box-v${version}'s sha256sums.txt"; return 1; }
  if [ "$verify" = true ]; then
    echo "  box-v${version} ${name}: signature and sha256 verified"
    return 0
  fi
  install -m 0755 "${dir}/${name}" "${dir}/box" || return 1
  PUBLISHED_BOX="${dir}/box"
  echo "  ${PUBLISHED_BOX}: box-v${version} ${name}, sha256 verified, installed as box"
}
