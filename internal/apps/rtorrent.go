package apps

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Rtorrent is the third torrent client's XML-RPC, as the method filter exposes it. Its
// listener answers POST /RPC2 only (the Arrs' own default urlBase is RPC2), and the
// filter checks each method before forwarding it to the daemon's socket.
type Rtorrent struct {
	client *Client
}

// NewRtorrent builds a client for the filter at baseURL, whose listener answers at the
// root: the path is RPC2, the Arr's own urlBase, not a prefix the route keeps.
func NewRtorrent(baseURL string) *Rtorrent {
	client := NewClient(baseURL, nil)
	client.Header.Set("Accept", "text/xml")
	return &Rtorrent{client: client}
}

// rtorrentReply is the envelope a call answers with: a value, or a fault.
type rtorrentReply struct {
	XMLName xml.Name `xml:"methodResponse"`
	Params  struct {
		Param []struct {
			Value struct {
				String string `xml:"string"`
			} `xml:"value"`
		} `xml:"param"`
	} `xml:"params"`
	Fault *struct {
		Value struct {
			Struct struct {
				Members []struct {
					Name  string `xml:"name"`
					Value struct {
						String string `xml:"string"`
					} `xml:"value"`
				} `xml:"member"`
			} `xml:"struct"`
		} `xml:"value"`
	} `xml:"fault"`
}

func (r *Rtorrent) call(ctx context.Context, method string) (string, error) {
	body := fmt.Sprintf(`<?xml version="1.0"?><methodCall><methodName>%s</methodName><params></params></methodCall>`, method)
	req, err := r.client.request(ctx, http.MethodPost, "/RPC2", "text/xml", []byte(body))
	if err != nil {
		return "", err
	}
	resp, err := r.client.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("rtorrent %s: %w", method, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if readErr != nil {
		return "", fmt.Errorf("rtorrent %s: read response: %w", method, readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", &HTTPError{Method: http.MethodPost, URL: req.URL.String(), Status: resp.StatusCode, Body: string(data)}
	}
	var reply rtorrentReply
	if err := xml.Unmarshal(bytes.TrimSpace(data), &reply); err != nil {
		return "", fmt.Errorf("rtorrent %s: decode response: %w", method, err)
	}
	if reply.Fault != nil {
		for _, m := range reply.Fault.Value.Struct.Members {
			if m.Name == "faultString" {
				return "", fmt.Errorf("rtorrent %s: %s", method, m.Value.String)
			}
		}
		return "", fmt.Errorf("rtorrent %s: refused", method)
	}
	if len(reply.Params.Param) == 0 {
		return "", nil
	}
	return reply.Params.Param[0].Value.String, nil
}

// Version is the daemon's own version, the receipt's evidence that the app serving is
// the one the chart pinned: rTorrent answers system.client_version with it.
func (r *Rtorrent) Version(ctx context.Context) (string, error) {
	return r.call(ctx, "system.client_version")
}

// WaitReady blocks until the filter answers for the daemon or timeout passes. The
// filter's healthz only checks the socket, so this call proves both ends.
func (r *Rtorrent) WaitReady(ctx context.Context, timeout time.Duration) error {
	return Retry(ctx, timeout, func(ctx context.Context) error {
		_, err := r.Version(ctx)
		return err
	})
}
