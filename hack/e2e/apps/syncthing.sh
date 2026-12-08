# shellcheck shell=bash
# syncthing's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_syncthing_values <file>: the values block a cell switches syncthing on with.
e2e_app_syncthing_values() { # e2e_app_syncthing_values <file>
  cat >>"$1" <<'EOF'

apps:
  syncthing:
    enabled: true
EOF
}

# e2e_app_syncthing_source <src> <device id out>: a running Syncthing's own
# generated identity and four folders -- one under its config, one under the
# library, and two in its home, one stored as ~/<name> and one absolute -- added
# through its REST API, and its GUI login switched on. The migration must keep the
# identity, drop that login and move the home's folders into the data root.
# e2e_app_syncthing_before_start: the two folders the source keeps in its home, each
# holding a file the run must carry by renaming the folder rather than copying it.
e2e_app_syncthing_before_start() {
  local src=${CELL_SRC:-}
  mkdir -p "$src/var/data/syncthing/config" "$src/var/data/syncthing/home-tilde" \
    "$src/var/data/syncthing/home-abs" "$src/var/data/library/Synced"
  printf 's5n e2e: this config directory was the source install\n' \
    >"$src/var/data/syncthing/config/.s5n-e2e-source"
  printf 's5n e2e: a folder stored as ~/home-tilde\n' >"$src/var/data/syncthing/home-tilde/tilde.txt"
  printf 's5n e2e: a folder stored under the home by its absolute path\n' \
    >"$src/var/data/syncthing/home-abs/abs.txt"
}

e2e_app_syncthing_source() { # e2e_app_syncthing_source <src> <id out>
  local src=${1:-${CELL_SRC:-}} idout=${2:-$WORK/source/syncthing.id} key code
  for _ in $(seq 1 180); do
    key=$(sed -n 's:.*<apikey>\([^<]*\)</apikey>.*:\1:p' \
      "$src/var/data/syncthing/config/config.xml" 2>/dev/null | head -1) || true
    [ -n "${key:-}" ] && break
    sleep 1
  done
  [ -n "${key:-}" ] ||
    { echo "the source syncthing wrote no <apikey>: the app never started"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/syncthing 8384 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" "$idout" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, key, idout = sys.argv[1:4]

def api(path, body=None, method="GET"):
    headers = {"X-API-Key": key}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        status = api("/rest/system/status")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("syncthing's API never answered")

my_id = status["myID"]
with open(idout, "w") as f:
    f.write(my_id + "\n")

# One folder under the home the official image declares and one under the data
# mount, plus the two shapes a folder in its home takes: ~/home-tilde, which is
# what the image's default folder looks like, and an absolute path under the same
# home. Both home folders hold a file the run must carry by renaming.
for folder_id, label, path in (
    ("sync", "Sync", "/var/syncthing/config/Sync"),
    ("shared", "Shared", "/library/Synced"),
    ("home-tilde", "Home tilde", "~/home-tilde"),
    ("home-abs", "Home absolute", "/var/syncthing/home-abs"),
):
    if [f for f in api("/rest/config/folders") if f.get("id") == folder_id]:
        continue
    api("/rest/config/folders", {
        "id": folder_id,
        "label": label,
        "path": path,
        "type": "sendreceive",
        "devices": [{"deviceID": my_id}],
    }, "POST")
    print(f"  syncthing: folder {folder_id} at {path}")

# A login of the source's own, which the migration must take off: the box's login
# is the login. A GUI change restarts the GUI listener, which can drop this very
# request and the port-forward with it: the shell reads the login back from the file.
try:
    api("/rest/config/gui", {"user": "sourceuser", "password": "syncthing-source-password"}, "PATCH")
except (urllib.error.URLError, ConnectionError, OSError):
    pass
print(f"  syncthing: device {my_id}")
PY
  then
    migrate_forward_stop
    return 1
  fi
  # The source stores a folder path as it was given: ~/home-tilde is what a folder
  # in the image's home looks like, and rewriting it is the migration's job.
  if ! grep -q 'path="~/home-tilde"' "$src/var/data/syncthing/config/config.xml"; then
    echo "the source syncthing did not store the folder as ~/home-tilde:"
    grep -o 'path="[^"]*"' "$src/var/data/syncthing/config/config.xml" | head -5
    migrate_forward_stop
    return 1
  fi
  for _ in $(seq 1 30); do
    grep -q '<user>sourceuser</user>' "$src/var/data/syncthing/config/config.xml" 2>/dev/null &&
      grep -q '<password>.' "$src/var/data/syncthing/config/config.xml" 2>/dev/null && break
    sleep 1
  done
  if ! grep -q '<user>sourceuser</user>' "$src/var/data/syncthing/config/config.xml"; then
    echo "syncthing did not keep the GUI login the seed set:"
    sed -n '/<gui /,/<\/gui>/p' "$src/var/data/syncthing/config/config.xml"
    migrate_forward_stop
    return 1
  fi
  echo "  syncthing: its GUI login is on"
  # The listener's restart can take the tunnel with it: open it again.
  migrate_forward_stop
  migrate_forward "$MIGRATE_LEGACY_NS" svc/syncthing 8384 || return 1
  # An API with no key and no session is open when the GUI has no login and refuses
  # when it has one; the app reloads its config, so wait for the refusal.
  for _ in $(seq 1 60); do
    code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
      "http://127.0.0.1:${MIGRATE_PF_PORT}/rest/system/status" 2>/dev/null || true)
    case "$code" in
      401 | 403) break ;;
    esac
    sleep 1
  done
  migrate_forward_stop
  case "${code:-}" in
    401 | 403) ;;
    *)
      echo "the source syncthing's API answered ${code:-nothing} with no key: its login is not on, so the check would prove nothing"
      return 1
      ;;
  esac
}

# e2e_app_syncthing_check <device id file> <source cert>: the box is the same
# device, both folders answer at the paths the plan rewrote, and the GUI no longer
# asks for the source's login.
e2e_app_syncthing_check() { # e2e_app_syncthing_check <device id> <cert>
  local wanted=${1:-$WORK/source/syncthing.id}
  local cert=${2:-${CELL_SRC}/var/data/syncthing/config/cert.pem} key rc
  wanted=$(cat "${1:-$WORK/source/syncthing.id}")
  key=$(sed -n 's:.*<apikey>\([^<]*\)</apikey>.*:\1:p' "$CONFIG_PATH/syncthing/config.xml" 2>/dev/null | head -1) || true
  [ -n "${key:-}" ] || { echo "the migrated syncthing's config.xml holds no <apikey>"; return 1; }
  # The identity file the source generated is the one box carries: a copy, not a
  # device that merely looks similar.
  if ! cmp -s "$cert" "$CONFIG_PATH/syncthing/cert.pem"; then
    echo "the migrated syncthing's cert.pem is not the source's: every peer would see a new device"
    return 1
  fi
  # The plan moves a folder the source kept in its home by renaming it, and says so in
  # the source's own spelling: `~` is the source image's home, not the box's.
  # shellcheck disable=SC2088 # the row prints the source's own ~ path, not this host's
  grep -qF "~/home-tilde → /data/sync/home-tilde" "$WORK/cutover.txt" ||
    { echo "the plan does not name the folder it renames out of the source's home in the source's own spelling:";
      grep -E "folders|home-" "$WORK/cutover.txt" | head -5; return 1; }
  migrate_forward "$NS" svc/syncthing 8384 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" "$wanted" <<'PY'
import json, sys, urllib.request

base, key, wanted = sys.argv[1:4]

def get(path, headers=None):
    request = urllib.request.Request(base + path, headers=headers or {})
    with urllib.request.urlopen(request, timeout=60) as resp:
        return resp.status, resp.read()

status, raw = get("/rest/system/status", {"X-API-Key": key})
status_doc = json.loads(raw)
problems = []
if status_doc.get("myID") != wanted:
    problems.append(f"device id is {status_doc.get('myID')!r}, want the source's {wanted!r}")
else:
    print(f"  syncthing: the same device ({wanted})")

# The GUI serves on the box (the route and the probes reach it), and it holds no
# login: no user, no password and no LDAP mode, so IsAuthEnabled is false
# (lib/config/guiconfiguration.go:40-43 at v2.1.7) and the box's login is the only
# one in front of it. The JSON spells the default authMode "static" whatever the
# file holds, and static without a user is no login.
code, _ = get("/")
if code != 200:
    problems.append(f"the GUI answers {code}, want 200")
gui = json.loads(get("/rest/config/gui", {"X-API-Key": key})[1])
if gui.get("user") or gui.get("password") or gui.get("authMode") == "ldap":
    problems.append(f"the GUI still holds a login: user={gui.get('user')!r} authMode={gui.get('authMode')!r}")
else:
    print("  syncthing: the GUI holds no login of its own")

folders = json.loads(get("/rest/config/folders", {"X-API-Key": key})[1])
paths = sorted(f["path"] for f in folders)
want = ["/config/Sync", "/data/media/Synced", "/data/sync/home-abs", "/data/sync/home-tilde"]
if paths != want:
    problems.append(f"folders are at {paths}, want {want}")
else:
    print(f"  syncthing: folders at {', '.join(paths)}")
if problems:
    sys.exit("\n  ".join(["syncthing:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
