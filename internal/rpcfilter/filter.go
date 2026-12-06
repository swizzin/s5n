package rpcfilter

import (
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

// Listener is one --listen value: the profile a port answers for, and the
// address it answers on.
type Listener struct {
	Profile Profile
	Addr    string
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
	stop := func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, srv := range servers {
			_ = srv.Shutdown(shutdownCtx)
		}
	}

	errs := make(chan error, len(f.opts.Listeners))
	for _, l := range f.opts.Listeners {
		ln, err := net.Listen("tcp", l.Addr)
		if err != nil {
			stop()
			return fmt.Errorf("rpc-filter: listen on %s: %w", l.Addr, err)
		}
		srv := &http.Server{
			Handler:           f.handler(profileFor(l.Profile)),
			ReadHeaderTimeout: 10 * time.Second,
			// A round trip carries its own deadline, so a slow d.multicall2 on a
			// large library is not cut off by a write deadline.
			ReadTimeout:    requestTimeout,
			IdleTimeout:    requestTimeout,
			MaxHeaderBytes: maxHeaderBytes,
		}
		servers = append(servers, srv)
		f.mu.Lock()
		f.addrs[l.Profile] = ln.Addr().String()
		f.mu.Unlock()
		f.logf("%s listening on %s, forwarding to %s", string(l.Profile), ln.Addr(), f.opts.Socket)
		go func() { errs <- srv.Serve(ln) }()
	}

	select {
	case <-ctx.Done():
		stop()
		return nil
	case err := <-errs:
		stop()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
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

	rep, err := f.roundTrip(r.Context(), body)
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
	// Nothing is read and nothing is forwarded: the caller keeps the connection
	// open by default, and this body is never going to be read.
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
// refuses: HTTP 200 and an XML-RPC fault (src/rpc/xmlrpc_tinyxml2.cc:1-360 at
// v0.16.29). A client that only understands a fault sees the same shape it sees
// from the daemon, and the filter never has to pretend to be HTTP's error codes.
func writeFault(w http.ResponseWriter, code int, message string) {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0"?>` + "\n<methodResponse><fault><value><struct>")
	b.WriteString("<member><name>faultCode</name><value><int>" + strconv.Itoa(code) + "</int></value></member>")
	b.WriteString("<member><name>faultString</name><value><string>")
	_ = xml.EscapeText(&b, []byte(message))
	b.WriteString("</string></value></member>")
	b.WriteString("</struct></value></fault></methodResponse>")
	w.Header().Set("Content-Type", "text/xml")
	w.Header().Set("Content-Length", strconv.Itoa(b.Len()))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b.Bytes())
}

// sizeString names a byte count the way a person wrote it.
func sizeString(n int64) string {
	const mib = 1 << 20
	if n%mib == 0 {
		return strconv.FormatInt(n/mib, 10) + " MiB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}
