# shellcheck shell=bash
# autobrr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_autobrr_values <file>: the values block a cell switches autobrr on with.
e2e_app_autobrr_values() { # e2e_app_autobrr_values <file>
  cat >>"$1" <<'EOF'

apps:
  autobrr:
    enabled: true
EOF
}

# e2e_app_autobrr_source: the one account autobrr allows, made by its own CLI under a
# name that is not box's, so the migration has to make it box's.
e2e_app_autobrr_source() {
  local pwfile="$WORK/source/source-account-password"
  if [ ! -s "$pwfile" ]; then
    printf '%s' "$(openssl rand -hex 16)" >"$pwfile"
    chmod 600 "$pwfile"
  fi
  migrate_source_account autobrr "$MIGRATE_SOURCE_ACCOUNT" "$pwfile"
}

# autobrr_e2e_feed_cleanup <pod> <dir>: stops the loopback feed server a check
# started inside the app's pod.
autobrr_e2e_feed_cleanup() { # autobrr_e2e_feed_cleanup <pod> <dir>
  local pod=$1 dir=$2
  $K -n "$NS" exec "$pod" -- sh -c '
    if [ -s "$1/pid" ]; then
      p=$(cat "$1/pid")
      kill -TERM "-$p" 2>/dev/null || kill "$p" 2>/dev/null || true
    fi
  ' sh "$dir" 2>/dev/null || true
}

# e2e_app_autobrr_rtorrent_add_check: one torrent added through autobrr's own
# filter, feed and rTorrent action API, at the daemon's default directory, then
# read back from the daemon. A loopback feed server inside the autobrr pod serves
# the RSS item and torrent because the release's NetworkPolicy admits no other
# source. The same call passes on the current pin and with the filter dropping
# the redundant d.directory.set argument.
e2e_app_autobrr_rtorrent_add_check() {
  local base user
  local name="s5n-e2e-autobrr-multi" label="s5n-e2e-autobrr"
  local torrent="$WORK/autobrr-add.torrent" meta="$WORK/autobrr-add.json" feed="$WORK/autobrr-add.xml"
  local hash rc=0 dir="/tmp/s5n-e2e-feed" up=0
  read -r base user <<<"$(
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' 2>/dev/null |
      python3 -c 'import json, sys
cfg = json.load(sys.stdin)
print(cfg["autobrr"]["urlBase"], cfg["autobrr"]["username"])' 2>/dev/null || true)" || true
  [ -n "$base" ] || { echo "the wiring config names no autobrr"; return 1; }
  # shellcheck disable=SC2034 # read by autobrr_session
  AUTOBRR_USER=$user
  AUTOBRR_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.autobrr-password}' 2>/dev/null |
    base64 -d || true)
  [ -n "$AUTOBRR_PASSWORD" ] || { echo "the release Secret holds no autobrr-password"; return 1; }

  rtorrent_e2e_stage_multifile "$NS" pod/rtorrent-0 "$name" "$torrent" "$meta" || return 1
  hash=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["infohash"])' "$meta") || return 1
  python3 - "$name" "$torrent" "$feed" <<'PY' || return 1
import os, sys
from xml.sax.saxutils import escape

name, torrent, feed = sys.argv[1:4]
size = os.path.getsize(torrent)
xml = f"""<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>s5n e2e</title>
<link>http://127.0.0.1:18080/</link><description>s5n e2e feed</description>
<item><title>{escape(name)}</title><guid>s5n-e2e-autobrr-1</guid>
<link>http://127.0.0.1:18081/torrent.bin</link>
<enclosure url="http://127.0.0.1:18081/torrent.bin" length="{size}" type="application/x-bittorrent"/>
</item></channel></rss>
"""
open(feed, "w", encoding="utf-8").write(xml)
PY

  $K -n "$NS" exec autobrr-0 -- sh -c "rm -rf '$dir'; mkdir -p '$dir'" || return 1
  printf '%s' "$(base64 -w0 "$feed")" |
    $K -n "$NS" exec -i autobrr-0 -- sh -c "base64 -d > '$dir/feed.xml'" || return 1
  printf '%s' "$(base64 -w0 "$torrent")" |
    $K -n "$NS" exec -i autobrr-0 -- sh -c "base64 -d > '$dir/torrent.bin'" || return 1
  $K -n "$NS" exec -i autobrr-0 -- sh -c "cat > '$dir/serve.sh'" <<'SH' || return 1
#!/bin/sh
serve() {
  port=$1
  type=$2
  file=$3
  while true; do
    { printf 'HTTP/1.0 200 OK\r\nContent-Type: %s\r\nContent-Length: %s\r\nConnection: close\r\n\r\n' "$type" "$(wc -c < "$file")"; cat "$file"; } |
      nc -l -p "$port" -w 5 >/dev/null 2>&1 || true
  done
}
serve 18080 application/xml /tmp/s5n-e2e-feed/feed.xml &
serve 18081 application/x-bittorrent /tmp/s5n-e2e-feed/torrent.bin &
wait
SH
  $K -n "$NS" exec autobrr-0 -- sh -c '
    cd "$1" || exit 1
    setsid sh "$1/serve.sh" >"$1/serve.log" 2>&1 </dev/null &
    echo $! >"$1/pid"
  ' sh "$dir" || return 1
  for _ in $(seq 1 20); do
    if $K -n "$NS" exec autobrr-0 -- sh -c '
      curl -fsS --max-time 2 http://127.0.0.1:18080/feed.xml >/dev/null 2>&1 &&
        curl -fsS --max-time 2 http://127.0.0.1:18081/torrent.bin >/dev/null 2>&1
    ' 2>/dev/null; then
      up=1
      break
    fi
    sleep 1
  done
  if [ "$up" != 1 ]; then
    echo "the autobrr pod's loopback feed server never answered:"
    $K -n "$NS" exec autobrr-0 -- cat "$dir/serve.log" 2>&1 | sed 's/^/    /' || true
    autobrr_e2e_feed_cleanup autobrr-0 "$dir"
    return 1
  fi

  port_forward autobrr-0 7474 || { autobrr_e2e_feed_cleanup autobrr-0 "$dir"; return 1; }
  python3 - "http://127.0.0.1:${PF_PORT}${base}" "$user" "$AUTOBRR_PASSWORD" "$label" <<'PY' || rc=1
import http.cookiejar, json, sys, urllib.error, urllib.request

base, user, password, label = sys.argv[1:5]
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
        raise SystemExit(f"autobrr {method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:400]}")
    return json.loads(raw) if raw.strip() else None

api("/api/auth/login", {"username": user, "password": password}, "POST")
downloaders = api("/api/downloaders") or []
rtorrent = next((d for d in downloaders
                 if (d.get("type") or "").upper() == "RTORRENT" and d.get("enabled", True)), None)
if rtorrent is None:
    raise SystemExit(f"autobrr holds no enabled rTorrent downloader: {downloaders!r}")
client_id = int(rtorrent["id"])

indexer = api("/api/indexer", {
    "name": "s5n-e2e",
    "implementation": "rss",
    "enabled": True,
    "settings": {},
}, "POST")
indexer_id = int(indexer["id"])

# autobrr stores every filter list column NOT NULL; a request that omits a
# list sends Go nil and pq.Array writes SQL NULL, so spell the empty lists.
filter_lists = {
    "announce_types": ["NEW"],
    "origins": [], "except_origins": [], "bonus": [],
    "resolutions": [], "codecs": [], "sources": [], "containers": [],
    "match_hdr": [], "except_hdr": [], "match_other": [], "except_other": [],
    "match_release_types": [], "formats": [], "quality": [], "media": [],
    "match_language": [], "except_language": [],
}
created = api("/api/filters", {"name": "s5n-e2e", "enabled": True, "priority": 0, **filter_lists}, "POST")
filter_id = int(created["id"])
api(f"/api/filters/{filter_id}", {
    "name": "s5n-e2e",
    "enabled": True,
    "priority": 0,
    **filter_lists,
    "indexers": [{"id": indexer_id}],
    "actions": [{
        "name": "s5n-e2e",
        "type": "RTORRENT",
        "enabled": True,
        "client_id": client_id,
        "save_path": "/data/downloads",
        "label": label,
    }],
}, "PUT")

feed = api("/api/feeds", {
    "name": "s5n-e2e",
    "indexer_id": indexer_id,
    "type": "RSS",
    "enabled": True,
    "url": "http://127.0.0.1:18080/feed.xml",
    "interval": 3600,
    "timeout": 30,
    "max_age": 0,
    "settings": {"download_type": "TORRENT"},
}, "POST")
api(f"/api/feeds/{int(feed['id'])}/forcerun", None, "POST")
PY
  if [ "$rc" = 0 ]; then
    rtorrent_e2e_assert_state "$NS" "$hash" "$name" "/data/downloads/$name" "$label" autobrr || rc=1
  fi
  port_forward_stop
  autobrr_e2e_feed_cleanup autobrr-0 "$dir"
  if [ "$rc" != 0 ]; then
    echo "  autobrr's last lines:"
    $K -n "$NS" logs autobrr-0 --tail=40 2>&1 | sed 's/^/    /' || true
  fi
  [ "$rc" = 0 ] || return "$rc"
  echo "  autobrr: added ${name} at /data/downloads through the filter, open and complete with label ${label}"
}

# e2e_app_autobrr_check [<type>...]: box's own account signs in, and autobrr holds
# exactly one downloader of each type named -- the release's qBittorrent by default,
# which is a cell's one; a group names the Arr types beside it. The names are the
# operator's and the migration keeps them, so what is asserted is the type; the
# qBittorrent row's address is asserted too, because it carries no credential (an Arr's
# key is masked by autobrr's API, and the receipt's own test is what proves that one).
e2e_app_autobrr_check() { # e2e_app_autobrr_check [<type>...]
  local base user jar="$WORK/autobrr-cell.jar" qbit
  local want=("$@")
  [ "${#want[@]}" -gt 0 ] || want=(QBITTORRENT)
  read -r base user <<<"$(
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' 2>/dev/null |
      python3 -c 'import json, sys
cfg = json.load(sys.stdin)
print(cfg["autobrr"]["urlBase"], cfg["autobrr"]["username"])' 2>/dev/null || true)" || true
  [ -n "$base" ] || { echo "the wiring config names no autobrr"; return 1; }
  # shellcheck disable=SC2034 # read by autobrr_session
  AUTOBRR_USER=$user
  AUTOBRR_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.autobrr-password}' 2>/dev/null |
    base64 -d || true)
  [ -n "$AUTOBRR_PASSWORD" ] || { echo "the release Secret holds no autobrr-password"; return 1; }
  port_forward autobrr-0 7474 || return 1
  autobrr_session "$base" "$jar"
  curl -sS -b "$jar" "http://127.0.0.1:${PF_PORT}${base}/api/downloaders" >"$WORK/autobrr-cell.json" 2>/dev/null || true
  port_forward_stop
  echo "  autobrr: POST ${base}/api/auth/login as ${user}: ${AUTOBRR_LOGIN_CODE}"
  [ "$AUTOBRR_LOGIN_CODE" = 204 ] ||
    { echo "autobrr refused the account box owns (${AUTOBRR_LOGIN_CODE})"; return 1; }
  qbit=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' 2>/dev/null |
    python3 -c 'import json, sys
print(json.load(sys.stdin)["qbittorrent"]["url"])' 2>/dev/null || true) || true
  [ -n "$qbit" ] || { echo "the wiring config names no qBittorrent"; return 1; }
  python3 - "$WORK/autobrr-cell.json" "${qbit%/}" "${want[@]}" <<'PY' || return 1
import json, sys

path, qbit = sys.argv[1:3]
want = sorted(sys.argv[3:])
rows = json.load(open(path))
print("  autobrr holds: %s" % ", ".join("%s(%s)" % (r.get("name"), r.get("type")) for r in rows))
problems = []
held = sorted(row.get("type") or "" for row in rows)
if held != want:
    problems.append("its downloaders are %s, want one of each %s" % (held, want))
for row in rows:
    if row.get("type") != "QBITTORRENT":
        continue
    if (row.get("host") or "").rstrip("/") != qbit:
        problems.append("its qBittorrent dials %r, want the release's %r" % (row.get("host"), qbit))
if problems:
    sys.exit("\n  ".join(["autobrr:"] + problems))
print("  autobrr: its own account is box's, and its downloaders are the release's")
PY
}
