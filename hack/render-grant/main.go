// Command render-grant prints one user's admission params and bindings.
//
//	render-grant <chart-dir> <namespace> <node-ports> <service-type> <puid> <pgid> [<allow>]
//
// <node-ports> is the comma-separated list of ports the grant assigns, as
// <app>=<port>, one per allowed app that exposes one on the node, and empty for a
// box that exposes none. A bare port is written as given.
//
// <allow> is the grant's allow list: apps, a catalog group's apps already expanded,
// or `all` (the default) for root's own box.
//
// The multi-document YAML it writes goes through `kubectl apply -f -` as root, at `box
// adduser` and again on every apply, so a release that blesses a new repository reaches
// existing seedboxes. It reads the chart directory it is given for the same reason.
//
// It is a hack because the logic belongs to box (internal/admission) and this is the
// platform layer's caller until `box adduser` exists.
package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/admission"
)

const usage = "usage: render-grant <chart-dir> <namespace> <node-ports> <service-type> <puid> <pgid> [<allow>]"

func main() {
	if len(os.Args) < 7 || len(os.Args) > 8 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ports, err := parsePorts(os.Args[3])
	if err != nil {
		fmt.Fprintf(os.Stderr, "render-grant: %v\n", err)
		os.Exit(1)
	}
	puid, err := strconv.Atoi(os.Args[5])
	if err != nil {
		fmt.Fprintf(os.Stderr, "render-grant: puid %q is not a number\n", os.Args[5])
		os.Exit(1)
	}
	pgid, err := strconv.Atoi(os.Args[6])
	if err != nil {
		fmt.Fprintf(os.Stderr, "render-grant: pgid %q is not a number\n", os.Args[6])
		os.Exit(1)
	}
	allowed := []string{admission.AllAllowed}
	if len(os.Args) == 8 && strings.TrimSpace(os.Args[7]) != "" {
		allowed = splitList(os.Args[7])
	}
	docs, err := admission.RenderChart(os.Args[1], admission.Grant{
		Namespace:   os.Args[2],
		Allowed:     allowed,
		NodePorts:   ports,
		ServiceType: os.Args[4],
		PUID:        puid,
		PGID:        pgid,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "render-grant: %v\n", err)
		os.Exit(1)
	}
	out, err := docs.YAML()
	if err != nil {
		fmt.Fprintf(os.Stderr, "render-grant: %v\n", err)
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(out); err != nil {
		fmt.Fprintf(os.Stderr, "render-grant: write: %v\n", err)
		os.Exit(1)
	}
}

// parsePorts reads the comma-separated list the caller was given, refusing a blank entry
// rather than skipping it: a list with a hole is a port the caller meant to grant.
func parsePorts(list string) ([]admission.NodePort, error) {
	list = strings.TrimSpace(list)
	if list == "" {
		return nil, nil
	}
	var ports []admission.NodePort
	for _, field := range strings.Split(list, ",") {
		field = strings.TrimSpace(field)
		app, portText := "", field
		if i := strings.IndexByte(field, '='); i >= 0 {
			app, portText = strings.TrimSpace(field[:i]), strings.TrimSpace(field[i+1:])
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			return nil, fmt.Errorf("node port %q is not a number", portText)
		}
		ports = append(ports, admission.NodePort{App: app, Port: port})
	}
	return ports, nil
}

// splitList reads a comma-separated list, dropping empty entries.
func splitList(list string) []string {
	var out []string
	for _, field := range strings.Split(list, ",") {
		if field = strings.TrimSpace(field); field != "" {
			out = append(out, field)
		}
	}
	return out
}
