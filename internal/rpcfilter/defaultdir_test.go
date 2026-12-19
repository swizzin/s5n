package rpcfilter

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const defaultDirXML = `<?xml version="1.0"?><methodResponse><params><param><value><string>/data/downloads</string></value></param></params></methodResponse>`

const okXML = `<?xml version="1.0"?><methodResponse><params><param><value><string>ok</string></value></param></params></methodResponse>`

// recordedBodies returns every request body the fake socket saw, in order.
func (f *fakeRPC) recordedBodies() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]byte, len(f.bodies))
	for i, b := range f.bodies {
		out[i] = append([]byte(nil), b...)
	}
	return out
}

// answerByMethod returns a fake socket answer function that answers the filter's
// directory.default query with query, and every other call with actual. Both are
// complete SCGI replies.
func answerByMethod(query, actual string) func([]byte) string {
	return func(body []byte) string {
		c, err := parseRequest(bytes.NewReader(body))
		if err == nil && c.method == "directory.default" {
			return query
		}
		return actual
	}
}

func defaultFramed(path string) string {
	xml := strings.Replace(defaultDirXML, "/data/downloads", path, 1)
	return scgiResponse([]byte(xml))
}

func okFramed() string { return scgiResponse([]byte(okXML)) }

// loadBody builds one top-level load call with its target, torrent and command
// arguments as XML string parameters.
func loadBody(method, torrent string, commands ...string) string {
	var b strings.Builder
	b.WriteString(`<methodCall><methodName>` + method + `</methodName><params>`)
	b.WriteString(`<param><value><string></string></value></param>`)
	b.WriteString(`<param><value><string>` + torrent + `</string></value></param>`)
	for _, command := range commands {
		b.WriteString(`<param><value><string>` + command + `</string></value></param>`)
	}
	b.WriteString(`</params></methodCall>`)
	return b.String()
}

func xmlValue(command string) string {
	return `<value><string>` + command + `</string></value>`
}

func TestNormalizeDirectoryPath(t *testing.T) {
	for _, tc := range []struct {
		name   string
		path   string
		want   string
		equals bool
	}{
		{"exact", "/data/downloads", "/data/downloads", true},
		{"trailing slash", "/data/downloads/", "/data/downloads", true},
		{"repeated slash", "/data//downloads", "/data/downloads", true},
		{"dot component", "/data/downloads/.", "/data/downloads", true},
		{"dotdot component", "/data/downloads/x/..", "/data/downloads", true},
		{"parent", "/data/downloads/..", "/data", false},
		{"parent root", "/data", "/data", false},
		{"child", "/data/downloads/tv", "/data/downloads/tv", false},
		{"prefix", "/data/downloadsx", "/data/downloadsx", false},
		{"relative", "data/downloads", "data/downloads", false},
		{"dot relative", "./data/downloads", "data/downloads", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeDirPath(tc.path); got != tc.want {
				t.Errorf("normalizeDirPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
			if got := normalizeDirPath(tc.path) == normalizeDirPath("/data/downloads"); got != tc.equals {
				t.Errorf("normalizeDirPath(%q) equals default = %v, want %v", tc.path, got, tc.equals)
			}
		})
	}
}

// TestLoadDropsDefaultDirectoryArgument is the filter's whole new behavior: the
// matching argument leaves, every other byte of the request stays as the caller
// sent it, and the rewritten call is what reaches the daemon.
func TestLoadDropsDefaultDirectoryArgument(t *testing.T) {
	for _, tc := range []struct {
		name      string
		profile   Profile
		body      string
		want      string
		wantQuery bool
	}{
		{
			name:      "arrs load.start unquoted",
			profile:   Arrs,
			body:      loadBody("load.start", testURL, "d.directory.set=/data/downloads"),
			want:      loadBody("load.start", testURL),
			wantQuery: true,
		},
		{
			name:      "arrs load.normal quoted with trailing slash",
			profile:   Arrs,
			body:      loadBody("load.normal", testURL, `d.directory.set="/data/downloads/"`),
			want:      loadBody("load.normal", testURL),
			wantQuery: true,
		},
		{
			name:    "arrs load.raw quoted and XML escaped keeps other arguments byte-exact",
			profile: Arrs,
			body: `<methodCall>
  <methodName>load.raw</methodName>
  <params>
    <param><value><string></string></value></param>
    <param><value><base64>ZDRlNGY=</base64></value></param>
    <param><value><string>d.custom1.set="tv &amp; \&quot;more\&quot;"</string></value></param>
    <param><value><string>d.directory.set=&quot;/data/downloads&quot;</string></value></param>
    <param><value><string>d.priority.set=3</string></value></param>
  </params>
</methodCall>`,
			want: `<methodCall>
  <methodName>load.raw</methodName>
  <params>
    <param><value><string></string></value></param>
    <param><value><base64>ZDRlNGY=</base64></value></param>
    <param><value><string>d.custom1.set="tv &amp; \&quot;more\&quot;"</string></value></param>
` + "    \n" + `    <param><value><string>d.priority.set=3</string></value></param>
  </params>
</methodCall>`,
			wantQuery: true,
		},
		{
			name:      "arrs load.raw_start default with dot and repeated slashes",
			profile:   Arrs,
			body:      loadBody("load.raw_start", "ZDRlNGY=", "d.custom1.set=tv", `d.directory.set="/data//downloads/."`, "d.priority.set=1"),
			want:      loadBody("load.raw_start", "ZDRlNGY=", "d.custom1.set=tv", "d.priority.set=1"),
			wantQuery: true,
		},
		{
			name:      "flood load.throw quoted default",
			profile:   Flood,
			body:      loadBody("load.throw", testURL, `d.custom1.set="tv"`, `d.directory.set="/data/downloads"`),
			want:      loadBody("load.throw", testURL, `d.custom1.set="tv"`),
			wantQuery: true,
		},
		{
			name:      "flood load.start_throw unquoted default with dotdot",
			profile:   Flood,
			body:      loadBody("load.start_throw", testURL, `d.directory.set=/data/downloads/x/..`, `d.connection_seed.set=initial_seed`),
			want:      loadBody("load.start_throw", testURL, `d.connection_seed.set=initial_seed`),
			wantQuery: true,
		},
		{
			name:      "load with a default and a child keeps only the child",
			profile:   Arrs,
			body:      loadBody("load.start", testURL, "d.directory.set=/data/downloads/", "d.directory.set=/data/downloads/tv", "d.custom1.set=tv"),
			want:      loadBody("load.start", testURL, "d.directory.set=/data/downloads/tv", "d.custom1.set=tv"),
			wantQuery: true,
		},
		{
			name:      "load with whitespace around equals still matches",
			profile:   Arrs,
			body:      loadBody("load.start", testURL, `d.directory.set = "/data/downloads"`, "d.custom1.set=tv"),
			want:      loadBody("load.start", testURL, "d.custom1.set=tv"),
			wantQuery: true,
		},
		{
			name:      "flood multicall load.start drops only its argument",
			profile:   Flood,
			body:      `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` + multicallEntry("d.open", testHash) + multicallEntry("load.start", "", testURL, `d.directory.set="/data/downloads"`, `d.custom1.set="tv"`) + multicallEntry("d.start", testHash) + `</data></array></value></param></params></methodCall>`,
			want:      `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` + multicallEntry("d.open", testHash) + multicallEntry("load.start", "", testURL, `d.custom1.set="tv"`) + multicallEntry("d.start", testHash) + `</data></array></value></param></params></methodCall>`,
			wantQuery: true,
		},
		{
			name:      "load raw with child and pretty layout is byte-exact",
			profile:   Arrs,
			body:      "<methodCall>\n  <methodName>load.raw</methodName>\n  <params>\n    <param><value><string></string></value></param>\n    <param><value><base64>ZDRlNGY=</base64></value></param>\n    <param><value><string>d.directory.set=\"/data/downloads/tv\"</string></value></param>\n  </params>\n</methodCall>",
			want:      "<methodCall>\n  <methodName>load.raw</methodName>\n  <params>\n    <param><value><string></string></value></param>\n    <param><value><base64>ZDRlNGY=</base64></value></param>\n    <param><value><string>d.directory.set=\"/data/downloads/tv\"</string></value></param>\n  </params>\n</methodCall>",
			wantQuery: true,
		},
		{
			name:      "directory_base.set is untouched",
			profile:   Arrs,
			body:      loadBody("load.raw", "ZDRlNGY=", `d.directory_base.set="/data/downloads"`),
			want:      loadBody("load.raw", "ZDRlNGY=", `d.directory_base.set="/data/downloads"`),
			wantQuery: false,
		},
		{
			name:      "direct directory set on an existing torrent is untouched",
			profile:   Flood,
			body:      `<methodCall><methodName>d.directory.set</methodName><params><param><value><string>` + testHash + `</string></value></param><param><value><string>/data/downloads</string></value></param></params></methodCall>`,
			want:      `<methodCall><methodName>d.directory.set</methodName><params><param><value><string>` + testHash + `</string></value></param><param><value><string>/data/downloads</string></value></param></params></methodCall>`,
			wantQuery: false,
		},
		{
			name:      "direct move inside a multicall is untouched",
			profile:   Flood,
			body:      `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` + multicallEntry("d.directory.set", testHash, "/data/downloads") + `</data></array></value></param></params></methodCall>`,
			want:      `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` + multicallEntry("d.directory.set", testHash, "/data/downloads") + `</data></array></value></param></params></methodCall>`,
			wantQuery: false,
		},
		{
			name:      "child directory is untouched",
			profile:   Arrs,
			body:      loadBody("load.start", testURL, `d.directory.set="/data/downloads/tv"`),
			want:      loadBody("load.start", testURL, `d.directory.set="/data/downloads/tv"`),
			wantQuery: true,
		},
		{
			name:      "parent directory is untouched",
			profile:   Arrs,
			body:      loadBody("load.start", testURL, `d.directory.set="/data/downloads/.."`),
			want:      loadBody("load.start", testURL, `d.directory.set="/data/downloads/.."`),
			wantQuery: true,
		},
		{
			name:      "prefix directory is untouched",
			profile:   Arrs,
			body:      loadBody("load.start", testURL, `d.directory.set="/data/downloadsx"`),
			want:      loadBody("load.start", testURL, `d.directory.set="/data/downloadsx"`),
			wantQuery: true,
		},
		{
			name:      "relative directory is untouched",
			profile:   Arrs,
			body:      loadBody("load.start", testURL, `d.directory.set="data/downloads"`),
			want:      loadBody("load.start", testURL, `d.directory.set="data/downloads"`),
			wantQuery: true,
		},
		{
			name:      "toolbox load.raw_verbose is unchanged",
			profile:   Toolbox,
			body:      loadBody("load.raw_verbose", "ZDRlNGY=", `d.directory.set="/data/downloads"`),
			want:      loadBody("load.raw_verbose", "ZDRlNGY=", `d.directory.set="/data/downloads"`),
			wantQuery: false,
		},
		{
			name:      "toolbox load.verbose is unchanged",
			profile:   Toolbox,
			body:      loadBody("load.verbose", "ZDRlNGY=", `d.directory.set="/data/downloads"`),
			want:      loadBody("load.verbose", "ZDRlNGY=", `d.directory.set="/data/downloads"`),
			wantQuery: false,
		},
		{
			name:      "toolbox multicall load.raw_verbose is unchanged",
			profile:   Toolbox,
			body:      `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` + multicallEntry("load.raw_verbose", "", "ZDRlNGY=", `d.directory.set="/data/downloads"`) + `</data></array></value></param></params></methodCall>`,
			want:      `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` + multicallEntry("load.raw_verbose", "", "ZDRlNGY=", `d.directory.set="/data/downloads"`) + `</data></array></value></param></params></methodCall>`,
			wantQuery: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := newFakeRPC(t, answerByMethod(defaultFramed("/data/downloads"), okFramed()))
			f, _ := newFilter(t, rpc.socket(), 0)
			rec := post(t, f.handler(profileFor(tc.profile)), tc.body)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ok") {
				t.Fatalf("status = %d, body = %q, want the daemon's answer", rec.Code, rec.Body.String())
			}
			bodies := rpc.recordedBodies()
			wantRequests := 1
			if tc.wantQuery {
				wantRequests = 2
			}
			if len(bodies) != wantRequests {
				t.Fatalf("the socket saw %d requests, want %d: %s", len(bodies), wantRequests, dumpRequests(bodies))
			}
			if tc.wantQuery && !bytes.Contains(bodies[0], []byte("<methodName>directory.default</methodName>")) {
				t.Errorf("first request = %s, want directory.default", bodies[0])
			}
			got := bodies[len(bodies)-1]
			if string(got) != tc.want {
				t.Errorf("forwarded body =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// TestEveryLoadFormDropsTheDefault covers each allowed load name and each path
// spelling the brief names, in both quoted and unquoted forms, with the daemon's
// default read from the socket.
func TestEveryLoadFormDropsTheDefault(t *testing.T) {
	forms := []string{
		"/data/downloads",
		"/data/downloads/",
		"/data//downloads",
		"/data/downloads/.",
		"/data/downloads/x/..",
	}
	methods := map[Profile][]string{
		Arrs:  {"load.start", "load.normal", "load.raw", "load.raw_start"},
		Flood: {"load.start", "load.normal", "load.raw", "load.raw_start", "load.throw", "load.start_throw"},
	}
	for _, p := range []Profile{Arrs, Flood} {
		for _, method := range methods[p] {
			for _, form := range forms {
				for _, quoted := range []bool{false, true} {
					name := fmt.Sprintf("%s/%s/%s/quoted=%v", p, method, form, quoted)
					t.Run(name, func(t *testing.T) {
						command := "d.directory.set=" + form
						if quoted {
							command = `d.directory.set="` + form + `"`
						}
						body := loadBody(method, testURL, "d.custom1.set=tv", command, "d.directory_base.set=/data/downloads/tv")
						want := loadBody(method, testURL, "d.custom1.set=tv", "d.directory_base.set=/data/downloads/tv")
						rpc := newFakeRPC(t, answerByMethod(defaultFramed("/data/downloads"), okFramed()))
						f, _ := newFilter(t, rpc.socket(), 0)
						rec := post(t, f.handler(profileFor(p)), body)
						if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ok") {
							t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
						}
						bodies := rpc.recordedBodies()
						if len(bodies) != 2 || string(bodies[1]) != want {
							t.Fatalf("forwarded %s, want %s", dumpRequests(bodies), want)
						}
					})
				}
			}
		}
	}
}

// The default comes from the daemon's own getter, not a constant in the filter.
func TestDefaultDirectoryComesFromTheDaemon(t *testing.T) {
	custom := "/srv/media/incoming"
	rpc := newFakeRPC(t, answerByMethod(defaultFramed(custom), okFramed()))
	f, _ := newFilter(t, rpc.socket(), 0)

	matching := loadBody("load.start", testURL, "d.directory.set="+custom)
	rec := post(t, f.handler(profileFor(Arrs)), matching)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	bodies := rpc.recordedBodies()
	if len(bodies) != 2 || string(bodies[1]) != loadBody("load.start", testURL) {
		t.Fatalf("custom default was not dropped: %s", dumpRequests(bodies))
	}

	other := loadBody("load.start", testURL, "d.directory.set=/data/downloads")
	rec = post(t, f.handler(profileFor(Arrs)), other)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	bodies = rpc.recordedBodies()
	if len(bodies) != 4 || string(bodies[3]) != other {
		t.Fatalf("the hard-coded /data/downloads was dropped with default %q: %s", custom, dumpRequests(bodies))
	}
}

// TestDefaultDirectoryReadFailureForwardsUnchanged covers fault, malformed,
// empty and socket errors: each forwards the caller's own bytes and still
// returns the daemon's answer.
func TestDefaultDirectoryReadFailureForwardsUnchanged(t *testing.T) {
	body := loadBody("load.start", testURL, "d.directory.set=/data/downloads", "d.custom1.set=tv")
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"fault", scgiResponse([]byte(faultResponse(faultRefused, "no such command")))},
		{"malformed XML", scgiResponse([]byte("<methodResponse><params>"))},
		{"empty answer", scgiResponse([]byte(""))},
		{"empty string", scgiResponse([]byte(`<methodResponse><params><param><value><string></string></value></param></params></methodResponse>`))},
		{"not a string", scgiResponse([]byte(`<methodResponse><params><param><value><int>7</int></value></param></params></methodResponse>`))},
		{"no param", scgiResponse([]byte(`<methodResponse><params></params></methodResponse>`))},
		{"socket closed before an answer", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := newFakeRPC(t, answerByMethod(tc.query, okFramed()))
			f, _ := newFilter(t, rpc.socket(), 0)
			rec := post(t, f.handler(profileFor(Arrs)), body)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ok") {
				t.Fatalf("status = %d, body = %q, want the daemon's answer", rec.Code, rec.Body.String())
			}
			bodies := rpc.recordedBodies()
			if len(bodies) != 2 {
				t.Fatalf("the socket saw %d requests, want the query and the original: %s", len(bodies), dumpRequests(bodies))
			}
			if string(bodies[1]) != body {
				t.Errorf("forwarded body = %s, want the original %s", bodies[1], body)
			}
		})
	}
}

func TestDefaultDirectoryTimeoutForwardsUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rpc.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				body, err := readSCGIRequest(bufio.NewReader(c), 1<<20)
				if err != nil {
					return
				}
				if bytes.Contains(body, []byte("<methodName>directory.default</methodName>")) {
					<-stop
					return
				}
				_, _ = io.WriteString(c, okFramed())
			}(conn)
		}
	}()
	t.Cleanup(func() {
		close(stop)
		ln.Close()
		wg.Wait()
	})

	log := &testLog{}
	f, err := New(Options{Socket: path, Log: log, Timeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	body := loadBody("load.start", testURL, "d.directory.set=/data/downloads")
	rec := post(t, f.handler(profileFor(Arrs)), body)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ok") {
		t.Fatalf("status = %d, body = %q, want the original request forwarded after the timeout", rec.Code, rec.Body.String())
	}
}

// The listener's own default query is the same filter call over SCGI.
func TestSCGIListenerDropsTheDefaultDirectory(t *testing.T) {
	rpc := newFakeRPC(t, answerByMethod(defaultFramed("/data/downloads"), okFramed()))
	_, addr := newSCGI(t, rpc.socket())
	body := loadBody("load.raw", "ZDRlNGY=", `d.directory.set="/data/downloads/"`, `d.custom1.set="tv"`)
	got := scgiAnswer(t, addr, scgiFrame(body))
	if !strings.HasPrefix(got, "Status: 200") || !strings.Contains(scgiBody(got), "ok") {
		t.Fatalf("answer = %q, want the daemon's header and body", got)
	}
	bodies := rpc.recordedBodies()
	want := loadBody("load.raw", "ZDRlNGY=", `d.custom1.set="tv"`)
	if len(bodies) != 2 || string(bodies[1]) != want {
		t.Fatalf("forwarded %s, want %s", dumpRequests(bodies), want)
	}
}

// The SCGI door fails open the same way when the daemon cannot answer the default
// query.
func TestSCGIListenerDefaultFailureForwardsUnchanged(t *testing.T) {
	rpc := newFakeRPC(t, answerByMethod(scgiResponse([]byte(faultResponse(faultRefused, "no"))), okFramed()))
	_, addr := newSCGI(t, rpc.socket())
	body := loadBody("load.raw", "ZDRlNGY=", `d.directory.set="/data/downloads"`, `d.custom1.set="tv"`)
	got := scgiAnswer(t, addr, scgiFrame(body))
	if !strings.HasPrefix(got, "Status: 200") || !strings.Contains(scgiBody(got), "ok") {
		t.Fatalf("answer = %q, want the daemon's header and body", got)
	}
	bodies := rpc.recordedBodies()
	if len(bodies) != 2 || string(bodies[1]) != body {
		t.Fatalf("forwarded %s, want the original %s", dumpRequests(bodies), body)
	}
}

// A request the original policy refuses is refused before any daemon query or
// rewrite.
func TestDeniedLoadIsNotRewrittenOrQueried(t *testing.T) {
	rpc := newFakeRPC(t, answerByMethod(defaultFramed("/data/downloads"), okFramed()))
	f, log := newFilter(t, rpc.socket(), 0)
	body := loadBody("load.start", testURL, "d.directory.set=/data/downloads", "execute.capture=cat,/etc/passwd")
	rec := post(t, f.handler(profileFor(Arrs)), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<fault>") {
		t.Fatalf("body = %q, want a refusal", rec.Body.String())
	}
	if got := len(rpc.recordedBodies()); got != 0 {
		t.Fatalf("the socket saw %d requests, want none (including no directory.default query)", got)
	}
	if !strings.Contains(log.String(), "execute.capture") {
		t.Errorf("log = %q, want the denied command named", log.String())
	}
}

// A rewrite never bypasses the allow-list: the rewritten call is parsed and
// permitted again, and a policy that would refuse it gets the refusal.
func TestRewrittenCallIsPermittedAgain(t *testing.T) {
	rpc := newFakeRPC(t, answerByMethod(defaultFramed("/data/downloads"), okFramed()))
	f, _ := newFilter(t, rpc.socket(), 0)
	p := profileFor(Arrs)
	body := loadBody("load.start", testURL, "d.directory.set=/data/downloads", "d.custom1.set=tv")
	c, err := parseRequest(strings.NewReader(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := p.permit(c); err != nil {
		t.Fatalf("the original call should be permitted: %v", err)
	}
	checked := 0
	permit := func(c *call) error {
		checked++
		if len(c.params) != 3 {
			t.Errorf("the re-checked call holds %d params, want the directory argument gone", len(c.params))
		}
		return newRefused(c.method)
	}
	_, err = f.rewriteDefaultDirectoryWith(context.Background(), p, c, []byte(body), permit)
	if err == nil {
		t.Fatal("the rewritten call was forwarded although the profile refused it")
	}
	if checked != 1 {
		t.Errorf("the rewritten call was permitted %d times, want once", checked)
	}
	if !strings.Contains(err.Error(), "load.start") {
		t.Errorf("error = %q, want it to name load.start", err)
	}
}

func multicallEntry(method string, params ...string) string {
	var b strings.Builder
	b.WriteString(`<value><struct><member><name>methodName</name><value><string>` + method + `</string></value></member>`)
	if len(params) > 0 {
		b.WriteString(`<member><name>params</name><value><array><data>`)
		for _, p := range params {
			b.WriteString(xmlValue(p))
		}
		b.WriteString(`</data></array></value></member>`)
	}
	b.WriteString(`</struct></value>`)
	return b.String()
}

func dumpRequests(bodies [][]byte) string {
	var b strings.Builder
	for i, body := range bodies {
		fmt.Fprintf(&b, "\n[%d] %s", i, body)
	}
	return b.String()
}
