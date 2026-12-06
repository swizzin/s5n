package rpcfilter

// directoryBaseSet is the base-directory setter autobrr, pyrosimple and the
// toolbox each name; it appears in three tables.
const directoryBaseSet = "d.directory_base.set"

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
	directoryBaseSet:   {args: 1},
	"view.set_visible": {args: 1},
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
	"d.custom1":               {},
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

var toolboxLoads = mergeGetters(arrsLoads, map[string]getter{
	// RtorrentItem.move_to_host, torrent/rtorrent.py:500-509.
	directoryBaseSet: {args: 1},
})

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
		"d.custom.set":          {lead: []role{roleValue, roleValue}},
		"d.custom2.set":         {lead: []role{roleValue}},
		"d.custom3.set":         {lead: []role{roleValue}},
		"d.custom4.set":         {lead: []role{roleValue}},
		"d.custom5.set":         {lead: []role{roleValue}},
		// --move, --move-and-set and --move-to-host, torrent/rtorrent.py:428-533
		// and rtcontrol.py:540-575.
		"d.directory.set":  {lead: []role{roleValue}},
		directoryBaseSet:   {lead: []role{roleValue}},
		"load.verbose":     {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		"load.raw_verbose": {lead: []role{roleValue}, rest: roleLoad, limit: 8},
		// RtorrentEngine.show, torrent/rtorrent.py:900-936.
		"view.add":             {lead: []role{roleValue}},
		"view.size":            {lead: []role{roleValue}},
		"view.filter":          {lead: []role{roleValue, roleFalse}},
		"view.set_visible":     {lead: []role{roleValue}},
		"view.set_not_visible": {lead: []role{roleValue}},
		"ui.current_view":      {},
		"ui.current_view.set":  {lead: []role{roleValue}},
		// RtorrentItem.set_throttle, torrent/rtorrent.py:319-321.
		"throttle.up.max":   {lead: []role{roleValue}},
		"throttle.down.max": {lead: []role{roleValue}},
		// The proxy's `log` is rTorrent's `print` (util/rpc.py:274-278), which
		// rtcontrol -V uses to put its result line in the client's log.
		"print": {lead: []role{roleValue}},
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
	Arrs:    {name: string(Arrs), methods: arrsMethods, fields: arrsFields, loads: arrsLoads},
	Toolbox: {name: string(Toolbox), methods: toolboxMethods, fields: toolboxFields, loads: toolboxLoads},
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
