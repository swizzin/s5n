# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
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
EARLIER_TAG=e2e-earlier
REFUSED=s5n-e2e-refused-image
BUSYBOX_IMAGE=${BUSYBOX_IMAGE:-docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec}  # renovate: datasource=docker
# The line release A's config.xml carries (a file the catalog's snapshot globs name),
# and what the failing image writes instead: only box's copy can hold the first and
# none of the second.
MARKER='<!-- s5n-e2e-update-marker -->'
BROKEN_WROTE='s5n-e2e-broken-image-rewrote-this'

# next_patch <version>: the next patch, which is what an image-only chart is published as.
next_patch() {
  python3 -c 'import sys; v = sys.argv[1].split("."); v[-1] = str(int(v[-1]) + 1); print(".".join(v))' "$1"
}

# dashboard_off_assert <when>: the box runs with dashboard.enabled: false. The values
# file still carries the switch, and no dashboard Deployment or Service is rendered.
dashboard_off_assert() {
  local when=$1 found
  grep -A1 '^dashboard:$' "$WORK/values.yaml" | grep -qx '  enabled: false' ||
    { echo "the values file lost dashboard.enabled: false ${when}"; fail=1; }
  found=$($K -n "$NS" get deployment,service -o name 2>/dev/null | grep -i dashboard || true)
  [ -z "$found" ] ||
    { echo "the dashboard rendered ${when} with dashboard.enabled: false: ${found}"; fail=1; }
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
  if [ -n "${RESTART_ONLY:-}" ]; then
    python3 - "$dest/values.yaml" "$RESTART_ONLY" <<'PY' || return 1
import re, sys
path, app = sys.argv[1:3]
text = open(path, encoding="utf-8").read()
new, n = re.subn(rf"(?m)^(  {app}:\n(?:(?!^  \S).*\n)*?    resources: )\{{\}}$", r"\1{requests: {cpu: 11m}}", text, count=1)
if n != 1:
    sys.exit(f"{path}: apps.{app} has no empty resources to change")
open(path, "w", encoding="utf-8").write(new)
PY
  fi
  helm package "$dest" --destination "$WORK/charts" >/dev/null
  helm push "$WORK/charts/s5n-${version}.tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
  sign_chart "$version" || return 1
  echo "  published s5n ${version}"
}

app_pods() {
  $K -n "$NS" get pods -l s5n.io/app -o jsonpath='{range .items[*]}{.metadata.labels.s5n\.io/app}{" "}{.metadata.uid}{"\n"}{end}' | sort
}

plan_names_restarts() {
  python3 - "$@" <<'PY'
import re, sys
before, after = ({tuple(l.split()) for l in open(p, encoding="utf-8") if l.strip()} for p in sys.argv[1:3])
plan = open(sys.argv[3], encoding="utf-8").read().splitlines()[0]
restarted = sorted({app for app, _ in before - after} - set(sys.argv[4:]))
found = re.search(r"(\d+) more apps? will restart", plan)
said = int(found.group(1)) if found else 0
if said != len(restarted):
    sys.exit(f"the plan said {said} more will restart, and these did: {restarted}\n{plan}")
print(f"  the plan counted what restarted: {restarted}")
PY
}

# update_chart_floor <dest> <version> <min-box>: this tree's chart at another version
# and min-box, signed with the run's key.
update_chart_floor() {
  local dest=$1 version=$2 minbox=$3
  rm -rf "$dest"
  cp -R charts/s5n "$dest"
  sed -i \
    -e "s/^version: .*/version: ${version}/" \
    -e "s/^appVersion: .*/appVersion: \"${version}\"/" \
    -e "s/^  box\.s5n\/min-box: .*/  box.s5n\/min-box: \"${minbox}\"/" \
    "$dest/Chart.yaml"
  helm package "$dest" --destination "$WORK/charts" >/dev/null
  helm push "$WORK/charts/s5n-${version}.tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
  sign_chart "$version" || return 1
  echo "  published s5n ${version} (min-box ${minbox})"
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

rebuild_image() { # rebuild_image <variable> <repository> <digest> <tag>
  local node="${CLUSTER}-control-plane" ref="$2:$4" found
  mkdir -p "$WORK/$4"
  printf 'FROM %s@%s\nLABEL s5n.io/e2e="%s"\n' "$2" "$3" "$4" >"$WORK/$4/Dockerfile"
  docker pull -q "$2@$3" >/dev/null || return 1
  docker build -q -t "$ref" "$WORK/$4" >/dev/null || return 1
  $KIND load docker-image --name "$CLUSTER" "$ref" >/dev/null || return 1
  # awk reads every line: an early exit closes the pipe and kills the read with SIGPIPE.
  found=$(docker exec "$node" ctr --namespace k8s.io images ls | awk -v ref="$ref" '$1 == ref {print $3}')
  [ -n "$found" ] || { echo "the node does not say which digest $4 names"; return 1; }
  # A loaded image is known by its tag only, and the kubelet asks for tag@digest:
  # name the digest too, as a pull by digest would, or every pull goes to the registry.
  docker exec "$node" ctr --namespace k8s.io images tag --force "$ref" "$2@${found}" >/dev/null || return 1
  printf -v "$1" '%s' "$found"
}

recorded_pin() { # recorded_pin <app> [digest]
  python3 - "$CONFIG_PATH/.box/pins.json" "$@" <<'PY'
import json, sys
path, app = sys.argv[1:3]
doc = json.load(open(path))
pin = next((p for p in doc["pins"] if p["app"] == app), None)
if pin is None:
    sys.exit(f"{path} records no pin for {app}")
if len(sys.argv) > 3:
    pin["digest"] = sys.argv[3]
    json.dump(doc, open(path, "w"), indent=2)
print(pin["digest"])
PY
}

failed_pins_assert() { # failed_pins_assert <digest prowlarr is held from, or nothing>
  python3 - "$WORK/update.json" "$1" <<'PY'
import json, sys
path, digest = sys.argv[1:3]
state = json.load(open(path))
held = [f["held"] for f in state.get("pinsFailed") or []]
want = [{"prowlarr": digest}] if digest else []
if held != want:
    sys.exit(f"{path}: pinsFailed holds {held}, want {want}")
if state.get("failed"):
    sys.exit(f"{path}: a failed pin update holds a release too: {state['failed']}")
print(f"  update.json: failed pin updates {held}")
PY
}

says() { # says <file> <text>: the file has the text, wherever box wrapped its lines
  grep -qF "$2" <<<"$(tr -s '[:space:]' ' ' <"$1")"
}

policy_answers() { # policy_answers <refused|allowed> <image>
  local i out
  for i in $(seq 1 60); do
    out=$($K -n "$NS" set image statefulset/prowlarr "prowlarr=$2" --dry-run=server 2>&1) &&
      { [ "$1" = allowed ] && return 0; }
    [ "$1" = refused ] && grep -qF "$REFUSED" <<<"$out" && return 0
    sleep 1
  done
  echo "Prowlarr's new image is not ${1} after 60 tries: ${out}"
  return 1
}

status_names_unfinished() { # status_names_unfinished <apply|update>
  "$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/unfinished-status.txt" 2>&1 &&
    { echo "box status exits 0 with an unfinished $1"; cat "$WORK/unfinished-status.txt"; return 1; }
  { says "$WORK/unfinished-status.txt" "box $1 interrupted" && says "$WORK/unfinished-status.txt" "sudo box $1"; } ||
    { echo "box status does not name the unfinished $1:"; cat "$WORK/unfinished-status.txt"; return 1; }
}
failed_pin() { # failed_pin <prowlarr repository> <digest> <tag>
  local repo=$1 digest=$2 tag=$3 built="" rebuilt uid copies
  local flags=(--chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml"
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node --kubeconfig "$WORK/kubeconfig")

  log "box pin prowlarr: it follows ${tag}, on an earlier build of that tag"
  rebuild_image built "$repo" "$digest" "$EARLIER_TAG" || return 1
  "$WORK/box" pin prowlarr "$tag" --yes "${flags[@]}" >"$WORK/pin.txt" 2>&1 ||
    { cat "$WORK/pin.txt"; return 1; }
  cat "$WORK/pin.txt"
  rebuilt=$(recorded_pin prowlarr) || return 1
  recorded_pin prowlarr "$built" >/dev/null || return 1
  "$WORK/box" apply --yes "${flags[@]}" >"$WORK/pin-apply.txt" 2>&1 ||
    { cat "$WORK/pin-apply.txt"; return 1; }
  wait_image_ready prowlarr-0 "${repo}:${tag}@${built}" ||
    { echo "prowlarr-0 is not ready on the earlier build of its pinned tag"; return 1; }

  log "box update --timer: Kubernetes refuses Prowlarr's rebuilt image, so box keeps the one it has"
  $K apply -f - >/dev/null <<EOF || return 1
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicy
metadata: {name: s5n-e2e-refuse}
spec:
  failurePolicy: Fail
  matchConstraints:
    resourceRules:
      - {apiGroups: [apps], apiVersions: [v1], operations: [UPDATE], resources: [statefulsets], resourceNames: [prowlarr]}
  validations:
    - expression: "object.spec.template.spec.containers.all(c, !c.image.endsWith('${rebuilt}'))"
      message: "${REFUSED}"
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingAdmissionPolicyBinding
metadata: {name: s5n-e2e-refuse}
spec: {policyName: s5n-e2e-refuse, validationActions: [Deny]}
EOF
  policy_answers refused "${repo}:${tag}@${rebuilt}" || return 1
  copies=$(find "$CONFIG_PATH/.box/snapshots" -mindepth 2 -maxdepth 2 -name prowlarr | wc -l)
  jellyfin_playback_due || return 1
  if "$WORK/box" update --timer "${flags[@]}" >"$WORK/pin-refused.txt" 2>&1; then
    cat "$WORK/pin-refused.txt"
    echo "the timer's update passed although Kubernetes refuses the image"; return 1
  fi
  cat "$WORK/pin-refused.txt"
  says "$WORK/pin-refused.txt" "$REFUSED" ||
    { echo "the update failed for another reason than the refusal"; return 1; }
  wait_image_ready prowlarr-0 "${repo}:${tag}@${built}" ||
    { echo "prowlarr-0 is not back on the image it had"; return 1; }
  failed_pins_assert "$rebuilt" || return 1
  [ "$(find "$CONFIG_PATH/.box/snapshots" -mindepth 2 -maxdepth 2 -name prowlarr | wc -l)" -le $((copies + 1)) ] ||
    { echo "the failed update left more than one copy of Prowlarr's config"; return 1; }
  "$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/pin-status.txt" 2>&1 || true
  cat "$WORK/pin-status.txt"
  says "$WORK/pin-status.txt" "prowlarr (update failed)" ||
    { echo "box status does not list Prowlarr as held"; return 1; }

  log "box update --timer: the next run leaves Prowlarr alone"
  uid=$($K -n "$NS" get pod prowlarr-0 -o jsonpath='{.metadata.uid}') || return 1
  copies=$(find "$CONFIG_PATH/.box/snapshots" -mindepth 2 -maxdepth 2 -name prowlarr | wc -l)
  jellyfin_playback_due || return 1
  "$WORK/box" update --timer "${flags[@]}" >"$WORK/pin-held.txt" 2>&1 ||
    { cat "$WORK/pin-held.txt"; return 1; }
  cat "$WORK/pin-held.txt"
  says "$WORK/pin-held.txt" "the update to ${tag} failed. The timer will try again when that tag is rebuilt" ||
    { echo "the timer did not say that it leaves Prowlarr alone"; return 1; }
  [ "$($K -n "$NS" get pod prowlarr-0 -o jsonpath='{.metadata.uid}')" = "$uid" ] ||
    { echo "the timer restarted Prowlarr again"; return 1; }
  [ "$(find "$CONFIG_PATH/.box/snapshots" -mindepth 2 -maxdepth 2 -name prowlarr | wc -l)" = "$copies" ] ||
    { echo "the timer copied Prowlarr's config again"; return 1; }
  failed_pins_assert "$rebuilt" || return 1

  log "box update: a person's run tries again, and Prowlarr gets the rebuilt image"
  $K delete validatingadmissionpolicybinding,validatingadmissionpolicy s5n-e2e-refuse >/dev/null || return 1
  policy_answers allowed "${repo}:${tag}@${rebuilt}" || return 1
  "$WORK/box" update --yes "${flags[@]}" >"$WORK/pin-retried.txt" 2>&1 ||
    { cat "$WORK/pin-retried.txt"; return 1; }
  cat "$WORK/pin-retried.txt"
  wait_image_ready prowlarr-0 "${repo}:${tag}@${rebuilt}" ||
    { echo "prowlarr-0 is not ready on the rebuilt image"; return 1; }
  failed_pins_assert ""
}

# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
update_box() {
  # The dashboard is off for this box, and the update below leaves the values file alone.
  cat >>"$WORK/values.yaml" <<'EOF'

dashboard:
  enabled: false
EOF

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
  [ "$fail" = 0 ] || { echo "box bootstrap failed; stopping the update scenario"; return 0; }
  dashboard_off_assert "after the install"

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

  # ---- rc charts: unasked selection, min-box refusal, named install ---------
  # Versions derive from the tree chart so this works on the 0.8 tree and after the
  # 0.9 cut: rc1 installs on the tree box, rc2 is above it, stable replaces rc1.
  rc1=$(next_patch "$CHART_VERSION")-rc.1 || true
  rc2=$(next_patch "$CHART_VERSION")-rc.2 || true
  stable=$(next_patch "$CHART_VERSION") || true
  if [ -z "$rc1" ] || [ -z "$rc2" ] || [ -z "$stable" ]; then
    echo "could not derive rc charts from ${CHART_VERSION}"
    fail=1; return 0
  fi
  log "rc charts: publish ${rc1}, ${rc2} and later stable ${stable}"
  update_chart_floor "$WORK/chart-rc1" "$rc1" "$CHART_VERSION" || { fail=1; return 0; }
  update_chart_floor "$WORK/chart-rc2" "$rc2" "$rc2" || { fail=1; return 0; }

  # Unasked selection lists tags but must not resolve or pull either rc manifest.
  revision_before=$(helm_revision "$NS") || true
  values_before_rc=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  registry_lines=$(docker logs "$REGISTRY" 2>&1 | wc -l) || true
  if "$WORK/box" update --check --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/update-rc-check.txt" 2>&1; then
    cat "$WORK/update-rc-check.txt"
  else
    cat "$WORK/update-rc-check.txt"; fail=1; return 0
  fi
  grep -qF "s5n ${CHART_VERSION} is current" "$WORK/update-rc-check.txt" ||
    { echo "box update --check did not stay current on ${CHART_VERSION} with only rc charts published:"; head -5 "$WORK/update-rc-check.txt"; fail=1; }
  if grep -qF -e "$rc1" -e "$rc2" -e "→" "$WORK/update-rc-check.txt"; then
    echo "box update --check named an rc chart or planned a move:"; cat "$WORK/update-rc-check.txt"; fail=1
  fi
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/update-rc-noop.txt" 2>&1; then
    cat "$WORK/update-rc-noop.txt"
  else
    cat "$WORK/update-rc-noop.txt"; fail=1; return 0
  fi
  grep -qF "s5n ${CHART_VERSION} is current" "$WORK/update-rc-noop.txt" ||
    { echo "box update --yes did not stay current on ${CHART_VERSION} with only rc charts published:"; head -5 "$WORK/update-rc-noop.txt"; fail=1; }
  if grep -qF -e "$rc1" -e "$rc2" -e "→" "$WORK/update-rc-noop.txt"; then
    echo "box update --yes named an rc chart or planned a move:"; cat "$WORK/update-rc-noop.txt"; fail=1
  fi
  revision_after=$(helm_revision "$NS") || true
  [ "$revision_after" = "$revision_before" ] ||
    { echo "an unasked rc update moved the release from revision ${revision_before} to ${revision_after}"; fail=1; }
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$CHART_VERSION" ] ||
    { echo "an unasked rc update left the release on ${release_chart}, want ${CHART_VERSION}"; fail=1; }
  [ "$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)" = "$values_before_rc" ] ||
    { echo "an unasked rc update rewrote the values file"; fail=1; }
  # The registry's request log is the proof: the tag listing was recorded but no rc
  # manifest was resolved or pulled during either unasked update. The registry writes
  # a request's log after its response, so wait for the log to go quiet before judging
  # the delta. Box reads manifests as the default Go client; the Helm and curl publish
  # calls can land late in the delta and do not count as box resolving them.
  registry_stable=0
  registry_count=""
  for _ in $(seq 1 100); do
    docker logs "$REGISTRY" >"$WORK/registry-unasked.txt" 2>&1 || true
    count=$(wc -l <"$WORK/registry-unasked.txt") || true
    if [ "$count" = "$registry_count" ]; then
      registry_stable=$((registry_stable + 1))
    else
      registry_stable=0
      registry_count=$count
    fi
    [ "$registry_stable" -ge 10 ] && break
    sleep 0.1
  done
  tail -n +"$((registry_lines + 1))" "$WORK/registry-unasked.txt" >"$WORK/registry-unasked-delta.txt" || true
  grep -qF "/v2/charts/s5n/tags/list" "$WORK/registry-unasked-delta.txt" ||
    { echo "the registry request log did not record the unasked update's tag listing:"; head -5 "$WORK/registry-unasked-delta.txt"; fail=1; }
  rc_pulls=$(grep -F -e "/manifests/${rc1}" -e "/manifests/${rc2}" "$WORK/registry-unasked-delta.txt" |
    grep -v -e 'Helm/' -e 'curl/' || true)
  if [ -n "$rc_pulls" ]; then
    echo "an unasked update resolved an rc chart manifest (${rc1} or ${rc2}), not the Helm/curl publish calls:"
    printf '%s\n' "$rc_pulls" | head -5
    fail=1
  fi

  log "box update --check --chart-version ${rc2}: refused above the tree box's min-box"
  if "$WORK/box" update --check --chart-version "$rc2" --chart-repo "$CHART_REPO" \
    --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --paths-in-node --kubeconfig "$WORK/kubeconfig" \
    >"$WORK/update-rc2-refused.txt" 2>&1; then
    cat "$WORK/update-rc2-refused.txt"
    echo "box accepted ${rc2} although its min-box is above box ${CHART_VERSION}"
    fail=1; return 0
  fi
  cat "$WORK/update-rc2-refused.txt"
  if ! grep -qF "needs box ${rc2} or newer" "$WORK/update-rc2-refused.txt" ||
    ! grep -qF "this is box ${CHART_VERSION}" "$WORK/update-rc2-refused.txt"; then
    echo "the refusal does not name min-box ${rc2} and box ${CHART_VERSION}:"; head -5 "$WORK/update-rc2-refused.txt"; fail=1
  fi
  revision_after=$(helm_revision "$NS") || true
  [ "$revision_after" = "$revision_before" ] ||
    { echo "the refused ${rc2} check moved the release from revision ${revision_before} to ${revision_after}"; fail=1; }
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$CHART_VERSION" ] ||
    { echo "the refused ${rc2} check left the release on ${release_chart}, want ${CHART_VERSION}"; fail=1; }

  log "box update --yes --chart-version ${rc1}: installs the signed rc chart"
  if "$WORK/box" update --yes --chart-version "$rc1" --chart-repo "$CHART_REPO" \
    --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --paths-in-node --kubeconfig "$WORK/kubeconfig" \
    >"$WORK/update-rc1.txt" 2>&1; then
    cat "$WORK/update-rc1.txt"
  else
    cat "$WORK/update-rc1.txt"; fail=1; return 0
  fi
  grep -qF "s5n ${CHART_VERSION} → ${rc1} · 1 step" "$WORK/update-rc1.txt" ||
    { echo "the named rc update did not plan from ${CHART_VERSION} to ${rc1}:"; head -3 "$WORK/update-rc1.txt"; fail=1; }
  grep -qF "$rc1" "$WORK/update-rc1.txt" ||
    { echo "the rc install output does not show ${rc1}"; head -5 "$WORK/update-rc1.txt"; fail=1; }
  has_receipt "$WORK/update-rc1.txt" ||
    { echo "the rc install output has no healthy wiring receipt:"; grep -i "wiring" "$WORK/update-rc1.txt" | head -5; fail=1; }
  apps_ready rc1 "after installing ${rc1}" || return 0
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$rc1" ] ||
    { echo "the release is on ${release_chart}, want ${rc1}"; fail=1; }

  log "stable ${stable}: normal selection moves forward and rc is not an intermediate step"
  update_chart_floor "$WORK/chart-stable" "$stable" "$CHART_VERSION" || { fail=1; return 0; }
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/update-stable.txt" 2>&1; then
    cat "$WORK/update-stable.txt"
  else
    cat "$WORK/update-stable.txt"; fail=1; return 0
  fi
  grep -qF "s5n ${rc1} → ${stable} · 1 step" "$WORK/update-stable.txt" ||
    { echo "normal selection from ${rc1} did not move in one step to stable ${stable}:"; head -3 "$WORK/update-stable.txt"; fail=1; }
  if grep -qF "$rc2" "$WORK/update-stable.txt"; then
    echo "stable selection named rc ${rc2} as a step:"; grep -F "$rc2" "$WORK/update-stable.txt" | head -3; fail=1
  fi
  has_receipt "$WORK/update-stable.txt" ||
    { echo "the move to stable ${stable} has no healthy wiring receipt:"; grep -i "wiring" "$WORK/update-stable.txt" | head -5; fail=1; }
  apps_ready stable "after moving to ${stable}" || return 0
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$stable" ] ||
    { echo "the release is on ${release_chart}, want ${stable}"; fail=1; }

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
  release_b=$(next_patch "$stable") || true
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

  RESTART_ONLY=qbittorrent update_chart "$WORK/chart-b" "$release_b" sonarr "$BROKEN_TAG" prowlarr "$MOVED_TAG"

  # ---- the step -------------------------------------------------------------
  # A release from before the platform layer is in the registry too, below the one this
  # box runs: a listing that pulled every version ever published would stop here.
  log "the registry holds a release older than the installed one, with no platform.yaml"
  vintage_chart 0.0.1

  log "box update: the step moves both apps, and box puts sonarr back on the image it ran"
  update_b_started=$(date -u +%Y-%m-%dT%H:%M:%SZ) || true
  values_before_update=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  app_pods >"$WORK/pods-before-b.txt"
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-b.txt" 2>&1; then
    cat "$WORK/update-b.txt"
  else
    cat "$WORK/update-b.txt"; fail=1; return 0
  fi
  app_pods >"$WORK/pods-after-b.txt"
  plan_names_restarts "$WORK/pods-before-b.txt" "$WORK/pods-after-b.txt" "$WORK/update-b.txt" sonarr prowlarr || fail=1
  grep -qF "1 more app will restart" "$WORK/update-b.txt" ||
    { echo "the plan does not count qbittorrent, whose pod changes and image doesn't:"; head -1 "$WORK/update-b.txt"; fail=1; }
  [ "$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)" = "$values_before_update" ] ||
    { echo "box update rewrote the values file"; fail=1; }
  dashboard_off_assert "after the update"

  # The release from before the platform layer was passed over, not read: the plan
  # starts at the release this box runs.
  # The version alone, not inside an address: 127.0.0.1 holds the same digits.
  if grep -qE '(^|[^0-9.])0\.0\.1([^0-9.]|$)' "$WORK/update-b.txt"; then
    echo "box read release 0.0.1, which is below the installed release:"
    grep -E '(^|[^0-9.])0\.0\.1([^0-9.]|$)' "$WORK/update-b.txt" | head -3
    fail=1
  fi
  grep -qF "s5n ${stable} → ${release_b} · 1 step" "$WORK/update-b.txt" ||
    { echo "the update did not plan from the installed release ${stable} to ${release_b}:"; head -3 "$WORK/update-b.txt"; fail=1; }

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
  update_log=$(box_log update)
  if [ -z "$update_log" ] || [ ! -f "$update_log" ]; then
    echo "box update wrote no run log under ${BOX_LOG_DIR}"; find "${BOX_LOG_DIR}" -maxdepth 1 -name '*.log' 2>/dev/null | head; fail=1
  fi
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
  python3 - "$WORK/notices.log" "$stable" "$release_b" <<'PY' || fail=1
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
    *"last update ${stable} → ${release_b} "*) ;;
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
  if [ -z "$job_start" ] || [ -z "$job_done" ]; then
    echo "the step left no completed wiring Job (start '${job_start}', completion '${job_done}'): the hooks-on apply never ran it"; fail=1
  fi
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
  values_before_update=$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-c.txt" 2>&1; then
    cat "$WORK/update-c.txt"
  else
    cat "$WORK/update-c.txt"; fail=1; return 0
  fi
  [ "$(sha256sum "$WORK/values.yaml" | cut -d' ' -f1)" = "$values_before_update" ] ||
    { echo "box update rewrote the values file on the release C step"; fail=1; }
  dashboard_off_assert "after the release C update"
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
  [ "$fail" = 0 ] || { echo "update checks failed before release D; stopping after box rollback"; return 0; }

  # ---- a pinned app's update that Kubernetes refuses -----------------------
  failed_pin "$prowlarr_repo" "$prowlarr_digest" "$prowlarr_tag" || { fail=1; return 0; }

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
  local applied_digest=""
  rebuild_image applied_digest "$sonarr_repo" "$sonarr_digest" "$APPLIED_TAG" || { fail=1; return 0; }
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
  [ "$fail" = 0 ] || { echo "apply or rollback checks failed; stopping before the Plex token step"; return 0; }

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

  # ---- a rollback killed while it restored --------------------------------
  # What the kill leaves: sonarr stopped and marked, with settings the copy does not hold.
  # Its image is already the old one, so only the finish makes this apply install anything.
  log "a killed rollback: box apply puts back all of sonarr's settings and starts it"
  local copy_step
  copy_step=$(basename "$(dirname "$(find "$CONFIG_PATH/.box/snapshots" -mindepth 2 -maxdepth 2 -name sonarr | sort | tail -1)")")
  $K -n "$NS" exec sonarr-0 -c sonarr -- /bin/sh -c "sed -i '\\#$MARKER#d' /config/config.xml" || fail=1
  $K -n "$NS" scale statefulset/sonarr --replicas=0 >/dev/null || fail=1
  $K -n "$NS" wait --for=delete pod/sonarr-0 --timeout=180s >/dev/null 2>&1 || true
  grep -qF "$MARKER" "$CONFIG_PATH/sonarr/config.xml" &&
    { echo "the marker is still in sonarr's config, so nothing below proves the restore"; fail=1; }
  $K -n "$NS" annotate --overwrite statefulset/sonarr \
    "box.s5n/restoring=$($K -n "$NS" get statefulset/sonarr -o jsonpath='{.metadata.generation}') ${copy_step} pin" >/dev/null || fail=1
  if ! "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-killed-rollback.txt" 2>&1; then
    cat "$WORK/apply-killed-rollback.txt"; fail=1; return 0
  fi
  cat "$WORK/apply-killed-rollback.txt"
  grep -qF "settings restored to finish the rollback" "$WORK/apply-killed-rollback.txt" ||
    { echo "apply did not say it finished sonarr's rollback"; fail=1; }
  grep -qF "$MARKER" "$CONFIG_PATH/sonarr/config.xml" ||
    { echo "the marker is not back in ${CONFIG_PATH}/sonarr/config.xml: apply did not finish the restore"; fail=1; }
  wait_image_ready sonarr-0 "$sonarr_image" ||
    { echo "sonarr-0 is not ready on ${sonarr_image} after the apply (it runs $(pod_image sonarr-0 || true))"; fail=1; }
  values_pin_assert "$WORK/values.yaml" "$sonarr_tag" "$sonarr_digest" || fail=1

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
  [ "$fail" = 0 ] || { echo "Plex token checks failed; stopping before the preset step"; return 0; }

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
  grep -qF "another box command is running: try again when it ends" "$WORK/apply-locked.txt" ||
    { echo "the refused apply did not say why:"; cat "$WORK/apply-locked.txt"; fail=1; }
  kill "$holder" 2>/dev/null || true
  wait "$holder" 2>/dev/null || true

  log "a killed run: an app stopped for a copy and a Helm revision left pending"
  local generation
  generation=$($K -n "$NS" get statefulset/qbittorrent -o jsonpath='{.metadata.generation}') || fail=1
  $K -n "$NS" annotate statefulset/qbittorrent "box.s5n/stopped-to-copy=$((generation + 1))" >/dev/null || fail=1
  $K -n "$NS" scale statefulset/qbittorrent --replicas=0 >/dev/null || fail=1
  local pending
  pending=$($K -n "$NS" get secret -l owner=helm,name=s5n -o json | python3 -c '
import base64, gzip, json, sys
newest = max(json.load(sys.stdin)["items"], key=lambda s: int(s["metadata"]["labels"]["version"]))
rel = json.loads(gzip.decompress(base64.b64decode(base64.b64decode(newest["data"]["release"]))))
rel["version"] += 1
rel["info"]["status"] = "pending-upgrade"
name = "sh.helm.release.v1.s5n.v%d" % rel["version"]
labels = dict(newest["metadata"]["labels"], version=str(rel["version"]), status="pending-upgrade")
labels["box.s5n/update"] = "true"
labels["box.s5n/process"] = "killed"
body = base64.b64encode(base64.b64encode(gzip.compress(json.dumps(rel).encode()))).decode()
json.dump({"apiVersion": "v1", "kind": "Secret", "type": newest["type"], "data": {"release": body},
           "metadata": {"name": name, "namespace": newest["metadata"]["namespace"], "labels": labels}}, open(sys.argv[1], "w"))
print(name)' "$WORK/pending.json") || fail=1
  $K create -f "$WORK/pending.json" >/dev/null || fail=1

  status_names_unfinished update || fail=1
  if "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-unfinished.txt" 2>&1; then
    echo "box apply ran while an update was unfinished"; fail=1
  fi
  grep -qF "box update was interrupted. Run \`sudo box update\` to finish it" "$WORK/apply-unfinished.txt" ||
    { echo "the refused apply did not say why:"; cat "$WORK/apply-unfinished.txt"; fail=1; }
  $K -n "$NS" label secret "$pending" box.s5n/update- >/dev/null || fail=1
  status_names_unfinished apply || fail=1

  # The saved preset is one more thing apply has to do, and the conf keeps its values.
  if ! "$WORK/box" apply --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --record "$WORK/cluster.yaml" --kubeconfig "$WORK/kubeconfig" >"$WORK/apply-preset.txt" 2>&1; then
    cat "$WORK/apply-preset.txt"; fail=1; return 0
  fi
  grep -q "an earlier box command stopped it" "$WORK/apply-preset.txt" ||
    { echo "apply did not start the stopped app:"; cat "$WORK/apply-preset.txt"; fail=1; }
  [ "$($K -n "$NS" get secret "$pending" -o jsonpath='{.metadata.labels.status}')" = failed ] ||
    { echo "the unfinished revision is not marked failed"; fail=1; }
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
    cat "$WORK/shell-version.txt"; shell_pod_events; fail=1; return 0
  fi
  grep -qE '[0-9]+\.[0-9]+\.[0-9]+' "$WORK/shell-version.txt" ||
    { echo "box shell -- mkbrr version printed no version:"; cat "$WORK/shell-version.txt"; fail=1; }
  if "$WORK/box" shell "${shell_args[@]}" -- sh -c 'touch /data/shell-probe' >"$WORK/shell-touch.txt" 2>&1; then
    cat "$WORK/shell-touch.txt"
  else
    cat "$WORK/shell-touch.txt"; shell_pod_events; fail=1
  fi
  owner=$(stat -c '%u:%g' "$DATA_PATH/shell-probe" 2>/dev/null || true)
  [ "$owner" = "${SEEDBOX_PUID}:${SEEDBOX_PGID}" ] ||
    { echo "/data/shell-probe is owned by '${owner:-nothing}', want the seedbox's ${SEEDBOX_PUID}:${SEEDBOX_PGID}"; fail=1; }
  qbt_port=$($K -n "$NS" get svc qbittorrent -o jsonpath='{.spec.ports[0].port}')
  api=$("$WORK/box" shell "${shell_args[@]}" -- curl -fsS "http://qbittorrent:${qbt_port}/api/v2/app/version" 2>"$WORK/shell-api.err" || true)
  case "$api" in
    v*) echo "  qBittorrent answered ${api} through the shell" ;;
    *) echo "box shell reached no qBittorrent API: '${api}'"; cat "$WORK/shell-api.err" 2>/dev/null || true; shell_pod_events; fail=1 ;;
  esac
  left=$($K -n "$NS" get pods -l s5n.io/role=shell --no-headers 2>/dev/null | grep -c . || true)
  [ "$left" = 0 ] ||
    { echo "${left} shell pods are still in ${NS}:"; $K -n "$NS" get pods -l s5n.io/role=shell; fail=1; }

  return 0
}

shell_pod_events() {
  echo "the shell pods' events:"
  $K -n "$NS" get events --sort-by=.lastTimestamp 2>&1 | grep -E 'pod/box-shell-|[Ee]rror' || echo "  none"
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

