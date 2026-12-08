# shellcheck shell=bash
# jfa-go's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_jfa_go_values <file>: the values block a cell switches jfa-go on with.
e2e_app_jfa_go_values() { # e2e_app_jfa_go_values <file>
  cat >>"$1" <<'EOF'

apps:
  jfa-go:
    enabled: true
EOF
}

# e2e_app_jfa_go_before_start: the file an older install's jfa-go left -- the app's own
# ini spelling, a URL root of its own, and the Jellyfin account it was set up with. The
# app authenticates that account at startup (main.go:454-456 at v0.6.0), so the cell
# waits for Jellyfin's seed before it expects this one up.
e2e_app_jfa_go_before_start() {
  local dir="${CELL_SRC}/var/data/jfa-go"
  mkdir -p "$dir/db"
  cat >"$dir/config.ini" <<EOF
[ui]
url_base = jfa-go
port = 8056
jellyfin_login = true
admin_only = true
jfa_url = https://legacy.example.test/jfa-go
redirect_url = https://legacy.example.test/jellyfin

[jellyfin]
server = http://jellyfin.legacy:8096
public_server = https://legacy.example.test/jellyfin
type = jellyfin
client = jfa-go
username = ${MIGRATE_APPS_JF_USER}
password = ${MIGRATE_APPS_JF_PASSWORD}
EOF
  printf 's5n e2e: this invite store is the source install\n' >"$dir/db/.s5n-e2e-source"
}

# e2e_app_jfa_go_source: the app has no state of its own to seed beyond the file above;
# it comes up once Jellyfin's account, which its seed makes, exists.
e2e_app_jfa_go_source() {
  # It exited on the refusal until now; a fresh pod is the next start on the account
  # Jellyfin's seed just made, rather than waiting out a CrashLoopBackOff.
  $K -n "$MIGRATE_LEGACY_NS" delete pod -l app=jfa-go --ignore-not-found >/dev/null 2>&1 || true
  $K -n "$MIGRATE_LEGACY_NS" rollout status deployment/jfa-go --timeout=300s
}

# e2e_app_jfa_go_after_install: a migrated Jellyfin keeps its own accounts, so box
# holds no password for the account jfa-go signs in with and holds jfa-go off until a
# run's wiring has signed in. Give Jellyfin's box account the release Secret's
# password, apply so the wiring proves it, then apply again so jfa-go starts.
e2e_app_jfa_go_after_install() {
  local pass rc want status_waiting
  # An app whose sign-in no run has proved is held off rather than started to fail, and
  # both the plan and box status say which step is missing.
  for want in "! jfa-go" "waiting" "jellyfin/login is pending" "jellyfin-box-password"; do
    grep -qF "$want" "$WORK/cutover.txt" ||
      { echo "the plan that held jfa-go off does not say so (${want}):";
        grep -v '^$' "$WORK/cutover.txt" | tail -12; return 1; }
  done
  if $K -n "$NS" get statefulset jfa-go >/dev/null 2>&1; then
    echo "jfa-go was started although no run had proved Jellyfin's login"
    return 1
  fi
  status_waiting=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || true
  for want in "jellyfin/login is pending" "jellyfin-box-password"; do
    grep -qF "$want" <<<"$status_waiting" ||
      { echo "box status does not say jfa-go waits for Jellyfin's login (${want}):";
        grep -v '^$' <<<"$status_waiting" | head -12; return 1; }
  done
  pass=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-box-password}' 2>/dev/null |
    base64 -d || true)
  [ -n "$pass" ] ||
    { echo "the release Secret holds no jellyfin-box-password to give Jellyfin's account"; return 1; }
  migrate_forward "$NS" svc/jellyfin 8096 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$MIGRATE_APPS_JF_USER" \
    "$MIGRATE_APPS_JF_PASSWORD" "$pass" <<'PYLOGIN'
import json, sys, urllib.error, urllib.request

base, source_user, password, box_password = sys.argv[1:5]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit("jellyfin refused %s (%d): %r" % (path, err.code, err.read()[:200]))
    return json.loads(raw) if raw.strip() else None

token = call("/Users/AuthenticateByName", {"Username": source_user, "Pw": password}, method="POST")["AccessToken"]
users = {u.get("Name"): u.get("Id") for u in call("/Users", token=token)}
box_user = "s5n"
if box_user in users:
    call("/Users/%s/Password" % users[box_user], {"CurrentPw": "", "NewPw": box_password, "ResetPassword": False},
         token=token, method="POST")
else:
    made = call("/Users/New", {"Name": box_user, "Password": box_password}, token=token, method="POST")
    users[box_user] = made["Id"]
    print("  jellyfin: made the account %r with the release Secret's password" % box_user)
policy = call("/Users/%s" % users[box_user], token=token)["Policy"]
policy["IsAdministrator"] = True
call("/Users/%s/Policy" % users[box_user], policy, token=token, method="POST")
print("  jellyfin: %r is an administrator" % box_user)
PYLOGIN
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || { echo "could not give Jellyfin's box account the Secret's password"; return 1; }
  # The run whose wiring signs in proves the sign-in; the one after it starts jfa-go.
  if apply "$WORK/cell-jfa-proved.txt"; then
    cat "$WORK/cell-jfa-proved.txt"
  else
    cat "$WORK/cell-jfa-proved.txt"; return 1
  fi
  if apply "$WORK/cell-jfa-enabled.txt"; then
    cat "$WORK/cell-jfa-enabled.txt"
  else
    cat "$WORK/cell-jfa-enabled.txt"; return 1
  fi
  wait_image_ready jfa-go-0 "$(chart_image jfa-go)" ||
    { echo "jfa-go-0 is not ready on its chart image after Jellyfin's login worked"; return 1; }
}

# e2e_app_jfa_go_check: the config file the rewriter sealed for the box, and the invite
# store the snapshot carried.
e2e_app_jfa_go_check() {
  local conf
  conf=$(config_read "$CLUSTER" "$CONFIG_PATH/jfa-go/config.ini") || {
    echo "the box holds no ${CONFIG_PATH}/jfa-go/config.ini"; return 1; }
  grep -qx 'url_base = /jfa-go' <<<"$conf" ||
    { echo "the box's jfa-go config.ini does not carry the chart's prefix: $(grep -E '^url_base' <<<"$conf")"; return 1; }
  grep -qx 'port = 8056' <<<"$conf" ||
    { echo "the box's jfa-go config.ini does not carry the chart's port: $(grep -E '^port' <<<"$conf")"; return 1; }
  grep -qx 'server = http://jellyfin:8096' <<<"$conf" ||
    { echo "the box's jfa-go config.ini does not name the release's Jellyfin: $(grep -E '^server' <<<"$conf")"; return 1; }
  grep -qx "jfa_url = https://${DOMAIN}/jfa-go" <<<"$conf" ||
    { echo "the box's jfa-go config.ini does not build its invite links from the box's host: $(grep -E '^jfa_url' <<<"$conf")"; return 1; }
  config_read "$CLUSTER" "$CONFIG_PATH/jfa-go/db/.s5n-e2e-source" >/dev/null 2>&1 ||
    { echo "the box's jfa-go holds no invite store: migrate did not carry the whole config directory"; return 1; }
  echo "  jfa-go: the chart's prefix, port and Jellyfin, and the invite store the source had"
}
