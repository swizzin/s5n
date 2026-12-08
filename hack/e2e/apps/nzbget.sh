# shellcheck shell=bash
# nzbget's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_nzbget_values <file>: the values block a cell switches nzbget on with.
e2e_app_nzbget_values() { # e2e_app_nzbget_values <file>
  cat >>"$1" <<'EOF'

apps:
  nzbget:
    enabled: true
EOF
}

# e2e_app_nzbget_source <src>: the source's roots on its data mount, a category
# with a directory of its own, and its own control login, all through the app's
# JSON-RPC saveconfig (daemon/remote/XmlRpc.cpp:3227-3247 at v26.3). The category is
# one no Arr carries, so the chart's own categories cannot be what the read-back sees.
e2e_app_nzbget_source() { # e2e_app_nzbget_source <src>
  local src=${1:-${CELL_SRC:-}} code base
  migrate_forward "$MIGRATE_LEGACY_NS" svc/nzbget 6789 || return 1
  base="http://127.0.0.1:${MIGRATE_PF_PORT}/jsonrpc"
  nzb_rpc() { # nzb_rpc <json>
    curl -sS -o /dev/null -w '%{http_code}' --max-time 20 -X POST \
      -H 'Content-Type: application/json' --data-raw "$1" "$base" || true
  }
  for _ in $(seq 1 180); do
    code=$(nzb_rpc '{"method":"version","params":[],"id":1}')
    [ "$code" = 200 ] && break
    sleep 1
  done
  if [ "${code:-}" != 200 ]; then
    echo "the source nzbget never answered its JSON-RPC API"
    migrate_forward_stop
    return 1
  fi
  # saveconfig replaces the whole option set with what it is sent: the image's four
  # categories are dropped, so Manual is Category1. At any other number it would sit past
  # a gap, where the app's own scan never reads it (daemon/main/Options.cpp at v26.3).
  # WebDir too: saveconfig replaces the whole option set, and this source is on another
  # image's install, whose UI directory the box's image does not have, so the web server
  # answers 503 while its JSON-RPC keeps working -- which is what the migration fixes.
  code=$(nzb_rpc '{"method":"saveconfig","params":["","MainDir","","/downloads","","DestDir","","/downloads/complete","","InterDir","","/downloads/incomplete","","WebDir","","/app/nzbget/webui","","Category1.Name","","Manual","","Category1.DestDir","","/downloads/complete/Manual","","ControlUsername","","source","","ControlPassword","","source-password"],"id":2}')
  if [ "$code" != 200 ]; then
    echo "the source nzbget refused the settings (${code:-nothing})"
    migrate_forward_stop
    return 1
  fi
  # Reload applies them to the running app; the file is already written.
  nzb_rpc '{"method":"reload","params":[],"id":3}' >/dev/null
  migrate_forward_stop
  if ! python3 - "$src/var/data/nzbget/nzbget.conf" <<'PY'
import sys
raw = open(sys.argv[1]).read()
want = ["MainDir=/downloads", "DestDir=/downloads/complete", "InterDir=/downloads/incomplete",
        "WebDir=/app/nzbget/webui", "Category1.Name=Manual", "Category1.DestDir=/downloads/complete/Manual",
        "ControlUsername=source"]
missing = [line for line in want if line not in raw]
if missing:
    sys.exit("nzbget.conf is missing %r" % missing)
PY
  then
    echo "the source nzbget never wrote its roots and category into nzbget.conf"
    return 1
  fi
  echo "  nzbget: MainDir /downloads, category Manual on its own directory, its own control login on"
}

# e2e_app_nzbget_check: the roots the chart seals on every start, the source's
# category with the directory the plan mapped, and the login off.
e2e_app_nzbget_check() {
  local rc
  migrate_forward "$NS" svc/nzbget 6789 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/jsonrpc" <<'PY'
import json, sys, urllib.request

url = sys.argv[1]

def rpc(method):
    body = json.dumps({"method": method, "params": [], "id": 1}).encode()
    req = urllib.request.Request(url, data=body, headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=30) as resp:
        return json.loads(resp.read())

options = {o["Name"]: o["Value"] for o in rpc("config")["result"]}
problems = []
for key, want in (("MainDir", "/config"), ("DestDir", "/data/downloads"),
                  ("InterDir", "/data/downloads/incomplete"),
                  ("ControlUsername", ""), ("ControlPassword", "")):
    if options.get(key) != want:
        problems.append(f"{key} is {options.get(key)!r}, want {want!r}")
categories = {}
n = 1
while f"Category{n}.Name" in options:
    categories[options[f"Category{n}.Name"]] = options.get(f"Category{n}.DestDir")
    n += 1
if categories.get("Manual") != "/data/downloads/complete/Manual":
    problems.append(f"category Manual is {categories.get('Manual')!r}, want /data/downloads/complete/Manual")
print(f"  nzbget: MainDir {options.get('MainDir')}, category Manual {categories.get('Manual')}, own login off")
if problems:
    sys.exit("\n  ".join(["nzbget:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
