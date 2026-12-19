# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- rTorrent read-back for the client adds --------------------------------
# The default-directory adds are made by Flood and autobrr through their own
# APIs, then read back from the running daemon over its SCGI socket. The files
# the torrent hashes are staged in the same pod under /data/downloads so the
# client's uid owns them and the data contract is the one a box mounts.

# shellcheck disable=SC2034 # read by rtorrent_e2e_assert_state
E2E_RTORRENT_STATE_PHP=$(cat <<'PHP'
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

function state_ok($state, $name, $directory, $label) {
    return is_array($state)
        && is_string($state["directory"] ?? null) && rtrim($state["directory"], "/") === rtrim($directory, "/")
        && ($state["name"] ?? null) === $name
        && ($state["is_multi_file"] ?? null) === "1"
        && ($state["custom1"] ?? null) === $label
        && ($state["is_open"] ?? null) === "1"
        && ($state["complete"] ?? null) === "1"
        && ($state["hashing"] ?? null) === "0"
        && ($state["bytes_done"] ?? null) === ($state["size_bytes"] ?? null)
        && ($state["left_bytes"] ?? null) === "0";
}

$hash = strtoupper($argv[1]);
$name = $argv[2];
$directory = $argv[3];
$label = $argv[4];

$state = array();
$seen = false;
for ($i = 0; $i < 60; $i++) {
    $got = rpc_call("d.hash", array($hash));
    if (is_string($got) && strtoupper($got) === $hash) {
        $seen = true;
        $state = array(
            "directory" => rpc_call("d.directory", array($hash)),
            "name" => rpc_call("d.name", array($hash)),
            "is_multi_file" => rpc_call("d.is_multi_file", array($hash)),
            "custom1" => rpc_call("d.custom1", array($hash)),
            "is_open" => rpc_call("d.is_open", array($hash)),
            "complete" => rpc_call("d.complete", array($hash)),
            "hashing" => rpc_call("d.hashing", array($hash)),
            "bytes_done" => rpc_call("d.bytes_done", array($hash)),
            "size_bytes" => rpc_call("d.size_bytes", array($hash)),
            "left_bytes" => rpc_call("d.left_bytes", array($hash)),
            "message" => rpc_call("d.message", array($hash)),
        );
        if (state_ok($state, $name, $directory, $label)) {
            exit(0);
        }
    }
    sleep(1);
}
if (!$seen) {
    fwrite(STDERR, "rTorrent holds no torrent " . $hash . "\n");
    exit(1);
}
fwrite(STDERR, "rTorrent torrent " . $hash . " state: " . json_encode($state) . "\n");
exit(1);
PHP
)

# rtorrent_e2e_stage_multifile <namespace> <pod> <name> <torrent out> <meta out>:
# builds a tiny multi-file torrent on the host, writes its files into the
# rTorrent pod under /data/downloads/<name>, and writes the torrent and meta
# (name, infohash) where the client's check can read them.
rtorrent_e2e_stage_multifile() { # rtorrent_e2e_stage_multifile <namespace> <pod> <name> <torrent out> <meta out>
  local ns=$1 pod=$2 name=$3 torrent=$4 meta=$5 spec="$5.stage.json"
  python3 - "$name" "$torrent" "$meta" "$spec" <<'PY' || return 1
import base64, hashlib, json, sys

name, torrent_out, meta_out, spec_out = sys.argv[1:5]
files = {
    "video.mkv": (b"s5n e2e: a multi-file torrent video payload, for rTorrent\n" * 4),
    "extras/notes.txt": b"s5n e2e: a second file in the torrent directory\n",
}
ordered = sorted(files.items())
data = b"".join(value for _, value in ordered)
piece_length = 16384
pieces = b"".join(hashlib.sha1(data[i:i + piece_length]).digest()
                  for i in range(0, len(data), piece_length))

def bencode(value):
    if isinstance(value, int):
        return b"i%de" % value
    if isinstance(value, bytes):
        return b"%d:%s" % (len(value), value)
    if isinstance(value, str):
        return bencode(value.encode())
    if isinstance(value, list):
        return b"l" + b"".join(bencode(v) for v in value) + b"e"
    if isinstance(value, dict):
        out = b"d"
        for key in sorted(value):
            out += bencode(key) + bencode(value[key])
        return out + b"e"
    raise TypeError(f"cannot bencode {type(value)!r}")

info = {
    "files": [{"length": len(value), "path": path.split("/")} for path, value in ordered],
    "name": name,
    "piece length": piece_length,
    "pieces": pieces,
}
torrent = bencode({"announce": "http://tracker.example.test/announce", "info": info})
open(torrent_out, "wb").write(torrent)
json.dump({"name": name, "infohash": hashlib.sha1(bencode(info)).hexdigest()},
          open(meta_out, "w", encoding="utf-8"))
json.dump({"name": name, "files": {path: base64.b64encode(value).decode() for path, value in ordered}},
          open(spec_out, "w", encoding="utf-8"))
PY
  # shellcheck disable=SC2016 # the PHP script is passed literally
  $K -n "$ns" exec -i "$pod" -c rtorrent -- php -r '
$spec = json_decode(stream_get_contents(STDIN), true);
if (!is_array($spec) || empty($spec["name"])) {
    fwrite(STDERR, "the rTorrent stage spec is not readable\n");
    exit(1);
}
$dir = "/data/downloads/" . $spec["name"];
if (!is_dir($dir) && !mkdir($dir, 0777, true)) {
    fwrite(STDERR, "could not make " . $dir . "\n");
    exit(1);
}
foreach (($spec["files"] ?? array()) as $rel => $b64) {
    $path = $dir . "/" . $rel;
    $parent = dirname($path);
    if (!is_dir($parent) && !mkdir($parent, 0777, true)) {
        fwrite(STDERR, "could not make " . $parent . "\n");
        exit(1);
    }
    if (file_put_contents($path, base64_decode($b64)) === false) {
        fwrite(STDERR, "could not write " . $path . "\n");
        exit(1);
    }
}
' <"$spec" || return 1
}

# rtorrent_e2e_assert_state <namespace> <hash> <name> <directory> <label> <tag>:
# waits for the torrent to be present, open and complete at the directory and
# label the client asked for.
rtorrent_e2e_assert_state() { # rtorrent_e2e_assert_state <namespace> <hash> <name> <directory> <label> <tag>
  local ns=$1 hash=$2 name=$3 directory=$4 label=$5 tag=$6
  $K -n "$ns" exec rtorrent-0 -c rtorrent -- php -r "$E2E_RTORRENT_STATE_PHP" \
    "$hash" "$name" "$directory" "$label" || return 1
  echo "  ${tag}: the daemon holds ${name} at ${directory}, open and complete, multi-file with label ${label}"
}
