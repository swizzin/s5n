# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- scenario: migrate-swizzin ---------------------------------------------
# A stopped classic swizzin host built from the files swizzin writes: qBittorrent,
# Sonarr and rTorrent, with magnet metadata beside a custom session path, a
# hardlinked download and library pair, and credential canaries the reader must
# never touch. The fixture host root is mounted at the real paths inside box's
# scratch container, with its home on one filesystem shared by the container and
# the kind node, so every home move is a rename the pods then see. The first
# apply stops after the journaled moves and before the apps switch on, so
# --rollback renames the data back; the next apply finishes on the same cluster.
# The fixture is small on purpose: three apps cover the catalog layouts, the
# shared downloads tree, a media category, and the custom rTorrent session path.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
migrate_swizzin_box() {
  local fix="$WORK/hostfs/swizzin" fix_home="$WORK/hostfs/swizzin/home"
  local alice_home="$fix_home/alice" config_root=/home/s5n/alice/config data_root=/home/s5n/alice/data
  local canary_master="CANARY-MASTER-PASSWORD-e2e-migrate-swizzin"
  local canary_alice="CANARY-ALICE-PASSWORD-e2e-migrate-swizzin"
  local canary_http="CANARY-HTPASSWD-HASH-e2e-migrate-swizzin"
  local survey final multi inode_before inode_after meta_sha migrate_units
  local sonarr_image sonarr_init sonarr_ready i journal journal_text unit sentinel leaked
  local file sentinel before_surveys after_surveys

  BOX_TMP="$WORK/box-tmp"
  rm -rf "$BOX_TMP"
  mkdir -p "$BOX_TMP"
  chmod 700 "$BOX_TMP"
  BOX_ROOT_TMPFS=64m
  migrate_units="$WORK/migrate-units"
  mkdir -p "$WORK/boxroot"
  cp "$WORK/box" "$WORK/boxroot/box" || { echo "could not stage box for the root runs"; fail=1; return 0; }
  printf 'FROM scratch\nCOPY box /box\n' >"$WORK/boxroot/Dockerfile"
  docker build -q -t "$BOX_ROOT_IMAGE" "$WORK/boxroot" >/dev/null || {
    echo "could not build the image box runs in as root"; fail=1; return 0; }

  # swizzin_mounts: the fixture host root at the real paths box's container reads.
  # The home is writable because the home moves and the ~/data link happen there.
  swizzin_mounts() {
    BOX_ROOT_MOUNTS=(
      "$fix/install:/install:ro"
      "$fix/etc/nginx:/etc/nginx:ro"
      "$fix/etc/systemd/system:/etc/systemd/system:ro"
      "$fix/etc/htpasswd:/etc/htpasswd:ro"
      "$fix/etc/htpasswd.d:/etc/htpasswd.d:ro"
      "$fix/var/lib/swizzin:/var/lib/swizzin:ro"
      "$fix/root:/root:ro"
      "$fix_home:/home"
    )
  }
  BOX_ROOT_PASSWD="$fix/etc/passwd"
  BOX_ROOT_KUBECONFIG="$WORK/kubeconfig"

  log "the swizzin fixture: locks, passwd, units, nginx, configs, data, canaries"
  node_root "$CLUSTER" "rm -rf '$fix' '$WORK/hostfs/swizzin-multi' '$CONFIG_PATH' '$WORK/hostfs/data'" ||
    { echo "could not clear the host paths for the swizzin fixture"; fail=1; return 0; }
  mkdir -p \
    "$fix/install" "$fix/root" \
    "$fix/etc/nginx/apps" "$fix/etc/nginx/conf.d" "$fix/etc/htpasswd.d" \
    "$fix/etc/systemd/system" "$fix/var/lib/swizzin/db/sonarr" \
    "$alice_home/.config/qBittorrent" "$alice_home/.config/Sonarr" \
    "$alice_home/.session" "$alice_home/torrents/qbittorrent" \
    "$alice_home/Media/TV" "$alice_home/rtorrent/Show" \
    "$alice_home/.config/navidrome" "$alice_home/music" \
    "$fix_home/s5n/alice/data" "$fix_home/s5n/alice/config/sonarr"

  for lock in nginx qbittorrent sonarr rtorrent rutorrent navidrome airsonic; do
    : >"$fix/install/.${lock}.lock"
  done
  cat >"$fix/etc/passwd" <<'EOF'
root:x:0:0:root:/root:/bin/bash
alice:x:1000:1000:Alice:/home/alice:/bin/bash
carol:x:1001:1001:Carol:/home/carol:/bin/bash
plex:x:109:109:Plex:/var/lib/plexmediaserver:/usr/sbin/nologin
EOF
  printf 'admin:%s\n' "$canary_master" >"$fix/root/.master.info"
  printf 'alice:%s\n' "$canary_alice" >"$fix/root/alice.info"
  printf 'alice:%s\n' "$canary_http" >"$fix/etc/htpasswd"
  printf 'alice:%s\n' "$canary_http" >"$fix/etc/htpasswd.d/htpasswd.alice"
  printf 'alice\n' >"$fix/var/lib/swizzin/db/sonarr/owner"
  cat >"$fix/var/lib/swizzin/unit-state" <<'EOF'
nginx.service active
qbittorrent@alice.service active
sonarr.service active
rtorrent@alice.service active
navidrome.service active
EOF
  cat >"$fix/etc/systemd/system/nginx.service" <<'EOF'
[Unit]
Description=A high performance web server and a reverse proxy server
After=network.target
[Service]
Type=forking
User=root
ExecStart=/usr/sbin/nginx
[Install]
WantedBy=multi-user.target
EOF
  cat >"$fix/etc/systemd/system/qbittorrent@.service" <<'EOF'
[Unit]
Description=qBittorrent-nox service for %i
Documentation=man:qbittorrent-nox(1)
Wants=network-online.target
After=network-online.target nss-lookup.target

[Service]
Type=exec
User=%i
Group=%i
ExecStart=/usr/bin/qbittorrent-nox

[Install]
WantedBy=multi-user.target
EOF
  cat >"$fix/etc/systemd/system/rtorrent@.service" <<'EOF'
[Unit]
Description=rTorrent
After=network.target

[Service]
Type=forking
KillMode=none
User=%i
ExecStartPre=-/bin/rm -f /home/%i/.sessions/rtorrent.lock
ExecStart=/usr/bin/screen -d -m -fa -S rtorrent /usr/bin/rtorrent
ExecStop=/usr/bin/screen -X -S rtorrent quit
WorkingDirectory=/home/%i/

[Install]
WantedBy=multi-user.target
EOF
  cat >"$fix/etc/systemd/system/sonarr.service" <<'EOF'
[Unit]
Description=Sonarr Daemon
After=syslog.target network.target
[Service]
User=alice
Group=alice
Type=simple
ExecStart=/opt/Sonarr/Sonarr -nobrowser -data=/home/alice/.config/Sonarr
TimeoutStopSec=20
KillMode=process
Restart=on-failure
[Install]
WantedBy=multi-user.target
EOF
  cat >"$fix/etc/systemd/system/navidrome.service" <<'EOF'
[Unit]
Description=Navidrome
After=network.target
[Service]
User=alice
Group=alice
ExecStart=/opt/navidrome/navidrome --configfile "/home/alice/.config/navidrome/navidrome.toml"
WorkingDirectory=/home/alice/.config/navidrome/
[Install]
WantedBy=multi-user.target
EOF
  mkdir -p "$fix/etc/systemd/system/multi-user.target.wants"
  ln -s /etc/systemd/system/navidrome.service "$fix/etc/systemd/system/multi-user.target.wants/navidrome.service"
  ln -s /etc/systemd/system/nginx.service "$fix/etc/systemd/system/multi-user.target.wants/nginx.service"
  ln -s /etc/systemd/system/qbittorrent@.service "$fix/etc/systemd/system/multi-user.target.wants/qbittorrent@alice.service"
  ln -s /etc/systemd/system/rtorrent@.service "$fix/etc/systemd/system/multi-user.target.wants/rtorrent@alice.service"
  ln -s /etc/systemd/system/sonarr.service "$fix/etc/systemd/system/multi-user.target.wants/sonarr.service"
  cat >"$fix/etc/nginx/apps/qbittorrent.conf" <<'EOF'
location /qbt {
    return 301 /qbittorrent/;
}

location /qbittorrent/ {
    proxy_pass http://alice.qbittorrent;
    proxy_http_version 1.1;
    auth_basic "What's the password?";
    auth_basic_user_file /etc/htpasswd;
    rewrite ^/qbittorrent/(.*) /$1 break;
}
EOF
  cat >"$fix/etc/nginx/conf.d/alice.qbittorrent.conf" <<'EOF'
upstream alice.qbittorrent {
  server 127.0.0.1:8081;
}
EOF
  cat >"$fix/etc/nginx/apps/sonarr.conf" <<'EOF'
location /sonarr {
    proxy_pass http://127.0.0.1:8989;
    proxy_set_header Host $host;
    auth_basic "What's the password?";
    auth_basic_user_file /etc/htpasswd.d/htpasswd.alice;
}
location /sonarr/api {
    auth_basic off;
    proxy_pass http://127.0.0.1:8989;
}
EOF
  cat >"$fix/etc/nginx/apps/navidrome.conf" <<'EOF'
location /navidrome {
    proxy_pass http://127.0.0.1:4533/navidrome;
}
EOF
  cat >"$fix/etc/nginx/apps/rutorrent.conf" <<'EOF'
location /rutorrent {
  auth_basic "What's the password?";
  auth_basic_user_file /etc/htpasswd;
  location ~ \.php$ {
    fastcgi_split_path_info ^(.+\.php)(/.+)$;
    fastcgi_pass unix:/run/php/php8.2-fpm.sock;
  }
}
EOF

  cat >"$alice_home/.config/qBittorrent/qBittorrent.conf" <<'EOF'
[Preferences]
WebUI\Port=8081
Downloads\SavePath=/home/alice/torrents/qbittorrent/
EOF
  cat >"$alice_home/.config/Sonarr/config.xml" <<'EOF'
<Config>
  <LogLevel>info</LogLevel>
  <UpdateMechanism>BuiltIn</UpdateMechanism>
  <BindAddress>127.0.0.1</BindAddress>
  <Port>8989</Port>
  <SslPort>9898</SslPort>
  <EnableSsl>False</EnableSsl>
  <LaunchBrowser>False</LaunchBrowser>
  <ApiKey>0123456789abcdef0123456789abcdef</ApiKey>
  <AuthenticationMethod>None</AuthenticationMethod>
  <UrlBase>sonarr</UrlBase>
  <Branch>main</Branch>
</Config>
EOF
  # A real swizzin Sonarr 4 database: the source image runs its migrations once
  # against the fixture config, then the root folder row names the home library
  # the plan moves. The release's Sonarr 5 migrates that schema on its first start.
  sonarr_image=$MIGRATE_SONARR_IMAGE
  sonarr_init="s5n-e2e-sonarr-init-${E2E_ID}"
  docker rm -f "$sonarr_init" >/dev/null 2>&1 || true
  if ! docker run -d --rm --name "$sonarr_init" -u "$(id -u):$(id -g)" \
    -v "$alice_home/.config/Sonarr:/config" "$sonarr_image" >/dev/null; then
    echo "could not start Sonarr to build the fixture database"; fail=1; return 0
  fi
  sonarr_ready=0
  for i in $(seq 1 90); do
    if docker logs "$sonarr_init" 2>&1 | grep -q 'Now listening on'; then
      sonarr_ready=1
      break
    fi
    sleep 1
  done
  if [ "$sonarr_ready" != 1 ]; then
    docker logs "$sonarr_init" 2>&1 | tail -20
  fi
  docker stop -t 5 "$sonarr_init" >/dev/null 2>&1 || true
  docker rm -f "$sonarr_init" >/dev/null 2>&1 || true
  [ "$sonarr_ready" = 1 ] ||
    { echo "Sonarr never started to build the fixture database"; fail=1; return 0; }
  python3 - "$alice_home/.config/Sonarr/sonarr.db" <<'PY' ||
import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("INSERT INTO RootFolders (Path) VALUES (?)", ("/home/alice/Media/TV",))
db.commit()
db.close()
PY
    { echo "could not add the fixture root folder to Sonarr's database"; fail=1; return 0; }
  # Navidrome's migrations fail on these tables, so it exits on every start, as 0.65
  # did on a 0.66 database: https://github.com/swizzin/s5n/issues/546
  cat >"$alice_home/.config/navidrome/navidrome.toml" <<'EOF'
MusicFolder = "/home/alice/music"
Port = "4533"
Address = "127.0.0.1"
BaseUrl = "/navidrome"
EOF
  python3 - "$alice_home/.config/navidrome/navidrome.db" <<'PY' ||
import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.executescript("""
CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY AUTOINCREMENT, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL, tstamp TIMESTAMP DEFAULT (datetime('now')));
INSERT INTO goose_db_version (version_id, is_applied) VALUES (0, 1);
CREATE TABLE library (id INTEGER PRIMARY KEY, name TEXT, path TEXT, remote_path TEXT);
INSERT INTO library VALUES (1, 'Music', '/home/alice/music', '');
CREATE TABLE media_file (id TEXT PRIMARY KEY, path TEXT, library_id INTEGER);
CREATE TABLE album (id TEXT PRIMARY KEY, library_id INTEGER, embed_art_path TEXT);
CREATE TABLE playlist (id TEXT PRIMARY KEY, path TEXT);
CREATE TABLE item_artwork (item_kind TEXT, item_id TEXT, image_type TEXT, source_path TEXT);
""")
db.close()
PY
    { echo "could not write the fixture Navidrome database"; fail=1; return 0; }
  printf 's5n e2e: a track\n' >"$alice_home/music/track.mp3"
  cat >"$alice_home/.rtorrent.rc" <<'EOF'
# swizzin's own rc
directory.default.set = /home/alice/rtorrent
network.port_range.set = 50100-50100
network.port_random.set = yes
session.path.set = /home/alice/.session
EOF
  python3 - "$alice_home/.session/abc.torrent.rtorrent" <<'PY'
import sys

def benc(value):
    if isinstance(value, int):
        return b"i%de" % value
    if isinstance(value, str):
        value = value.encode()
    if isinstance(value, bytes):
        return b"%d:%s" % (len(value), value)
    if isinstance(value, dict):
        return b"d" + b"".join(benc(k) + benc(value[k]) for k in sorted(value)) + b"e"
    raise TypeError(type(value))

with open(sys.argv[1], "wb") as f:
    f.write(benc({"info": {"name": "Show"}, "rtorrent": {"directory": "/home/alice/rtorrent/Show", "state": 1}}))
PY
  printf 'metadata bytes, not bencode: \000\377\n' >"$alice_home/.session/abc.meta"
  chmod 0640 "$alice_home/.session/abc.meta"

  printf 's5n e2e: a downloaded file, and the library copy is the same inode\n' \
    >"$alice_home/torrents/qbittorrent/show.mkv"
  ln -f "$alice_home/torrents/qbittorrent/show.mkv" "$alice_home/Media/TV/show.mkv"
  printf 's5n e2e: an rTorrent download\n' >"$alice_home/rtorrent/Show/episode.mkv"

  # ---- the multi-user refusal, on a copy of the same fixture ---------------
  multi="$WORK/hostfs/swizzin-multi"
  cp -a "$fix" "$multi" || { echo "could not copy the fixture for the multi-user refusal"; fail=1; return 0; }
  printf 'bob:x:1002:1002:Bob:/home/bob:/bin/bash\n' >>"$multi/etc/passwd"
  mkdir -p "$multi/home/bob/.config/qBittorrent"
  cat >"$multi/home/bob/.config/qBittorrent/qBittorrent.conf" <<'EOF'
[Preferences]
WebUI\Port=8082
Downloads\SavePath=/home/bob/torrents/qbittorrent/
EOF
  node_root "$CLUSTER" "chown -R 1000:1000 '$fix_home' && chown 0:1000 '$fix_home/s5n/alice' && chmod 0750 '$fix_home/s5n/alice'" ||
    { echo "could not give the fixture home to the swizzin user"; fail=1; return 0; }
  # The node's /home is its own tmpfs, so the fixture home box renames inside
  # its container has to be bound over it: the pods mount the plan's hostPath
  # /home/s5n/alice/data and see the same tree box moved.
  node_root "$CLUSTER" "umount /home 2>/dev/null || true; mount --bind '$fix_home' /home && test -d /home/s5n/alice/data" ||
    { echo "could not bind the fixture home into the node at /home"; fail=1; return 0; }
  inode_before=$(node_root "$CLUSTER" "stat -c '%i' /home/alice/torrents/qbittorrent/show.mkv") ||
    { echo "could not read the fixture hardlink's inode"; fail=1; return 0; }
  meta_sha=$(node_root "$CLUSTER" "sha256sum /home/alice/.session/abc.meta" | awk '{print $1}') ||
    { echo "could not hash the fixture magnet metadata"; fail=1; return 0; }
  log "box migrate discover on a two-user copy: refused, naming both users and no canary"
  if box_migrate migrate discover --source swizzin --root "$multi" --out "$WORK/multi.tar.gz" \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    >"$WORK/multi.txt" 2>&1; then
    cat "$WORK/multi.txt"
    echo "discover accepted a swizzin box with two users"; fail=1; return 0
  fi
  cat "$WORK/multi.txt"
  # shellcheck disable=SC2016 # the backticks are box's message, not a command here
  grep -qF 'this box has 2 swizzin users: box migrates a single-user box today; multi-user migration comes with `box adduser` (users: alice, bob)' \
    "$WORK/multi.txt" ||
    { echo "the multi-user refusal did not print the exact line"; fail=1; }
  for sentinel in "$canary_master" "$canary_alice" "$canary_http"; do
    if grep -qF -- "$sentinel" "$WORK/multi.txt"; then
      echo "the multi-user refusal leaked a canary sentinel"; fail=1
    fi
  done
  [ ! -e "$WORK/multi.tar.gz" ] ||
    { echo "the multi-user refusal wrote a snapshot"; fail=1; }
  [ "$fail" = 0 ] || return 0

  swizzin_mounts

  # ---- discover: the fixture host root, read as a live host ----------------
  survey="$WORK/migrate-$(date -u +%Y%m%dT%H%M%SZ)-survey.tar.gz"
  log "box migrate discover --source swizzin: the fixture host root"
  if ! box_root "$CLUSTER" migrate discover --source swizzin --root / --out "$survey" \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    >"$WORK/discover.txt" 2>&1; then
    cat "$WORK/discover.txt"; fail=1; return 0
  fi
  cat "$WORK/discover.txt"
  [ -f "$survey" ] || { echo "discover wrote no survey at ${survey}"; fail=1; return 0; }
  rm -rf "$WORK/survey-unpacked"
  mkdir -p "$WORK/survey-unpacked"
  node_root "$CLUSTER" "tar -xzf '$survey' -C '$WORK/survey-unpacked' --no-same-owner && chown -R $(id -u):$(id -g) '$WORK/survey-unpacked'" ||
    { echo "could not unpack the survey snapshot"; fail=1; return 0; }
  for want in \
    'kind: swizzin' \
    'from: /home/alice/Media' \
    'to: /home/s5n/alice/data/media' \
    'from: /home/alice/rtorrent' \
    'to: /home/s5n/alice/data/downloads/rtorrent' \
    'from: /home/alice/torrents' \
    'to: /home/s5n/alice/data/downloads/torrents' \
    'from: /home/alice/.session' \
    'to: /config/sessions' \
    'root: /home/s5n/alice/data' \
    'swizzin/airsonic'; do
    grep -qF -- "$want" "$WORK/survey-unpacked/plan.yaml" ||
      { echo "the plan does not hold ${want}:"; grep -n "home\|root:\|swizzin\|\.session" "$WORK/survey-unpacked/plan.yaml" | head -20; fail=1; }
  done
  for app in qbittorrent sonarr rtorrent; do
    grep -qE "^    ${app}:" "$WORK/survey-unpacked/plan.yaml" ||
      { echo "the plan has no ${app} app"; fail=1; }
  done
  grep -qF 'the seedbox tree is /home/s5n/alice: data /home/s5n/alice/data' "$WORK/survey-unpacked/report.txt" ||
    { echo "the report does not name the chosen seedbox tree:"; grep -n "seedbox tree" "$WORK/survey-unpacked/report.txt" | head -3; fail=1; }
  # shellcheck disable=SC2088 # the report prints the source's own ~ path
  grep -qF '~/data (/home/alice/data) is absent' "$WORK/survey-unpacked/report.txt" ||
    { echo "the report does not say the ~/data link target is absent"; fail=1; }
  for path in source/install/locks.json source/etc/nginx/apps/qbittorrent.conf.json \
              source/etc/nginx/conf.d/alice.qbittorrent.conf.json source/swizdb/sonarr/owner.json \
              source/systemd/units.json source/unit-state.json; do
    [ -f "$WORK/survey-unpacked/$path" ] ||
      { echo "the survey's raw evidence omits ${path}"; fail=1; }
  done
  grep -qF '# auth_basic_user_file omitted' "$WORK/survey-unpacked/source/etc/nginx/apps/qbittorrent.conf.json" ||
    { echo "the nginx raw evidence did not redact auth_basic_user_file"; fail=1; }
  for want in 'nginx.service enabled' 'qbittorrent@.service present' 'qbittorrent@alice.service enabled' \
              'rtorrent@.service present' 'rtorrent@alice.service enabled' 'sonarr.service enabled'; do
    grep -qxF "$want" "$WORK/survey-unpacked/source/systemd/units.json" ||
      { echo "the raw unit evidence does not hold '${want}':";
        cat "$WORK/survey-unpacked/source/systemd/units.json"; fail=1; }
  done
  if find "$WORK/survey-unpacked/source" -type f | grep -Eq '(^|/)(root|htpasswd)'; then
    echo "the snapshot carries a credential path under source/"; fail=1
  fi
  for sentinel in "$canary_master" "$canary_alice" "$canary_http"; do
    if grep -RFq -- "$sentinel" "$WORK/survey-unpacked" "$WORK/discover.txt"; then
      echo "a canary sentinel leaked into the survey or discover output"; fail=1
    fi
  done
  [ "$fail" = 0 ] || return 0

  # ---- cutover while the source runs: refused, stop recipe, survey kept -----
  final="$WORK/migrate-$(date -u +%Y%m%dT%H%M%SZ)-final.tar.gz"
  swizzin_cutover() { # swizzin_cutover <transcript> [extra args...]
    local out=$1
    shift
    box_root "$CLUSTER" migrate cutover --yes --source swizzin --root / --out "$final" \
      --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
      --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --record "$WORK/cluster.yaml" \
      --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
      --config-path "$config_root" --box-namespace "$NS" --paths-in-node \
      --unit-dir "$migrate_units" --host-guard-plan-only "$@" >"$out" 2>&1
  }
  before_surveys=$(find "$WORK" -maxdepth 1 -name 'migrate-*-survey.tar.gz' | wc -l)
  log "box migrate cutover with nginx and the units active: refused, nginx first, survey kept"
  if swizzin_cutover "$WORK/cutover-running.txt"; then
    cat "$WORK/cutover-running.txt"
    echo "cutover took a final snapshot while the swizzin units were active"; fail=1; return 0
  fi
  cat "$WORK/cutover-running.txt"
  for want in \
    'the source is still running' \
    'stop nginx first: it holds ports 80 and 443' \
    '$ sudo systemctl stop nginx' \
    'qbittorrent@alice.service' \
    'rtorrent@alice.service' \
    'sonarr.service'; do
    grep -qF -- "$want" "$WORK/cutover-running.txt" ||
      { echo "the running cutover refusal does not say '${want}'"; fail=1; }
  done
  nginx_at=$(grep -nF '$ sudo systemctl stop nginx' "$WORK/cutover-running.txt" | head -1 | cut -d: -f1)
  qbit_at=$(grep -nF 'qbittorrent@alice.service' "$WORK/cutover-running.txt" | head -1 | cut -d: -f1)
  [ -n "$nginx_at" ] && [ -n "$qbit_at" ] && [ "$nginx_at" -lt "$qbit_at" ] ||
    { echo "the stop recipe did not print nginx before the app units"; fail=1; }
  if grep -qF 'qbittorrent@.service' "$WORK/cutover-running.txt"; then
    echo "the stop recipe names the template unit instead of its enabled instance"; fail=1
  fi
  [ ! -e "$final" ] ||
    { echo "a refused cutover wrote the final snapshot ${final}"; fail=1; }
  after_surveys=$(find "$WORK" -maxdepth 1 -name 'migrate-*-survey.tar.gz' | wc -l)
  [ "${after_surveys:-0}" -gt "${before_surveys:-0}" ] ||
    { echo "the refused cutover kept no survey"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- stopped: final snapshot, install, and a stop after the home moves ----
  cat >"$fix/var/lib/swizzin/unit-state" <<'EOF'
nginx.service inactive
qbittorrent@alice.service inactive
sonarr.service inactive
rtorrent@alice.service inactive
navidrome.service inactive
EOF
  # An empty directory mounted over one app's config destination passes preflight
  # and fails its rename after the journaled home moves and before enable, which is
  # the window --rollback exists for.
  mkdir -p "$WORK/hostfs/blocker"
  swizzin_mounts
  BOX_ROOT_MOUNTS+=("$WORK/hostfs/blocker:$config_root/sonarr:ro")
  log "box migrate cutover stopped: final snapshot, install, moves, then the stopped apply"
  if swizzin_cutover "$WORK/cutover-stopped.txt"; then
    cat "$WORK/cutover-stopped.txt"
    echo "the blocked first apply finished instead of stopping after the home moves"; fail=1; return 0
  fi
  cat "$WORK/cutover-stopped.txt"
  [ -f "$final" ] || { echo "cutover wrote no final snapshot at ${final}"; fail=1; return 0; }
  node_root "$CLUSTER" "test -L /home/alice/data" ||
    { echo "the stopped apply did not create the ~/data link before stopping"; fail=1; }
  [ "$(node_root "$CLUSTER" "readlink /home/alice/data")" = "$data_root" ] ||
    { echo "the ~/data link does not point at ${data_root}"; fail=1; }
  node_root "$CLUSTER" "test -f /home/s5n/alice/data/downloads/torrents/qbittorrent/show.mkv" ||
    { echo "the stopped apply did not move qBittorrent's downloads"; fail=1; }
  node_root "$CLUSTER" "test -f /home/s5n/alice/data/media/tv/show.mkv" ||
    { echo "the stopped apply did not move and rename the media tree"; fail=1; }
  node_root "$CLUSTER" "test ! -e /home/alice/torrents && test ! -e /home/alice/Media" ||
    { echo "the source's home trees survived the home move"; fail=1; }
  journal=$(node_root "$CLUSTER" "find '$fix_home/s5n/alice/config/.box/migrate' -name journal.json | head -1") || true
  [ -n "${journal:-}" ] ||
    { echo "the stopped apply wrote no move journal under the config root"; fail=1; return 0; }
  journal_text=$(node_root "$CLUSTER" "cat '$journal'") || true
  if ! printf '%s\n' "$journal_text" | grep -qF '"phase": "done"' ||
    ! printf '%s\n' "$journal_text" | grep -qF '"kind": "home"'; then
    echo "the journal does not record the home moves as done:"
    printf '%s\n' "$journal_text" | head -20
    fail=1
  fi
  # The first apply moved qBittorrent's rewritten config before stopping on
  # Sonarr, so the exact mapped save path is visible before the app or its init
  # container rewrites the file to box's contract.
  qbit_migrated=$(config_read "$CLUSTER" "$config_root/qbittorrent/qBittorrent/qBittorrent.conf") ||
    { echo "the stopped apply did not place qBittorrent's migrated config"; fail=1; }
  printf '%s\n' "$qbit_migrated" | grep -qE '^Downloads\\SavePath="?/data/downloads/torrents/qbittorrent/?"?$' ||
    { echo "the migrated qBittorrent save path is not the mapped download tree:";
      printf '%s\n' "$qbit_migrated" | grep -n 'SavePath' || true; fail=1; }
  if printf '%s\n' "$qbit_migrated" | grep -qF '/home/alice'; then
    echo "the migrated qBittorrent config still names the source home"; fail=1
  fi
  rm -rf "$WORK/final-unpacked"
  mkdir -p "$WORK/final-unpacked"
  node_root "$CLUSTER" "tar -xzf '$final' -C '$WORK/final-unpacked' --no-same-owner && chown -R $(id -u):$(id -g) '$WORK/final-unpacked'" ||
    { echo "could not unpack the final snapshot"; fail=1; return 0; }
  [ -f "$WORK/final-unpacked/config/rtorrent/.session/abc.meta" ] ||
    { echo "the final snapshot does not carry the magnet metadata beside the custom session"; fail=1; }
  [ "$(stat -c '%a' "$WORK/final-unpacked/config/rtorrent/.session/abc.meta")" = 640 ] ||
    { echo "the snapshot did not keep the magnet metadata's 0640 mode"; fail=1; }
  [ "$(sha256sum "$WORK/final-unpacked/config/rtorrent/.session/abc.meta" | awk '{print $1}')" = "$meta_sha" ] ||
    { echo "the snapshot changed the magnet metadata's bytes"; fail=1; }
  [ -f "$WORK/final-unpacked/config/rtorrent/.session/abc.torrent.rtorrent" ] ||
    { echo "the final snapshot does not carry the custom session's torrent file"; fail=1; }
  for sentinel in "$canary_master" "$canary_alice" "$canary_http"; do
    if grep -RFq -- "$sentinel" "$WORK/final-unpacked" "$WORK/cutover-stopped.txt"; then
      echo "a canary sentinel leaked into the final snapshot or cutover output"; fail=1
    fi
  done
  [ "$fail" = 0 ] || return 0

  # ---- rollback: reverse the journaled moves, keep the inode, remove the link -
  swizzin_mounts
  log "box migrate apply --rollback: reverse the moves before the new apps start"
  if ! box_root "$CLUSTER" migrate apply --rollback "$final" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --record "$WORK/cluster.yaml" \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/rollback.txt" 2>&1; then
    cat "$WORK/rollback.txt"; fail=1; return 0
  fi
  cat "$WORK/rollback.txt"
  grep -qF 'renamed back: ' "$WORK/rollback.txt" ||
    { echo "rollback reported no reversed renames"; fail=1; }
  grep -qF "removed link: /home/alice/data" "$WORK/rollback.txt" ||
    { echo "rollback did not remove the ~/data link"; fail=1; }
  grep -qF 'start the swizzin services again, nginx last' "$WORK/rollback.txt" ||
    { echo "rollback did not print the source restart suggestion"; fail=1; }
  for file in /home/alice/Media/TV/show.mkv /home/alice/torrents/qbittorrent/show.mkv \
              /home/alice/rtorrent/Show/episode.mkv; do
    node_root "$CLUSTER" "test -f '$file'" || { echo "rollback did not restore ${file}"; fail=1; }
  done
  # shellcheck disable=SC2016 # the command substitution runs inside the node
  node_root "$CLUSTER" 'test -d /home/s5n/alice/data && [ -z "$(ls -A /home/s5n/alice/data)" ]' ||
    { echo "rollback left data in the data root"; fail=1; }
  node_root "$CLUSTER" "test ! -L /home/alice/data && test ! -e /home/alice/data" ||
    { echo "rollback left the ~/data link behind"; fail=1; }
  node_root "$CLUSTER" "test ! -L /home/alice/config" ||
    { echo "a migration that stopped before the apps were on made ~/config"; fail=1; }
  inode_after=$(node_root "$CLUSTER" "stat -c '%i' /home/alice/Media/TV/show.mkv") || true
  [ "$inode_before" = "$inode_after" ] ||
    { echo "rollback changed the file's inode (${inode_before} -> ${inode_after})"; fail=1; }
  [ "$(node_root "$CLUSTER" "stat -c '%h' /home/alice/Media/TV/show.mkv")" = 2 ] ||
    { echo "rollback broke the hardlink pair"; fail=1; }
  for unit in qbittorrent@alice.service rtorrent@alice.service sonarr.service; do
    grep -qF -- "$unit" "$WORK/rollback.txt" ||
      { echo "rollback's restart suggestion omits ${unit}"; fail=1; }
  done
  if grep -qE 'systemctl start .*@\.service' "$WORK/rollback.txt"; then
    echo "rollback's restart suggestion names a template unit"; fail=1
  fi
  nginx_at=$(grep -nF '$ sudo systemctl start nginx' "$WORK/rollback.txt" | head -1 | cut -d: -f1)
  sonarr_at=$(grep -nF 'sonarr.service' "$WORK/rollback.txt" | head -1 | cut -d: -f1)
  [ -n "$nginx_at" ] && [ -n "$sonarr_at" ] && [ "$sonarr_at" -lt "$nginx_at" ] ||
    { echo "rollback's restart suggestion did not put nginx last"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # ---- apply: finish on the same installed box, moves and configs in place --
  swizzin_mounts
  log "box migrate apply: the journaled run again, configs rewritten and apps switched on"
  if ! box_root "$CLUSTER" migrate apply "$final" --yes \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --record "$WORK/cluster.yaml" \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
    --config-path "$config_root" --box-namespace "$NS" --paths-in-node \
    --unit-dir "$migrate_units" --host-guard-plan-only >"$WORK/apply.txt" 2>&1; then
    cat "$WORK/apply.txt"
    $K -n "$NS" get pods >&2 || true
    fail=1; return 0
  fi
  cat "$WORK/apply.txt"
  has_receipt "$WORK/apply.txt" ||
    { echo "the finished apply reported no healthy receipt"; fail=1; return 0; }
  migrate_assert_ready "$CTX" qbittorrent sonarr rtorrent || { fail=1; return 0; }

  # Navidrome can't start, so the migration turned it off, kept its settings and finished.
  grep -qE '^! navidrome +off +couldn.t start: it crashed [0-9]+ times' "$WORK/apply.txt" ||
    { echo "the apply does not say that Navidrome is off:"; grep -n navidrome "$WORK/apply.txt" | head; fail=1; }
  grep -qF '$ sudo box install navidrome' "$WORK/apply.txt" ||
    { echo "the apply does not say how to turn Navidrome on"; fail=1; }
  if $K -n "$NS" get statefulset navidrome >/dev/null 2>&1; then
    echo "Navidrome still runs after the migration turned it off"; fail=1
  fi
  node_root "$CLUSTER" "test -f '$config_root/navidrome/navidrome.db' && test -f /home/s5n/alice/data/media/music/track.mp3" ||
    { echo "Navidrome's settings or music did not move"; fail=1; }
  migrate_assert_ownership "$CLUSTER" "$config_root" 1000 1000 || { fail=1; return 0; }

  # The apply report counts the stored paths each rewriter changed, and the
  # apps' own files no longer name the source home.
  apply_report="${final%.tar.gz}-apply-report.txt"
  config_read "$CLUSTER" "$apply_report" >"$WORK/apply-report.txt" 2>/dev/null ||
    { echo "the apply wrote no report beside ${final}"; fail=1; return 0; }
  for app in qbittorrent sonarr rtorrent; do
    grep -qE "^  ${app} +[0-9.]+ (bytes|KiB|MiB|GiB) · .* 1 path" "$WORK/apply-report.txt" ||
      { echo "the apply report does not say ${app} rewrote a stored path:"; grep -E "^  ${app}" "$WORK/apply-report.txt" | head -3; fail=1; }
  done
  qbit_conf=$(config_read "$CLUSTER" "$config_root/qbittorrent/qBittorrent/qBittorrent.conf") ||
    { echo "the migrated qBittorrent config is missing"; fail=1; return 0; }
  printf '%s\n' "$qbit_conf" | grep -qF 'Session\DefaultSavePath=/data/downloads' ||
    { echo "qBittorrent's save path is not in box's downloads tree:"; printf '%s\n' "$qbit_conf" | grep -n 'SavePath\|Port'; fail=1; }
  if printf '%s\n' "$qbit_conf" | grep -qF '/home/alice'; then
    echo "qBittorrent's config still names the source home"; fail=1
  fi
  rtorrent_rc=$(config_read "$CLUSTER" "$config_root/rtorrent/rtorrent.rc") ||
    { echo "the migrated rTorrent rc is missing"; fail=1; return 0; }
  if printf '%s\n' "$rtorrent_rc" | grep -qE 'session(\.path\.set)? *='; then
    echo "the migrated rTorrent rc still names the source session path"; fail=1
  fi
  [ -f "$WORK/final-unpacked/config/rtorrent/.session/abc.meta" ] || { fail=1; }
  node_root "$CLUSTER" "test -f '$config_root/rtorrent/sessions/abc.meta' && test ! -e '$config_root/rtorrent/.session'" ||
    { echo "the custom session files were not placed under sessions/"; fail=1; }
  [ "$(node_root "$CLUSTER" "sha256sum '$config_root/rtorrent/sessions/abc.meta'" | awk '{print $1}')" = "$meta_sha" ] ||
    { echo "the migrated magnet metadata changed bytes"; fail=1; }
  [ "$(node_root "$CLUSTER" "stat -c '%a' '$config_root/rtorrent/sessions/abc.meta'")" = 640 ] ||
    { echo "the migrated magnet metadata lost its 0640 mode"; fail=1; }
  node_root "$CLUSTER" "cat '$config_root/rtorrent/sessions/abc.torrent.rtorrent'" >"$WORK/rtorrent-session.bin" ||
    { echo "could not read the migrated rTorrent session file"; fail=1; }
  grep -aqF '/data/downloads/rtorrent/Show' "$WORK/rtorrent-session.bin" ||
    { echo "the migrated rTorrent session does not point at the moved download tree"; fail=1; }

  # Sonarr's database and config.xml point at the renamed media category.
  node_root "$CLUSTER" "cat '$config_root/sonarr/sonarr.db'" >"$WORK/sonarr-migrated.db" ||
    { echo "could not read the migrated Sonarr database"; fail=1; return 0; }
  python3 - "$WORK/sonarr-migrated.db" <<'PY' ||
import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
root = [r[0] for r in db.execute("SELECT Path FROM RootFolders ORDER BY Id")]
assert root == ["/data/media/tv"], root
PY
    { echo "the migrated Sonarr database does not hold /data/media/tv"; fail=1; }
  sonarr_xml=$(config_read "$CLUSTER" "$config_root/sonarr/config.xml") ||
    { echo "the migrated Sonarr config.xml is missing"; fail=1; return 0; }
  printf '%s\n' "$sonarr_xml" | grep -qF '<BindAddress>*</BindAddress>' ||
    { echo "Sonarr's BindAddress was not rewritten for the pod"; fail=1; }
  if printf '%s\n' "$sonarr_xml" | grep -qF '127.0.0.1'; then
    echo "Sonarr's config.xml still binds to localhost"; fail=1
  fi

  # The home data moved by rename: both names of the hardlink kept its inode.
  node_root "$CLUSTER" "test -f /home/s5n/alice/data/downloads/torrents/qbittorrent/show.mkv && test -f /home/s5n/alice/data/media/tv/show.mkv" ||
    { echo "the moved download and library files are not in box's layout"; fail=1; }
  [ "$(node_root "$CLUSTER" "stat -c '%i' /home/s5n/alice/data/media/tv/show.mkv")" = "$inode_before" ] ||
    { echo "the home move changed the hardlinked file's inode"; fail=1; }
  [ "$(node_root "$CLUSTER" "stat -c '%h' /home/s5n/alice/data/media/tv/show.mkv")" = 2 ] ||
    { echo "the home move broke the hardlink pair"; fail=1; }
  node_root "$CLUSTER" "test -f /home/s5n/alice/data/downloads/rtorrent/Show/episode.mkv" ||
    { echo "the rTorrent download tree did not move"; fail=1; }
  node_root "$CLUSTER" "test ! -e /home/alice/Media && test ! -e /home/alice/torrents && test ! -e /home/alice/rtorrent" ||
    { echo "the source home trees are still in the old home after apply"; fail=1; }
  node_root "$CLUSTER" "test -L /home/alice/data" &&
    [ "$(node_root "$CLUSTER" "readlink /home/alice/data")" = "$data_root" ] ||
    { echo "apply did not leave the ~/data link pointing at ${data_root}"; fail=1; }
  for want in "data $data_root" "config $config_root"; do
    [ "$(node_root "$CLUSTER" "readlink /home/alice/${want%% *}")" = "${want#* }" ] ||
      { echo "/home/alice/${want%% *} does not link to ${want#* }"; fail=1; }
    [ "$(node_root "$CLUSTER" "stat -c %u:%g /home/alice/${want%% *}")" = "$(node_root "$CLUSTER" "stat -c %u:%g '${want#* }'")" ] ||
      { echo "/home/alice/${want%% *} does not belong to the seedbox's user"; fail=1; }
  done

  # The old source configs are untouched, and no swizzin unit was started.
  qbit_source=$(config_read "$CLUSTER" /home/alice/.config/qBittorrent/qBittorrent.conf) ||
    { echo "the source qBittorrent config is missing"; fail=1; }
  printf '%s\n' "$qbit_source" | grep -qF 'Downloads\SavePath=/home/alice/torrents/qbittorrent/' ||
    { echo "the migration changed the source qBittorrent config"; fail=1; }
  rtorrent_source=$(config_read "$CLUSTER" /home/alice/.rtorrent.rc) ||
    { echo "the source rTorrent rc is missing"; fail=1; }
  printf '%s\n' "$rtorrent_source" | grep -qF 'session.path.set = /home/alice/.session' ||
    { echo "the migration changed the source rTorrent rc"; fail=1; }
  for unit in nginx.service qbittorrent@alice.service sonarr.service rtorrent@alice.service; do
    grep -qxF "${unit} inactive" "$fix/var/lib/swizzin/unit-state" ||
      { echo "the fixture unit state changed during the migration (${unit})"; fail=1; }
  done
  if grep -qE 'systemctl (start|restart|enable)' "$WORK/apply.txt"; then
    echo "the apply printed or ran a systemctl start for the old swizzin units"; fail=1
  fi
  for sentinel in "$canary_master" "$canary_alice" "$canary_http"; do
    if grep -qF -- "$sentinel" "$WORK/apply.txt"; then
      echo "a canary sentinel leaked into the apply output"; fail=1
    fi
    # Regular files only: an app's config directory holds its own unix socket.
    leaked=$(node_root "$CLUSTER" "find '$config_root' '$data_root' -type f -exec grep -lF -- '$sentinel' {} + 2>/dev/null" || true)
    if [ -n "$leaked" ]; then
      echo "a canary sentinel leaked into the migrated configs or data: ${leaked}"; fail=1
    fi
  done
  echo "  swizzin: qBittorrent, Sonarr and rTorrent migrated; data moved by rename, rollback restored it"
}
