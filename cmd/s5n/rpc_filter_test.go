package main

// rpc_filter_test.go holds the flags the chart passes: one address per profile
// and a body limit that rTorrent can actually read.

import (
	"strings"
	"testing"
)

func TestRPCFilterFlags(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		want    []string // "profile=address" pairs
		maxBody int64
		wantErr string
	}{
		{
			name:    "one profile",
			args:    []string{"--socket", "/run/rtorrent/rpc.sock", "--listen", "arrs=:5000"},
			want:    []string{"arrs=:5000"},
			maxBody: 64 << 20,
		},
		{
			name: "two profiles and a smaller body",
			args: []string{"--socket", "/run/rtorrent/rpc.sock", "--listen", "arrs=:5000",
				"--listen", "toolbox=:5001", "--max-body", "1MiB"},
			want:    []string{"arrs=:5000", "toolbox=:5001"},
			maxBody: 1 << 20,
		},
		{
			name: "an SCGI listener beside the HTTP ones",
			args: []string{"--socket", "/run/rtorrent/rpc.sock", "--listen", "arrs=:5000",
				"--listen-scgi", "flood=:5002"},
			want:    []string{"arrs=:5000", "flood=:5002"},
			maxBody: 64 << 20,
		},
		{
			name:    "an SCGI listener without an address",
			args:    []string{"--socket", "/run/rtorrent/rpc.sock", "--listen", "arrs=:5000", "--listen-scgi", "flood"},
			wantErr: "--listen-scgi",
		},
		{
			name:    "no socket",
			args:    []string{"--listen", "arrs=:5000"},
			wantErr: "--socket",
		},
		{
			name:    "no listener",
			args:    []string{"--socket", "/run/rtorrent/rpc.sock"},
			wantErr: "--listen",
		},
		{
			name:    "a listener without an address",
			args:    []string{"--socket", "/run/rtorrent/rpc.sock", "--listen", "arrs"},
			wantErr: "<profile>=<address>",
		},
		{
			name:    "a listener without a profile",
			args:    []string{"--socket", "/run/rtorrent/rpc.sock", "--listen", "=:5000"},
			wantErr: "<profile>=<address>",
		},
		{
			name:    "a body that is not a size",
			args:    []string{"--socket", "/run/rtorrent/rpc.sock", "--listen", "arrs=:5000", "--max-body", "lots"},
			wantErr: "--max-body",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := rpcFilterOptions(tc.args)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("accepted %v", tc.args)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error = %q, want it to name %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("rpcFilterOptions: %v", err)
			}
			var got []string
			for _, l := range opts.Listeners {
				got = append(got, string(l.Profile)+"="+l.Addr)
			}
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Errorf("listeners = %v, want %v", got, tc.want)
			}
			if opts.MaxBody != tc.maxBody {
				t.Errorf("max body = %d, want %d", opts.MaxBody, tc.maxBody)
			}
			if opts.Socket != "/run/rtorrent/rpc.sock" {
				t.Errorf("socket = %q", opts.Socket)
			}
		})
	}
}

func TestParseSize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		bad  bool
	}{
		{"64MiB", 64 << 20, false},
		{"1MiB", 1 << 20, false},
		{"67108864", 64 << 20, false},
		{"8KiB", 8 << 10, false},
		{"0", 0, true},
		{"-1MiB", -1 << 20, true},
		{"64MB", 0, true},
		{"miB", 0, true},
		{"", 0, true},
		{"99999999999999999999", 0, true},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := parseSize(tc.in)
			if tc.bad {
				if err == nil {
					t.Fatalf("parseSize(%q) = %d, want an error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseSize(%q): %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("parseSize(%q) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}
