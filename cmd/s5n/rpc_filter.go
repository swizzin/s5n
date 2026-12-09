// rpc_filter.go is `s5n rpc-filter`: the method filter that stands in front of
// rTorrent's XML-RPC socket. The chart runs it beside rTorrent, points its
// /RPC2 at it, and gives each client group the address its own profile answers
// on (internal/rpcfilter holds the lists and the reasoning).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/rpcfilter"
)

func runRPCFilter(args []string) error {
	opts, err := rpcFilterOptions(args)
	if err != nil {
		return err
	}
	f, err := rpcfilter.New(opts)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return f.Serve(ctx)
}

// rpcFilterOptions parses the subcommand's flags, so a test can drive every
// answer without opening a listener.
func rpcFilterOptions(args []string) (rpcfilter.Options, error) {
	fs := flag.NewFlagSet("rpc-filter", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	socket := fs.String("socket", "", "the rTorrent SCGI socket allowed requests are forwarded to")
	maxBody := fs.String("max-body", "64MiB", "the largest request body to forward, at most 64MiB")
	var listens stringList
	fs.Var(&listens, "listen", "a profile and the HTTP address it answers /RPC2 on, <profile>=<address> (repeatable; profiles: "+strings.Join(rpcfilter.Profiles(), ", ")+")")
	var scgiListens stringList
	fs.Var(&scgiListens, "listen-scgi", "a profile and the address it answers SCGI on, <profile>=<address> (repeatable; for a client that speaks the daemon's own framing)")
	if err := fs.Parse(args); err != nil {
		return rpcfilter.Options{}, err
	}
	if strings.TrimSpace(*socket) == "" {
		return rpcfilter.Options{}, errors.New("--socket is required: name the rTorrent SCGI socket")
	}
	size, err := parseSize(*maxBody)
	if err != nil {
		return rpcfilter.Options{}, fmt.Errorf("--max-body %q: %w", *maxBody, err)
	}
	if len(listens) == 0 && len(scgiListens) == 0 {
		return rpcfilter.Options{}, errors.New("--listen or --listen-scgi is required: give at least one <profile>=<address>")
	}
	var ls []rpcfilter.Listener
	for _, group := range []struct {
		flag string
		list []string
		scgi bool
	}{{"--listen", listens, false}, {"--listen-scgi", scgiListens, true}} {
		for _, l := range group.list {
			name, addr, ok := strings.Cut(l, "=")
			if !ok || name == "" || addr == "" {
				return rpcfilter.Options{}, fmt.Errorf("%s %q: write <profile>=<address>", group.flag, l)
			}
			ls = append(ls, rpcfilter.Listener{Profile: rpcfilter.Profile(name), Addr: addr, SCGI: group.scgi})
		}
	}
	return rpcfilter.Options{Socket: *socket, MaxBody: size, Listeners: ls}, nil
}

// parseSize reads a byte count with an optional KiB, MiB or GiB suffix: the
// chart writes the limit the way a person reads it.
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	scale := int64(1)
	for _, unit := range []struct {
		suffix string
		scale  int64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}} {
		if rest, ok := strings.CutSuffix(s, unit.suffix); ok {
			s, scale = rest, unit.scale
			break
		}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("write a number of bytes, optionally with KiB, MiB or GiB")
	}
	if n <= 0 {
		return 0, fmt.Errorf("a size is positive")
	}
	if n > (1<<62)/scale {
		return 0, fmt.Errorf("a size that large is not a request body")
	}
	return n * scale, nil
}
