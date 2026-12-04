// Command render-grant prints one user's admission params and bindings.
//
//	render-grant <chart-dir> <namespace> <node-ports> <service-type> <puid> <pgid>
//
// <node-ports> is the comma-separated list of ports the grant assigns, one per app the
// box enables that exposes one on the node, and empty for a box that exposes none.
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

const usage = "usage: render-grant <chart-dir> <namespace> <node-ports> <service-type> <puid> <pgid>"

func main() {
	if len(os.Args) != 7 {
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
	docs, err := admission.RenderChart(os.Args[1], admission.Grant{
		Namespace:   os.Args[2],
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
func parsePorts(list string) ([]int, error) {
	list = strings.TrimSpace(list)
	if list == "" {
		return nil, nil
	}
	var ports []int
	for _, field := range strings.Split(list, ",") {
		field = strings.TrimSpace(field)
		port, err := strconv.Atoi(field)
		if err != nil {
			return nil, fmt.Errorf("node port %q is not a number", field)
		}
		ports = append(ports, port)
	}
	return ports, nil
}
