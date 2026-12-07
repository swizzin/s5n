package nft

// What a failed netlink write means: box lacking root is the operator's to fix,
// while a kernel with no nf_tables and root without CAP_NET_ADMIN are the host's
// and never change. A retry of that second answer cannot help, so box says it once.

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/hostguard"
)

// capNetAdminBit is CAP_NET_ADMIN in the capability set's numbering (include/uapi/linux/capability.h).
const capNetAdminBit = 12

// processRights is the effective uid and whether CAP_NET_ADMIN is held. A
// variable so a test can be root in a container that was given no capability.
var processRights = func() (uid int, netAdmin bool) {
	return os.Geteuid(), capNetAdmin()
}

// capNetAdmin reads the effective capability set from /proc: a container's root
// is uid 0 with a smaller set, and EPERM is then the host's answer, not root's.
func capNetAdmin() bool {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(raw)) {
		value, ok := strings.CutPrefix(line, "CapEff:")
		if !ok {
			continue
		}
		bits, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		if err != nil {
			return false
		}
		return bits&(1<<capNetAdminBit) != 0
	}
	return false
}

// netlinkErr marks a netlink error that says this host cannot filter packets,
// so the platform can carry on instead of advising a retry that cannot work.
func netlinkErr(err error) error {
	if err != nil && noPacketFilter(err) {
		return fmt.Errorf("%w: %w", hostguard.ErrNoPacketFilter, err)
	}
	return err
}

// listErr is netlinkErr for the first read: a dump request for a subsystem the
// kernel has not registered answers EINVAL (net/netfilter/nfnetlink.c:250 at
// v6.12), while a batch answers EOPNOTSUPP. EINVAL from a write is not that, so
// only this read reads it that way.
func listErr(err error) error {
	if err != nil && errors.Is(err, syscall.EINVAL) {
		return fmt.Errorf("%w: %w", hostguard.ErrNoPacketFilter, err)
	}
	return netlinkErr(err)
}

// noPacketFilter is whether err is the host refusing the packet filter outright,
// rather than box lacking the privilege to ask: nfnetlink answers EPERM to a
// namespace root without CAP_NET_ADMIN (net/netfilter/nfnetlink.c:659 at v6.12),
// and a kernel without nf_tables has no subsystem to route the batch to
// (net/netfilter/nfnetlink.c:404 at v6.12), or no NETLINK_NETFILTER protocol at
// all (net/netlink/af_netlink.c:663 at v6.12).
func noPacketFilter(err error) bool {
	switch {
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
		uid, netAdmin := processRights()
		return uid == 0 && !netAdmin
	case errors.Is(err, syscall.EAFNOSUPPORT), errors.Is(err, syscall.EOPNOTSUPP),
		errors.Is(err, syscall.EPROTONOSUPPORT), errors.Is(err, syscall.ENOENT):
		return true
	}
	return false
}
