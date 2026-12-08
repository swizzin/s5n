# shellcheck shell=bash
# transmission's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_transmission_values <file>: the values block a cell switches transmission on with.
e2e_app_transmission_values() { # e2e_app_transmission_values <file>
  cat >>"$1" <<'EOF'

apps:
  transmission:
    enabled: true
EOF
}

# e2e_app_transmission_source <src>: one torrent added through Transmission's own
# RPC, from a .torrent this script makes, over the same downloads tree the Arrs import
# from. The torrent is stopped at the end so the resume file the migration rewrites is
# on the host before the source is cut over.
# e2e_app_transmission_before_start: its RPC reachable from this run, its own login off,
# downloads on the mount its torrent is added over, and the stock peer port. The chart's
# init container writes these on the box; the source needs them to answer a seed at all.
# Its watch directory, and a hook whose script is this run's own, are the migration's:
# one moves with the downloads, and the other is a file the box never receives.
e2e_app_transmission_before_start() {
  mkdir -p "${CELL_SRC}/var/data/Downloads/watch"
  cat >"${CELL_SRC}/var/data/transmission/settings.json" <<'EOF'
{
    "download-dir": "/downloads",
    "peer-port": 51413,
    "rpc-authentication-required": false,
    "rpc-bind-address": "0.0.0.0",
    "rpc-enabled": true,
    "rpc-host-whitelist-enabled": false,
    "rpc-port": 9091,
    "rpc-url": "/transmission/",
    "rpc-whitelist-enabled": false,
    "script-torrent-done-enabled": true,
    "script-torrent-done-filename": "/usr/local/bin/transmission-postprocess.sh",
    "watch-dir": "/downloads/watch",
    "watch-dir-enabled": true
}
EOF
}

e2e_app_transmission_source() { # e2e_app_transmission_source <src>
  local src=${1:-${CELL_SRC:-}} rc
  local file="$src/var/data/Downloads/transmission.mkv" torrent="$src/var/data/transmission/transmission.torrent"
  printf 's5n e2e: a downloaded file Transmission checks the torrent against\n' >"$file"
  python3 hack/make-torrent.py --file "$file" --name transmission.mkv \
    --announce http://tracker.example.test/announce --out "$torrent" \
    --meta "$WORK/source/transmission-torrent.json" >/dev/null ||
    { echo "could not make the source Transmission's torrent"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/transmission 9091 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$torrent" <<'PY'
import base64, json, sys, time, urllib.error, urllib.request

base, torrent_file = sys.argv[1:3]
sid = None

def rpc(payload):
    global sid
    headers = {"Content-Type": "application/json"}
    if sid:
        headers["X-Transmission-Session-Id"] = sid
    request = urllib.request.Request(base + "/transmission/rpc",
                                     data=json.dumps(payload).encode(), headers=headers, method="POST")
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            return json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as err:
        if err.code != 409:
            sys.exit("Transmission RPC answered %d: %s" % (err.code, err.read().decode("utf-8", "replace")[:300]))
        sid = err.headers.get("X-Transmission-Session-Id")
        if not sid:
            sys.exit("Transmission's 409 carried no session id")
        return rpc(payload)

for _ in range(120):
    try:
        rpc({"method": "session-get"})
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("Transmission's RPC never answered")

# The torrent's bytes travel in the call: a path the daemon cannot read is answered
# "unrecognized info", the same as a file that is not a torrent.
with open(torrent_file, "rb") as fh:
    metainfo = base64.b64encode(fh.read()).decode()
added = rpc({"method": "torrent-add", "arguments": {
    "metainfo": metainfo,
    "download-dir": "/downloads",
    "paused": False,
}})
if added.get("result") != "success":
    sys.exit("Transmission refused the torrent: %r" % added)
torrent = (added.get("arguments") or {}).get("torrent-added") or {}
tid = torrent.get("id")
if tid is None:
    sys.exit("Transmission added no torrent: %r" % added)

# The file is already on disk: ask for the check rather than trust that adding one
# starts it.
rpc({"method": "torrent-verify", "arguments": {"ids": [tid]}})
for _ in range(120):
    got = rpc({"method": "torrent-get", "arguments": {"ids": [tid],
               "fields": ["id", "name", "downloadDir", "percentDone", "status",
                          "error", "errorString", "files"]}})
    rows = (got.get("arguments") or {}).get("torrents") or []
    if rows and rows[0].get("percentDone") == 1:
        break
    time.sleep(1)
else:
    sys.exit("Transmission never verified the torrent: %r" % got)
row = rows[0]
if row.get("downloadDir") != "/downloads":
    sys.exit("the source torrent's downloadDir is %r, want /downloads" % row.get("downloadDir"))
rpc({"method": "torrent-stop", "arguments": {"ids": [tid]}})
print("  transmission: added %r at %s, verified complete, stopped so its resume is saved"
      % (row.get("name"), row.get("downloadDir")), file=sys.stderr)
PY
  rc=$?
  migrate_forward_stop
  if [ "$rc" != 0 ]; then
    # What the daemon could see of the file the torrent names, from inside its pod
    # and from this host.
    echo "  the source Transmission's view of /downloads:"
    $K -n "$MIGRATE_LEGACY_NS" exec deployment/transmission -- sh -c \
      'id; ls -lan /downloads; wc -c /downloads/transmission.mkv; sha1sum /downloads/transmission.mkv' 2>&1 | sed 's/^/    /' || true
    echo "  this host's view:"
    # shellcheck disable=SC2012 # a failure's listing, for a person
    ls -lan "$src/var/data/Downloads" 2>&1 | sed 's/^/    /' || true
    sha1sum "$file" 2>&1 | sed 's/^/    /' || true
    sed 's/^/    torrent: /' "$WORK/source/transmission-torrent.json" 2>&1 || true
    echo "  the source Transmission's log:"
    $K -n "$MIGRATE_LEGACY_NS" logs deployment/transmission --tail=60 2>&1 | sed 's/^/    /' || true
    return "$rc"
  fi
  for _ in $(seq 1 60); do
    if find "$src/var/data/transmission/resume" -name '*.resume' -print -quit 2>/dev/null | grep -q .; then
      break
    fi
    sleep 1
  done
  find "$src/var/data/transmission/resume" -name '*.resume' -print -quit 2>/dev/null | grep -q . ||
    { echo "the source Transmission wrote no .resume file, so the migration has no stored destination to rewrite"; return 1; }
  echo "  transmission: one torrent, its resume saved under the source's config"
}

# e2e_app_transmission_check: the torrent the source added is still there, its
# download directory is the box's, the same bytes verify complete through the
# release's own client, and the settings a migration decides are the box's: the watch
# folder moved with the downloads, and the source's own hook is off.
e2e_app_transmission_check() {
  local rc
  python3 - "$(config_read "$CLUSTER" "$CONFIG_PATH/transmission/settings.json")" \
    "${src:-}/var/data/transmission/settings.json" <<'PY' || return 1
import json, sys

live_raw, source_raw = sys.argv[1:3]
if not live_raw:
    sys.exit("the box holds no transmission settings.json under the config path")
live = json.loads(live_raw)
source = {}
try:
    with open(source_raw, encoding="utf-8") as fp:
        source = json.load(fp)
except OSError:
    pass  # a source whose settings this run cannot read has nothing to compare
# The watch directory is the person's data, so a source that watched a folder watches
# the box's; the daemon writes the key even when it watches none.
watched = source.get("watch-dir") or ""
if watched.startswith("/") and live.get("watch-dir") != "/data/downloads/watch":
    sys.exit("the migrated Transmission watches %r, want the box's /data/downloads/watch"
             % live.get("watch-dir"))
# A hook's script is the source image's, so a hook it had is off with no script.
for hook in ("script-torrent-added", "script-torrent-done", "script-torrent-done-seeding"):
    named = source.get(hook + "-filename") or source.get(hook.replace("-", "_") + "_filename")
    if not named:
        continue
    if live.get(hook + "-filename") != "" or live.get(hook + "-enabled") is not False:
        sys.exit("the migrated Transmission still runs the source's %s (%s): %r, enabled %r"
                 % (hook, named, live.get(hook + "-filename"), live.get(hook + "-enabled")))
print("  transmission: the watch directory is the box's and the source's scripts are off", file=sys.stderr)
PY
  migrate_forward "$NS" svc/transmission 9091 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" <<'PY'
import json, sys, time, urllib.error, urllib.request

base = sys.argv[1]
sid = None

def rpc(payload):
    global sid
    headers = {"Content-Type": "application/json"}
    if sid:
        headers["X-Transmission-Session-Id"] = sid
    request = urllib.request.Request(base + "/transmission/rpc",
                                     data=json.dumps(payload).encode(), headers=headers, method="POST")
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            return json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as err:
        if err.code != 409:
            sys.exit("Transmission RPC answered %d: %s" % (err.code, err.read().decode("utf-8", "replace")[:300]))
        sid = err.headers.get("X-Transmission-Session-Id")
        if not sid:
            sys.exit("Transmission's 409 carried no session id")
        return rpc(payload)

for _ in range(120):
    try:
        settings = rpc({"method": "session-get"})
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("the migrated Transmission's RPC never answered")

args = settings.get("arguments") or {}
if args.get("download-dir") != "/data/downloads":
    sys.exit("the migrated Transmission downloads into %r, want /data/downloads" % args.get("download-dir"))

got = rpc({"method": "torrent-get", "arguments": {
    "fields": ["id", "name", "downloadDir", "percentDone", "status", "error"]}})
rows = (got.get("arguments") or {}).get("torrents") or []
if len(rows) != 1:
    sys.exit("the migrated Transmission holds %d torrents, want the one it was seeded with" % len(rows))
row = rows[0]
if row.get("downloadDir") != "/data/downloads":
    sys.exit("the torrent's downloadDir is %r, want the box's /data/downloads" % row.get("downloadDir"))
# The resume the migration rewrote names the box's paths, so the files are found where
# they are: a full check either passes at once or is asked for and polled.
rpc({"method": "torrent-verify", "arguments": {"ids": [row["id"]]}})
for _ in range(120):
    got = rpc({"method": "torrent-get", "arguments": {
        "ids": [row["id"]], "fields": ["id", "percentDone", "status", "error"]}})
    live = ((got.get("arguments") or {}).get("torrents") or [{}])[0]
    if live.get("percentDone") == 1 and live.get("status") == 0:
        break
    time.sleep(1)
else:
    sys.exit("the migrated torrent did not verify complete: %r" % live)
if live.get("error"):
    sys.exit("the migrated torrent reports error %r" % live.get("error"))
print("  transmission: the torrent's downloadDir is /data/downloads and it verifies complete")
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
