// Package rpcfilter is `s5n rpc-filter`, the method filter that stands between
// the clients an Arr-shaped seedbox has and rTorrent's XML-RPC socket.
//
// rTorrent's RPC interface runs the command it is given, including the ones that
// start a process (`execute*`, `method.insert` with an execute payload, a `$`
// reference in an argument, or a `d.*=` field in a multicall list), so a peer
// that reaches `/RPC2` holds a shell as the app's uid over the data claim. A
// client is identified by the listener it reached -- the chart's NetworkPolicy
// decides who reaches which port -- never by a header it sets, and each profile
// carries the list of methods that profile's clients are shown to send. A
// request is forwarded only when every methodName in it, including every call in
// a system.multicall and every command an argument would run, is on that list.
package rpcfilter

// valueKind is the XML-RPC type of one value. The request is forwarded as its
// own bytes, so a kind is decoded only as far as the policy has to look at it.
type valueKind uint8

const (
	kindString valueKind = iota
	kindInt
	kindBool
	kindDouble
	kindBase64
	kindDate
	kindNil
	kindArray
	kindStruct
)

// value is one decoded parameter (or one element of a multicall's array).
type value struct {
	kind    valueKind
	text    string
	number  int64
	truth   bool
	items   []value
	members []member
}

// member is one <member> of a struct: the multicall entry's methodName and params.
type member struct {
	name  string
	value value
}

// call is one XML-RPC method call: the request itself or one entry of a
// system.multicall.
type call struct {
	method string
	params []value
}

// Field looks a member up by name.
func (v value) field(name string) (value, bool) {
	for _, m := range v.members {
		if m.name == name {
			return m.value, true
		}
	}
	return value{}, false
}
