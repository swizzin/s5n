package rpcfilter

import "fmt"

// methodMulticall is the XML-RPC method rTorrent's own layer answers, which the
// toolbox's client uses to read many fields of one torrent in one request.
const methodMulticall = "system.multicall"

// The two members of a system.multicall entry, in the order rTorrent reads them.
const (
	memberMethodName = "methodName"
	memberParams     = "params"
)

// maxFields is the most columns one multicall may name. The largest list a
// client sends is pyrosimple's on-demand prefetch (torrent/engine.py:340-390 at
// 2.14.2), about twenty-five.
const maxFields = 128

// maxCalls is the most calls one system.multicall may carry. go-rtorrent sends
// one per field of one torrent (rtorrent.go:652-657 at v1.13.0).
const maxCalls = 256

// Profile is one --listen name: the identity a caller has by reaching that
// address, and the methods that profile's clients are shown to send. The
// chart's NetworkPolicy decides who reaches which port, so a caller cannot claim
// another profile with a header.
type Profile string

// The profiles this filter knows.
const (
	Arrs    Profile = "arrs"
	Toolbox Profile = "toolbox"
	// Flood is the profile the chart serves over SCGI: Flood's rTorrent client speaks
	// the daemon's own protocol, so the filter frames its answer the same way.
	Flood Profile = "flood"
)

// Profiles lists the --listen names in the order the help text shows them.
func Profiles() []string { return []string{string(Arrs), string(Toolbox), string(Flood)} }

// role is what one parameter after the RPC target is.
type role uint8

const (
	roleNone  role = iota // no parameter fits here
	roleValue             // a value the app reads, never a command
	roleEmpty             // the parameter must be empty
	roleField             // one multicall column: a getter command
	roleLoad              // one command run against the newly added torrent
)

// rule is how a method's parameters are read after the target: lead first, then
// a bounded run of rest.
type rule struct {
	lead  []role
	rest  role
	limit int
}

func (r rule) same(o rule) bool {
	if r.rest != o.rest || r.limit != o.limit || len(r.lead) != len(o.lead) {
		return false
	}
	for i := range r.lead {
		if r.lead[i] != o.lead[i] {
			return false
		}
	}
	return true
}

// profile is one listener's policy: which methods it may call, which columns a
// multicall may name, and which commands a load argument may run.
type profile struct {
	name    string
	methods map[string]rule
	fields  map[string]getter
	loads   map[string]getter
	// literals are whole multicall columns allowed as they stand. Flood's tracker
	// and scrape columns are one fixed cat="$t.multicall=..." expression each; the
	// expansion is a t.multicall of allowlisted getters and a literal separator, so
	// the exact bytes are what may pass and nothing else carrying `$` may.
	literals map[string]bool
	// rewriteDefaultDir drops a load argument setting the daemon's default directory.
	rewriteDefaultDir bool
}

// profileFor is the policy of a --listen name. A name with no table refuses
// every request: deny is the default the tables opt out of.
func profileFor(p Profile) *profile {
	if v, ok := profiles[p]; ok {
		return v
	}
	return &profile{name: string(p), methods: map[string]rule{}, fields: map[string]getter{}, loads: map[string]getter{}}
}

// refused names what a request would have had to call: a method, a multicall
// column, the command a load argument would run, or a parameter that is not the
// shape the method takes.
type refused struct{ name string }

// newRefused keeps a name to what a log line and a fault string carry: printable
// ASCII, at most 64 bytes, so no caller can put a second line in the log.
func newRefused(name string) refused {
	var b []byte
	for _, r := range name {
		if len(b) >= 64 {
			break
		}
		if r < 0x20 || r > 0x7e {
			b = append(b, '?')
			continue
		}
		b = append(b, byte(r))
	}
	return refused{name: string(b)}
}

func (r refused) Error() string {
	return fmt.Sprintf("%q is not allowed on this profile", r.name)
}

// permit reports why a profile refuses a call, or nil when it may be forwarded.
func (p *profile) permit(c *call) error { return p.permitAt(c, 0) }

func (p *profile) permitAt(c *call, depth int) error {
	r, ok := p.methods[c.method]
	if !ok {
		return newRefused(c.method)
	}
	// A multicall inside a multicall is refused: nothing a client sends nests
	// them, and the shape only saves a caller writing the calls out.
	if depth > 0 && c.method == methodMulticall {
		return newRefused(c.method)
	}
	// system.multicall is one of the few methods that takes no target
	// (rpc/xmlrpc_tinyxml2.cc:330-334 at v0.16.29).
	if c.method == methodMulticall {
		return p.permitMulticall(c.params, depth)
	}

	// rTorrent takes the first parameter as the RPC target: an empty string is
	// no target, a 40-byte hash names one, and it is not the method's own
	// argument (rpc/rpc_manager.cc:31-64).
	params := c.params
	if len(params) > 0 {
		if params[0].kind != kindString {
			return newRefused(c.method)
		}
		params = params[1:]
	}

	if len(params) < len(r.lead) || r.rest == roleNone && len(params) > len(r.lead) {
		return newRefused(c.method)
	}
	for i, want := range r.lead {
		if err := p.check(want, params[i]); err != nil {
			return err
		}
	}
	rest := params[len(r.lead):]
	if r.limit > 0 && len(rest) > r.limit {
		return newRefused(c.method)
	}
	for _, v := range rest {
		if err := p.check(r.rest, v); err != nil {
			return err
		}
	}
	return nil
}

func (p *profile) permitMulticall(params []value, depth int) error {
	if len(params) != 1 || params[0].kind != kindArray {
		return newRefused(methodMulticall)
	}
	entries := params[0].items
	if len(entries) == 0 || len(entries) > maxCalls {
		return newRefused(methodMulticall)
	}
	for _, entry := range entries {
		if entry.kind != kindStruct {
			return newRefused(methodMulticall)
		}
		// rTorrent reads an entry by position, never by name: the first member
		// must be methodName and the next one, whatever it is called, is the
		// parameters (rpc/xmlrpc_tinyxml2.cc:337-354 at v0.16.29). So the
		// entry is exactly methodName, then optionally params, and nothing else.
		ms := entry.members
		if len(ms) == 0 || len(ms) > 2 || ms[0].name != memberMethodName || len(ms) == 2 && ms[1].name != memberParams {
			return newRefused("a multicall entry that is not methodName then params")
		}
		name := ms[0].value
		if name.kind != kindString {
			return newRefused(memberMethodName)
		}
		if err := checkMethodName(name.text); err != nil {
			return newRefused(name.text)
		}
		inner := &call{method: name.text}
		if len(ms) == 2 {
			if ms[1].value.kind != kindArray {
				return newRefused(memberParams)
			}
			inner.params = ms[1].value.items
		}
		if err := p.permitAt(inner, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (p *profile) check(want role, v value) error {
	switch want {
	case roleValue:
		switch v.kind {
		case kindString, kindDouble, kindDate:
			if !plainValue(v.text) {
				return newRefused("a value carrying $ or longer than 64 KiB")
			}
		case kindInt, kindBool, kindBase64:
			// base64 is a metafile's own bytes: any byte may appear in it, and
			// rTorrent reads it as data, never as a command.
		default:
			return newRefused("a structured value")
		}
		return nil
	case roleEmpty:
		if v.kind == kindString && v.text == "" {
			return nil
		}
		return newRefused("the empty prefilter")
	case roleField:
		if v.kind != kindString {
			return newRefused("a multicall column")
		}
		return p.permitField(v.text, 0)
	case roleLoad:
		if v.kind != kindString {
			return newRefused("a load argument")
		}
		return p.permitLoad(v.text)
	}
	return newRefused("a parameter it does not take")
}

// permitField checks one multicall column: the field is a command, and rTorrent
// runs it once per row (command_events.cc:272-295 at v0.16.29), so a column like
// `execute.capture=cat,...` is the shell this filter exists to stop.
func (p *profile) permitField(spec string, depth int) error {
	if p.literals[spec] {
		return nil
	}
	cmd, err := readCommand(spec)
	if err != nil {
		return newRefused(spec)
	}
	g, ok := p.fields[cmd.name]
	if !ok {
		return newRefused(cmd.name)
	}
	if g.multicall {
		// pyrosimple sends a tracker, file or peer multicall as one column
		// (torrent/engine.py:423 and :956-966 at 2.14.2); its own columns are
		// getters, and one level is all a client sends.
		if depth >= 1 {
			return newRefused(cmd.name)
		}
		if len(cmd.args) <= 1 {
			return nil
		}
		for _, a := range cmd.args[1:] {
			if err := p.permitField(a, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if g.args == 0 {
		if len(cmd.args) > 1 || len(cmd.args) == 1 && cmd.args[0] != "" {
			return newRefused(spec)
		}
		return nil
	}
	if len(cmd.args) != g.args {
		return newRefused(spec)
	}
	for _, a := range cmd.args {
		if !plainValue(a) {
			return newRefused(spec)
		}
	}
	return nil
}

// permitLoad checks one extra argument of a load: rTorrent runs it as a command
// against the new torrent (command_events.cc:165-179 and
// core/download_factory.cc:369-371 at v0.16.29), with the same grammar and the
// same `$` expansion as a config file.
func (p *profile) permitLoad(spec string) error {
	cmd, err := readCommand(spec)
	if err != nil {
		return newRefused("an argument that is not one command with literal values")
	}
	g, ok := p.loads[cmd.name]
	if !ok {
		return newRefused(cmd.name)
	}
	if len(cmd.args) != g.args {
		return newRefused(cmd.name)
	}
	for _, a := range cmd.args {
		if !plainValue(a) {
			return newRefused(cmd.name)
		}
	}
	return nil
}
