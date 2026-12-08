# shellcheck shell=bash
# rtorrent's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_rtorrent_values <file>: the values block a cell switches rtorrent on with.
e2e_app_rtorrent_values() { # e2e_app_rtorrent_values <file>
  cat >>"$1" <<'EOF'

apps:
  rtorrent:
    enabled: true
EOF
}

# E2E_APP_RTORRENT_RPC is the XML-RPC client both of rTorrent's steps run from
# inside the pod, over the SCGI socket its rc names (src/rpc/scgi_task.cc:120-175 at
# v0.16.29): the daemon has no HTTP server of its own, and the filter in front of its
# socket answers only the methods a client sends, so d.hashing and the peer range are
# asked at the socket, as the image's PHP does for ruTorrent's plugins.
E2E_APP_RTORRENT_RPC=$(cat <<'PHP'
$socket = "/run/rtorrent/rpc.sock";

function rpc_call($method, $params = array()) {
    global $socket;
    $body = '<?xml version="1.0"?><methodCall><methodName>' . $method . '</methodName><params>';
    foreach ($params as $param) {
        $body .= '<param><value><string>' . htmlspecialchars($param, ENT_XML1) . '</string></value></param>';
    }
    $body .= '</params></methodCall>';
    $head = "CONTENT_LENGTH\0" . strlen($body) . "\0"
        . "SCGI\0" . "1\0"
        . "REQUEST_METHOD\0" . "POST\0"
        . "REQUEST_URI\0" . "/RPC2\0"
        . "CONTENT_TYPE\0" . "text/xml\0";
    $handle = @stream_socket_client("unix://" . $socket, $errno, $errstr, 5);
    if ($handle === false) {
        return null;
    }
    fwrite($handle, strlen($head) . ":" . $head . "," . $body);
    stream_set_timeout($handle, 60);
    $raw = "";
    while (!feof($handle)) {
        $chunk = fread($handle, 8192);
        if ($chunk === false || $chunk === "") {
            break;
        }
        $raw .= $chunk;
    }
    fclose($handle);
    $at = strpos($raw, "\r\n\r\n");
    $reply = $at === false ? $raw : substr($raw, $at + 4);
    if (preg_match('#<fault>(.*?)</fault>#s', $reply, $match)) {
        return "fault: " . trim(preg_replace('#\s+#', " ", strip_tags($match[1])));
    }
    if (!preg_match('#<param>\s*<value>(.*?)</value>\s*</param>#s', $reply, $match)) {
        return "unreadable: " . trim(preg_replace('#\s+#', " ", strip_tags($reply)));
    }
    return html_entity_decode(trim(strip_tags($match[1])), ENT_QUOTES | ENT_XML1);
}

function answered() {
    $last = null;
    for ($i = 0; $i < 120; $i++) {
        $last = rpc_call("system.client_version");
        if ($last !== null && strpos($last, "fault:") !== 0 && strpos($last, "unreadable:") !== 0) {
            return $last;
        }
        sleep(2);
    }
    fwrite(STDERR, "rTorrent never answered its XML-RPC socket: " . var_export($last, true) . "\n");
    exit(1);
}

$mode = isset($argv[1]) ? $argv[1] : "";
$version = answered();

if ($mode === "seed") {
    $hash = strtoupper($argv[2]);
    $torrent = $argv[3];
    $directory = $argv[4];
    $loaded = rpc_call("load.start", array("", $torrent, "d.directory.set=" . $directory));
    if ($loaded === null || strpos($loaded, "fault:") === 0) {
        fwrite(STDERR, "load.start " . $torrent . ": " . var_export($loaded, true) . "\n");
        exit(1);
    }
    $state = array();
    for ($i = 0; $i < 180; $i++) {
        $state["directory"] = rpc_call("d.directory", array($hash));
        $state["complete"] = rpc_call("d.complete", array($hash));
        $state["hashing"] = rpc_call("d.hashing", array($hash));
        $state["bytes_done"] = rpc_call("d.bytes_done", array($hash));
        $state["size_bytes"] = rpc_call("d.size_bytes", array($hash));
        if ($state["complete"] === "1" && $state["hashing"] === "0") {
            break;
        }
        sleep(1);
    }
    if (rpc_call("d.hash", array($hash)) !== $hash) {
        fwrite(STDERR, "the source holds no torrent " . $hash . "\n");
        exit(1);
    }
    if (rtrim((string) $state["directory"], "/") !== rtrim($directory, "/")) {
        fwrite(STDERR, "the source torrent loads from " . var_export($state["directory"], true) . ", want " . $directory . "\n");
        exit(1);
    }
    if ($state["complete"] !== "1" || $state["hashing"] !== "0") {
        fwrite(STDERR, "the source torrent never completed: " . json_encode($state) . "\n");
        exit(1);
    }
    if ($state["bytes_done"] !== $state["size_bytes"]) {
        fwrite(STDERR, "the source torrent is " . $state["bytes_done"] . " of " . $state["size_bytes"] . " bytes\n");
        exit(1);
    }
    $saved = rpc_call("d.save_full_session", array($hash));
    if ($saved === null || strpos($saved, "fault:") === 0) {
        fwrite(STDERR, "d.save_full_session: " . var_export($saved, true) . "\n");
        exit(1);
    }
    fwrite(STDERR, "  rtorrent: added " . $hash . " at " . $directory . ", complete and seeding, its session saved\n");
    exit(0);
}

if ($mode === "check") {
    $hash = strtoupper($argv[2]);
    $directory = $argv[3];
    $range = $argv[4];
    $port = $argv[5];
    // The pod is Ready when the daemon's peer port is listening, which the rc sets
    // before it loads its session: the torrent appears a moment later.
    $present = null;
    for ($i = 0; $i < 120; $i++) {
        $present = rpc_call("d.hash", array($hash));
        if ($present === $hash) {
            break;
        }
        sleep(1);
    }
    if ($present !== $hash) {
        fwrite(STDERR, "the migrated daemon holds no torrent " . $hash . ": " . var_export($present, true) . "\n");
        exit(1);
    }
    $now = rpc_call("d.directory", array($hash));
    if (rtrim((string) $now, "/") !== rtrim($directory, "/")) {
        fwrite(STDERR, "the migrated torrent loads from " . var_export($now, true) . ", want " . $directory . "\n");
        exit(1);
    }
    // The resume a migration carries can claim completion from the source's numbers:
    // a full hash check is what proves the files are where the rewritten path says.
    $checked = rpc_call("d.check_hash", array($hash));
    if ($checked === null || strpos($checked, "fault:") === 0) {
        fwrite(STDERR, "d.check_hash: " . var_export($checked, true) . "\n");
        exit(1);
    }
    $state = array();
    for ($i = 0; $i < 180; $i++) {
        $state["complete"] = rpc_call("d.complete", array($hash));
        $state["hashing"] = rpc_call("d.hashing", array($hash));
        $state["bytes_done"] = rpc_call("d.bytes_done", array($hash));
        $state["size_bytes"] = rpc_call("d.size_bytes", array($hash));
        $state["left_bytes"] = rpc_call("d.left_bytes", array($hash));
        if ($state["complete"] === "1" && $state["hashing"] === "0") {
            break;
        }
        sleep(1);
    }
    if ($state["complete"] !== "1" || $state["hashing"] !== "0") {
        fwrite(STDERR, "the migrated torrent does not verify complete: " . json_encode($state) . "\n");
        exit(1);
    }
    if ($state["bytes_done"] !== $state["size_bytes"] || $state["left_bytes"] !== "0") {
        fwrite(STDERR, "the migrated torrent is " . $state["bytes_done"] . " of " . $state["size_bytes"] . " bytes, " . $state["left_bytes"] . " left\n");
        exit(1);
    }
    $listening = rpc_call("network.listen.port.range");
    if ($listening !== $range) {
        fwrite(STDERR, "the migrated daemon listens on " . var_export($listening, true) . ", want the grant range " . $range . "\n");
        exit(1);
    }
    $bound = rpc_call("network.listen.port");
    if ($bound !== $port) {
        fwrite(STDERR, "the migrated daemon bound port " . var_export($bound, true) . ", want the grant's " . $port . "\n");
        exit(1);
    }
    fwrite(STDERR, "  rtorrent: " . $hash . " loads from " . $directory . ", verifies complete, listens on " . $bound . "\n");
    exit(0);
}

fwrite(STDERR, "unknown mode " . $mode . "\n");
exit(2);
PHP
)

# e2e_app_rtorrent_rpc <namespace> <target> <mode> [args...]: one of the two
# conversations above, from inside the pod whose files it reads.
e2e_app_rtorrent_rpc() { # e2e_app_rtorrent_rpc <namespace> <target> <mode> [args...]
  local ns=$1 target=$2
  shift 2
  $K -n "$ns" exec "$target" -c rtorrent -- php -r "$E2E_APP_RTORRENT_RPC" "$@"
}

# e2e_app_rtorrent_source <src>: one torrent added to the source daemon over its
# own XML-RPC, from a .torrent this script makes over a file under the source's
# downloads. load.start with d.directory.set is the call the Arrs send
# (RTorrentProxy.cs:166-186 at 5.0.0.3041); d.save_full_session is what writes the
# merged <hash>.torrent a restart loads (src/session/download_storer.cc:85-95 at
# v0.16.29), so the session the migration carries holds the source's directory.
# e2e_app_rtorrent_before_start: the source's own rc -- its session and download
# directories, its peer range, the one line the chart does not own naming a path the
# migration has to rewrite, and one line naming PHP the way the image's own binary does
# (/usr/bin/php84) rather than the symlink the plugin scripts use. box's own keys come
# from the chart's rc.
e2e_app_rtorrent_before_start() {
  mkdir -p "${CELL_SRC}/var/data/rtorrent/scripts"
  printf '<?php exit(0);\n' >"${CELL_SRC}/var/data/rtorrent/scripts/event.php"
  cat >"${CELL_SRC}/var/data/rtorrent/rtorrent.rc" <<EOF
# The source install's rc, at the paths it keeps: /config and /downloads.
system.daemon.set = true
network.scgi.open_local = /run/rtorrent/rpc.sock
execute.nothrow = chmod,0660,/run/rtorrent/rpc.sock
execute.nothrow = mkdir,-p,/config/.sessions
execute.nothrow = mkdir,-p,/downloads/watch
execute.nothrow = /usr/bin/php84,/config/scripts/event.php
session.path.set = /config/.sessions
directory.default.set = /downloads
network.listen.port.range.set = ${MIGRATE_APPS_RTORRENT_RANGE}
network.listen.port.random.set = no
log.open_file = "rtorrent", /proc/self/fd/1
log.add_output = "errors", "rtorrent"
EOF
}

e2e_app_rtorrent_source() { # e2e_app_rtorrent_source <src>
  local src=${1:-${CELL_SRC:-}} hash
  local file="$src/var/data/Downloads/rtorrent.mkv" torrent="$src/var/data/rtorrent/rtorrent.torrent"
  printf 's5n e2e: a downloaded file rTorrent checks the torrent against\n' >"$file"
  python3 hack/make-torrent.py --file "$file" --name rtorrent.mkv \
    --announce http://tracker.example.test/announce --out "$torrent" \
    --meta "$WORK/source/rtorrent-torrent.json" >/dev/null ||
    { echo "could not make the source rTorrent's torrent"; return 1; }
  hash=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["infohash"])' \
    "$WORK/source/rtorrent-torrent.json") ||
    { echo "could not read the source rTorrent's torrent hash"; return 1; }
  e2e_app_rtorrent_rpc "$MIGRATE_LEGACY_NS" deployment/rtorrent seed \
    "$hash" /config/rtorrent.torrent /downloads ||
    {
      echo "  the source rTorrent's view of /downloads:"
      $K -n "$MIGRATE_LEGACY_NS" exec deployment/rtorrent -- sh -c \
        'id; ls -lan /downloads; wc -c /downloads/rtorrent.mkv' 2>&1 | sed 's/^/    /' || true
      echo "  the source rTorrent's log:"
      $K -n "$MIGRATE_LEGACY_NS" logs deployment/rtorrent --tail=60 2>&1 | sed 's/^/    /' || true
      return 1
    }
  # A full save runs on the session thread: the file appearing under the source's
  # session directory is the flush, not the daemon's exit.
  for _ in $(seq 1 60); do
    [ -s "$src/var/data/rtorrent/.sessions/${hash^^}.torrent" ] && break
    sleep 1
  done
  [ -s "$src/var/data/rtorrent/.sessions/${hash^^}.torrent" ] ||
    { echo "the source rTorrent wrote no .sessions/${hash^^}.torrent, so the migration has no stored directory to rewrite"; return 1; }
  # shellcheck disable=SC2012 # the session's file names, for a person
  echo "  rtorrent: one torrent, its session under the source's own .sessions: $(ls "$src/var/data/rtorrent/.sessions" | tr '\n' ' ')"
}

# e2e_app_rtorrent_check: the torrent the source added is still there, its
# directory is the box's, a full hash check passes against the files at that path, the
# daemon answers on the peer port the source announced, the rc keeps box's lines, and the
# session tree is the chart's alone.
e2e_app_rtorrent_check() {
  local hash port range kept
  hash=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["infohash"])' \
    "$WORK/source/rtorrent-torrent.json") || { echo "could not read the seeded torrent's hash"; return 1; }
  port=$(python3 - "$WORK/grant.yaml" <<'PY'
import sys, yaml
grant = yaml.safe_load(open(sys.argv[1])) or {}
print(((grant.get("apps") or {}).get("rtorrent") or {}).get("torrent", {}).get("port", ""))
PY
  ) || true
  case "$port" in
    ''|*[!0-9]*) echo "the grant records no rtorrent torrent port"; return 1 ;;
  esac
  # The source's number, kept rather than picked: the grant, the install's own row
  # and the daemon all have to say so.
  if [ "$port" != "$MIGRATE_APPS_RTORRENT_PORT" ]; then
    echo "the grant's rtorrent torrent port ${port} is not the ${MIGRATE_APPS_RTORRENT_PORT} the source announced"
    return 1
  fi
  # The install says it kept the source's number. A cell runs cutover, not the migrate
  # scenario's apply transcript, so there the Service's node port is the same answer.
  if [ -s "$WORK/apply-migrate.txt" ]; then
    grep -qE "^· rtorrent torrent port +kept +${MIGRATE_APPS_RTORRENT_PORT} from the source$" "$WORK/apply-migrate.txt" ||
      { echo "the install did not keep the source's rtorrent torrent port ${MIGRATE_APPS_RTORRENT_PORT}:";
        grep -i 'rtorrent torrent port' "$WORK/apply-migrate.txt" || true; return 1; }
  else
    kept=$($K -n "$NS" get svc rtorrent-peers -o jsonpath='{.spec.ports[?(@.name=="bt-tcp")].nodePort}' 2>/dev/null) || true
    [ "$kept" = "$MIGRATE_APPS_RTORRENT_PORT" ] ||
      { echo "the install did not keep the source's rtorrent torrent port ${MIGRATE_APPS_RTORRENT_PORT}: its Service is on ${kept:-none}"; return 1; }
  fi
  range="${port}-${port}"
  e2e_app_rtorrent_rpc "$NS" pod/rtorrent-0 check "$hash" /data/downloads "$range" "$port" ||
    {
      echo "  the migration's rows for rtorrent:"
      grep -E "^  rtorrent " "$WORK/apply-report-rows.txt" 2>/dev/null | sed 's/^/    /' || true
      echo "  the snapshot's rtorrent entries:"
      # shellcheck disable=SC2154 # snapshot is the flow's
      tar -tzf "$snapshot" 2>/dev/null | grep -E '^config/rtorrent/' | sed 's/^/    /' || true
      echo "  the migrated rtorrent config on the host:"
      # shellcheck disable=SC2012 # a failure's listing, for a person
      ls -lanR "$CONFIG_PATH/rtorrent" 2>&1 | sed 's/^/    /' | head -60 || true
      echo "  the box's view of the torrent and its sessions:"
      $K -n "$NS" exec rtorrent-0 -c rtorrent -- sh -c \
        'id; ls -lan /data/downloads; ls -lan /config/sessions; ls -lan /config/.sessions' 2>&1 | sed 's/^/    /' || true
      echo "  the migrated rTorrent's log:"
      $K -n "$NS" logs rtorrent-0 -c rtorrent --tail=60 2>&1 | sed 's/^/    /' || true
      return 1
    }
  # The rc the migration left: box's own lines are gone, the source's paths are gone,
  # a line the person kept names the box's tree, and the PHP a source ran is the image's
  # own, which links /usr/local/bin/php for the plugin scripts.
  [ -f "$CONFIG_PATH/rtorrent/rtorrent.rc" ] ||
    { echo "${CONFIG_PATH}/rtorrent/rtorrent.rc is not there"; return 1; }
  grep -qF 'execute.nothrow = mkdir,-p,/data/downloads/watch' "$CONFIG_PATH/rtorrent/rtorrent.rc" ||
    { echo "the migrated rtorrent.rc does not rewrite the person's /downloads/watch line:";
      sed 's/^/    /' "$CONFIG_PATH/rtorrent/rtorrent.rc"; return 1; }
  # A source whose rc names PHP at its own image's path runs the image's php afterwards;
  # one that names none has no line to rewrite.
  if grep -qE '^execute(\.[a-z]+)? *=.*php' "${src:-}/var/data/rtorrent/rtorrent.rc" 2>/dev/null; then
    grep -qF 'execute.nothrow = /usr/local/bin/php,/config/scripts/event.php' "$CONFIG_PATH/rtorrent/rtorrent.rc" ||
      { echo "the migrated rtorrent.rc does not run the image's php for the source's PHP line:";
        grep -F 'execute' "$CONFIG_PATH/rtorrent/rtorrent.rc" | sed 's/^/    /'; return 1; }
  fi
  if grep -qF "$MIGRATE_APPS_RTORRENT_PORT" "$CONFIG_PATH/rtorrent/rtorrent.rc" ||
    grep -qF '/config/.sessions' "$CONFIG_PATH/rtorrent/rtorrent.rc"; then
    echo "the migrated rtorrent.rc still names the source's peer port or session directory:"
    sed 's/^/    /' "$CONFIG_PATH/rtorrent/rtorrent.rc"
    return 1
  fi
  [ -s "$CONFIG_PATH/rtorrent/sessions/${hash^^}.torrent" ] ||
    { echo "${CONFIG_PATH}/rtorrent/sessions/${hash^^}.torrent is not there: the session was not moved to the chart's directory"; return 1; }
  [ ! -e "$CONFIG_PATH/rtorrent/.sessions" ] ||
    { echo "${CONFIG_PATH}/rtorrent/.sessions is still there: the source's session tree is a copy the daemon never reads"; return 1; }
  echo "  rtorrent: the daemon listens on ${port}, and the rc keeps the person's line with the box's path"
}
