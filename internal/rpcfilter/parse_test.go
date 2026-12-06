package rpcfilter

import (
	"strings"
	"testing"
)

// TestParseRequestReadsEachClientsShape holds one request body per call shape a
// client builds, so a parser change that loses a base64 body, an empty target
// or a multicall array is caught before the policy sees it.
func TestParseRequestReadsEachClientsShape(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		method string
		params int
		kinds  []valueKind
	}{
		{
			// Sonarr's probe, RTorrentProxy.cs:37 at 5.0.0.3041.
			name:   "version call with no params",
			body:   `<?xml version="1.0"?><methodCall><methodName>system.client_version</methodName><params></params></methodCall>`,
			method: "system.client_version",
		},
		{
			// Sonarr's GetTorrents, RTorrentProxy.cs:44-59 at 5.0.0.3041.
			name: "target, view and field list",
			body: `<methodCall><methodName>d.multicall2</methodName><params>` +
				`<param><value><string></string></value></param>` +
				`<param><value><string>main</string></value></param>` +
				`<param><value><string>d.name=</string></value></param>` +
				`</params></methodCall>`,
			method: "d.multicall2",
			params: 3,
			kinds:  []valueKind{kindString, kindString, kindString},
		},
		{
			// What the Arrs put on the wire: XmlRpcRequestBuilder.Apply sends
			// XDocument.ToString(), which indents every element by two spaces and
			// drops the declaration (src/NzbDrone.Common/Http/XmlRpcRequestBuilder.cs
			// at Lidarr 3.2.1.5196, the same file in Sonarr and Radarr).
			name: "an Arr's indented document",
			body: "<methodCall>\n  <methodName>d.multicall2</methodName>\n  <params>\n" +
				"    <param>\n      <value>\n        <string></string>\n      </value>\n    </param>\n" +
				"    <param>\n      <value>\n        <string>main</string>\n      </value>\n    </param>\n" +
				"    <param>\n      <value>\n        <string>d.name=</string>\n      </value>\n    </param>\n" +
				"  </params>\n</methodCall>",
			method: "d.multicall2",
			params: 3,
			kinds:  []valueKind{kindString, kindString, kindString},
		},
		{
			// pyrosimple's xmlrpc.client.dumps: a newline after each element, a
			// struct's members and an array's values each on their own line.
			name: "Python's xmlrpc.client layout",
			body: "<?xml version='1.0'?>\n<methodCall>\n<methodName>system.multicall</methodName>\n<params>\n" +
				"<param>\n<value><array><data>\n<value><struct>\n" +
				"<member>\n<name>methodName</name>\n<value><string>d.name</string></value>\n</member>\n" +
				"<member>\n<name>params</name>\n<value><array><data>\n<value><string>0123456789ABCDEF0123456789ABCDEF01234567</string></value>\n</data></array></value>\n</member>\n" +
				"</struct></value>\n</data></array></value>\n</param>\n</params>\n</methodCall>\n",
			method: "system.multicall",
			params: 1,
			kinds:  []valueKind{kindArray},
		},
		{
			// Sonarr's AddFromTorrentFile, RTorrentProxy.cs:92-105 at 5.0.0.3041.
			name: "torrent file is base64",
			body: `<methodCall><methodName>load.raw_start</methodName><params>` +
				`<param><value><string></string></value></param>` +
				`<param><value><base64>ZDRlNGY=</base64></value></param>` +
				`<param><value><string>d.custom1.set=tv</string></value></param>` +
				`</params></methodCall>`,
			method: "load.raw_start",
			params: 3,
			kinds:  []valueKind{kindString, kindBase64, kindString},
		},
		{
			// go-rtorrent's multicall, rtorrent.go:646-657 at v1.13.0.
			name: "multicall of structs",
			body: `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` +
				`<value><struct>` +
				`<member><name>methodName</name><value><string>d.is_active</string></value></member>` +
				`<member><name>params</name><value><array><data><value><string>abc</string></value></data></array></value></member>` +
				`</struct></value>` +
				`</data></array></value></param></params></methodCall>`,
			method: "system.multicall",
			params: 1,
			kinds:  []valueKind{kindArray},
		},
		{
			name: "typed scalars",
			body: `<methodCall><methodName>d.priority.set</methodName><params>` +
				`<param><value><string></string></value></param>` +
				`<param><value><i4>3</i4></value></param>` +
				`<param><value><boolean>1</boolean></value></param>` +
				`</params></methodCall>`,
			method: "d.priority.set",
			params: 3,
			kinds:  []valueKind{kindString, kindInt, kindBool},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := parseRequest(strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("parseRequest: %v", err)
			}
			if c.method != tc.method {
				t.Errorf("method = %q, want %q", c.method, tc.method)
			}
			if len(c.params) != tc.params {
				t.Fatalf("params = %d, want %d", len(c.params), tc.params)
			}
			for i, k := range tc.kinds {
				if c.params[i].kind != k {
					t.Errorf("param %d kind = %d, want %d", i, c.params[i].kind, k)
				}
			}
		})
	}
}

// TestParseRequestRefusesWhatItCannotCheck is the security side: every body here
// is one a parser that trusts its input would accept, and each would either
// smuggle a second document or cost the pod its memory.
func TestParseRequestRefusesWhatItCannotCheck(t *testing.T) {
	for _, tc := range []struct{ name, body, wantErr string }{
		{
			name:    "a DOCTYPE",
			body:    `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY e "x">]><methodCall><methodName>x</methodName></methodCall>`,
			wantErr: "DOCTYPE",
		},
		{
			name:    "an entity declaration",
			body:    `<!DOCTYPE methodCall [<!ENTITY e "x">]><methodCall><methodName>&e;</methodName></methodCall>`,
			wantErr: "DOCTYPE",
		},
		{
			name:    "an external entity reference",
			body:    `<methodCall><methodName>&xxe;</methodName></methodCall>`,
			wantErr: "entity",
		},
		{
			name:    "a processing instruction",
			body:    `<?php echo 1; ?><methodCall><methodName>x</methodName></methodCall>`,
			wantErr: "processing instruction",
		},
		{
			name:    "two documents",
			body:    `<methodCall><methodName>x</methodName></methodCall><methodCall><methodName>y</methodName></methodCall>`,
			wantErr: "after",
		},
		{
			name:    "no methodCall",
			body:    `<methodResponse><params></params></methodResponse>`,
			wantErr: "methodCall",
		},
		{
			name:    "an empty methodName",
			body:    `<methodCall><methodName></methodName></methodCall>`,
			wantErr: "methodName",
		},
		{
			name:    "a method name with a newline",
			body:    "<methodCall><methodName>d.name\nx</methodName></methodCall>",
			wantErr: "methodName",
		},
		{
			name:    "two values in one param",
			body:    `<methodCall><methodName>x</methodName><params><param><value><string>a</string><string>b</string></value></param></params></methodCall>`,
			wantErr: "value",
		},
		{
			name:    "an unknown value type",
			body:    `<methodCall><methodName>x</methodName><params><param><value><entity>a</entity></value></param></params></methodCall>`,
			wantErr: "entity",
		},
		{
			name:    "an integer that is not one",
			body:    `<methodCall><methodName>x</methodName><params><param><value><int>1;drop</int></value></param></params></methodCall>`,
			wantErr: "int",
		},
		{
			name:    "more elements than a request may hold",
			body:    `<methodCall><methodName>x</methodName><params>` + strings.Repeat(`<param><value><array><data></data></array></value></param>`, maxElements) + `</params></methodCall>`,
			wantErr: "too many elements",
		},
		{
			name:    "values nested deeper than a request may hold",
			body:    `<methodCall><methodName>x</methodName><params><param>` + strings.Repeat(`<value><array><data>`, maxValueDepth+2) + strings.Repeat(`</data></array></value>`, maxValueDepth+2) + `</param></params></methodCall>`,
			wantErr: "nested",
		},
		{
			name:    "two method names, of which rTorrent runs the first",
			body:    `<methodCall><methodName>execute.capture</methodName><methodName>d.name</methodName></methodCall>`,
			wantErr: "one <methodName>",
		},
		{
			name:    "two params, of which rTorrent reads the first",
			body:    `<methodCall><methodName>d.multicall2</methodName><params><param><value><string>execute.capture=id</string></value></param></params><params></params></methodCall>`,
			wantErr: "one <params>",
		},
		{
			name:    "params before the method name",
			body:    `<methodCall><params></params><methodName>d.name</methodName></methodCall>`,
			wantErr: "methodName",
		},
		{
			name:    "a namespaced element, which rTorrent's parser does not match",
			body:    `<methodCall xmlns:a="urn:x"><a:methodName>d.name</a:methodName><methodName>execute.capture</methodName></methodCall>`,
			wantErr: "namespace",
		},
		{
			name:    "a default namespace",
			body:    `<methodCall xmlns="urn:x"><methodName>d.name</methodName></methodCall>`,
			wantErr: "namespace",
		},
		{
			name:    "a comment, which splits a text rTorrent reads only the first part of",
			body:    `<methodCall><methodName>d.name</methodName><params><param><value><string>a<!-- -->b</string></value></param></params></methodCall>`,
			wantErr: "comment",
		},
		{
			name:    "text in two pieces",
			body:    `<methodCall><methodName>d.name</methodName><params><param><value><string>a<![CDATA[b]]></string></value></param></params></methodCall>`,
			wantErr: "one piece",
		},
		{
			name:    "a truncated document",
			body:    `<methodCall><methodName>x</methodName><params><param><value><string>a</string>`,
			wantErr: "unexpected",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseRequest(strings.NewReader(tc.body))
			if err == nil {
				t.Fatalf("parseRequest accepted %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to name %q", err, tc.wantErr)
			}
		})
	}
}

// FuzzParse feeds arbitrary bytes to the parser: it must answer with an error or
// a request, never a panic, and a method it returns must be one it can name in a
// log line.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		`<methodCall><methodName>x</methodName></methodCall>`,
		`<methodCall><methodName>system.multicall</methodName><params><param><value><array><data></data></array></value></param></params></methodCall>`,
		`<!DOCTYPE x []>`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body string) {
		c, err := parseRequest(strings.NewReader(body))
		if err != nil {
			return
		}
		if c.method == "" || len(c.method) > maxMethodLen {
			t.Fatalf("method %q is not one a log line can carry", c.method)
		}
		for _, r := range c.method {
			if r < 0x21 || r > 0x7e {
				t.Fatalf("method %q holds a character a log line cannot carry", c.method)
			}
		}
	})
}
