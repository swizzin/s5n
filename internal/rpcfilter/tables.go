package rpcfilter

// The two setters more than one profile sends; one spelling here, so a typo has one
// place to be.
const (
	methodCustomSet  = "d.custom.set"
	methodCustom2Set = "d.custom2.set"
)

// getter is one command a multicall column may name: args is how many literal
// arguments the command takes (rTorrent spells a no-argument call `d.name=`,
// which parses to one empty argument), and multicall marks the names whose own
// arguments are columns.
type getter struct {
	args      int
	multicall bool
}

// arrsFields is what the Arrs and autobrr read a torrent list with.
var arrsFields = map[string]getter{
	// Sonarr, Radarr and Lidarr, Download/Clients/rTorrent/RTorrentProxy.cs:44-59
	// at 5.0.0.3041; Prowlarr 3.1.0.5799 carries the same list.
	"d.name":               {},
	"d.hash":               {},
	"d.base_path":          {},
	"d.custom1":            {},
	"d.size_bytes":         {},
	"d.left_bytes":         {},
	"d.down.rate":          {},
	"d.ratio":              {},
	"d.is_open":            {},
	"d.is_active":          {},
	"d.complete":           {},
	"d.timestamp.finished": {},
	// autobrr's own list, go-rtorrent rtorrent.go:391 at v1.13.0.
	"d.directory":         {},
	"d.creation_date":     {},
	"d.timestamp.started": {},
}

// arrsLoads is the commands Sonarr, Radarr, Lidarr and autobrr put after the URL
// or the torrent file. Every extra argument is run against the new torrent
// (core/download_factory.cc:369-371 at v0.16.29), so this list is the whole of
// what a load may do beyond adding the torrent.
var arrsLoads = map[string]getter{
	// RTorrentProxy.cs:166-186 at 5.0.0.3041.
	"d.custom1.set":   {args: 1},
	"d.priority.set":  {args: 1},
	"d.directory.set": {args: 1},
	// autobrr, internal/action/run_rtorrent.go:44-90 at v1.92.0 over go-rtorrent
	// v1.13.0 (Field.Cmd and Command name the command, rtorrent.go:198-216).
	methodDirectoryBaseSet: {args: 1},
	"view.set_visible":     {args: 1},
}

// toolboxFields is arrsFields plus every getter pyrosimple 2.14.2 names, which
// is what the toolbox image at 1.0.0 ships. rTorrent's other getters are not
// here: pyrosimple's d_<METHOD> and rtxmlrpc <METHOD> forms can ask for any name,
// and those that are not listed are refused.
var toolboxFields = mergeGetters(arrsFields, map[string]getter{
	// RtorrentEngine.PREFETCH_FIELDS, torrent/rtorrent.py:642-653.
	"d.is_multi_file": {},
	"d.up.rate":       {},
	// The `requires` and accessors of pyrosimple's fields, torrent/engine.py:340-900.
	"d.completed_bytes":       {},
	"d.custom":                {args: 1},
	"d.custom2":               {},
	"d.custom3":               {},
	"d.custom4":               {},
	"d.custom5":               {},
	"d.custom.keys":           {},
	"d.directory_base":        {},
	"d.download_bytes.base64": {},
	"d.down.total":            {},
	"d.ignore_commands":       {},
	"d.is_private":            {},
	"d.message":               {},
	"d.priority":              {},
	"d.session_file":          {},
	"d.size_chunks":           {},
	"d.size_files":            {},
	"d.throttle_name":         {},
	"d.tied_to_file":          {},
	"d.timestamp.last_active": {},
	"d.timestamp.last_xfer":   {},
	"d.up.total":              {},
	"d.views":                 {},
	// RtorrentItem._get_files, torrent/rtorrent.py:122-146, and purge's extra
	// attributes (:547-558).
	"f.multicall":        {multicall: true},
	"f.path":             {},
	"f.size_bytes":       {},
	"f.last_touched":     {},
	"f.priority":         {},
	"f.is_created":       {},
	"f.is_open":          {},
	"f.completed_chunks": {},
	"f.size_chunks":      {},
	// RtorrentItem.announce_urls, torrent/rtorrent.py:243-256.
	"t.multicall":  {multicall: true},
	"t.url":        {},
	"t.is_enabled": {},
	// The p_<METHOD> manifold, torrent/engine.py:920-966, over
	// src/command_peer.cc:50-81 at v0.16.29.
	"p.multicall":         {multicall: true},
	"p.address":           {},
	"p.port":              {},
	"p.client_version":    {},
	"p.options_str":       {},
	"p.id":                {},
	"p.id_html":           {},
	"p.up_rate":           {},
	"p.up_total":          {},
	"p.down_rate":         {},
	"p.down_total":        {},
	"p.peer_rate":         {},
	"p.peer_total":        {},
	"p.is_encrypted":      {},
	"p.is_incoming":       {},
	"p.is_obfuscated":     {},
	"p.is_snubbed":        {},
	"p.is_unwanted":       {},
	"p.is_preferred":      {},
	"p.snubbed":           {},
	"p.banned":            {},
	"p.completed_percent": {},
})

// toolboxLoads is arrsLoads: RtorrentItem.move_to_host loads a metafile with the
// same d.directory_base.set autobrr sends (torrent/rtorrent.py:500-509 at 2.14.2).
var toolboxLoads = arrsLoads

// floodFields is every column Flood's torrent list, contents, peer and tracker
// multicalls name, read at v4.16.4: torrentList.ts:6-184, torrentContent.ts:5-21,
// torrentPeer.ts:5-32, torrentTracker.ts:5-13. The cat="$t.multicall=..." columns
// are not getters and are not here: they are floodLiterals.
var floodFields = map[string]getter{
	"d.hash":                  {},
	"d.name":                  {},
	"d.message":               {},
	"d.state":                 {},
	"d.custom2":               {},
	"d.is_active":             {},
	"d.complete":              {},
	"d.is_private":            {},
	"d.connection_seed":       {},
	"d.down.sequential":       {},
	"d.is_open":               {},
	"d.hashing":               {},
	"d.priority":              {},
	"d.up.rate":               {},
	"d.up.total":              {},
	"d.down.rate":             {},
	"d.down.total":            {},
	"d.ratio":                 {},
	"d.bytes_done":            {},
	"d.size_bytes":            {},
	"d.directory":             {},
	"d.custom":                {args: 1},
	"d.creation_date":         {},
	"d.timestamp.finished":    {},
	"d.timestamp.last_active": {},
	"d.custom1":               {},
	"d.peers_complete":        {},
	"d.peers_accounted":       {},
	"false":                   {},
	"f.path":                  {},
	"f.priority":              {},
	"f.size_bytes":            {},
	"f.size_chunks":           {},
	"f.completed_chunks":      {},
	"p.address":               {},
	"p.client_version":        {},
	"p.completed_percent":     {},
	"p.down_rate":             {},
	"p.up_rate":               {},
	"p.is_encrypted":          {},
	"p.is_incoming":           {},
	"t.url":                   {},
	"t.type":                  {},
	"t.is_enabled":            {},
	"t.disable":               {},
}

// floodLoads is every command Flood puts after a torrent's bytes or URL
// (torrentPropertiesUtil.ts:95-110 and clientGatewayService.ts:200-205 at v4.16.4).
// rTorrent runs each against the new torrent, so this is the whole of what a load
// may do beyond adding it.
var floodLoads = map[string]getter{
	"d.tied_to_file.set":    {args: 1},
	methodCustomSet:         {args: 2},
	"d.directory.set":       {args: 1},
	methodDirectoryBaseSet:  {args: 1},
	"d.custom1.set":         {args: 1},
	methodCustom2Set:        {args: 1},
	"d.down.sequential.set": {args: 1},
	"d.connection_seed.set": {args: 1},
}

// floodSettingGetters is every setting Flood's client-settings page reads
// (clientSetting.ts:5-116) and the summary it draws (transferSummary.ts:5-17).
// Each is called with an empty target, and its setter is <name>.set with one value
// (clientGatewayService.ts:960-1010); dht.mode.set is the one setter whose getter
// has another name.
var floodSettingGetters = []string{
	"dht.statistics",
	"dht.port",
	"directory.default",
	"network.http.max_open",
	"network.http.max_total_connections",
	"network.local_address",
	"network.max_open_files",
	"network.port_open",
	"network.port_random",
	"network.port_range",
	"network.listen.port.range",
	"pieces.hash.on_completion",
	"pieces.memory.max",
	"protocol.pex",
	"throttle.global_down.max_rate",
	"throttle.global_up.max_rate",
	"throttle.max_peers.normal",
	"throttle.max_peers.seed",
	"throttle.max_downloads",
	"throttle.max_downloads.global",
	"throttle.max_uploads",
	"throttle.max_uploads.global",
	"throttle.min_peers.normal",
	"throttle.min_peers.seed",
	"trackers.numwant",
	"throttle.global_up.rate",
	"throttle.global_up.total",
	"throttle.global_down.rate",
	"throttle.global_down.total",
}

// floodLiterals is the whole columns Flood's torrent list sends that are one command
// expression rather than a getter (torrentList.ts:148,172,185,195 at v4.17.0):
// cat="$t.multicall=..." over the tracker URLs, the scrape counts and, from v4.17.0,
// the length of each tracker's error and warning message (never the text), with the
// literal | and ||| separators. Flood sends each one when system.listMethods
// advertises the commands it names, as rTorrent 0.16 does. rTorrent expands the
// quoted argument itself, so the exact bytes are the only form allowed: anything
// else carrying `$` is refused, and a refused column fails Flood's whole list.
var floodLiterals = map[string]bool{
	`cat="$t.multicall=d.hash=,t.is_enabled=,t.url=,cat={|||}"`:                                                                            true,
	`cat="$t.multicall=d.hash=,t.scrape_complete=,cat={|||}"`:                                                                              true,
	`cat="$t.multicall=d.hash=,t.scrape_incomplete=,cat={|||}"`:                                                                            true,
	`cat="$t.multicall=d.hash=,t.is_enabled=,t.type=,string.length=(t.error_message),cat={|},string.length=(t.warning_message),cat={|||}"`: true,
}

// floodMulticall is the shape f/p/t.multicall share with d.multicall2: the target,
// an empty view, then columns (clientGatewayService.ts:365,426,447).
var floodMulticall = rule{lead: []role{roleValue}, rest: roleField, limit: maxFields}

// floodMethods is every method Flood v4.17.0's rTorrent client sends, with the
// shape its parameters take. It is read-only where Flood only reads and it never
// carries execute*, method.*, schedule* or import: those families are how this
// filter is a filter, not a proxy.
var floodMethods = func() map[string]rule {
	m := map[string]rule{
		// The discovery Flood filters its column lists with
		// (clientGatewayService.ts:106-125); it is a list, not a command.
		"system.listMethods": {},
		// Every write Flood makes is one multicall of the methods below.
		methodMulticall: {},
		// The torrent list and the four multicalls it and the detail pages read.
		"d.multicall2": floodMulticall,
		"d.multicall":  floodMulticall,
		"f.multicall":  floodMulticall,
		"p.multicall":  floodMulticall,
		"t.multicall":  floodMulticall,
		// Adding a torrent: the file, the URL, and the same with start. Flood
		// prefers the _throw pair when rTorrent advertises it
		// (clientGatewayService.ts:244,309); the extra arguments are the same
		// checked loads.
		"load.raw":         {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		"load.raw_start":   {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		"load.start":       {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		"load.normal":      {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		"load.throw":       {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		"load.start_throw": {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		// The selected-size cache Flood writes on a torrent (clientGatewayService.ts:415).
		methodCustomSet: {lead: []role{roleValue, roleValue}},
		// Starting, stopping, checking, erasing, priority, labels and moving.
		"d.open":                {},
		"d.start":               {},
		"d.stop":                {},
		"d.close":               {},
		"d.check_hash":          {},
		"d.erase":               {},
		"d.save_full_session":   {},
		"d.update_priorities":   {},
		"d.is_multi_file":       {},
		"d.tracker_announce":    {},
		"d.priority.set":        {lead: []role{roleValue}},
		"d.custom1.set":         {lead: []role{roleValue}},
		methodCustom2Set:        {lead: []role{roleValue}},
		"d.tied_to_file.set":    {lead: []role{roleValue}},
		"d.directory.set":       {lead: []role{roleValue}},
		methodDirectoryBaseSet:  {lead: []role{roleValue}},
		"d.down.sequential.set": {lead: []role{roleValue}},
		"d.connection_seed.set": {lead: []role{roleValue}},
		"d.tracker.insert":      {lead: []role{roleValue, roleValue}},
		"f.priority.set":        {lead: []role{roleValue}},
		// The session directory a tracker change is written beside
		// (clientGatewayService.ts:937).
		"session.path": {},
	}
	for _, name := range floodSettingGetters {
		m[name] = rule{}
		m[name+".set"] = rule{lead: []role{roleValue}}
	}
	m["dht.mode.set"] = rule{lead: []role{roleValue}}
	return m
}()

// arrsMethods is every method an Arr, autobrr or the chart's probe calls, and
// the shape its parameters take.
var arrsMethods = map[string]rule{
	// The chart's readiness probe.
	"system.client_version": {},
	// RTorrentProxy.cs:44-59 at 5.0.0.3041 sends (target, view, fields...);
	// 0.16 answers the old d.multicall2 name too (src/main.cc:368).
	"d.multicall2": {lead: []role{roleValue}, rest: roleField, limit: maxFields},
	"d.multicall":  {lead: []role{roleValue}, rest: roleField, limit: maxFields},
	// RTorrentProxy.cs:70-112 and run_rtorrent.go:92-121: (target, torrent, commands...).
	"load.start":     {lead: []role{roleValue}, rest: roleLoad, limit: 8},
	"load.normal":    {lead: []role{roleValue}, rest: roleLoad, limit: 8},
	"load.raw":       {lead: []role{roleValue}, rest: roleLoad, limit: 8},
	"load.raw_start": {lead: []role{roleValue}, rest: roleLoad, limit: 8},
	// RTorrentProxy.cs:114-158.
	"d.custom1.set":            {lead: []role{roleValue}},
	"d.views.push_back_unique": {lead: []role{roleValue}},
	"d.erase":                  {},
	"d.name":                   {},
	// autobrr's ratio-group check, run_rtorrent.go:78-89.
	"view.list": {},
	// autobrr's downloader test: Name is system.hostname
	// (internal/downloader/connection.go:160 at v1.92.0; go-rtorrent
	// rtorrent.go:339-340 at v1.13.0).
	"system.hostname": {},
}

// toolboxMethods is arrsMethods plus pyrosimple's listing and actions. Every
// name in toolboxFields is also a method: pyrosimple calls a field directly when
// it is not in its prefetch (torrent/rtorrent.py:228-229).
var toolboxMethods = func() map[string]rule {
	m := mergeRules(arrsMethods, map[string]rule{
		// RtorrentEngine.open, torrent/rtorrent.py:732-766, and the fields its
		// engine reads. startup_time is an old rTorrent command 0.16 no longer
		// answers; the client catches the fault either way (:759-762).
		"system.api_version":     {},
		"system.library_version": {},
		"system.time_usec":       {},
		"system.hostname":        {},
		"system.cwd":             {},
		"system.listMethods":     {},
		"session.name":           {},
		"session.path":           {},
		"startup_time":           {},
		// HasMethod and the metric jobs, torrent/rtorrent.py:716-721.
		methodMulticall: {},
		// -Q 1/2 sends a prefilter expression (torrent/rtorrent.py:841-872); the
		// default FAST_QUERY is 0 (util/config.py:40), which sends none.
		"d.multicall.filtered": {lead: []role{roleValue, roleEmpty}, rest: roleField, limit: maxFields},
		// RtorrentItem.start/stop/delete/flush, torrent/rtorrent.py:258-264,
		// :535-541 and :619-621.
		"d.open":              {},
		"d.start":             {},
		"d.stop":              {},
		"d.close":             {},
		"d.check_hash":        {},
		"d.save_resume":       {},
		"d.delete_tied":       {},
		"d.update_priorities": {},
		// --ignore, --prio, --throttle, --custom and --tag, torrent/rtorrent.py:266-373.
		"d.ignore_commands.set": {lead: []role{roleValue}},
		"d.priority.set":        {lead: []role{roleValue}},
		"d.throttle_name.set":   {lead: []role{roleValue}},
		methodCustomSet:         {lead: []role{roleValue, roleValue}},
		methodCustom2Set:        {lead: []role{roleValue}},
		"d.custom3.set":         {lead: []role{roleValue}},
		"d.custom4.set":         {lead: []role{roleValue}},
		"d.custom5.set":         {lead: []role{roleValue}},
		// --move, --move-and-set and --move-to-host, torrent/rtorrent.py:428-533
		// and rtcontrol.py:540-575.
		"d.directory.set":      {lead: []role{roleValue}},
		methodDirectoryBaseSet: {lead: []role{roleValue}},
		"load.verbose":         {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		"load.raw_verbose":     {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		// RtorrentItem.set_throttle, torrent/rtorrent.py:319-321.
		"throttle.up.max":   {lead: []role{roleValue}},
		"throttle.down.max": {lead: []role{roleValue}},
	})
	for name, g := range toolboxFields {
		if _, ok := m[name]; ok {
			continue
		}
		if g.multicall {
			m[name] = rule{lead: []role{roleValue}, rest: roleField, limit: maxFields}
			continue
		}
		lead := make([]role, g.args)
		for i := range lead {
			lead[i] = roleValue
		}
		m[name] = rule{lead: lead}
	}
	return m
}()

// profiles is the policy each --listen name gets.
var profiles = map[Profile]*profile{
	Arrs:    {name: string(Arrs), methods: arrsMethods, fields: arrsFields, loads: arrsLoads, rewriteDefaultDir: true},
	Toolbox: {name: string(Toolbox), methods: toolboxMethods, fields: toolboxFields, loads: toolboxLoads},
	Flood:   {name: string(Flood), methods: floodMethods, fields: floodFields, loads: floodLoads, literals: floodLiterals, rewriteDefaultDir: true},
}

func mergeGetters(base, extra map[string]getter) map[string]getter {
	out := make(map[string]getter, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		if was, ok := out[k]; ok && was != v {
			panic("rpcfilter: " + k + " has two different rules")
		}
		out[k] = v
	}
	return out
}

func mergeRules(base, extra map[string]rule) map[string]rule {
	out := make(map[string]rule, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		if was, ok := out[k]; ok && !was.same(v) {
			panic("rpcfilter: " + k + " has two different rules")
		}
		out[k] = v
	}
	return out
}
