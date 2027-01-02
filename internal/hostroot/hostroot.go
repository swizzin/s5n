// Package hostroot is where box keeps its own files on the host: /etc/s5n, one
// name per file.
//
// Not /etc/swizzin: swizzin classic is a git checkout there, and `rm -rf
// /etc/swizzin` (how swizzin is retired) would take box's records with it. Every
// host path box owns lives here, so a move is one constant.
package hostroot

// Dir is the directory box owns on the host.
const Dir = "/etc/s5n"

// RecordName is bootstrap's cluster record, beneath Dir.
const RecordName = "cluster.yaml"

// RecordPath is where box records the cluster decision.
const RecordPath = Dir + "/" + RecordName

// ConfigName is root's config (internal/hostconf), beside the record.
const ConfigName = "box.yaml"

// GuardName is the host guard's inputs (internal/hostguard), beside the record:
// the networks, uids and exemptions the boot unit replays before the cluster is up.
const GuardName = "guard.conf"

// GuardPath is what box-host-guard.service loads.
const GuardPath = Dir + "/" + GuardName

// SeedboxName is the directory holding one grant per user (internal/seedbox).
const SeedboxName = "seedboxes"

// SeedboxDir holds one grant per user, root-owned and root-written.
const SeedboxDir = Dir + "/" + SeedboxName

const MoveName = "seedbox-move.json"

const MovePath = Dir + "/" + MoveName
