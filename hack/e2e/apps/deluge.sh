# shellcheck shell=bash
# deluge's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_deluge_values <file>: the values block a cell switches deluge on with.
e2e_app_deluge_values() { # e2e_app_deluge_values <file>
  cat >>"$1" <<'EOF'

apps:
  deluge:
    enabled: true
EOF
}

# e2e_app_deluge_config <config dir>: the files both of the source's processes read,
# written before either starts, because a fresh pair races two generated daemon passwords
# (apps/deluge/README.md, "A first start"). The web login is this run's own. The watch
# folder its AutoAdd plugin keeps, and the plugin directory a distribution package scans,
# are the migration's: one moves with the downloads and the other is the image's own.
e2e_app_deluge_config() { # e2e_app_deluge_config <config dir>
  local dir=$1 salt hash
  salt=$(openssl rand -hex 20)
  hash=$(printf '%s%s' "$salt" "$MIGRATE_APPS_DELUGE_PASSWORD" | openssl sha1 | awk '{print $2}')
  printf 'localclient:%s:10\n' "$MIGRATE_APPS_DELUGE_PASSWORD" >"$dir/auth"
  cat >"$dir/core.conf" <<'EOF'
{"format": 1, "file": 1}
{"autoadd_location": "/downloads/watch", "download_location": "/downloads", "move_completed": false, "allow_remote": false, "plugins_location": "/usr/lib/python3/dist-packages/deluge/plugins"}
EOF
  cat >"$dir/autoadd.conf" <<'EOF'
{"format": 1, "file": 1}
{"next_id": 2, "watchdirs": {"1": {"abspath": "/downloads/watch", "download_location": "/downloads/tv", "enabled": false, "path": "/downloads/watch"}}}
EOF
  cat >"$dir/hostlist.conf" <<EOF
{"format": 1, "file": 3}
{"hosts": [["localclient", "127.0.0.1", 58846, "localclient", "${MIGRATE_APPS_DELUGE_PASSWORD}"]]}
EOF
  cat >"$dir/web.conf" <<EOF
{"format": 1, "file": 2}
{"default_daemon": "localclient", "interface": "0.0.0.0", "port": 8112, "base": "/", "pwd_salt": "${salt}", "pwd_sha1": "${hash}"}
EOF
}

# e2e_app_deluge_source <src>: one torrent added through the web UI's JSON API, from
# a .torrent this script makes, over the downloads tree the Arrs import from.
# e2e_app_deluge_before_start: both of the source's processes read these files, and a
# fresh pair races two generated daemon passwords (apps/deluge/README.md, "A first start").
e2e_app_deluge_before_start() {
  e2e_app_deluge_config "${CELL_SRC}/var/data/deluge"
}

e2e_app_deluge_source() { # e2e_app_deluge_source <src>
  local src=${1:-${CELL_SRC:-}} rc
  local file="$src/var/data/Downloads/deluge.mkv" torrent="$src/var/data/deluge/deluge.torrent"
  printf 's5n e2e: a downloaded file Deluge checks the torrent against\n' >"$file"
  python3 hack/make-torrent.py --file "$file" --name deluge.mkv \
    --announce http://tracker.example.test/announce --out "$torrent" \
    --meta "$WORK/source/deluge-torrent.json" >/dev/null ||
    { echo "could not make the source Deluge's torrent"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/deluge 8112 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$torrent" "$MIGRATE_APPS_DELUGE_PASSWORD" <<'PY'
import base64, json, sys, time, urllib.error, urllib.request

base, torrent_file, password = sys.argv[1:4]
cookie = None

def call(method, params):
    global cookie
    headers = {"Content-Type": "application/json"}
    if cookie:
        headers["Cookie"] = cookie
    request = urllib.request.Request(base + "/json",
                                     data=json.dumps({"method": method, "params": params, "id": 1}).encode(),
                                     headers=headers, method="POST")
    with urllib.request.urlopen(request, timeout=60) as resp:
        for value in resp.headers.get_all("Set-Cookie") or []:
            if value.startswith("_session_id="):
                cookie = value.split(";", 1)[0]
        doc = json.loads(resp.read() or b"{}")
    if doc.get("error"):
        sys.exit("%s: %r" % (method, doc["error"]))
    return doc.get("result")

for _ in range(120):
    try:
        if call("auth.login", [password]) is True:
            break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("the source Deluge's web API never answered auth.login")

if call("web.connected", []) is not True:
    for _ in range(60):
        hosts = call("web.get_hosts", []) or []
        if hosts:
            call("web.connect", [hosts[0][0]])
            if call("web.connected", []) is True:
                break
        time.sleep(1)
    else:
        sys.exit("the source Deluge's web UI never connected to its own daemon")

with open(torrent_file, "rb") as fh:
    filedump = base64.b64encode(fh.read()).decode()
if not call("core.add_torrent_file", ["deluge.torrent", filedump, {"download_location": "/downloads"}]):
    sys.exit("the source Deluge added no torrent")

rows = {}
for _ in range(120):
    rows = call("core.get_torrents_status", [{}, ["name", "save_path", "progress"]]) or {}
    if len(rows) == 1 and list(rows.values())[0].get("progress") == 100.0:
        break
    time.sleep(1)
else:
    sys.exit("the source Deluge never verified the torrent: %r" % (rows,))
row = list(rows.values())[0]
if row.get("save_path") != "/downloads":
    sys.exit("the source torrent's save_path is %r, want /downloads" % (row.get("save_path"),))
print("  deluge: added %r at %s, verified complete"
      % (row.get("name"), row.get("save_path")), file=sys.stderr)
PY
  rc=$?
  migrate_forward_stop
  if [ "$rc" != 0 ]; then
    echo "  the source Deluge's view of /downloads:"
    $K -n "$MIGRATE_LEGACY_NS" exec deployment/deluge -c deluge -- sh -c \
      'id; ls -lan /downloads; wc -c /downloads/deluge.mkv' 2>&1 | sed 's/^/    /' || true
    echo "  the source Deluge's logs:"
    $K -n "$MIGRATE_LEGACY_NS" logs deployment/deluge -c deluge --tail=80 2>&1 | sed 's/^/    /' || true
    return "$rc"
  fi
  [ -s "$src/var/data/deluge/state/torrents.state" ] ||
    { echo "the source Deluge wrote no state/torrents.state, so the migration has no stored save path to rewrite"; return 1; }
  echo "  deluge: one torrent, its state saved under the source's config"
}

# e2e_app_deluge_json <url> <password> <python statements>: one signed-in session
# against Deluge's JSON API, with the cookie auth.login hands back.
e2e_app_deluge_json() { # e2e_app_deluge_json <url> <password> <statements>
  python3 - "$1" "$2" "$3" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, password, script = sys.argv[1:4]
cookie = None

def call(method, params):
    global cookie
    headers = {"Content-Type": "application/json"}
    if cookie:
        headers["Cookie"] = cookie
    request = urllib.request.Request(base + "/json",
                                     data=json.dumps({"method": method, "params": params, "id": 1}).encode(),
                                     headers=headers, method="POST")
    with urllib.request.urlopen(request, timeout=60) as resp:
        for value in resp.headers.get_all("Set-Cookie") or []:
            if value.startswith("_session_id="):
                cookie = value.split(";", 1)[0]
        doc = json.loads(resp.read() or b"{}")
    if doc.get("error"):
        sys.exit("%s: %r" % (method, doc["error"]))
    return doc.get("result")

for _ in range(120):
    try:
        if call("auth.login", [password]) is True:
            break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("the migrated Deluge's web API never accepted the release Secret's password")

exec(script)
PY
}

# e2e_app_deluge_check: the torrent the source added is still there, its save path is
# the box's, and the daemon found its file, so the torrent is seeding. The paths a
# migration decides are the box's too: the AutoAdd watch folder moved with the downloads,
# and the plugin directory is the image's own.
e2e_app_deluge_check() {
  local rc password
  python3 - "$(config_read "$CLUSTER" "$CONFIG_PATH/deluge/core.conf")" \
    "$(config_read "$CLUSTER" "$CONFIG_PATH/deluge/autoadd.conf")" <<'PY' || return 1
import json, sys

def body(text):
    # Deluge saves a version header and then the settings, each as its own JSON value,
    # and the app writes the header indented: the second value is what the keys are in.
    dec = json.JSONDecoder()
    text = text.lstrip()
    if not text:
        return {}
    _, at = dec.raw_decode(text)
    rest = text[at:].strip()
    return json.loads(rest) if rest else {}

core, autoadd = sys.argv[1:3]
if not core:
    sys.exit("the box holds no deluge core.conf under the config path")
settings = body(core)
if settings.get("autoadd_location") != "/data/downloads/watch":
    sys.exit("the migrated Deluge watches %r, want the box's /data/downloads/watch"
             % settings.get("autoadd_location"))
if settings.get("plugins_location") != "/config/plugins":
    sys.exit("the migrated Deluge scans plugins at %r, want the image's /config/plugins"
             % settings.get("plugins_location"))
if not autoadd:
    sys.exit("the box holds no deluge autoadd.conf under the config path")
watch = (body(autoadd).get("watchdirs") or {}).get("1") or {}
for key, want in (("abspath", "/data/downloads/watch"), ("download_location", "/data/downloads/tv")):
    if watch.get(key) != want:
        sys.exit("the migrated AutoAdd watch folder's %s is %r, want %r" % (key, watch.get(key), want))
print("  deluge: the AutoAdd watch folder is the box's and the plugin directory is the image's", file=sys.stderr)
PY
  password=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.deluge-web-password}' | base64 -d)
  migrate_forward "$NS" svc/deluge 8112 || return 1
  e2e_app_deluge_json "http://127.0.0.1:${MIGRATE_PF_PORT}" "$password" '
rows = {}
for _ in range(120):
    try:
        if call("web.connected", []) is not True:
            hosts = call("web.get_hosts", []) or []
            if hosts:
                call("web.connect", [hosts[0][0]])
        rows = call("core.get_torrents_status", [{}, ["name", "save_path", "progress", "state"]]) or {}
    except SystemExit:
        # The web UI may still be waiting for its daemon: the next round dials again.
        time.sleep(2)
        continue
    if len(rows) == 1:
        row = list(rows.values())[0]
        if row.get("progress") == 100.0 and row.get("state") == "Seeding":
            break
    time.sleep(1)
else:
    sys.exit("the migrated torrent never seeded: %r" % (rows,))
row = list(rows.values())[0]
if row.get("save_path") != "/data/downloads":
    sys.exit("the migrated torrent saves into %r, want /data/downloads" % (row.get("save_path"),))
print("  deluge: the torrent saves into /data/downloads and is seeding")
'
  rc=$?
  migrate_forward_stop
  return "$rc"
}
