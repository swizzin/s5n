# shellcheck shell=bash
# maintainerr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_maintainerr_values <file>: the values block a cell switches maintainerr on with.
e2e_app_maintainerr_values() { # e2e_app_maintainerr_values <file>
  cat >>"$1" <<'EOF'

apps:
  maintainerr:
    enabled: true
EOF
}

# e2e_app_maintainerr_source <jellyfin key>: the Jellyfin connection, the two
# Arrs and the download client, through the app's own settings API, each validated by
# it against the thing it names.
e2e_app_maintainerr_source() { # e2e_app_maintainerr_source <jellyfin key> <jellyfin user id>
  local jfkey=${1:-$(cat "$WORK/source/jellyfin-maintainerr.key" 2>/dev/null || true)}
  local jfuser=${2:-$(cat "$WORK/source/jellyfin-user-id" 2>/dev/null || true)} rc
  if [ -z "$jfkey" ]; then
    # A cell brings the catalog's first media server (Plex) and no Jellyfin, so there
    # is no connection this source can make; the cross-app wiring is the groups lane's.
    echo "  maintainerr: no Jellyfin in this cell, so its source holds no connection"
    printf 'none\n' >"$WORK/source/maintainerr.status"
    return 0
  fi
  migrate_forward "$MIGRATE_LEGACY_NS" svc/maintainerr 6246 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/api" "$jfkey" "$jfuser" "$MIGRATE_LEGACY_NS" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, jfkey, jf_user, ns = sys.argv[1:5]

def api(path, body=None, method="GET"):
    data, headers = None, {}
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=120) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit(f"{method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:400]}")
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/settings")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(3)
else:
    sys.exit("maintainerr never answered")

steps = [
    ("/settings/jellyfin", {
        "jellyfin_url": "http://jellyfin.%s:8096" % ns,
        "jellyfin_api_key": jfkey,
        "jellyfin_user_id": jf_user,
        "jellyfin_server_name": "legacy",
    }),
    ("/settings/radarr", {"serverName": "Radarr", "url": "http://radarr.%s:7878" % ns, "apiKey": "source-radarr-key"}),
    ("/settings/sonarr", {"serverName": "Sonarr", "url": "http://sonarr.%s:8989" % ns, "apiKey": "source-sonarr-key"}),
    ("/settings/download-client", {
        "download_client_type": "qbittorrent",
        "download_client_url": "http://qbittorrent.%s:8080" % ns,
        "download_client_username": "admin",
        "download_client_password": "source",
        "download_client_delete_data": True,
        "download_client_fallback_ratio": 1,
    }),
]
for path, body in steps:
    answer = api(path, body, "POST")
    if not answer or answer.get("status") != "OK":
        sys.exit("%s answered %r" % (path, answer))
print("  maintainerr: jellyfin, radarr, sonarr and the download client are connected", file=sys.stderr)
PY
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || return 1
  printf 'connected\n' >"$WORK/source/maintainerr.status"
}

# e2e_app_maintainerr_check: the Arrs and the download client point at the
# release, and the media server the rewriter does not migrate is left and named.
e2e_app_maintainerr_check() { # e2e_app_maintainerr_check
  local rc
  if [ "$(cat "$WORK/source/maintainerr.status" 2>/dev/null || true)" = none ]; then
    # Its source held no connection (a cell has no Jellyfin), so what is asserted is
    # that the migration invented none.
    migrate_forward "$NS" svc/maintainerr 6246 || return 1
    python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/maintainerr/api" <<'PYNONE'
import json, sys, urllib.request

base = sys.argv[1]

def api(path):
    with urllib.request.urlopen(base + path, timeout=30) as resp:
        return json.loads(resp.read() or b"{}")

settings = api("/settings")
problems = []
if settings.get("plex_hostname") or settings.get("media_server_type"):
    problems.append("the app was given a media server its source did not have: %r" % {
        k: settings.get(k) for k in ("media_server_type", "plex_hostname")})
for name in ("radarr", "sonarr"):
    rows = api("/settings/" + name)
    if rows:
        problems.append("%s: %d servers, and its source had none" % (name, len(rows)))
print("  maintainerr: no media server and no Arr it did not have")
if problems:
    sys.exit("\n  ".join(["maintainerr:"] + problems))
PYNONE
    rc=$?
    migrate_forward_stop
    return "$rc"
  fi
  # The plan named this app's media server as one box does not migrate, and left it
  # where the source had it: a Jellyfin box's own server is not what the source's
  # Maintainerr was set up against.
  grep -qF "store media servers box does not migrate; they are left as stored" "$WORK/cutover.txt" ||
    { echo "the plan did not name the media server it leaves as stored:";
      grep -i "jellyfin\|media server" "$WORK/cutover.txt" | head -5; return 1; }
  migrate_forward "$NS" svc/maintainerr 6246 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/maintainerr/api" "$MIGRATE_LEGACY_NS" <<'PY'
import json, sys, urllib.request

base, ns = sys.argv[1:3]

def api(path):
    with urllib.request.urlopen(base + path, timeout=30) as resp:
        return json.loads(resp.read() or b"{}")

problems = []
settings = api("/settings")
for name, want in (("radarr", "http://radarr:7878/radarr"), ("sonarr", "http://sonarr:8989/sonarr")):
    rows = api("/settings/" + name)
    if len(rows) != 1:
        problems.append(f"{name}: {len(rows)} servers, want the one it was migrated with")
        continue
    url = (rows[0].get("url") or "").rstrip("/")
    if url != want:
        problems.append(f"{name} dials {url!r}, want {want!r}")
    print(f"  maintainerr: {name} -> {url}")
client = (settings.get("download_client_url") or "").rstrip("/")
if client != "http://qbittorrent:8080":
    problems.append(f"the download client is {client!r}, want the release's qbittorrent:8080")
# The media server is settingsExternal in the rewriter: a Jellyfin it does not
# migrate is left where it points and named on the report, never pointed at a
# release whose own server is not what the source's Maintainerr was set up against.
jellyfin = settings.get("jellyfin_url") or ""
if jellyfin != "http://jellyfin.%s:8096" % ns:
    problems.append(f"jellyfin_url is {jellyfin!r}, and the rewriter leaves a media server it does not migrate as the source had it")
print(f"  maintainerr: download client {client}, jellyfin_url left at {jellyfin}")
if problems:
    sys.exit("\n  ".join(["maintainerr:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
