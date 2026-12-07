# shellcheck shell=bash
# flood's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_flood_values <file>: the values block a cell switches flood on with.
e2e_app_flood_values() { # e2e_app_flood_values <file>
  cat >>"$1" <<'EOF'

apps:
  flood:
    enabled: true
EOF
}

# e2e_app_flood_source <destination out>: one feed and one RSS rule, written
# through Flood's own API, whose destination is under the source's downloads. The
# destination is also written into the rule the box must read back.
e2e_app_flood_source() { # e2e_app_flood_source <destination out>
  local destout=${1:-$WORK/source/flood.destination}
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

# e2e_app_flood_check <destination file>: the box's Flood reads the rule the
# source had, with its destination on the box's data root, and drives the release's
# qBittorrent. Its own login is off, so the cookie comes from its authenticate route.
e2e_app_flood_check() { # e2e_app_flood_check <destination file>
  local rc
  migrate_forward "$NS" svc/flood 3000 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/flood" "${1:-$WORK/source/flood.destination}" <<'PY'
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
