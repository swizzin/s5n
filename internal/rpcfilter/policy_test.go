package rpcfilter

import (
	"strings"
	"testing"
)

func str(s string) value    { return value{kind: kindString, text: s} }
func b64() value            { return value{kind: kindBase64, text: "d4:infod4:name1:xe"} }
func num(n int64) value     { return value{kind: kindInt, number: n} }
func arr(vs ...value) value { return value{kind: kindArray, items: vs} }
func obj(ms ...member) value {
	return value{kind: kindStruct, members: ms}
}
func mem(name string, v value) member { return member{name: name, value: v} }

// mc is one system.multicall entry, shaped as go-rtorrent's multicallEntry
// (rtorrent.go:646-657 at v1.13.0): methodName first, then the params array.
func mc(method string, params ...value) value {
	return obj(mem("methodName", str(method)), mem("params", arr(params...)))
}

const (
	testHash = "0123456789abcdef0123456789abcdef01234567"
	testURL  = "magnet:?xt=urn:btih:" + testHash
)

// TestEveryClientCallArrives is one request per call shape each client builds,
// with the source line it was read from: the allowlists are only as good as the
// claim that a client sends this shape, so each fixture names where it comes from.
func TestEveryClientCallArrives(t *testing.T) {
	for _, tc := range []struct {
		profile Profile
		name    string
		call    call
	}{
		// --- Sonarr/Radarr/Lidarr, Download/Clients/rTorrent/RTorrentProxy.cs
		// at 5.0.0.3041 (Prowlarr 3.1.0.5799's copy is identical).
		{Arrs, "version (RTorrentProxy.cs:37)", call{"system.client_version", nil}},
		{Arrs, "GetTorrents (RTorrentProxy.cs:44-59)", call{"d.multicall2", []value{
			str(""), str(""),
			str("d.name="), str("d.hash="), str("d.base_path="), str("d.custom1="),
			str("d.size_bytes="), str("d.left_bytes="), str("d.down.rate="), str("d.ratio="),
			str("d.is_open="), str("d.is_active="), str("d.complete="), str("d.timestamp.finished="),
		}}},
		{Arrs, "AddTorrentFromUrl, started (RTorrentProxy.cs:70-90)", call{"load.start", []value{
			str(""), str(testURL), str("d.custom1.set=tv"), str("d.priority.set=1"),
			str("d.directory.set=/data/downloads/tv"),
		}}},
		{Arrs, "AddTorrentFromUrl, stopped (RTorrentProxy.cs:79)", call{"load.normal", []value{
			str(""), str(testURL), str("d.custom1.set=tv"),
		}}},
		{Arrs, "AddTorrentFromFile, started (RTorrentProxy.cs:105)", call{"load.raw_start", []value{
			str(""), b64(), str("d.custom1.set=tv"),
		}}},
		{Arrs, "AddTorrentFromFile, stopped (RTorrentProxy.cs:101)", call{"load.raw", []value{
			str(""), b64(), str("d.custom1.set=tv"),
		}}},
		{Arrs, "SetTorrentLabel (RTorrentProxy.cs:116)", call{"d.custom1.set", []value{str(testHash), str("tv")}}},
		{Arrs, "PushTorrentUniqueView (RTorrentProxy.cs:126)", call{"d.views.push_back_unique", []value{str(testHash), str("sonarr_imported")}}},
		{Arrs, "RemoveTorrent (RTorrentProxy.cs:136)", call{"d.erase", []value{str(testHash)}}},
		{Arrs, "HasHashTorrent (RTorrentProxy.cs:148)", call{"d.name", []value{str(testHash)}}},

		// --- autobrr, internal/action/run_rtorrent.go at v1.92.0, over
		// go-rtorrent v1.13.0 (rtorrent.go:211-216 quotes every value).
		{Arrs, "the downloader test (internal/downloader/connection.go:160, go-rtorrent rtorrent.go:339-340)", call{"system.hostname", nil}},
		{Arrs, "Views, for a ratio group (run_rtorrent.go:78)", call{"view.list", nil}},
		{Arrs, "add a magnet (run_rtorrent.go:92-107)", call{"load.start", []value{
			str(""), str(testURL), str(`d.custom1.set="tv"`), str(`d.directory.set="/data/downloads/tv"`),
			str(`d.priority.set="3"`), str(`view.set_visible="rat_0"`),
		}}},
		{Arrs, "add a torrent file, stopped, no subfolder (run_rtorrent.go:51-65,113-121)", call{"load.raw", []value{
			str(""), b64(), str(`d.custom1.set="tv"`), str(`d.directory_base.set="/data/downloads/tv"`),
		}}},
		{Arrs, "add a magnet, stopped (run_rtorrent.go:94-100)", call{"load.normal", []value{
			str(""), str(testURL), str(`d.custom1.set="tv"`),
		}}},

		// --- pyrosimple 2.14.2, the toolbox image at 1.0.0 ships it.
		{Toolbox, "RtorrentEngine.open (torrent/rtorrent.py:732-741)", call{"system.multicall", []value{
			arr(
				mc("system.client_version"),
				mc("system.library_version"),
				mc("system.time_usec"),
				mc("session.name"),
				mc("session.path"),
				mc("system.cwd"),
			),
		}}},
		{Toolbox, "startup_time, which 0.16 no longer answers (torrent/rtorrent.py:760)", call{"startup_time", nil}},
		{Toolbox, "GetTorrents (torrent/rtorrent.py:838-839, engine.py:391)", call{"d.multicall2", []value{
			str(""), str("main"),
			str("d.base_path="), str("d.complete="), str("d.custom=memo_alias"),
			str("d.down.rate="), str("d.hash="), str("d.is_active="), str("d.is_multi_file="),
			str("d.is_open="), str("d.name="), str("d.size_bytes="), str("d.up.rate="),
			str("d.custom=tags"), str("t.multicall=,t.url=,t.is_enabled="),
		}}},
		{Toolbox, "--start (torrent/rtorrent.py:258-260)", call{"d.open", []value{str(testHash)}}},
		{Toolbox, "--start, second call (torrent/rtorrent.py:260)", call{"d.start", []value{str(testHash)}}},
		{Toolbox, "--stop (torrent/rtorrent.py:262-264)", call{"d.close", []value{str(testHash)}}},
		{Toolbox, "--prio (torrent/rtorrent.py:271-283)", call{"d.priority.set", []value{str(testHash), str("3")}}},
		{Toolbox, "--delete (torrent/rtorrent.py:535-541)", call{"d.delete_tied", []value{str(testHash)}}},
		{Toolbox, "--tag (torrent/rtorrent.py:285-310)", call{"d.custom.set", []value{str(testHash), str("tags"), str("x y")}}},
		{Toolbox, "--tag, read first (torrent/rtorrent.py:290)", call{"d.custom", []value{str(testHash), str("tags")}}},
		{Toolbox, "--custom 1=y (torrent/rtorrent.py:362-363)", call{"d.custom1.set", []value{str(testHash), str("y")}}},
		{Toolbox, "--throttle (torrent/rtorrent.py:319-321)", call{"throttle.up.max", []value{str(""), str("seed")}}},
		{Toolbox, "--throttle, the set (torrent/rtorrent.py:339)", call{"d.throttle_name.set", []value{str(testHash), str("seed")}}},
		{Toolbox, "--hash-check (torrent/rtorrent.py:375-377)", call{"d.check_hash", []value{str(testHash)}}},
		{Toolbox, "--move-and-set (torrent/rtorrent.py:573)", call{"d.directory.set", []value{str(testHash), str("/data/downloads/x")}}},
		{Toolbox, "--ignore (torrent/rtorrent.py:266-269)", call{"d.ignore_commands.set", []value{str(testHash), num(1)}}},
		{Toolbox, "--flush (torrent/rtorrent.py:619-621)", call{"d.save_resume", []value{str(testHash)}}},
		{Toolbox, "files (torrent/rtorrent.py:133-135)", call{"f.multicall", []value{
			str(testHash), str(""),
			str("f.path="), str("f.size_bytes="), str("f.last_touched="), str("f.priority="),
			str("f.is_created="), str("f.is_open="),
		}}},
		{Toolbox, "--move-to-host, the load (torrent/rtorrent.py:509)", call{"load.raw_verbose", []value{
			str(""), b64(), str(`d.directory_base.set="/data/downloads/tv"`),
		}}},

		// --- Flood v4.16.4 and v4.17.0, server/services/rTorrent/. rTorrent 0.16
		// advertises cat, so the cat="$t.multicall=..." columns are sent as written.
		{Flood, "system.listMethods (clientGatewayService.ts:106-115)", call{"system.listMethods", nil}},
		{Flood, "the torrent list (clientGatewayService.ts:168, torrentList.ts:6-184)", call{"d.multicall2", []value{
			str(""), str("main"),
			str("d.hash="), str("d.name="), str("d.message="), str("d.state="), str("d.custom2="),
			str("d.is_active="), str("d.complete="), str("d.is_private="), str("d.connection_seed="),
			str("d.down.sequential="), str("d.is_open="), str("d.hashing="), str("d.priority="),
			str("d.up.rate="), str("d.up.total="), str("d.down.rate="), str("d.down.total="),
			str("d.ratio="), str("d.bytes_done="), str("d.size_bytes="), str("d.directory="),
			str("d.custom=addtime"), str("d.custom=flood.selected_size"),
			str("d.creation_date="), str("d.timestamp.finished="), str("d.timestamp.last_active="),
			str("d.custom1="),
			str(`cat="$t.multicall=d.hash=,t.is_enabled=,t.url=,cat={|||}"`),
			str("d.peers_complete="),
			str(`cat="$t.multicall=d.hash=,t.scrape_complete=,cat={|||}"`),
			str("d.peers_accounted="),
			str(`cat="$t.multicall=d.hash=,t.scrape_incomplete=,cat={|||}"`),
		}}},
		{Flood, "the torrent list at v4.17.0, tracker message lengths last (torrentList.ts:193-198)", call{"d.multicall2", []value{
			str(""), str("main"),
			str("d.hash="), str("d.name="), str("d.message="), str("d.state="), str("d.custom2="),
			str("d.is_active="), str("d.complete="), str("d.is_private="), str("d.connection_seed="),
			str("d.down.sequential="), str("d.is_open="), str("d.hashing="), str("d.priority="),
			str("d.up.rate="), str("d.up.total="), str("d.down.rate="), str("d.down.total="),
			str("d.ratio="), str("d.bytes_done="), str("d.size_bytes="), str("d.directory="),
			str("d.custom=addtime"), str("d.custom=flood.selected_size"),
			str("d.creation_date="), str("d.timestamp.finished="), str("d.timestamp.last_active="),
			str("d.custom1="),
			str(`cat="$t.multicall=d.hash=,t.is_enabled=,t.url=,cat={|||}"`),
			str("d.peers_complete="),
			str(`cat="$t.multicall=d.hash=,t.scrape_complete=,cat={|||}"`),
			str("d.peers_accounted="),
			str(`cat="$t.multicall=d.hash=,t.scrape_incomplete=,cat={|||}"`),
			str(`cat="$t.multicall=d.hash=,t.is_enabled=,t.type=,string.length=(t.error_message),cat={|},string.length=(t.warning_message),cat={|||}"`),
		}}},
		{Flood, "files (clientGatewayService.ts:365, torrentContent.ts:5-21)", call{"f.multicall", []value{
			str(testHash), str(""), str("f.path="), str("f.priority="), str("f.size_bytes="),
			str("f.size_chunks="), str("f.completed_chunks="),
		}}},
		{Flood, "peers (clientGatewayService.ts:426, torrentPeer.ts:5-32)", call{"p.multicall", []value{
			str(testHash), str(""), str("p.address="), str("p.client_version="), str("p.completed_percent="),
			str("p.down_rate="), str("p.up_rate="), str("p.is_encrypted="), str("p.is_incoming="),
		}}},
		{Flood, "trackers (clientGatewayService.ts:447, torrentTracker.ts:5-13)", call{"t.multicall", []value{
			str(testHash), str(""), str("t.url="), str("t.type="), str("t.is_enabled="),
		}}},
		{Flood, "add a torrent file (clientGatewayService.ts:265)", call{"load.raw", []value{
			str(""), b64(), str(`d.tied_to_file.set=""`), str("d.custom.set=addtime,1700000000"),
			str(`d.directory.set="/data/downloads/tv"`), str(`d.custom1.set="tv"`),
			str("d.down.sequential.set=1"), str("d.connection_seed.set=initial_seed"),
			str(`d.custom2.set="VRS24mrkerhello"`),
		}}},
		{Flood, "add a torrent file, started (clientGatewayService.ts:265)", call{"load.raw_start", []value{
			str(""), b64(), str(`d.directory_base.set="/data/downloads/tv"`),
		}}},
		{Flood, "add a URL (clientGatewayService.ts:309-315)", call{"system.multicall", []value{
			arr(mc("load.start", str(""), str(testURL), str(`d.directory.set="/data/downloads/tv"`))),
		}}},
		{Flood, "add a URL, the _throw pair rTorrent 0.16 advertises (clientGatewayService.ts:309)", call{"system.multicall", []value{
			arr(mc("load.start_throw", str(""), str(testURL), str(`d.custom1.set="tv"`))),
		}}},
		{Flood, "start (clientGatewayService.ts:802-815)", call{"system.multicall", []value{
			arr(mc("d.open", str(testHash)), mc("d.start", str(testHash))),
		}}},
		{Flood, "stop (clientGatewayService.ts:825-838)", call{"system.multicall", []value{
			arr(mc("d.stop", str(testHash)), mc("d.close", str(testHash))),
		}}},
		{Flood, "recheck (clientGatewayService.ts:348-356)", call{"system.multicall", []value{
			arr(mc("d.check_hash", str(testHash))),
		}}},
		{Flood, "erase (clientGatewayService.ts:626-628)", call{"system.multicall", []value{
			arr(mc("d.erase", str(testHash))),
		}}},
		{Flood, "priority (clientGatewayService.ts:670-675)", call{"system.multicall", []value{
			arr(mc("d.priority.set", str(testHash), str("1")), mc("d.update_priorities", str(testHash))),
		}}},
		{Flood, "sequential (clientGatewayService.ts:693-698)", call{"system.multicall", []value{
			arr(mc("d.down.sequential.set", str(testHash), str("1"))),
		}}},
		{Flood, "tags (clientGatewayService.ts:713)", call{"system.multicall", []value{
			arr(mc("d.custom1.set", str(testHash), str("tv"))),
		}}},
		{Flood, "trackers (clientGatewayService.ts:732-746)", call{"system.multicall", []value{
			arr(
				mc("t.multicall", str(testHash), str(""), str("t.disable=")),
				mc("d.tracker.insert", str(testHash), str("0"), str("https://tracker.example.com/announce")),
				mc("d.save_full_session", str(testHash)),
			),
		}}},
		{Flood, "a file's priority (clientGatewayService.ts:778-786)", call{"system.multicall", []value{
			arr(mc("f.priority.set", str(testHash+":f0"), str("1")), mc("d.update_priorities", str(testHash))),
		}}},
		{Flood, "the selected-size cache (clientGatewayService.ts:415)", call{"d.custom.set", []value{
			str(testHash), str("flood.selected_size"), str(`{"last_update_at":1,"selected_size":2}`),
		}}},
		{Flood, "moving (clientGatewayService.ts:473-476,544)", call{"system.multicall", []value{
			arr(mc("d.is_multi_file", str(testHash)), mc("d.directory.set", str(testHash), str("/data/downloads/x"))),
		}}},
		{Flood, "a tracker change's session file (clientGatewayService.ts:937)", call{"session.path", []value{str("")}}},
		{Flood, "the client settings (clientGatewayService.ts:956, clientSetting.ts:5-116)", call{"system.multicall", []value{
			arr(
				mc("dht.statistics", str("")),
				mc("dht.port", str("")),
				mc("directory.default", str("")),
				mc("network.http.max_open", str("")),
				mc("network.listen.port.range", str("")),
				mc("pieces.hash.on_completion", str("")),
				mc("pieces.memory.max", str("")),
				mc("protocol.pex", str("")),
				mc("throttle.global_down.max_rate", str("")),
				mc("throttle.max_peers.normal", str("")),
				mc("trackers.numwant", str("")),
			),
		}}},
		{Flood, "the transfer summary (transferSummary.ts:5-17)", call{"system.multicall", []value{
			arr(
				mc("throttle.global_up.rate", str("")),
				mc("throttle.global_up.total", str("")),
				mc("throttle.global_down.rate", str("")),
				mc("throttle.global_down.total", str("")),
			),
		}}},
		{Flood, "saving client settings (clientGatewayService.ts:977-1015)", call{"system.multicall", []value{
			arr(
				mc("dht.mode.set", str(""), str("auto")),
				mc("network.http.max_open.set", str(""), str("32")),
				mc("pieces.memory.max.set", str(""), str("536870912")),
				mc("throttle.global_down.max_rate.set", str(""), str("0")),
				mc("directory.default.set", str(""), str("/data/downloads")),
			),
		}}},
	} {
		t.Run(string(tc.profile)+"/"+tc.name, func(t *testing.T) {
			if err := profileFor(tc.profile).permit(&tc.call); err != nil {
				t.Fatalf("%s refused: %v", tc.call.method, err)
			}
		})
	}
}

// TestWhatAPeerWouldTryIsRefused is the other half: each request here is what
// the filter exists to stop, or one a client does not send.
func TestWhatAPeerWouldTryIsRefused(t *testing.T) {
	for _, tc := range []struct {
		profile Profile
		name    string
		call    call
		want    string
	}{
		{Arrs, "execute", call{"execute.throw", []value{str(""), str("sh"), str("-c"), str("id")}}, "execute.throw"},
		{Flood, "execute", call{"execute.throw", []value{str(""), str("sh"), str("-c"), str("id")}}, "execute.throw"},
		{Flood, "method.insert", call{"method.insert", []value{str(""), str("x"), str("simple"), str("execute=x")}}, "method.insert"},
		{Flood, "schedule2", call{"schedule2", []value{str(""), str("0"), str("0"), str("execute.sh")}}, "schedule2"},
		{Flood, "import", call{"import", []value{str(""), str("/config/evil.rc")}}, "import"},
		// Flood's tracker and scrape columns are one exact cat expression each; a
		// caller writing its own, with another command inside, is refused.
		{Flood, "a cat column of its own", call{"d.multicall2", []value{
			str(""), str("main"), str(`cat="$t.multicall=d.hash=,execute.throw=id,cat={|||}"`),
		}}, "cat"},
		{Arrs, "a cat column on the Arr listener", call{"d.multicall2", []value{
			str(""), str("main"), str(`cat="$t.multicall=d.hash=,t.url=,cat={|||}"`),
		}}, "cat"},
		{Arrs, "execute.capture", call{"execute.capture", []value{str(""), str("cat"), str("/etc/passwd")}}, "execute.capture"},
		{Arrs, "method.insert", call{"method.insert", []value{str(""), str("x"), str("simple"), str("execute=x")}}, "method.insert"},
		{Arrs, "schedule", call{"schedule", []value{str(""), str("x"), str("0"), str("0"), str("execute=x")}}, "schedule"},
		{Arrs, "import", call{"import", []value{str(""), str("/tmp/x.rc")}}, "import"},
		{Arrs, "shutdown", call{"system.shutdown.quick", nil}, "system.shutdown.quick"},
		{Arrs, "a state change", call{"d.start", []value{str(testHash)}}, "d.start"},
		{Arrs, "system.multicall", call{"system.multicall", []value{arr(mc("d.name", str(testHash)))}}, "system.multicall"},
		{Arrs, "a column that runs a command", call{"d.multicall2", []value{
			str(""), str(""), str("execute.capture=cat,/etc/passwd"),
		}}, "execute.capture"},
		{Arrs, "a column that expands into one", call{"d.multicall2", []value{
			str(""), str(""), str("cat=$d.name="),
		}}, "cat=$d.name="},
		{Arrs, "a setter as a column", call{"d.multicall2", []value{
			str(""), str(""), str("d.custom1.set=tv"),
		}}, "d.custom1.set"},
		{Arrs, "a column with an argument it does not take", call{"d.multicall2", []value{
			str(""), str(""), str("d.name=extra"),
		}}, "d.name=extra"},
		{Arrs, "a load argument that runs a command", call{"load.start", []value{
			str(""), str(testURL), str("execute.capture=cat,/etc/passwd"),
		}}, "execute.capture"},
		{Arrs, "a load argument with a second command", call{"load.start", []value{
			str(""), str(testURL), str("d.custom1.set=tv;execute=cat"),
		}}, "one command"},
		{Arrs, "a load argument with an expansion", call{"load.start", []value{
			str(""), str(testURL), str("d.custom1.set=$d.name"),
		}}, "one command"},
		{Arrs, "a load argument with a split value", call{"load.start", []value{
			str(""), str(testURL), str("d.custom1.set=tv,d.name="),
		}}, "d.custom1.set"},
		{Arrs, "a load argument setting a field it may not", call{"load.start", []value{
			str(""), str(testURL), str("d.views.remove=tv"),
		}}, "d.views.remove"},
		{Arrs, "a label carrying an expansion", call{"d.custom1.set", []value{str(testHash), str("$execute=cat")}}, "a value"},
		{Arrs, "an unknown method", call{"d.get_priority", []value{str(testHash)}}, "d.get_priority"},
		{Toolbox, "a multicall inside a multicall", call{"system.multicall", []value{arr(
			mc("system.multicall", arr(mc("d.name", str(testHash)))),
		)}}, "system.multicall"},
		{Toolbox, "one denied call in a multicall", call{"system.multicall", []value{arr(
			mc("d.name", str(testHash)),
			mc("execute.throw", str(""), str("sh"), str("-c"), str("id")),
		)}}, "execute.throw"},
		{Toolbox, "a multicall entry with no methodName", call{"system.multicall", []value{arr(
			obj(mem("params", arr(str("")))),
		)}}, "methodName"},
		{Toolbox, "a multicall whose params are not an array", call{"system.multicall", []value{arr(
			obj(mem("methodName", str("d.name")), mem("params", str(""))),
		)}}, "params"},
		{Toolbox, "execute, still", call{"execute.throw", []value{str(""), str("sh")}}, "execute.throw"},
		{Toolbox, "method.insert, still", call{"method.insert", []value{str("")}}, "method.insert"},
		{Toolbox, "a fast-query prefilter", call{"d.multicall.filtered", []value{
			str(""), str("main"), str(`"not=$d.complete="`), str("d.name="),
		}}, "prefilter"},
		{Toolbox, "a field that is not a plain getter", call{"d.multicall2", []value{
			str(""), str("main"), str("d.custom=tags,execute=cat"),
		}}, "d.custom=tags,execute=cat"},
		{Toolbox, "a getter the list does not carry", call{"d.multicall2", []value{
			str(""), str("main"), str("d.get_priority="),
		}}, "d.get_priority"},
		{Toolbox, "a structured argument where a value goes", call{"d.custom1.set", []value{str(testHash), arr()}}, "structured"},
		{Toolbox, "the ncurses current view", call{"ui.current_view.set", []value{
			str(""), str("rtcontrol"),
		}}, "ui.current_view.set"},
		{Toolbox, "a view built by hand", call{"view.filter", []value{
			str(""), str("main"), str("false="),
		}}, "view.filter"},
	} {
		t.Run(string(tc.profile)+"/"+tc.name, func(t *testing.T) {
			err := profileFor(tc.profile).permit(&tc.call)
			if err == nil {
				t.Fatalf("%s was allowed", tc.call.method)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to name %q", err, tc.want)
			}
		})
	}
}

// TestTheTwoProfilesDiffer is what makes the split worth having: the toolbox may
// change a torrent's state and the Arrs may not, and neither may run a shell.
func TestTheTwoProfilesDiffer(t *testing.T) {
	for _, tc := range []struct {
		name string
		call call
		arrs bool
		tb   bool
	}{
		{"start", call{"d.start", []value{str(testHash)}}, false, true},
		{"erase", call{"d.erase", []value{str(testHash)}}, true, true},
		{"a multicall", call{"system.multicall", []value{arr(mc("d.name", str(testHash)))}}, false, true},
		{"execute", call{"execute.throw", []value{str(""), str("sh")}}, false, false},
		{"method.insert", call{"method.insert", []value{str("")}}, false, false},
		{"a field list", call{"d.multicall2", []value{str(""), str("main"), str("d.name=")}}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, p := range []struct {
				profile *profile
				want    bool
			}{{profileFor(Arrs), tc.arrs}, {profileFor(Toolbox), tc.tb}} {
				err := p.profile.permit(&tc.call)
				if got := err == nil; got != p.want {
					t.Errorf("%s: allowed = %v, want %v (%v)", p.profile.name, got, p.want, err)
				}
			}
		})
	}
}

// TestAMulticallColumnHoldsOneLevel is the nesting rule: a tracker multicall is
// a column pyrosimple sends, a multicall inside that one is not.
func TestAMulticallColumnHoldsOneLevel(t *testing.T) {
	if err := profileFor(Toolbox).permit(&call{"d.multicall2", []value{
		str(""), str("main"), str("t.multicall=,t.url="),
	}}); err != nil {
		t.Fatalf("a tracker column was refused: %v", err)
	}
	err := profileFor(Toolbox).permit(&call{"d.multicall2", []value{
		str(""), str("main"), str("t.multicall=,f.multicall=,f.path="),
	}})
	if err == nil {
		t.Fatal("a multicall inside a multicall column was allowed")
	}
	if !strings.Contains(err.Error(), "f.multicall") {
		t.Errorf("error = %q, want it to name the nested multicall", err)
	}
}

// TestAFieldListIsBounded keeps one request from becoming a workload: rTorrent
// answers every column for every torrent, and the filter forwards one body.
func TestAFieldListIsBounded(t *testing.T) {
	fields := make([]value, 0, maxFields+1)
	fields = append(fields, str(""), str(""))
	for i := 0; i <= maxFields; i++ {
		fields = append(fields, str("d.name="))
	}
	if err := profileFor(Arrs).permit(&call{"d.multicall2", fields}); err == nil {
		t.Fatalf("a field list of %d was allowed", maxFields+1)
	}
}

// FuzzPolicy feeds arbitrary names and arguments to the policy: it must answer
// allow or refuse for any request, and nothing it allows may be a method that
// runs a command.
func FuzzPolicy(f *testing.F) {
	f.Add("d.name", "d.name=")
	f.Add("execute.throw", "sh")
	f.Add("load.start", "d.custom1.set=tv")
	f.Add("system.multicall", "")
	f.Fuzz(func(t *testing.T, method, arg string) {
		for _, p := range []*profile{profileFor(Arrs), profileFor(Toolbox), profileFor(Flood)} {
			c := call{method, []value{str(""), str(arg)}}
			if err := p.permit(&c); err != nil {
				continue
			}
			for _, bad := range []string{"execute", "method.", "schedule", "import"} {
				if strings.HasPrefix(method, bad) {
					t.Fatalf("%s allowed %q", p.name, method)
				}
			}
		}
	})
}

// TestAMulticallEntryIsReadAsRTorrentReadsIt keeps the filter and rTorrent on one
// reading of a system.multicall entry. rTorrent never looks a member up by name:
// it requires the first member to be methodName and takes the next member,
// whatever it is called, as the parameters (rpc/xmlrpc_tinyxml2.cc:337-354 at
// v0.16.29). An entry that hides a column behind another member name, or puts
// anything else around the two, is refused before the policy reads it.
func TestAMulticallEntryIsReadAsRTorrentReadsIt(t *testing.T) {
	entry := func(members ...string) string {
		return `<?xml version="1.0"?><methodCall><methodName>system.multicall</methodName><params><param><value><array><data><value><struct>` +
			strings.Join(members, "") + `</struct></value></data></array></value></param></params></methodCall>`
	}
	member := func(name, value string) string {
		return `<member><name>` + name + `</name><value>` + value + `</value></member>`
	}
	list := func(items ...string) string {
		var b strings.Builder
		for _, it := range items {
			b.WriteString(`<value><string>` + it + `</string></value>`)
		}
		return `<array><data>` + b.String() + `</data></array>`
	}
	method := member("methodName", `<string>d.multicall2</string>`)
	benign := member("params", list("", "main", "d.name="))
	for _, tc := range []struct{ name, body string }{
		{"a column behind another member name", entry(method, member("x", list("", "main", "execute.capture=sh,-c,id")), benign)},
		{"the parameters before the method", entry(benign, method)},
		{"a third member", entry(method, benign, member("params", list("", "main", "d.name=")))},
		{"a second member not called params", entry(method, member("x", list("", "main", "d.name=")))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := parseRequest(strings.NewReader(tc.body))
			if err != nil {
				return
			}
			if err := profileFor(Toolbox).permit(c); err == nil {
				t.Fatalf("%s was allowed", tc.name)
			}
		})
	}
	c, err := parseRequest(strings.NewReader(entry(method, benign)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := profileFor(Toolbox).permit(c); err != nil {
		t.Fatalf("the plain shape was refused: %v", err)
	}
}
