package rpcfilter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The XML-RPC fault codes the filter itself answers with, taken from the set
// rTorrent's own parser uses (src/rpc/xmlrpc_tinyxml2.cc:26-32 at v0.16.29). A
// refused request is not a missing method: rTorrent answers a command that
// refuses with the same code (:294-296).
const (
	faultParse   = -503
	faultRefused = -507
)

// maxHeaderBytes bounds one HTTP request's header block.
const maxHeaderBytes = 16 << 10

// Listener is one --listen value: the profile a port answers for, the address it
// answers on, and whether it speaks HTTP (/RPC2) or SCGI, which is the daemon's
// own framing and what Flood's rTorrent client writes.
type Listener struct {
	Profile Profile
	Addr    string
	// SCGI serves the same policy over the daemon's netstring protocol instead of
	// HTTP: SCGI in, one parsed and permitted request out to the socket.
	SCGI bool
}

// Options is what the command line hands the filter.
type Options struct {
	// Socket is the rTorrent SCGI socket an allowed request is forwarded to.
	Socket string
	// Listeners are the addresses to answer on, one per profile.
	Listeners []Listener
	// MaxBody is the largest request body the filter forwards. rTorrent refuses
	// a body over 64 MiB itself (src/rpc/scgi_task.h:20 at v0.16.29).
	MaxBody int64
	// Log is where a denial is written. nil writes to os.Stderr.
	Log io.Writer
	// Timeout is how long one round trip to the socket may take. 0 is 60s, the
	// deadline rTorrent closes a request at (src/rpc/scgi_task.h:21).
	Timeout time.Duration
}

// Filter is the filter's whole life: one rTorrent socket, and the HTTP servers
// that stand in front of it.
type Filter struct {
	opts  Options
	mu    sync.Mutex
	addrs map[Profile]string
}

// New checks an Options and builds the filter. Every refusal happens here, before
// a listener opens.
func New(o Options) (*Filter, error) {
	if o.Socket == "" {
		return nil, errors.New("rpc-filter: no socket: name the rTorrent SCGI socket to forward allowed requests to")
	}
	if o.MaxBody == 0 {
		o.MaxBody = defaultMaxBody
	}
	if o.MaxBody < 1 {
		return nil, fmt.Errorf("rpc-filter: --max-body %d: a body limit is a positive size", o.MaxBody)
	}
	if o.MaxBody > maxForwardBody {
		return nil, fmt.Errorf("rpc-filter: --max-body %s: rTorrent reads at most 64 MiB of one request", strconv.FormatInt(o.MaxBody, 10))
	}
	if o.Timeout == 0 {
		o.Timeout = requestTimeout
	}
	if o.Log == nil {
		o.Log = os.Stderr
	}
	seen := map[Profile]bool{}
	for _, l := range o.Listeners {
		if _, ok := profiles[l.Profile]; !ok {
			return nil, fmt.Errorf("rpc-filter: --listen %q: name one of these profiles: %v", string(l.Profile), Profiles())
		}
		if seen[l.Profile] {
			return nil, fmt.Errorf("rpc-filter: --listen %q twice: one address per profile", string(l.Profile))
		}
		if l.Addr == "" {
			return nil, fmt.Errorf("rpc-filter: --listen %q: no address", string(l.Profile))
		}
		seen[l.Profile] = true
	}
	return &Filter{opts: o, addrs: map[Profile]string{}}, nil
}

// addr is the address a profile's listener bound, once Serve has bound it.
func (f *Filter) addr(p Profile) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addrs[p]
}

func (f *Filter) logf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fmt.Fprintf(f.opts.Log, "rpc-filter: "+format+"\n", args...)
}

// Serve binds every listener and answers until ctx is cancelled.
func (f *Filter) Serve(ctx context.Context) error {
	if len(f.opts.Listeners) == 0 {
		return errors.New("rpc-filter: nothing to listen on: give at least one --listen <profile>=<address>")
	}
	var servers []*http.Server
	var conns []net.Listener
	stop := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, srv := range servers {
			_ = srv.Shutdown(shutdownCtx)
		}
		for _, ln := range conns {
			_ = ln.Close()
		}
	}

	errs := make(chan error, len(f.opts.Listeners))
	for _, l := range f.opts.Listeners {
		ln, err := net.Listen("tcp", l.Addr)
		if err != nil {
			stop()
			return fmt.Errorf("rpc-filter: listen on %s: %w", l.Addr, err)
		}
		p := profileFor(l.Profile)
		f.mu.Lock()
		f.addrs[l.Profile] = ln.Addr().String()
		f.mu.Unlock()
		if l.SCGI {
			conns = append(conns, ln)
			f.logf("%s listening on %s (SCGI), forwarding to %s", l.Profile, ln.Addr(), f.opts.Socket)
			go func() { errs <- f.serveSCGI(ln, p) }()
			continue
		}
		srv := &http.Server{
			Handler:           f.handler(p),
			ReadHeaderTimeout: 10 * time.Second,
			// A round trip carries its own deadline, so a slow d.multicall2 on a
			// large library is not cut off by a write deadline.
			ReadTimeout:    requestTimeout,
			IdleTimeout:    requestTimeout,
			MaxHeaderBytes: maxHeaderBytes,
		}
		servers = append(servers, srv)
		f.logf("%s listening on %s, forwarding to %s", l.Profile, ln.Addr(), f.opts.Socket)
		go func() { errs <- srv.Serve(ln) }()
	}

	select {
	case <-ctx.Done():
		stop()
		return nil
	case err := <-errs:
		stop()
		if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
			return nil
		}
		return err
	}
}

// serveSCGI answers one profile over the daemon's own protocol. It is a listener of
// its own because rTorrent's SCGI framing is not HTTP: Flood writes a netstring and
// reads the answer as the daemon writes it, and the policy between them is this
// filter's, not the caller's.
func (f *Filter) serveSCGI(ln net.Listener, p *profile) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go f.handleSCGI(conn, p)
	}
}

// handleSCGI reads one SCGI request, permits it as the listener's profile, and
// answers in the same framing. A refusal is an XML-RPC fault, as the daemon's own
// refusal of a command is, so a client parses one shape from both.
func (f *Filter) handleSCGI(conn net.Conn, p *profile) {
	defer conn.Close()
	remote := conn.RemoteAddr().String()
	_ = conn.SetDeadline(time.Now().Add(f.opts.Timeout))
	r := bufio.NewReader(conn)
	// Flood's startup check connects and closes without a byte. That is not a request,
	// so it is closed with no log line and no answer.
	if _, err := r.Peek(1); err != nil && errors.Is(err, io.EOF) {
		return
	}
	body, err := readSCGIRequest(r, f.opts.MaxBody)
	if err != nil {
		// The reason is not logged: it can quote the request back.
		f.logf("%s %s denied: a request the filter cannot read", p.name, remote)
		_ = writeSCGIReply(conn, faultParse, "malformed SCGI request")
		return
	}
	c, err := parseRequest(bytes.NewReader(body))
	if err != nil {
		f.logf("%s %s denied: a request the filter cannot read", p.name, remote)
		_ = writeSCGIReply(conn, faultParse, "malformed XML-RPC request")
		return
	}
	if err := p.permit(c); err != nil {
		f.logf("%s %s denied: %v", p.name, remote, err)
		_ = writeSCGIReply(conn, faultRefused, "method not allowed: "+faultName(err))
		return
	}
	forward, err := f.rewriteDefaultDirectory(context.Background(), p, c, body)
	if err != nil {
		_ = conn.SetDeadline(time.Now().Add(f.opts.Timeout))
		f.logf("%s %s denied: %v", p.name, remote, err)
		_ = writeSCGIReply(conn, faultRefused, "method not allowed: "+faultName(err))
		return
	}
	rep, err := f.roundTrip(context.Background(), forward)
	// The default-directory query and the forwarded call used this
	// connection's time too; give the answer its own deadline so a fail-open
	// reply still reaches the caller.
	_ = conn.SetDeadline(time.Now().Add(f.opts.Timeout))
	if err != nil {
		f.logf("%s %s: %v", p.name, remote, err)
		_ = writeSCGIStatus(conn, http.StatusBadGateway, "text/plain", []byte("the rTorrent socket did not answer\n"))
		return
	}
	_ = writeSCGIStatus(conn, rep.status, rep.contentType, rep.body)
}

// maxSCGIHeader bounds the name/value block one SCGI request may carry. The
// callers' own headers are a few dozen bytes; this is the same cap the HTTP
// listener puts on its headers.
const maxSCGIHeader = maxHeaderBytes

// readSCGIRequest reads one SCGI request: a netstring length, the NUL-terminated
// header block, a comma, then CONTENT_LENGTH bytes of body
// (src/rpc/scgi_task.cc:139-156 at v0.16.29). Everything a caller could make the
// filter read is capped before it is read.
func readSCGIRequest(r *bufio.Reader, maxBody int64) ([]byte, error) {
	var size int64
	digits := 0
	for {
		b, err := r.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("read the netstring length: %w", err)
		}
		if b == ':' {
			break
		}
		if b < '0' || b > '9' {
			return nil, fmt.Errorf("the netstring length holds %q", b)
		}
		size = size*10 + int64(b-'0')
		if digits++; digits > 6 || size > maxSCGIHeader {
			return nil, errors.New("the SCGI header is larger than this filter reads")
		}
	}
	if size == 0 {
		return nil, errors.New("the SCGI header is empty")
	}
	header := make([]byte, size)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, fmt.Errorf("read the SCGI header: %w", err)
	}
	if b, err := r.ReadByte(); err != nil || b != ',' {
		return nil, errors.New("the SCGI header is not a netstring: it does not end in ','")
	}

	length := int64(-1)
	fields := strings.Split(string(header), "\x00")
	// A header is name, value, name, value, ... and ends in a NUL.
	if (len(fields)-1)%2 != 0 {
		return nil, errors.New("the SCGI header is not name/value pairs")
	}
	for i := 0; i+1 < len(fields); i += 2 {
		if strings.EqualFold(fields[i], "CONTENT_LENGTH") {
			n, err := strconv.ParseInt(strings.TrimSpace(fields[i+1]), 10, 64)
			if err != nil || n < 0 {
				return nil, errors.New("the SCGI CONTENT_LENGTH is not a length")
			}
			length = n
		}
	}
	if length < 0 {
		return nil, errors.New("the SCGI header has no CONTENT_LENGTH")
	}
	if length > maxBody {
		return nil, fmt.Errorf("the request body is larger than this filter forwards (%d bytes)", maxBody)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("read the request body: %w", err)
	}
	return body, nil
}

// writeSCGIReply answers with one of the filter's own faults.
func writeSCGIReply(w io.Writer, code int, message string) error {
	return writeSCGIStatus(w, http.StatusOK, "text/xml", faultResponse(code, message))
}

// writeSCGIStatus writes the header block rTorrent writes (src/rpc/scgi_task.h:47-49
// at v0.16.29) and then the body. Flood's client reads it as text and parses the
// methodResponse out of it, as it does with the daemon's own answers.
func writeSCGIStatus(w io.Writer, status int, contentType string, body []byte) error {
	if contentType == "" {
		contentType = "text/xml"
	}
	header := fmt.Sprintf("Status: %d %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n",
		status, http.StatusText(status), contentType, len(body))
	_, err := w.Write(append([]byte(header), body...))
	return err
}

// handler is one profile's HTTP surface. The profile is fixed by the listener,
// never read from the request: a caller cannot claim the toolbox's list by
// sending a header.
func (f *Filter) handler(p *profile) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /RPC2", func(w http.ResponseWriter, r *http.Request) { f.rpc2(w, r, p) })
	mux.HandleFunc("/RPC2", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		http.Error(w, "only POST is answered at /RPC2", http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("GET /healthz", f.healthz)
	mux.HandleFunc("HEAD /healthz", f.healthz)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "only GET is answered at /healthz", http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	return mux
}

func (f *Filter) rpc2(w http.ResponseWriter, r *http.Request, p *profile) {
	if r.ContentLength > f.opts.MaxBody {
		f.refuseBody(w, r, p)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, f.opts.MaxBody+1))
	if err != nil {
		http.Error(w, "the request body could not be read", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > f.opts.MaxBody {
		f.refuseBody(w, r, p)
		return
	}

	c, err := parseRequest(bytes.NewReader(body))
	if err != nil {
		// The reason is not logged: it quotes the body back.
		f.logf("%s %s denied: a request the filter cannot read", p.name, r.RemoteAddr)
		writeFault(w, faultParse, "malformed XML-RPC request")
		return
	}
	if err := p.permit(c); err != nil {
		f.logf("%s %s denied: %v", p.name, r.RemoteAddr, err)
		writeFault(w, faultRefused, "method not allowed: "+faultName(err))
		return
	}
	forward, err := f.rewriteDefaultDirectory(r.Context(), p, c, body)
	if err != nil {
		f.logf("%s %s denied: %v", p.name, r.RemoteAddr, err)
		writeFault(w, faultRefused, "method not allowed: "+faultName(err))
		return
	}

	rep, err := f.roundTrip(r.Context(), forward)
	if err != nil {
		f.logf("%s %s: %v", p.name, r.RemoteAddr, err)
		http.Error(w, "the rTorrent socket did not answer", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", rep.contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(rep.body)))
	w.WriteHeader(rep.status)
	_, _ = w.Write(rep.body)
}

func (f *Filter) refuseBody(w http.ResponseWriter, r *http.Request, p *profile) {
	f.logf("%s %s denied: a body over %s", p.name, r.RemoteAddr, sizeString(f.opts.MaxBody))
	// Nothing is read and nothing is forwarded; closing the connection is what
	// keeps the rest of the body from being sent.
	w.Header().Set("Connection", "close")
	http.Error(w, "the request body is larger than this listener forwards", http.StatusRequestEntityTooLarge)
}

func (f *Filter) healthz(w http.ResponseWriter, r *http.Request) {
	conn, err := net.DialTimeout("unix", f.opts.Socket, healthTimeout)
	if err != nil {
		http.Error(w, "the rTorrent socket did not open", http.StatusServiceUnavailable)
		return
	}
	conn.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok\n")
}

// faultName is the name a refusal carries, so the fault string says what the
// caller may not call without quoting its body.
func faultName(err error) string {
	var r refused
	if errors.As(err, &r) {
		return r.name
	}
	return "the request"
}

// writeFault answers a refused call the way rTorrent answers a command that
// refuses: HTTP 200 and an XML-RPC fault (src/rpc/xmlrpc_tinyxml2.cc:282-300 at
// v0.16.29), so a client parses one shape whether the daemon or the filter
// refused it.
func writeFault(w http.ResponseWriter, code int, message string) {
	b := faultResponse(code, message)
	w.Header().Set("Content-Type", "text/xml")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// faultBody is the methodResponse a refusal carries.
func faultResponse(code int, message string) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0"?>` + "\n<methodResponse><fault><value><struct>")
	b.WriteString("<member><name>faultCode</name><value><int>" + strconv.Itoa(code) + "</int></value></member>")
	b.WriteString("<member><name>faultString</name><value><string>")
	_ = xml.EscapeText(&b, []byte(message))
	b.WriteString("</string></value></member>")
	b.WriteString("</struct></value></fault></methodResponse>")
	return b.Bytes()
}

// sizeString names a byte count the way a person wrote it.
func sizeString(n int64) string {
	const mib = 1 << 20
	if n%mib == 0 {
		return strconv.FormatInt(n/mib, 10) + " MiB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}
