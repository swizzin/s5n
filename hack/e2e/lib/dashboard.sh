# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- the dashboard: one pod serving the page and the API ----------------------
# The page is bento's build, baked into the s5n image; the API it reads is this
# box's and answers from memory. Every enabled app is in the list, the Service each
# status comes from is not, and the page and the API are behind the box's login like
# every app path: a viewer with no session gets the portal.
#
# assert_dashboard <address> <ca-file|->.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
assert_dashboard() {
  local addr=$1 ca=$2
  local ca_args=(--cacert "$ca")
  [ "$ca" = - ] && ca_args=(-k)
  local jar="$WORK/dashboard-jar.txt"
  local hdrs="$WORK/dashboard-headers.txt"
  local code location etag cache asset
  rm -f "$jar"

  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -H 'Accept: text/html' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/api/box/v1/apps" \
    2>"$WORK/dashboard.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  dashboard: /api/box/v1/apps with no cookie: ${code} -> ${location%%\?*}"
  [ "$code" = 302 ] ||
    { echo "the dashboard's API answered ${code} with no session: it is not behind the login"; fail=1; }
  case "$location" in
    "https://${DOMAIN}/auth/"*) : ;;
    *) echo "the dashboard's API sent the browser to ${location}, not the portal"; fail=1 ;;
  esac

  # The page is the box's front door, and the login is in front of it too.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -H 'Accept: text/html' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/" \
    2>"$WORK/dashboard.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  dashboard: / with no cookie: ${code} -> ${location%%\?*}"
  [ "$code" = 302 ] ||
    { echo "the dashboard's page answered ${code} with no session: it is not behind the login"; fail=1; }
  case "$location" in
    "https://${DOMAIN}/auth/"*) : ;;
    *) echo "the dashboard's page sent the browser to ${location}, not the portal"; fail=1 ;;
  esac

  portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/api/box/v1/apps" "$addr" "$ca"
  echo "  dashboard: POST /auth/api/firstfactor: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] ||
    { echo "the portal refused the box's own account (${PORTAL_CODE})"; fail=1; }

  # The page is the API pod's own files: the shell at /, a client route the build
  # has no file for falling back to it, and a hashed asset the browser may keep for
  # a year. Its cache headers are what prove the pod served it.
  code=$(curl -sS -D "$hdrs" -o "$WORK/dashboard-index.html" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" -H 'Accept: text/html' \
    "https://${DOMAIN}/" 2>"$WORK/dashboard.err" || true)
  echo "  dashboard: GET / with that session: ${code}"
  [ "$code" = 200 ] ||
    { echo "the dashboard's page answered ${code} to a signed-in request"; fail=1; }
  grep -q '<title>s5n' "$WORK/dashboard-index.html" ||
    { echo "the dashboard's page is not the box's shell: $(head -c 120 "$WORK/dashboard-index.html")"; fail=1; }
  cache=$(sed -n 's/^[Cc]ache-[Cc]ontrol: *//p' "$hdrs" | tr -d '\r' | head -1)
  case "$cache" in
    no-cache*) : ;;
    *) echo "the shell's Cache-Control is '${cache}': a deploy would not be picked up"; fail=1 ;;
  esac

  code=$(curl -sS -o "$WORK/dashboard-client-route.html" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" -H 'Accept: text/html' \
    "https://${DOMAIN}/apps/no-such-page" 2>"$WORK/dashboard.err" || true)
  echo "  dashboard: GET a client route with that session: ${code}"
  [ "$code" = 200 ] || { echo "the dashboard answered ${code} to a client route"; fail=1; }
  grep -q '<title>s5n' "$WORK/dashboard-client-route.html" ||
    { echo "a path the build has no file for did not fall back to the shell"; fail=1; }

  asset=$(python3 - "$WORK/dashboard-index.html" <<'PY'
import re
import sys

html = open(sys.argv[1], encoding="utf-8").read()
found = re.search(r"/_app/immutable/[^\"']+", html)
print(found.group(0) if found else "")
PY
)
  if [ -z "$asset" ]; then
    echo "the dashboard's shell names no hashed asset, so nothing proves its caching"
    fail=1
  else
    : >"$hdrs"
    code=$(curl -sS -D "$hdrs" -o /dev/null -w '%{http_code}' -b "$jar" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${asset}" \
      2>"$WORK/dashboard.err" || true)
    cache=$(sed -n 's/^[Cc]ache-[Cc]ontrol: *//p' "$hdrs" | tr -d '\r' | head -1)
    echo "  dashboard: ${asset}: ${code} with Cache-Control '${cache}'"
    [ "$code" = 200 ] || { echo "the shell's hashed asset answered ${code}"; fail=1; }
    case "$cache" in
      *immutable*max-age=31536000*) : ;;
      *) echo "a hashed asset's Cache-Control is '${cache}', not immutable for a year"; fail=1 ;;
    esac
  fi

  : >"$hdrs"
  code=$(curl -sS -D "$hdrs" -o "$WORK/dashboard-apps.json" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    -H 'Accept: application/json' -H 'X-Requested-With: XMLHttpRequest' \
    "https://${DOMAIN}/api/box/v1/apps" 2>"$WORK/dashboard.err" || true)
  echo "  dashboard: GET /api/box/v1/apps with that session: ${code}"
  [ "$code" = 200 ] ||
    { echo "the dashboard's API answered ${code} to a signed-in request"; fail=1; return 0; }
  etag=$(sed -n 's/^[Ee][Tt]ag: *//p' "$hdrs" | tr -d '\r' | head -1)
  # The list is one file read and its bytes: a viewer that has the ETag gets nothing back.
  code=$(curl -sS -o /dev/null -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    -H "If-None-Match: ${etag}" -H 'X-Requested-With: XMLHttpRequest' \
    "https://${DOMAIN}/api/box/v1/apps" 2>"$WORK/dashboard.err" || true)
  echo "  dashboard: the same list with its ETag ${etag}: ${code}"
  [ "$code" = 304 ] || { echo "a re-validated app list answered ${code}, want 304"; fail=1; }

  APPS="$APPS" python3 - "$WORK/dashboard-apps.json" "$DOMAIN" <<'PY' || fail=1
import json
import os
import sys

path, host = sys.argv[1], sys.argv[2]
try:
    doc = json.load(open(path, encoding="utf-8"))
except ValueError:
    sys.exit("the app list is not JSON: %r" % open(path, encoding="utf-8").read()[:200])
problems = []
if doc.get("host") != host:
    problems.append("host is %r, want the box's %r" % (doc.get("host"), host))
if not doc.get("s5n"):
    problems.append("the list names no s5n release")
if not doc.get("theme"):
    problems.append("the list names no theme, so the page starts in none")
apps = doc.get("apps") or []
want = {a for a in os.environ["APPS"].split(",") if a}
have = {}
for app in apps:
    have.setdefault(app.get("app"), []).append(app)
    for key in ("id", "app", "title", "group", "href"):
        if not app.get(key):
            problems.append("%r has no %s" % (app.get("id"), key))
    for key in ("probe", "service"):
        if key in app:
            problems.append("%r carries %s, which is the API's own" % (app.get("id"), key))
    href = app.get("href") or ""
    if not (href.startswith("/") or href.startswith("https://")):
        problems.append("%r opens at %r" % (app.get("id"), href))
    if app.get("group") not in ("torrent", "usenet", "indexers", "library", "media", "tools"):
        problems.append("%r is in group %r" % (app.get("id"), app.get("group")))
missing = sorted(want - set(have))
extra = sorted(set(have) - want)
if missing:
    problems.append("not in the list: " + ", ".join(missing))
if extra:
    problems.append("in the list and not enabled: " + ", ".join(extra))
# Every instance is one row, and its id is the instance: two rows named alike are
# two cards for one app.
ids = [a.get("id") for a in apps]
if len(ids) != len(set(ids)):
    problems.append("two rows share an id")
if any(" " in (i or "") for i in ids):
    problems.append("a row's id is not a DNS label")
if not any(a.get("version") for a in apps):
    problems.append("no app carries a version: the chart's pins are missing")
if problems:
    print("the dashboard's app list: " + "; ".join(problems))
    sys.exit(1)
print("  dashboard: %d apps, one row per enabled app and its instances" % len(apps))
PY

  # me is what the login forwards: the name it admitted and where sign-out goes.
  code=$(curl -sS -o "$WORK/dashboard-me.json" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    -H 'Accept: application/json' -H 'X-Requested-With: XMLHttpRequest' \
    "https://${DOMAIN}/api/box/v1/me" 2>"$WORK/dashboard.err" || true)
  echo "  dashboard: GET /api/box/v1/me with that session: ${code}"
  [ "$code" = 200 ] || { echo "me answered ${code} to a signed-in request"; fail=1; }
  LOGIN="$LOGIN" python3 - "$WORK/dashboard-me.json" <<'PY' || fail=1
import json
import os
import sys

try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
except ValueError:
    sys.exit("me is not JSON: %r" % open(sys.argv[1], encoding="utf-8").read()[:200])
if doc.get("user") != os.environ["LOGIN"]:
    sys.exit("me names %r, want the account the portal admitted %r" % (doc.get("user"), os.environ["LOGIN"]))
if not doc.get("logout"):
    sys.exit("me carries no sign-out address")
print("  dashboard: signed in as %s" % doc["user"])
PY

  # The edge overwrites a client-sent Remote-User, and the dashboard route has no
  # header filter of its own: a forged header must still read as the admitted login.
  code=$(curl -sS -o "$WORK/dashboard-me-forged.json" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    -H 'Remote-User: intruder' \
    -H 'Accept: application/json' -H 'X-Requested-With: XMLHttpRequest' \
    "https://${DOMAIN}/api/box/v1/me" 2>"$WORK/dashboard.err" || true)
  echo "  dashboard: GET /api/box/v1/me with a forged Remote-User: ${code}"
  [ "$code" = 200 ] || { echo "me with a forged Remote-User answered ${code}"; fail=1; }
  LOGIN="$LOGIN" python3 - "$WORK/dashboard-me-forged.json" <<'PY' || fail=1
import json
import os
import sys

try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
except ValueError:
    sys.exit("me with a forged Remote-User is not JSON: %r" % open(sys.argv[1], encoding="utf-8").read()[:200])
if doc.get("user") != os.environ["LOGIN"]:
    sys.exit("me with a forged Remote-User names %r, want the admitted account %r"
             % (doc.get("user"), os.environ["LOGIN"]))
print("  dashboard: a forged Remote-User still reads as %s" % doc["user"])
PY

  # The status stream is one connection the route must not time out, and it opens with
  # the snapshot rather than an empty page.
  curl -sS -N --max-time 2 -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
    -H 'Accept: text/event-stream' -H 'X-Requested-With: XMLHttpRequest' \
    "https://${DOMAIN}/api/box/v1/status" >"$WORK/dashboard-status.txt" 2>"$WORK/dashboard.err" || true
  grep -q '^retry: 5000' "$WORK/dashboard-status.txt" ||
    { echo "the status stream carries no retry hint: $(head -c 200 "$WORK/dashboard-status.txt")"; fail=1; }
  grep -q '^event: snapshot' "$WORK/dashboard-status.txt" ||
    { echo "the status stream opened with no snapshot: $(head -c 200 "$WORK/dashboard-status.txt")"; fail=1; }
  echo "  dashboard: the status stream opened with a snapshot"

  # The snapshot must say every listed app is up. The apps answered the e2e's own waits by
  # now, so an app the API reads as down is the API failing to read Kubernetes: a Role that
  # does not grant EndpointSlices, a policy that does not admit the API server, or a Service
  # the config does not name -- the class of bug no render can show. The snapshot fills as
  # soon as the list is read, and the poll covers a reconnect.
  local tries=0 verdict=""
  while :; do
    curl -sS -N --max-time 2 -b "$jar" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
      -H 'Accept: text/event-stream' -H 'X-Requested-With: XMLHttpRequest' \
      "https://${DOMAIN}/api/box/v1/status" >"$WORK/dashboard-status.txt" 2>"$WORK/dashboard.err" || true
    verdict=$(python3 - "$WORK/dashboard-apps.json" "$WORK/dashboard-status.txt" <<'PY'
import json
import sys

apps = [a["id"] for a in json.load(open(sys.argv[1], encoding="utf-8")).get("apps") or []]
snapshot = None
lines = open(sys.argv[2], encoding="utf-8").read().splitlines()
for i, line in enumerate(lines):
    if line == "event: snapshot" and i + 1 < len(lines) and lines[i + 1].startswith("data: "):
        snapshot = json.loads(lines[i + 1][len("data: "):])
        break
if snapshot is None:
    print("no snapshot data")
    sys.exit()
state = {s["id"]: s["state"] for s in snapshot.get("apps") or []}
wrong = ["%s=%s" % (a, state.get(a, "unchecked")) for a in apps if state.get(a) != "up"]
print(", ".join(wrong) if wrong else "ok")
PY
)
    [ "$verdict" = ok ] && break
    tries=$((tries + 1))
    [ "$tries" -ge 8 ] && break
    sleep 5
  done
  if [ "$verdict" = ok ]; then
    echo "  dashboard: the snapshot reads every listed app as up"
  else
    echo "the dashboard's API cannot read these apps as up after $((tries * 5)) s: ${verdict}"
    fail=1
  fi

  # ---- the attention record ---------------------------------------------------
  # box creates <release>-attention with the box's first condition, so the pod
  # started with the mount optional and no ConfigMap behind it. The kubelet projects
  # it when it appears, and the API polls the file: a notice must reach the stream
  # without a restart, and clearing it must reach the stream too.
  local notice='[{"id":"stopped","event":"stopped","text":"e2e: this box needs a person","since":"2026-12-12T00:00:00Z"}]'
  $K -n "$NS" create configmap s5n-attention --from-literal=notices.json="$notice" >/dev/null ||
    { echo "the attention record could not be created"; fail=1; }
  attention_wait "$WORK/dashboard-attention.txt" present "$jar" "$addr" "${ca_args[@]}"
  [ "$ATTENTION" = ok ] || { echo "the dashboard's stream carried no notice after 150 s: ${ATTENTION}"; fail=1; }
  [ "$ATTENTION" = ok ] && echo "  dashboard: a notice box wrote reached the stream"
  # box clears by writing an empty list and never deletes the ConfigMap, so clear it
  # the same way.
  $K -n "$NS" patch configmap s5n-attention --type merge -p '{"data":{"notices.json":"[]"}}' >/dev/null ||
    { echo "the attention record could not be cleared"; fail=1; }
  attention_wait "$WORK/dashboard-attention.txt" absent "$jar" "$addr" "${ca_args[@]}"
  [ "$ATTENTION" = ok ] || { echo "the dashboard's stream kept a notice that cleared: ${ATTENTION}"; fail=1; }
  [ "$ATTENTION" = ok ] && echo "  dashboard: the cleared record left the stream"
  $K -n "$NS" delete configmap s5n-attention --ignore-not-found >/dev/null || true
}

# attention_wait <file> <present|absent> <jar> <address> <curl args...>: poll the status
# stream's snapshot until it carries the e2e's one notice, or stops carrying it. Up to
# 150 s: the kubelet's ConfigMap sync period is the part box does not control, and the
# verdict is left in ATTENTION.
attention_wait() {
  local file=$1 want=$2 jar=$3 addr=$4
  shift 4
  local tries=0
  ATTENTION="no snapshot"
  while :; do
    curl -sS -N --max-time 2 -b "$jar" --resolve "${DOMAIN}:443:${addr}" "$@" \
      -H 'Accept: text/event-stream' -H 'X-Requested-With: XMLHttpRequest' \
      "https://${DOMAIN}/api/box/v1/status" >"$file" 2>"$WORK/dashboard.err" || true
    ATTENTION=$(WANT="$want" python3 - "$file" <<'PY'
import json
import os
import sys

lines = open(sys.argv[1], encoding="utf-8").read().splitlines()
snapshot = None
for i, line in enumerate(lines):
    if line == "event: snapshot" and i + 1 < len(lines) and lines[i + 1].startswith("data: "):
        snapshot = json.loads(lines[i + 1][len("data: "):])
        break
if snapshot is None:
    print("no snapshot")
    sys.exit()
ids = [n.get("id") for n in snapshot.get("notices") or []]
want = os.environ["WANT"] == "present"
print("ok" if ("stopped" in ids) == want else "the snapshot's notices are %r" % ids)
PY
)
    [ "$ATTENTION" = ok ] && return 0
    tries=$((tries + 1))
    [ "$tries" -ge 30 ] && return 0
    sleep 5
  done
}

