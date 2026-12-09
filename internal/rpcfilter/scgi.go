package rpcfilter

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// What the socket may cost one request. rTorrent answers at most 100 MiB
// (src/rpc/scgi_task.h:22 at v0.16.29) and closes a request that takes longer
// than 60s (:21).
const (
	maxReply       = 100 << 20
	maxReplyHeader = 8 << 10
	dialTimeout    = 2 * time.Second
	requestTimeout = 60 * time.Second
	healthTimeout  = time.Second
	maxForwardBody = 64 << 20
	defaultMaxBody = 64 << 20
)

// reply is rTorrent's answer, read out of its SCGI header block.
type reply struct {
	status      int
	contentType string
	body        []byte
}

// roundTrip writes one request to the rTorrent socket and reads its answer.
func (f *Filter) roundTrip(ctx context.Context, body []byte) (reply, error) {
	dialer := net.Dialer{Timeout: dialTimeout}
	conn, err := dialer.DialContext(ctx, "unix", f.opts.Socket)
	if err != nil {
		return reply{}, err
	}
	defer conn.Close()

	deadline := time.Now().Add(f.opts.Timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return reply{}, err
	}
	if _, err := conn.Write(scgiRequest(body)); err != nil {
		return reply{}, err
	}
	return readReply(bufio.NewReader(conn))
}

// scgiRequest frames one body the way rTorrent reads it (src/rpc/scgi_task.cc:
// 139-156 at v0.16.29): a netstring whose header starts with CONTENT_LENGTH and
// holds NUL-terminated name/value pairs, then a ',' and the body. CONTENT_TYPE
// is text/xml so a body starting with '{' is not read as JSON (:178-181), and
// ACCEPT_ENCODING is absent so the answer is not compressed (:449).
func scgiRequest(body []byte) []byte {
	var header bytes.Buffer
	fmt.Fprintf(&header, "CONTENT_LENGTH\x00%d\x00", len(body))
	header.WriteString("SCGI\x001\x00REQUEST_METHOD\x00POST\x00REQUEST_URI\x00/RPC2\x00CONTENT_TYPE\x00text/xml\x00")

	var out bytes.Buffer
	fmt.Fprintf(&out, "%d:", header.Len())
	out.Write(header.Bytes())
	out.WriteByte(',')
	out.Write(body)
	return out.Bytes()
}

// readReply reads rTorrent's answer: "Status: 200 OK", the content type, the
// length, a blank line, then the body (src/rpc/scgi_task.h:47-49 at v0.16.29).
func readReply(r *bufio.Reader) (reply, error) {
	var out reply
	length := int64(-1)
	headerSize := 0
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return reply{}, fmt.Errorf("read the socket's header: %w", err)
		}
		headerSize += len(line)
		if headerSize > maxReplyHeader {
			return reply{}, errors.New("the socket's header is longer than a header block may be")
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return reply{}, fmt.Errorf("the socket wrote a header line without a colon: %q", line)
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(name) {
		case "status":
			code, _, _ := strings.Cut(value, " ")
			n, err := strconv.Atoi(code)
			if err != nil || n < 100 || n > 599 {
				return reply{}, fmt.Errorf("the socket's status is not a status code: %q", value)
			}
			out.status = n
		case "content-type":
			out.contentType = value
		case "content-length":
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n < 0 {
				return reply{}, fmt.Errorf("the socket's content length is not a length: %q", value)
			}
			length = n
		}
	}
	if out.status == 0 || length < 0 {
		return reply{}, errors.New("the socket's answer has no status or no content length")
	}
	if length > maxReply {
		return reply{}, fmt.Errorf("the socket's answer is %d bytes, more than this filter reads", length)
	}
	out.body = make([]byte, length)
	if _, err := io.ReadFull(r, out.body); err != nil {
		return reply{}, fmt.Errorf("read the socket's body: %w", err)
	}
	if out.contentType == "" {
		out.contentType = "text/xml"
	}
	return out, nil
}
