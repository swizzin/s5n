package main

// hostid.go is the one place box reads the host's identity. A migration that leaves
// a media server's bulk where it read it records this, and apply uses the record only
// on the host that recorded it: a directory at the same path on another machine is
// another tree, however much it looks like the one in the snapshot.

import (
	"os"
	"strings"
)

// machineIDFiles are where a Linux host writes its identity, in the order box looks.
var machineIDFiles = []string{"/etc/machine-id", "/var/lib/dbus/machine-id"}

// hostIdentity is this host's machine-id, empty when it has none: a host without one
// never has a snapshot's tree copied back by reference.
func hostIdentity() string {
	for _, name := range machineIDFiles {
		raw, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		if id := strings.TrimSpace(string(raw)); id != "" {
			return id
		}
	}
	return ""
}
