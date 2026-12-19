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

# e2e_app_flood_rtorrent_add_check: one torrent added through Flood's own API at
# the daemon's default directory, then read back from the daemon. The same call
# passes on the current pin and with the filter dropping the redundant
# d.directory.set argument; the assertion is the resulting torrent's state.
e2e_app_flood_rtorrent_add_check() {
  local name="s5n-e2e-flood-multi" label="s5n-e2e-flood"
  local torrent="$WORK/flood-add.torrent" meta="$WORK/flood-add.json" hash rc
  rtorrent_e2e_stage_multifile "$NS" pod/rtorrent-0 "$name" "$torrent" "$meta" || return 1
  hash=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["infohash"])' "$meta") || return 1
  migrate_forward "$NS" svc/flood 3000 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/flood" "$torrent" "$label" <<'PY'
import base64, http.cookiejar, json, sys, urllib.error, urllib.request

base, torrent_path, label = sys.argv[1:4]
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None, method="GET"):
    request = urllib.request.Request(
        base + path,
        data=None if body is None else json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
        method=method,
    )
    try:
        with opener.open(request, timeout=60) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        raise SystemExit(f"flood {method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:300]}")
    return json.loads(raw) if raw.strip() else None

auth = api("/api/auth/authenticate", {}, "POST")
if not auth.get("success"):
    raise SystemExit(f"flood refused its own authenticate route: {auth!r}")

payload = {
    "files": [base64.b64encode(open(torrent_path, "rb").read()).decode()],
    "destination": "/data/downloads",
    "tags": [label],
    "start": True,
}
api("/api/torrents/add-files", payload, "POST")
PY
  then
    migrate_forward_stop
    return 1
  fi
  migrate_forward_stop
  rtorrent_e2e_assert_state "$NS" "$hash" "$name" "/data/downloads/$name" "$label" flood || return 1
}

# e2e_app_flood_check <destination file>: the box's Flood answers its own API, its
# Deployment carries the flags of the one client apps.flood.client names, and it
# lists that client's torrents. Its own login is off, so the cookie comes from its
# authenticate route. The destination file is the migration's; a fresh release has
# none, and then only the client is asserted.
e2e_app_flood_check() { # e2e_app_flood_check <destination file>
  local rc destfile=${1:-$WORK/source/flood.destination}
  $K -n "$NS" get statefulset flood -o json >"$WORK/flood-sts.json" ||
    { echo "the release runs no flood StatefulSet"; return 1; }
  migrate_forward "$NS" svc/flood 3000 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/flood" "$destfile" "$WORK/flood-sts.json" \
    "$WORK/flood.client" <<'PY'
import http.cookiejar, json, os, sys, time, urllib.error, urllib.request

base, destfile, stsfile, clientfile = sys.argv[1:5]
# The one client the chart gave Flood, from the environment it sets: only that
# client's flags are there, and they name the release's Service.
sts = json.load(open(stsfile, encoding="utf-8"))
container = next(c for c in sts["spec"]["template"]["spec"]["containers"] if c["name"] == "flood")
env = {e["name"]: e.get("value") for e in container.get("env") or []}
groups = {
    "rtorrent": ["FLOOD_OPTION_RTHOST", "FLOOD_OPTION_RTPORT"],
    "qbittorrent": ["FLOOD_OPTION_QBURL", "FLOOD_OPTION_QBUSER", "FLOOD_OPTION_QBPASS"],
    "transmission": ["FLOOD_OPTION_TRURL", "FLOOD_OPTION_TRUSER", "FLOOD_OPTION_TRPASS"],
    "deluge": ["FLOOD_OPTION_DEHOST", "FLOOD_OPTION_DEPORT", "FLOOD_OPTION_DEUSER", "FLOOD_OPTION_DEPASS"],
}
present = [client for client, names in groups.items() if any(name in env for name in names)]
if len(present) != 1:
    raise SystemExit(f"flood carries the flags of {present}, want exactly one client's")
client = present[0]
extra = [name for other, names in groups.items() if other != client for name in names if name in env]
if extra:
    raise SystemExit(f"flood drives {client} and also sets {extra}")
if client == "qbittorrent" and not str(env.get("FLOOD_OPTION_QBURL") or "").startswith("http://qbittorrent:"):
    raise SystemExit(f"flood's qBittorrent URL is {env.get('FLOOD_OPTION_QBURL')!r}")
if client == "rtorrent" and (env.get("FLOOD_OPTION_RTHOST") != "rtorrent" or not env.get("FLOOD_OPTION_RTPORT")):
    raise SystemExit(f"flood's rTorrent address is {env.get('FLOOD_OPTION_RTHOST')}:{env.get('FLOOD_OPTION_RTPORT')}")
if client == "transmission" and not str(env.get("FLOOD_OPTION_TRURL") or "").endswith("/transmission/rpc"):
    raise SystemExit(f"flood's Transmission URL is {env.get('FLOOD_OPTION_TRURL')!r}, want the daemon's RPC path")
if client == "deluge" and env.get("FLOOD_OPTION_DEHOST") != "deluge":
    raise SystemExit(f"flood's Deluge host is {env.get('FLOOD_OPTION_DEHOST')!r}")
with open(clientfile, "w") as fh:
    fh.write(client + " " + str(env.get("FLOOD_OPTION_RTPORT") or "") + "\n")

# The migration's rule, when there is one: the source saved under /downloads, and
# the plan renames that onto the box's /data/downloads.
want_rule = None
if os.path.exists(destfile):
    source = open(destfile).read().strip()
    if not source.startswith("/downloads/"):
        raise SystemExit(f"the seeded destination {source!r} is not under the source's /downloads")
    want_rule = "/data/downloads/" + source[len("/downloads/"):]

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

if want_rule is not None:
    rules = api("/api/feed-monitor/rules") or []
    destinations = [r.get("destination") for r in rules if r.get("type") == "rule"]
    if destinations != [want_rule]:
        raise SystemExit(f"flood's migrated rule saves to {destinations}, want [{want_rule!r}]")

try:
    connected = api("/api/client/connection-test")
except urllib.error.HTTPError as err:
    raise SystemExit(f"flood's connection test answered {err.code}: {err.read().decode('utf-8', 'replace')[:200]}")
if connected.get("isConnected") is not True:
    raise SystemExit(f"flood is not connected to the release's {client}: {connected!r}")

# The migration's source seeded one torrent in the client it ran, so after the
# migration Flood listing that torrent is Flood reading the chosen client's list.
# A fresh release seeds none, and then the list only has to answer. Flood reads the
# client's list on its own poll, so the first answer can still be empty.
seeded = {"qbittorrent": "s5n-e2e-sample.bin", "rtorrent": "rtorrent.mkv"}.get(client, "") if want_rule is not None else ""
def torrent_names(answer):
    # The route answers {id, torrents}, torrents keyed by hash; some builds answer
    # the keyed object or an array. Every shape carries the same torrent objects.
    if isinstance(answer, dict) and isinstance(answer.get("torrents"), dict):
        items = answer["torrents"].values()
    elif isinstance(answer, dict):
        items = answer.values()
    elif isinstance(answer, list):
        items = answer
    else:
        raise SystemExit(f"flood's torrent list is {type(answer).__name__}, want an object or a list")
    return [t.get("name") for t in items if isinstance(t, dict)]

names = []
for _ in range(30):
    names = torrent_names(api("/api/torrents"))
    if not seeded or seeded in names:
        break
    time.sleep(2)
if seeded and seeded not in names:
    raise SystemExit(f"flood's {client} lists {names}, want the seeded {seeded!r}")
print(f"  flood: drives the release's {client} and lists {len(names)} torrent(s): {', '.join(str(n) for n in names)}")
PY
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || return "$rc"

  # A Flood that drives rTorrent reaches the filter's SCGI listener, not the daemon:
  # the same policy as /RPC2 answers there, so execute.throw is refused and its
  # command never runs. The call is made from the Flood pod, the one caller the
  # policy admits to that port.
  local client port
  read -r client port <"$WORK/flood.client" || true
  [ "$client" = rtorrent ] || return 0
  [ -n "$port" ] || { echo "flood drives rTorrent but names no filter port"; return 1; }
  local reply
  reply=$($K -n "$NS" exec flood-0 -- /usr/local/bin/node -e '
const net = require("net");
const port = Number(process.argv[1]);
const body = "<methodCall><methodName>execute.throw</methodName><params>"
  + "<param><value><string></string></value></param>"
  + "<param><value><string>sh</string></value></param>"
  + "<param><value><string>-c</string></value></param>"
  + "<param><value><string>touch /data/.s5n-scgi-pwned</string></value></param>"
  + "</params></methodCall>";
const NUL = String.fromCharCode(0);
const header = ["CONTENT_LENGTH", Buffer.byteLength(body), "SCGI", "1", "REQUEST_METHOD", "POST", "REQUEST_URI", "/RPC2", "CONTENT_TYPE", "text/xml", ""].join(NUL);
const socket = net.connect(port, "rtorrent", () => socket.end(header.length + ":" + header + "," + body));
let answer = "";
socket.setEncoding("utf8");
socket.on("data", (chunk) => { answer += chunk; });
socket.on("end", () => process.stdout.write(answer));
socket.on("error", (err) => { console.error(err.message); process.exit(1); });
' "$port" 2>&1 || true)
  if ! grep -q "faultCode" <<<"$reply" || ! grep -q "execute.throw" <<<"$reply"; then
    echo "the filter's SCGI port answered ${reply:-nothing} to execute.throw, want an XML-RPC fault naming it"
    return 1
  fi
  if $K -n "$NS" exec flood-0 -- test -e /data/.s5n-scgi-pwned 2>/dev/null; then
    echo "execute.throw reached the daemon through the SCGI port: the filter is not in front of it"
    return 1
  fi
  echo "  flood: the filter's SCGI port refuses execute.throw, and nothing ran"
  e2e_app_flood_rtorrent_add_check || return 1
}
