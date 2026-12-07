# shellcheck shell=bash
# jackett's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_jackett_values <file>: the values block a cell switches jackett on with.
e2e_app_jackett_values() { # e2e_app_jackett_values <file>
  cat >>"$1" <<'EOF'

apps:
  jackett:
    enabled: true
EOF
}

# e2e_app_jackett_source <src> <key out>: the app's own API key, and one public
# indexer configured through its API. A public definition has no login section, so
# applying its configuration stores it without calling the tracker: the fixture talks
# to no site. The key is read from the settings file the app wrote it in.
e2e_app_jackett_source() { # e2e_app_jackett_source <src> <key out>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/jackett.key} key
  for _ in $(seq 1 180); do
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

# e2e_app_jackett_check <key file>: the settings the chart seals on the box --
# port, prefix and no dashboard password -- the API key the source had, and the one
# indexer it was migrated with. The list is read through the app's own API, so a
# file the app rejected would not pass.
e2e_app_jackett_check() { # e2e_app_jackett_check <key file>
  local keyfile=${1:-$WORK/source/jackett.key} key rc
  key=$(cat "$keyfile")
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
