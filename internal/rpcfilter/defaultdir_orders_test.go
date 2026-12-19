package rpcfilter

import (
	"bufio"
	"bytes"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A trailing default-directory setter after another directory command is not
// redundant: it overrides the earlier setter on 0.16.29, so dropping it would
// change where the load ends up. The load goes through byte-exact.
func TestLoadKeepsTrailingDefaultAfterAnotherDirectorySetter(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "child then default",
			body: loadBody("load.start", testURL, "d.directory.set=/data/downloads/tv", "d.directory.set=/data/downloads", "d.custom1.set=tv"),
		},
		{
			name: "base then default",
			body: loadBody("load.start", testURL, "d.directory_base.set=/data/downloads/tv", "d.directory.set=/data/downloads"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc := newFakeRPC(t, answerByMethod(defaultFramed("/data/downloads"), okFramed()))
			f, _ := newFilter(t, rpc.socket(), 0)
			rec := post(t, f.handler(profileFor(Arrs)), tc.body)
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ok") {
				t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
			}
			bodies := rpc.recordedBodies()
			if len(bodies) != 2 || string(bodies[1]) != tc.body {
				t.Fatalf("forwarded %s, want the original byte-exact", dumpRequests(bodies))
			}
		})
	}
}

// A multicall that changes directory.default before a load is left alone: the
// default read before forwarding is not the default the later load sees.
func TestMulticallDefaultSetterSkipsTheRewrite(t *testing.T) {
	body := `<methodCall><methodName>system.multicall</methodName><params><param><value><array><data>` +
		multicallEntry("directory.default.set", "", "/srv/new-default") +
		multicallEntry("load.start", "", testURL, `d.directory.set="/data/downloads"`) +
		`</data></array></value></param></params></methodCall>`
	rpc := newFakeRPC(t, answerByMethod(defaultFramed("/data/downloads"), okFramed()))
	f, _ := newFilter(t, rpc.socket(), 0)
	rec := post(t, f.handler(profileFor(Flood)), body)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ok") {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	bodies := rpc.recordedBodies()
	if len(bodies) != 1 || string(bodies[0]) != body {
		t.Fatalf("forwarded %s, want the original unchanged", dumpRequests(bodies))
	}
}

// The SCGI listener still returns the original request's answer after the
// directory.default query times out; the query must not eat the connection's
// answer deadline.
func TestSCGITimeoutFailOpenStillAnswers(t *testing.T) {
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

	f, err := New(Options{
		Socket:    path,
		Listeners: []Listener{{Profile: Flood, Addr: "127.0.0.1:0", SCGI: true}},
		Log:       &testLog{},
		Timeout:   200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	addr := startSCGI(t, f)
	body := loadBody("load.raw", "ZDRlNGY=", `d.directory.set="/data/downloads"`, `d.custom1.set="tv"`)
	got := scgiAnswer(t, addr, scgiFrame(body))
	if !strings.HasPrefix(got, "Status: 200") || !strings.Contains(scgiBody(got), "ok") {
		t.Fatalf("SCGI answer = %q, want the daemon's answer after the default query timed out", got)
	}
}
