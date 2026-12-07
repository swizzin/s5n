# shellcheck shell=bash
# filebrowser's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_filebrowser_values <file>: the values block a cell switches filebrowser on with.
e2e_app_filebrowser_values() { # e2e_app_filebrowser_values <file>
  cat >>"$1" <<'EOF'

apps:
  filebrowser:
    enabled: true
EOF
}

# e2e_app_filebrowser_before_start: the image has no config of its own to start on, so
# a cell writes it before the container does; migrate-apps calls the source below
# before its manifests, which is the same moment.
e2e_app_filebrowser_before_start() {
  e2e_app_filebrowser_source "${CELL_SRC}"
}

# e2e_app_filebrowser_source <src>: the config FileBrowser Quantum's installer writes,
# which the chart writes from a ConfigMap on the box: the app makes its admin and its
# scopes per source from it.
e2e_app_filebrowser_source() { # e2e_app_filebrowser_source <src>
  local src=${1:-${CELL_SRC:-}}
  cat >"$src/var/data/filebrowser/config.yaml" <<'EOF'
http:
  port: 8080
server:
  cacheDir: /cache
  database:
    path: /config/database.sqlite
  sources:
    - path: /library
      name: media
      config:
        defaultEnabled: true
    - path: /downloads
      config:
        defaultEnabled: true
auth:
  methods:
    password:
      enabled: true
EOF
}

# e2e_app_filebrowser_check: the app answers on the database the migration
# rewrote, and every source path in it is the box's one /data.
e2e_app_filebrowser_check() { # e2e_app_filebrowser_check
  local rc
  migrate_forward "$NS" svc/filebrowser 8080 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/filebrowser" "$CONFIG_PATH/filebrowser/database.sqlite" <<'PY'
import json, sqlite3, sys, urllib.request

base, db_path = sys.argv[1:3]
with urllib.request.urlopen(base + "/api/health", timeout=30) as resp:
    health = json.loads(resp.read() or b"{}")
if health.get("message") != "ok":
    sys.exit(f"filebrowser does not answer its own health check: {health!r}")

db = sqlite3.connect("file:%s?mode=ro" % db_path, uri=True)
problems = []
rows = list(db.execute("SELECT username, user_data FROM users"))
if not rows:
    problems.append("the database holds no user row: the migration carried none")
for username, data in rows:
    try:
        doc = json.loads(data)
    except Exception:
        problems.append(f"{username}: user_data is not JSON")
        continue
    scopes = doc.get("backendScopes") or doc.get("sourcePermissions") or []
    paths = sorted({s.get("path") for s in scopes if isinstance(s, dict)})
    if paths != ["/data"]:
        problems.append(f"{username}: scopes {paths}, want the box's one source [/data]")
    for path in (doc.get("backendSourcePermissions") or {}):
        if path != "/data":
            problems.append(f"{username}: a permission still names {path}")
    for link in ((doc.get("settings") or {}).get("sidebarLinks") or []):
        if link.get("category") == "source" and link.get("sourceName") not in ("data", "/data", None):
            problems.append(f"{username}: a sidebar link still names the source {link.get('sourceName')!r}")
    print(f"  filebrowser: {username} reads the box's one source (/data)")
if problems:
    sys.exit("\n  ".join(["filebrowser:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
