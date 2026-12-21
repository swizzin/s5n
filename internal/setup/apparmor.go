package setup

import "github.com/swizzin/s5n/internal/hostapparmor"

// appArmorEnabled is the sysfs file a kernel with AppArmor exports; it reads "Y\n"
// when AppArmor is on.
const appArmorEnabled = "sys/module/apparmor/parameters/enabled"

// appArmorSecurityFS is the directory securityfs mounts AppArmor's interface on. A
// host with no AppArmor module has no such directory.
const appArmorSecurityFS = "sys/kernel/security/apparmor"

// AppArmorEnabled reports whether the machine at root enforces AppArmor for kubelet
// and containerd: securityfs exists, the parser exists, and the enabled parameter
// starts with Y (pkg/security/apparmor/validate.go:78 at v1.37.0;
// pkg/apparmor/apparmor_linux.go:34 at v2.3.8). A host without it has kubelet or
// containerd refuse any pod naming a profile; on one with it, an unconfined pod is
// taken by a path-attached profile and denied its config path.
func AppArmorEnabled(root string) bool {
	return hostapparmor.Enabled(root)
}
