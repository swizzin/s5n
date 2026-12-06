package rpcfilter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRPC is an rTorrent SCGI socket: it reads the netstring header and body the
// filter writes, answers with the header block rTorrent's own task writes
// (src/rpc/scgi_task.h:47-49 at v0.16.29), and keeps what it saw so a test can
// prove a denied request never arrived.
type fakeRPC struct {
	t        *testing.T
	ln       net.Listener
	answer   func(body []byte) string
	mu       sync.Mutex
	headers  []string
	bodies   [][]byte
	count    int
	done     chan struct{}
	serveErr chan error
}

func newFakeRPC(t *testing.T, answer func(body []byte) string) *fakeRPC {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rpc.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeRPC{t: t, ln: ln, answer: answer, done: make(chan struct{}), serveErr: make(chan error, 1)}
	if answer == nil {
		f.answer = func(body []byte) string { return scgiResponse(body) }
	}
	go f.serve()
	t.Cleanup(func() {
		ln.Close()
		<-f.done
	})
	return f
}

func (f *fakeRPC) socket() string { return f.ln.Addr().String() }

func (f *fakeRPC) serve() {
	defer close(f.done)
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.handle(conn)
	}
}

func (f *fakeRPC) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)

	// netstring: <length>:<header>,
	size, err := br.ReadString(':')
	if err != nil {
		f.serveErr <- fmt.Errorf("readnetstring: %w", err)
		return
	}
	n, err := strconv.Atoi(strings.TrimSuffix(size, ":"))
	if err != nil {
		f.serveErr <- fmt.Errorf("bad netstring length %q: %w", size, err)
		return
	}
	header := make([]byte, n)
	if _, err := io.ReadFull(br, header); err != nil {
		f.serveErr <- fmt.Errorf("read header: %w", err)
		return
	}
	if b, err := br.ReadByte(); err != nil || b != ',' {
		f.serveErr <- fmt.Errorf("header does not end in ',': %q %v", b, err)
		return
	}

	contentLength := -1
	fields := strings.Split(string(header), "\x00")
	if len(fields) == 0 || fields[0] != "CONTENT_LENGTH" {
		f.serveErr <- fmt.Errorf("header does not start with CONTENT_LENGTH: %q", header)
		return
	}
	if len(fields) > 1 {
		contentLength, err = strconv.Atoi(fields[1])
		if err != nil {
			f.serveErr <- fmt.Errorf("bad CONTENT_LENGTH %q: %w", fields[1], err)
			return
		}
	}

	body := make([]byte, contentLength)
	if _, err := io.ReadFull(br, body); err != nil {
		f.serveErr <- fmt.Errorf("read body: %w", err)
		return
	}

	f.mu.Lock()
	f.count++
	f.headers = append(f.headers, string(header))
	f.bodies = append(f.bodies, body)
	f.mu.Unlock()

	_, _ = io.WriteString(conn, f.answer(body))
}

// seen reports how many requests reached the socket, and the last header and body.
func (f *fakeRPC) seen() (int, string, []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.count == 0 {
		return 0, "", nil
	}
	return f.count, f.headers[f.count-1], f.bodies[f.count-1]
}

// scgiResponse is the answer rTorrent writes: an HTTP-shaped header with Status
// instead of a status line, then the body.
func scgiResponse(body []byte) string {
	return "Status: 200 OK\r\nContent-Type: text/xml\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + string(body)
}

type testLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *testLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *testLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func newFilter(t *testing.T, socket string, maxBody int64) (*Filter, *testLog) {
	t.Helper()
	log := &testLog{}
	f, err := New(Options{Socket: socket, MaxBody: maxBody, Log: log, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return f, log
}

func post(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/RPC2", strings.NewReader(body))
	req.RemoteAddr = "192.0.2.9:4321"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// faultBody decodes the answer a client gets for a refused call, so a test
// proves it is an XML-RPC fault rather than a string that looks like one.
type faultBody struct {
	Fault struct {
		Value struct {
			Members []struct {
				Name  string `xml:"name"`
				Value struct {
					Int    *int    `xml:"int"`
					String *string `xml:"string"`
				} `xml:"value"`
			} `xml:"struct>member"`
		} `xml:"value"`
	} `xml:"fault"`
}

func decodeFault(t *testing.T, body string) (int, string) {
	t.Helper()
	var f faultBody
	if err := xml.Unmarshal([]byte(body), &f); err != nil {
		t.Fatalf("the answer is not XML: %v (%q)", err, body)
	}
	var code int
	var message string
	for _, m := range f.Fault.Value.Members {
		switch m.Name {
		case "faultCode":
			if m.Value.Int == nil {
				t.Fatalf("faultCode is not an int: %q", body)
			}
			code = *m.Value.Int
		case "faultString":
			if m.Value.String == nil {
				t.Fatalf("faultString is not a string: %q", body)
			}
			message = *m.Value.String
		}
	}
	if code == 0 || message == "" {
		t.Fatalf("the answer carries no fault: %q", body)
	}
	return code, message
}

const versionCall = `<?xml version="1.0"?><methodCall><methodName>system.client_version</methodName><params></params></methodCall>`

// TestAnAllowedRequestReachesTheSocketAndItsAnswerComesBack is the whole path:
// the request goes out as the bytes the caller sent, and rTorrent's own header
// block becomes an HTTP answer.
func TestAnAllowedRequestReachesTheSocketAndItsAnswerComesBack(t *testing.T) {
	rpc := newFakeRPC(t, func(body []byte) string {
		return scgiResponse([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><string>0.16.29</string></value></param></params></methodResponse>`))
	})
	f, _ := newFilter(t, rpc.socket(), 0)

	rec := post(t, f.handler(profileFor(Arrs)), versionCall)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/xml" {
		t.Errorf("Content-Type = %q, want text/xml", got)
	}
	if !strings.Contains(rec.Body.String(), "0.16.29") {
		t.Errorf("body = %q, want rTorrent's answer", rec.Body.String())
	}

	count, header, body := rpc.seen()
	if count != 1 {
		t.Fatalf("the socket saw %d requests, want 1", count)
	}
	if string(body) != versionCall {
		t.Errorf("forwarded body = %q, want the caller's own bytes", body)
	}
	// rTorrent reads the header as NUL-terminated pairs and insists on
	// CONTENT_LENGTH first (src/rpc/scgi_task.cc:139-156 at v0.16.29).
	if !strings.HasPrefix(header, "CONTENT_LENGTH\x00"+strconv.Itoa(len(versionCall))+"\x00") {
		t.Errorf("header = %q, want CONTENT_LENGTH first", header)
	}
	for _, want := range []string{"SCGI\x001\x00", "REQUEST_METHOD\x00POST\x00", "REQUEST_URI\x00/RPC2\x00"} {
		if !strings.Contains(header, want) {
			t.Errorf("header = %q, want it to hold %q", header, want)
		}
	}
}

// TestADeniedRequestNeverReachesTheSocket is the contract's security sentence:
// nothing is forwarded, the caller gets an XML-RPC fault, and one line names the
// profile, the caller and the method it tried.
func TestADeniedRequestNeverReachesTheSocket(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, log := newFilter(t, rpc.socket(), 0)

	body := `<methodCall><methodName>execute.throw</methodName><params>` +
		`<param><value><string></string></value></param>` +
		`<param><value><string>sh</string></value></param>` +
		`<param><value><string>-c</string></value></param>` +
		`<param><value><string>id</string></value></param>` +
		`</params></methodCall>`
	rec := post(t, f.handler(profileFor(Arrs)), body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	code, message := decodeFault(t, rec.Body.String())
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
	for _, want := range []string{"arrs", "192.0.2.9:4321", "execute.throw"} {
		if !strings.Contains(line, want) {
			t.Errorf("log = %q, want it to hold %q", line, want)
		}
	}
	for _, secret := range []string{"sh", "-c", "id", "methodCall"} {
		if strings.Contains(line, secret) {
			t.Errorf("log = %q, want no part of the body", line)
		}
	}
}

// TestOneDeniedCallDeniesTheMulticall rounds out the sentence above: a request
// is forwarded only if every call in it is allowed.
func TestOneDeniedCallDeniesTheMulticall(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, log := newFilter(t, rpc.socket(), 0)

	body := `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` +
		`<value><struct><member><name>methodName</name><value><string>d.name</string></value></member>` +
		`<member><name>params</name><value><array><data><value><string>` + testHash + `</string></value></data></array></value></member></struct></value>` +
		`<value><struct><member><name>methodName</name><value><string>execute.throw</string></value></member></struct></value>` +
		`</data></array></value></param></params></methodCall>`
	rec := post(t, f.handler(profileFor(Toolbox)), body)

	if !strings.Contains(rec.Body.String(), "execute.throw") {
		t.Errorf("body = %q, want a fault naming the denied call", rec.Body.String())
	}
	if count, _, _ := rpc.seen(); count != 0 {
		t.Fatalf("the socket saw %d requests, want none", count)
	}
	if !strings.Contains(log.String(), "execute.throw") {
		t.Errorf("log = %q, want the denied call named", log.String())
	}
}

// TestEachListenerAnswersItsOwnProfile is the contract's other half: callers are
// told apart by the port they reached, so the same bytes are refused on one
// listener and forwarded on the other.
func TestEachListenerAnswersItsOwnProfile(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, _ := newFilter(t, rpc.socket(), 0)

	// pyrosimple calls d.start with the hash as the call's only parameter, which
	// rTorrent reads as its target (torrent/rtorrent.py:258-260, rpc_manager.cc:31-39).
	body := `<methodCall><methodName>d.start</methodName><params>` +
		`<param><value><string>` + testHash + `</string></value></param>` +
		`</params></methodCall>`

	arrs := post(t, f.handler(profileFor(Arrs)), body)
	if !strings.Contains(arrs.Body.String(), "<fault>") {
		t.Errorf("the arrs listener forwarded d.start: %q", arrs.Body.String())
	}
	if count, _, _ := rpc.seen(); count != 0 {
		t.Fatalf("the socket saw %d requests after the arrs call, want none", count)
	}

	tb := post(t, f.handler(profileFor(Toolbox)), body)
	if strings.Contains(tb.Body.String(), "<fault>") {
		t.Errorf("the toolbox listener refused d.start: %q", tb.Body.String())
	}
	if count, _, _ := rpc.seen(); count != 1 {
		t.Fatalf("the socket saw %d requests after the toolbox call, want 1", count)
	}
}

func TestTheHTTPLayerAnswersItsOwnPaths(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, _ := newFilter(t, rpc.socket(), 0)
	h := f.handler(profileFor(Arrs))

	for _, tc := range []struct {
		name, method, path string
		status             int
		allow              string
	}{
		{"another method on RPC2", http.MethodGet, "/RPC2", http.StatusMethodNotAllowed, "POST"},
		{"another method on healthz", http.MethodPost, "/healthz", http.StatusMethodNotAllowed, "GET, HEAD"},
		{"a path nobody serves", http.MethodGet, "/", http.StatusNotFound, ""},
		{"a path that is not RPC2", http.MethodPost, "/RPC2/extra", http.StatusNotFound, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d", rec.Code, tc.status)
			}
			if tc.allow != "" && rec.Header().Get("Allow") != tc.allow {
				t.Errorf("Allow = %q, want %q", rec.Header().Get("Allow"), tc.allow)
			}
		})
	}
}

func TestHealthzIsWhetherTheSocketOpens(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, _ := newFilter(t, rpc.socket(), 0)
	h := f.handler(profileFor(Arrs))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if count, _, _ := rpc.seen(); count != 0 {
		t.Fatalf("healthz made %d RPC calls, want none", count)
	}

	gone, err := New(Options{Socket: filepath.Join(t.TempDir(), "nothing.sock"), Log: &testLog{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec = httptest.NewRecorder()
	gone.handler(profileFor(Arrs)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d with no socket, want 503", rec.Code)
	}
}

func TestABodyOverTheLimitIsRefusedBeforeItIsRead(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, _ := newFilter(t, rpc.socket(), 64)
	h := f.handler(profileFor(Arrs))

	big := strings.Replace(versionCall, "system.client_version", strings.Repeat("x", 128), 1)
	rec := post(t, h, big)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d, want 413", rec.Code)
	}
	if count, _, _ := rpc.seen(); count != 0 {
		t.Fatalf("the socket saw %d requests, want none", count)
	}

	// A body with no Content-Length is cut off at the same limit.
	req := httptest.NewRequest(http.MethodPost, "/RPC2", io.NopCloser(strings.NewReader(big)))
	req.ContentLength = -1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d without a length, want 413", rec.Code)
	}
}

func TestAnUnreadableRequestIsAFaultAndNeverABodyInTheLog(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, log := newFilter(t, rpc.socket(), 0)

	secret := "s3cr3t-token"
	body := `<!DOCTYPE methodCall [<!ENTITY x "` + secret + `">]><methodCall><methodName>x</methodName></methodCall>`
	rec := post(t, f.handler(profileFor(Arrs)), body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<fault>") {
		t.Errorf("body = %q, want a fault", rec.Body.String())
	}
	if strings.Contains(log.String(), secret) || strings.Contains(rec.Body.String(), secret) {
		t.Errorf("the refused body reached the log or the answer: log %q body %q", log.String(), rec.Body.String())
	}
	if count, _, _ := rpc.seen(); count != 0 {
		t.Fatalf("the socket saw %d requests, want none", count)
	}
}

// TestATruncatedBodyIsAFault covers a body cut short by the caller: the filter
// cannot parse it, so it forwards nothing and says so in the shape a client
// already handles.
func TestATruncatedBodyIsAFault(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, _ := newFilter(t, rpc.socket(), 0)

	cut := versionCall[:len(versionCall)-12]
	req := httptest.NewRequest(http.MethodPost, "/RPC2", io.NopCloser(strings.NewReader(cut)))
	req.ContentLength = int64(len(versionCall))
	rec := httptest.NewRecorder()
	f.handler(profileFor(Arrs)).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<fault>") {
		t.Errorf("status = %d, body = %q, want 200 and a fault", rec.Code, rec.Body.String())
	}
	if count, _, _ := rpc.seen(); count != 0 {
		t.Fatalf("the socket saw %d requests, want none", count)
	}
}

func TestASocketThatDoesNotAnswerIsAGatewayError(t *testing.T) {
	f, err := New(Options{Socket: filepath.Join(t.TempDir(), "nothing.sock"), Timeout: time.Second, Log: &testLog{}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := post(t, f.handler(profileFor(Arrs)), versionCall)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rec.Code)
	}
}

func TestASocketAnswerWithoutALengthIsRefused(t *testing.T) {
	rpc := newFakeRPC(t, func(body []byte) string {
		return "Status: 200 OK\r\nContent-Type: text/xml\r\n\r\nnope"
	})
	f, _ := newFilter(t, rpc.socket(), 0)
	rec := post(t, f.handler(profileFor(Arrs)), versionCall)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", rec.Code)
	}
}

// TestServeBindsItsListenersAndStops proves the one command the chart runs: each
// --listen address answers its own profile, and a cancelled context closes them.
func TestServeBindsItsListenersAndStops(t *testing.T) {
	rpc := newFakeRPC(t, nil)
	f, err := New(Options{
		Socket:    rpc.socket(),
		Listeners: []Listener{{Profile: Arrs, Addr: "127.0.0.1:0"}},
		Timeout:   time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Serve(ctx) }()
	t.Cleanup(cancel)

	deadline := time.Now().Add(5 * time.Second)
	for f.addr(Arrs) == "" {
		if time.Now().After(deadline) {
			t.Fatal("Serve bound no address")
		}
		time.Sleep(time.Millisecond)
	}
	addr := f.addr(Arrs)
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve returned %v, want nil after a cancel", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop after its context was cancelled")
	}
}

func TestNewRefusesWhatItCannotServe(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts Options
		want string
	}{
		{"no socket", Options{}, "socket"},
		{"an unknown profile", Options{Socket: "/x", Listeners: []Listener{{Profile: "arrs ", Addr: ":1"}}}, "profile"},
		{"a profile twice", Options{Socket: "/x", Listeners: []Listener{{Profile: Arrs, Addr: ":1"}, {Profile: Arrs, Addr: ":2"}}}, "twice"},
		{"an address nobody gave", Options{Socket: "/x", Listeners: []Listener{{Profile: Arrs}}}, "address"},
		{"a body larger than rTorrent reads", Options{Socket: "/x", Listeners: []Listener{{Profile: Arrs, Addr: ":1"}}, MaxBody: maxForwardBody + 1}, "64 MiB"},
		{"a negative body limit", Options{Socket: "/x", Listeners: []Listener{{Profile: Arrs, Addr: ":1"}}, MaxBody: -1}, "body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.opts)
			if err == nil {
				t.Fatal("New accepted it")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to name %q", err, tc.want)
			}
		})
	}
}
