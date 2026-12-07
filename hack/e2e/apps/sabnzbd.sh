# shellcheck shell=bash
# sabnzbd's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_sabnzbd_values <file>: the values block a cell switches sabnzbd on with.
e2e_app_sabnzbd_values() { # e2e_app_sabnzbd_values <file>
  cat >>"$1" <<'EOF'

apps:
  sabnzbd:
    enabled: true
EOF
}

# e2e_app_sabnzbd_source <src> <key out>: SABnzbd's folders, two categories, a
# server that is never contacted and a web login, all through its own config API,
# the only writer of sabnzbd.ini.
e2e_app_sabnzbd_source() { # e2e_app_sabnzbd_source <src> <key out>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/sabnzbd.key} key base
  for _ in $(seq 1 180); do
    key=$(sed -n 's/^api_key = //p' "$src/var/data/sabnzbd/sabnzbd.ini" 2>/dev/null | head -1)
    [ -n "$key" ] && break
    sleep 1
  done
  [ -n "${key:-}" ] || { echo "the source sabnzbd wrote no api_key: the app never started"; return 1; }
  printf '%s\n' "$key" >"$keyout"
  migrate_forward "$MIGRATE_LEGACY_NS" svc/sabnzbd 8080 || return 1
  base="http://127.0.0.1:${MIGRATE_PF_PORT}/api"
  sab_set() { # sab_set <section> [<key>=<value>]...
    local section=$1 arg
    shift
    local args=()
    for arg in "$@"; do args+=(--data-urlencode "$arg"); done
    curl -sS -o /dev/null --max-time 30 --get \
      --data-urlencode "mode=set_config" --data-urlencode "section=${section}" \
      --data-urlencode "apikey=${key}" ${args[@]+"${args[@]}"} "$base" || true
  }
  sab_set misc keyword=complete_dir value=/downloads/complete
  sab_set misc keyword=download_dir value=/downloads/incomplete
  sab_set misc keyword=script_dir value=/downloads/scripts
  # A web login the migration has to switch off; the chart's own box has none.
  sab_set misc keyword=username value=source
  sab_set misc keyword=password value=source-password
  # The two categories the Arrs download into, each with a directory of its own.
  sab_set categories name=TV dir=/downloads/complete/TV
  sab_set categories name=Movies dir=/downloads/complete/Movies
  # A server that is never contacted: the fixture talks no NNTP, and the migration
  # reads no server field.
  sab_set servers name=news.example.test host=news.example.test port=119 \
    connections=8 username=fake password=fake enable=1
  migrate_forward_stop
  if ! python3 - "$src/var/data/sabnzbd/sabnzbd.ini" <<'PY'
import sys
raw = open(sys.argv[1]).read()
want = ["complete_dir = /downloads/complete", "download_dir = /downloads/incomplete",
        "script_dir = /downloads/scripts", "username = source",
        "[[tv]]", "[[movies]]", "[[news.example.test]]"]
missing = [line for line in want if line not in raw]
if missing:
    sys.exit("sabnzbd.ini is missing %r" % missing)
PY
  then
    echo "the source sabnzbd never wrote its folders and categories into sabnzbd.ini"
    return 1
  fi
  echo "  sabnzbd: complete_dir /downloads/complete, two categories, one server, its own web login on"
}

# e2e_app_sabnzbd_check <key file>: the folders under /data/downloads, the
# categories that follow them, and the login the migration switches off.
e2e_app_sabnzbd_check() { # e2e_app_sabnzbd_check <key>
  local key rc
  key=$(cat "${1:-$WORK/source/sabnzbd.key}")
  migrate_forward "$NS" svc/sabnzbd 8080 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/sabnzbd/api" "$key" <<'PY'
import json, sys, urllib.parse, urllib.request

base, key = sys.argv[1:3]

def api(**params):
    params.update({"apikey": key, "output": "json"})
    with urllib.request.urlopen(base + "?" + urllib.parse.urlencode(params), timeout=30) as resp:
        return json.loads(resp.read() or b"{}")

def config(section):
    # A section is read as a whole: a key/value one as a map, a list of categories
    # as rows.
    return (api(mode="get_config", section=section).get("config") or {}).get(section)

problems = []
misc = config("misc") or {}
# script_dir is the one folder the chart does not seal, so the value the app reports
# is the migration's own; complete_dir and download_dir are the chart's data
# contract, sealed before the app starts, and this proves the release is coherent.
for name, value in (("script_dir", "/data/downloads/scripts"),
                    ("complete_dir", "/data/downloads"),
                    ("download_dir", "/data/downloads/incomplete")):
    if (misc.get(name) or "").rstrip("/") != value:
        problems.append(f"misc/{name} is {misc.get(name)!r}, want {value}")
for name in ("username", "password"):
    if misc.get(name):
        problems.append(f"misc/{name} is set: the box's login is the only one")
categories = config("categories") or []
by_name = {}
for row in categories if isinstance(categories, list) else [categories]:
    by_name[row.get("name")] = row
for name in ("tv", "movies"):
    if name not in by_name:
        problems.append(f"SABnzbd lost the source's category {name!r}: {sorted(by_name)}")
servers = config("servers") or []
names = [row.get("name") for row in (servers if isinstance(servers, list) else [servers])]
if "news.example.test" not in names:
    problems.append(f"the source's news server is gone: {names}")
print(f"  sabnzbd: script_dir {misc.get('script_dir')}, complete_dir {misc.get('complete_dir')}, categories {sorted(by_name)}, server {names}, own login off")
if problems:
    sys.exit("\n  ".join(["sabnzbd:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
