package rpcfilter

// The SCGI listener is the same filter in the daemon's own framing: Flood's
// rTorrent client writes a netstring, so the policy is applied to the same
// parsed request before anything is forwarded, and a refusal comes back as the
// daemon's own kind of fault.

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// startSCGI runs one SCGI listener through Serve and returns the address it bound.
func startSCGI(t *testing.T, f *Filter) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve returned %v after a cancel, want nil", err)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for f.addr(Flood) == "" {
		if time.Now().After(deadline) {
			t.Fatal("Serve bound no SCGI address")
		}
		time.Sleep(time.Millisecond)
	}
	return f.addr(Flood)
}

// newSCGI starts a filter whose only listener is the Flood profile over SCGI.
func newSCGI(t *testing.T, socket string) (*testLog, string) {
	t.Helper()
	log := &testLog{}
	f, err := New(Options{
		Socket:    socket,
		Listeners: []Listener{{Profile: Flood, Addr: "127.0.0.1:0", SCGI: true}},
		Log:       log,
		Timeout:   2 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return log, startSCGI(t, f)
}

// scgiFrame is what Flood's client writes (scgiUtil.ts at v4.16.4): the netstring
// header with CONTENT_LENGTH first, a comma, then the body.
func scgiFrame(body string) string {
	header := fmt.Sprintf("CONTENT_LENGTH\x00%d\x00SCGI\x001\x00REQUEST_METHOD\x00POST\x00"+
		"REQUEST_URI\x00/RPC2\x00CONTENT_TYPE\x00text/xml\x00", len(body))
	return fmt.Sprintf("%d:%s,%s", len(header), header, body)
}

// scgiAnswer sends raw bytes and returns everything the filter answered.
func scgiAnswer(t *testing.T, addr, raw string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatalf("write: %v", err)
	}
	// A malformed request can end where a comma should be: the half-close is the
	// caller's own end of it, not the body's.
	if cw, ok := conn.(*net.TCPConn); ok {
		_ = cw.CloseWrite()
	}
	data, err := io.ReadAll(conn)
	if err != nil && len(data) == 0 {
		t.Fatalf("read: %v", err)
	}
	return string(data)
}

// scgiBody is an answer's XML, with the header block rTorrent writes before it.
func scgiBody(answer string) string {
	i := strings.Index(answer, "\r\n\r\n")
	if i < 0 {
		return answer
	}
	return answer[i+4:]
}

func TestTheSCGIListenerForwardsAnAllowedCall(t *testing.T) {
	answer := `<?xml version="1.0"?><methodResponse><params><param><value><string>/config/.sessions</string></value></param></params></methodResponse>`
	rpc := newFakeRPC(t, func([]byte) string { return scgiResponse([]byte(answer)) })
	_, addr := newSCGI(t, rpc.socket())

	body := `<?xml version="1.0"?><methodCall><methodName>session.path</methodName><params><param><value><string></string></value></param></params></methodCall>`
	got := scgiAnswer(t, addr, scgiFrame(body))
	if !strings.HasPrefix(got, "Status: 200") || !strings.Contains(got, "Content-Type: text/xml") {
		t.Fatalf("the answer is not the daemon's header block: %q", got)
	}
	if scgiBody(got) != answer {
		t.Fatalf("body = %q, want the socket's own answer", scgiBody(got))
	}
	count, _, seen := rpc.seen()
	if count != 1 || string(seen) != body {
		t.Fatalf("the socket saw %d requests (%q), want the caller's own bytes", count, seen)
	}
}

// TestTheSCGIListenerRefusesExecute is the reason the listener exists: Flood's
// own door carries the same policy, so a caller cannot run a shell through it.
func TestTheSCGIListenerRefusesExecute(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	log, addr := newSCGI(t, rpc.socket())

	body := `<methodCall><methodName>execute.throw</methodName><params>` +
		`<param><value><string></string></value></param>` +
		`<param><value><string>sh</string></value></param>` +
		`<param><value><string>-c</string></value></param>` +
		`<param><value><string>touch /data/pwned</string></value></param>` +
		`</params></methodCall>`
	got := scgiAnswer(t, addr, scgiFrame(body))
	code, message := decodeFault(t, scgiBody(got))
	if code != faultRefused {
		t.Errorf("fault code = %d, want %d", code, faultRefused)
	}
	if !strings.Contains(message, "execute.throw") {
		t.Errorf("fault string = %q, want it to name the method", message)
	}
	if count, _, _ := rpc.seen(); count != 0 {
		t.Fatalf("the socket saw %d requests, want none", count)
	}
	line := log.String()
	for _, want := range []string{"flood", "execute.throw"} {
		if !strings.Contains(line, want) {
			t.Errorf("log = %q, want it to hold %q", line, want)
		}
	}
	if strings.Contains(line, "touch") {
		t.Errorf("log = %q, want no part of the body", line)
	}
}

// TestTheSCGIFramingCarriesTheSameParser is the differential half: a body the
// HTTP listener refuses is refused here too, so the two transports cannot read
// one request two ways. Each body hides a command behind a shape rTorrent reads
// and a trusting parser would not.
func TestTheSCGIFramingCarriesTheSameParser(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	_, addr := newSCGI(t, rpc.socket())

	for _, tc := range []struct{ name, body string }{
		{
			name: "a namespaced method name",
			body: `<methodCall xmlns:a="urn:x"><a:methodName>execute.throw</a:methodName>` +
				`<methodName>session.path</methodName></methodCall>`,
		},
		{
			name: "a comment splitting the method name",
			body: `<methodCall><methodName>session.<!-- -->path</methodName></methodCall>`,
		},
		{
			name: "two method names, of which rTorrent runs the first",
			body: `<methodCall><methodName>execute.throw</methodName><methodName>session.path</methodName></methodCall>`,
		},
		{
			name: "two params, of which rTorrent reads the first",
			body: `<methodCall><methodName>d.multicall2</methodName><params><param><value><string>execute.capture=id</string></value></param></params><params></params></methodCall>`,
		},
		{
			name: "a multicall entry whose params come first",
			body: `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` +
				`<value><struct><member><name>params</name><value><array><data><value><string></string></value></data></array></value></member>` +
				`<member><name>methodName</name><value><string>execute.throw</string></value></member></struct></value>` +
				`</data></array></value></param></params></methodCall>`,
		},
		{
			name: "a DOCTYPE",
			body: `<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY e "x">]><methodCall><methodName>session.path</methodName></methodCall>`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The parser refuses most of these and the multicall reader the last:
			// what matters is that a fault comes back and nothing was forwarded.
			got := scgiAnswer(t, addr, scgiFrame(tc.body))
			decodeFault(t, scgiBody(got))
			if count, _, _ := rpc.seen(); count != 0 {
				t.Fatalf("the socket saw %d requests, want none", count)
			}
		})
	}

	// The listener still answers an allowed call after all of that.
	body := `<methodCall><methodName>session.path</methodName><params><param><value><string></string></value></param></params></methodCall>`
	got := scgiAnswer(t, addr, scgiFrame(body))
	if strings.Contains(got, "<fault>") {
		t.Fatalf("an allowed call after the refusals was refused: %q", got)
	}
	if count, _, _ := rpc.seen(); count != 1 {
		t.Fatalf("the socket saw %d requests, want 1", count)
	}
}

// TestTheSCGIListenerRefusesAHiddenCommandInALoad keeps the load rule on the
// SCGI door: a load runs every extra argument against the new torrent, so the
// name after the URL must be an allowed setter and its value must be plain.
func TestTheSCGIListenerRefusesAHiddenCommandInALoad(t *testing.T) {
	for _, tc := range []struct{ name, command string }{
		{"another command after the URL", "execute2=id"},
		{"a value rTorrent would expand", "d.custom1.set=$execute"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := newFakeRPC(t, nil)
			log, addr := newSCGI(t, rpc.socket())
			body := `<?xml version="1.0"?><methodCall><methodName>load.start_throw</methodName><params>` +
				`<param><value><string></string></value></param>` +
				`<param><value><string>magnet:?xt=urn:btih:` + testHash + `</string></value></param>` +
				`<param><value><string>` + tc.command + `</string></value></param>` +
				`</params></methodCall>`
			got := scgiAnswer(t, addr, scgiFrame(body))
			code, message := decodeFault(t, scgiBody(got))
			if code != faultRefused {
				t.Errorf("fault code = %d, want %d", code, faultRefused)
			}
			if message == "" {
				t.Error("the fault names nothing")
			}
			if count, _, _ := rpc.seen(); count != 0 {
				t.Fatalf("the socket saw %d requests, want none", count)
			}
			if !strings.Contains(log.String(), "flood") {
				t.Errorf("log = %q, want the profile named", log.String())
			}
		})
	}
}

// TestTheSCGIListenerIgnoresAConnectionThatSendsNothing: Flood's startup check opens
// the port and closes it without a byte. That is not a request, so nothing is logged
// and nothing is answered.
func TestTheSCGIListenerIgnoresAConnectionThatSendsNothing(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	log, addr := newSCGI(t, rpc.socket())

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if cw, ok := conn.(*net.TCPConn); ok {
		if err := cw.CloseWrite(); err != nil {
			t.Fatalf("close write: %v", err)
		}
	}
	data, err := io.ReadAll(conn)
	if err != nil && len(data) == 0 {
		t.Fatalf("read: %v", err)
	}
	if len(data) != 0 {
		t.Fatalf("the filter answered a connection that sent nothing: %q", data)
	}
	if line := log.String(); strings.Contains(line, "denied") {
		t.Fatalf("the filter logged a connection that sent nothing: %q", line)
	}
	if count, _, _ := rpc.seen(); count != 0 {
		t.Fatalf("the socket saw %d requests, want none", count)
	}
}

// A connection that sent a byte and closed is a request the filter cannot read: it
// is logged and refused as before.
func TestTheSCGIListenerRefusesARequestThatStopsMidFrame(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	log, addr := newSCGI(t, rpc.socket())

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "1"); err != nil {
		t.Fatalf("write: %v", err)
	}
	if cw, ok := conn.(*net.TCPConn); ok {
		_ = cw.CloseWrite()
	}
	data, err := io.ReadAll(conn)
	if err != nil && len(data) == 0 {
		t.Fatalf("read: %v", err)
	}
	code, _ := decodeFault(t, scgiBody(string(data)))
	if code != faultParse {
		t.Fatalf("fault code = %d, want %d", code, faultParse)
	}
	if line := log.String(); !strings.Contains(line, "denied: a request the filter cannot read") {
		t.Fatalf("log = %q, want the denial", line)
	}
}

// TestTheSCGIListenerRefusesWhatItCannotFrame caps what a caller can make the
// listener read before any XML is parsed.
func TestTheSCGIListenerRefusesWhatItCannotFrame(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{
			name: "a length that is not a number",
			raw:  "12x",
		},
		{
			name: "a header larger than the cap",
			raw:  "999999:",
		},
		{
			name: "a header that is not a netstring",
			raw:  strings.TrimSuffix(scgiFrame("x"), ",x"),
		},
		{
			name: "a header with no CONTENT_LENGTH",
			raw: func() string {
				header := "SCGI\x001\x00REQUEST_METHOD\x00GET\x00"
				return fmt.Sprintf("%d:%s,", len(header), header)
			}(),
		},
		{
			name: "a CONTENT_LENGTH that is not a length",
			raw: func() string {
				header := "CONTENT_LENGTH\x00many\x00SCGI\x001\x00"
				return fmt.Sprintf("%d:%s,", len(header), header)
			}(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := newFakeRPC(t, nil)
			_, addr := newSCGI(t, rpc.socket())
			got := scgiAnswer(t, addr, tc.raw)
			if scgiBody(got) == got {
				t.Fatalf("the filter answered no header block: %q", got)
			}
			code, _ := decodeFault(t, scgiBody(got))
			if code != faultParse {
				t.Errorf("fault code = %d, want %d", code, faultParse)
			}
			if count, _, _ := rpc.seen(); count != 0 {
				t.Fatalf("the socket saw %d requests, want none", count)
			}
		})
	}
}
