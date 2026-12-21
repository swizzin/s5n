// Package hostapparmor reads the host's AppArmor state and manages the
// s5n-owned runtime profile and k0scontroller drop-in that keep runc out of
// the special unconfined profile on AppArmor hosts that restrict unprivileged
// unconfined changes.
package hostapparmor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/swizzin/s5n/internal/atomicfile"
)

// Host paths box owns for the AppArmor runtime bridge.
const (
	ProfileName           = "s5n-runtime"
	containerdProfileName = "cri-containerd.apparmor.d"
	profileFile           = "etc/apparmor.d/s5n-runtime"
	dropInFile            = "etc/systemd/system/k0scontroller.service.d/10-s5n-apparmor.conf"
	enabledFile           = "sys/module/apparmor/parameters/enabled"
	securityFS            = "sys/kernel/security/apparmor"
	profilesFile          = "sys/kernel/security/apparmor/profiles"
	restrictedFile        = "proc/sys/kernel/apparmor_restrict_unprivileged_unconfined"
	appArmorDir           = "etc/apparmor.d"
	parserFile            = "sbin/apparmor_parser"
)

// The profile grants everything unconfined grants; only the label changes, so
// runc's change into a pod profile is not stacked with AppArmor's special
// unconfined profile. The comment revision makes a box upgrading from the old
// profile text reload containerd's loaded default profile once; later runs see
// the file unchanged and do not touch the loaded policy again.
const profileContents = "# box reloads containerd's default pod profile under this label\n" +
	"profile " + ProfileName + " flags=(unconfined) {\n}\n"

const dropInContents = "[Unit]\n" +
	"After=apparmor.service\n" +
	"\n" +
	"[Service]\n" +
	"AppArmorProfile=" + ProfileName + "\n"

// State is what the host's kernel says about AppArmor.
type State struct {
	Enabled    bool
	Restricted bool
}

// Options are the host root and command runner; zero values read and change
// the real host.
type Options struct {
	// Root is the filesystem root; empty is "/".
	Root string
	// Run runs a host command (apparmor_parser, systemctl); nil uses the host.
	Run func(ctx context.Context, name string, args ...string) error
	// RunInput runs a host command with input on stdin (apparmor_parser
	// reading a profile from stdin); nil uses the host.
	RunInput func(ctx context.Context, input, name string, args ...string) error
}

func rootOr(root string) string {
	if root == "" {
		return "/"
	}
	return root
}

// Enabled reports whether the machine at root enforces AppArmor for kubelet and
// containerd: securityfs exists, box is not in a container, the parser exists,
// and the enabled parameter starts with "Y" and more follows
// (pkg/security/apparmor/validate.go:78 at v1.37.0; pkg/apparmor/apparmor_linux.go:34 at v2.3.8).
func Enabled(root string) bool {
	r := rootOr(root)
	if _, err := os.Stat(filepath.Join(r, securityFS)); err != nil {
		return false
	}
	if os.Getenv("container") != "" {
		return false
	}
	if !parserInstalled(r) {
		return false
	}
	return enabledParameter(r)
}

// KernelEnabled reports whether the kernel exposes AppArmor enabled, by kubelet's
// test alone: securityfs exists and the enabled parameter starts with "Y" and more.
func KernelEnabled(root string) bool {
	r := rootOr(root)
	if _, err := os.Stat(filepath.Join(r, securityFS)); err != nil {
		return false
	}
	return enabledParameter(r)
}

func enabledParameter(root string) bool {
	data, err := os.ReadFile(filepath.Join(root, enabledFile))
	return err == nil && len(data) > 1 && data[0] == 'Y'
}

// parserInstalled reports whether the parser exists at root, the path containerd
// checks for its own support decision.
func parserInstalled(root string) bool {
	_, err := os.Stat(filepath.Join(rootOr(root), parserFile))
	return err == nil
}

// Restricted reports whether the kernel refuses unprivileged tasks changes out
// of the special unconfined profile.
func Restricted(root string) bool {
	data, err := os.ReadFile(filepath.Join(rootOr(root), restrictedFile))
	return err == nil && bytes.Equal(bytes.TrimSpace(data), []byte("1"))
}

// Probe reads the host's AppArmor state at root.
func Probe(root string) State {
	return State{Enabled: Enabled(root), Restricted: Restricted(root)}
}

// Loaded reports whether the s5n-runtime profile is loaded in the kernel.
func Loaded(root string) bool {
	return profileLoaded(root, ProfileName)
}

// profileLoaded reports whether name is in the kernel's loaded-profile list.
func profileLoaded(root, name string) bool {
	data, err := os.ReadFile(filepath.Join(rootOr(root), profilesFile))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, name+" (") {
			return true
		}
	}
	return false
}

// RuntimeMissedParser reports whether containerd started before the parser was
// installed, and so decided AppArmor is unsupported until it restarts. Its default
// profile in the kernel proves the opposite. booted is the host's boot time. What
// cannot be read answers false, because it proves nothing.
func RuntimeMissedParser(root string, booted time.Time) bool {
	if booted.IsZero() || profileLoaded(root, containerdProfileName) {
		return false
	}
	info, err := os.Stat(filepath.Join(rootOr(root), parserFile))
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	// The change time is when the package landed; the modified time is the build's.
	installed := time.Unix(st.Ctim.Unix())
	started, ok := containerdStarted(root, booted)
	return ok && started.Before(installed)
}

// containerdStarted is when the oldest running containerd started. Docker's own can
// be newer than the cluster's, so the oldest is the careful answer.
func containerdStarted(root string, booted time.Time) (time.Time, bool) {
	stats, err := filepath.Glob(filepath.Join(rootOr(root), "proc/[0-9]*/stat"))
	if err != nil {
		return time.Time{}, false
	}
	var oldest time.Time
	for _, path := range stats {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// pid (comm) state ppid ...: the start is field 22, in ticks since boot.
		_, rest, ok := strings.Cut(string(raw), " (containerd) ")
		fields := strings.Fields(rest)
		if !ok || len(fields) < 20 {
			continue
		}
		ticks, err := strconv.ParseInt(fields[19], 10, 64)
		if err != nil {
			continue
		}
		started := booted.Add(time.Duration(ticks) * time.Second / userHZ)
		if oldest.IsZero() || started.Before(oldest) {
			oldest = started
		}
	}
	return oldest, !oldest.IsZero()
}

// userHZ is the tick /proc counts in, fixed by the kernel's ABI on amd64 and arm64.
const userHZ = 100

// DropInPresent reports whether the k0scontroller systemd drop-in is on disk.
func DropInPresent(root string) bool {
	_, err := os.Stat(filepath.Join(rootOr(root), dropInFile))
	return err == nil
}

// Ensure installs and loads the runtime profile and k0scontroller drop-in when
// the host is AppArmor enabled and restricted. It is idempotent, reports
// whether anything changed, and never restarts k0s.
func Ensure(ctx context.Context, opts Options) (changed bool, err error) {
	root := rootOr(opts.Root)
	state := Probe(root)
	if !state.Enabled || !state.Restricted {
		if !parserInstalled(root) || (!state.Enabled && os.Getenv("container") == "") {
			// Without AppArmor or the parser the drop-in names a profile the
			// kernel cannot load; retire any bridge an earlier box left.
			return remove(ctx, opts)
		}
		return false, nil
	}
	profilePath := filepath.Join(root, profileFile)
	wroteProfile, err := writeIfChanged(profilePath, profileContents)
	if err != nil {
		return false, fmt.Errorf("write %s: %w", profilePath, err)
	}
	reload := wroteProfile || !Loaded(root)
	if reload {
		if err := runHost(ctx, opts, "apparmor_parser", "-Kr", profilePath); err != nil {
			return wroteProfile, fmt.Errorf("load AppArmor profile %s: %w", profilePath, err)
		}
		changed = true
	}
	if reload {
		if err := replaceContainerdProfile(ctx, root, opts); err != nil {
			return changed, err
		}
	}
	dropInPath := filepath.Join(root, dropInFile)
	wroteDropIn, err := writeIfChanged(dropInPath, dropInContents)
	if err != nil {
		return changed, fmt.Errorf("write %s: %w", dropInPath, err)
	}
	if wroteDropIn {
		if err := runHost(ctx, opts, "systemctl", "daemon-reload"); err != nil {
			return true, fmt.Errorf("systemctl daemon-reload: %w", err)
		}
		changed = true
	}
	return changed, nil
}

// replaceContainerdProfile reloads containerd's default pod profile when it is
// already loaded. containerd generates that profile with its daemon's current
// AppArmor label in the signal-receive rule and does not replace an already
// loaded one; a box moving onto the s5n-runtime profile would otherwise keep
// signaling from s5n-runtime denied for pods created under RuntimeDefault.
func replaceContainerdProfile(ctx context.Context, root string, opts Options) error {
	if !profileLoaded(root, containerdProfileName) {
		return nil
	}
	text := containerdDefaultProfile(root, rootlessKitPath())
	if err := runHostInput(ctx, opts, text, "apparmor_parser", "-Kr"); err != nil {
		return fmt.Errorf("reload %s for the %s runtime profile: %w", containerdProfileName, ProfileName, err)
	}
	return nil
}

// rootlessKitPath is containerd's own check for the RootlessKit rule its
// default profile includes when the binary is installed.
func rootlessKitPath() string {
	path, err := exec.LookPath("rootlesskit")
	if err != nil {
		return ""
	}
	return path
}

// containerdDefaultProfile renders containerd's default pod AppArmor profile
// with this host's runtime as its daemon profile. The rules follow containerd
// v2.3's contrib/apparmor/template.go; box only reloads the profile containerd
// itself generated, with the new daemon label containerd will run under.
func containerdDefaultProfile(root, rootlessKit string) string {
	var b strings.Builder
	if appArmorMacroExists(root, "abi/3.0") {
		b.WriteString("abi <abi/3.0>,\n")
	}
	if appArmorMacroExists(root, "tunables/global") {
		b.WriteString("#include <tunables/global>\n")
	} else {
		b.WriteString("@{PROC}=/proc/\n")
	}
	b.WriteString("\nprofile " + containerdProfileName + " flags=(attach_disconnected,mediate_deleted) {\n")
	if appArmorMacroExists(root, "abstractions/base") {
		b.WriteString("  #include <abstractions/base>\n")
	}
	rootless := ""
	if rootlessKit != "" {
		rootless = "  # https://github.com/containerd/nerdctl/issues/2730\n  signal (receive) peer=" + rootlessKit + ",\n"
	}
	profile := strings.NewReplacer(
		"{{NAME}}", containerdProfileName,
		"{{DAEMON}}", ProfileName,
		"{{ROOTLESS}}", rootless,
	).Replace(`

  network,
  # Disallow AF_ALG (Linux kernel crypto API); see https://copy.fail/
  deny network alg,
  # Disallow AF_VSOCK to prevent host/guest communication.
  deny network vsock,
  capability,
  file,
  umount,
  # Host (privileged) processes may send signals to container processes.
  signal (receive) peer=unconfined,
  # runc may send signals to container processes.
  signal (receive) peer=runc,
  # crun may send signals to container processes.
  signal (receive) peer=crun,
  # Manager may send signals to container processes.
  signal (receive) peer={{DAEMON}},
  # Container processes may send signals amongst themselves.
  signal (send,receive) peer={{NAME}},
  # With kernel.apparmor_restrict_unprivileged_unconfined=1, an unprivileged
  # profile change is converted to stacking, producing "{{NAME}}//&unconfined".
  # Allow signals to peers with this stacked label as well.
  signal (send,receive) peer={{NAME}}//&unconfined,
{{ROOTLESS}}
  deny @{PROC}/* w,   # deny write for all files directly in /proc (not in a subdir)
  # deny write to files not in /proc/<number>/** or /proc/sys/**
  deny @{PROC}/{[^1-9/],[^1-9/][^0-9/],[^1-9s/][^0-9y/][^0-9s/],[^1-9/][^0-9/][^0-9/][^0-9/]*}/** w,
  deny @{PROC}/sys/[^k]** w,  # deny /proc/sys except /proc/sys/k* (effectively /proc/sys/kernel)
  deny @{PROC}/sys/kernel/{?,??,[^s][^h][^m]**} w,  # deny everything except shm* in /proc/sys/kernel/
  deny @{PROC}/sysrq-trigger rwklx,
  deny @{PROC}/kcore rwklx,

  deny mount,

  deny /sys/[^f]*/** wklx,
  deny /sys/f[^s]*/** wklx,
  deny /sys/fs/[^c]*/** wklx,
  deny /sys/fs/c[^g]*/** wklx,
  deny /sys/fs/cg[^r]*/** wklx,
  deny /sys/firmware/** rwklx,
  deny /sys/devices/virtual/powercap/** rwklx,
  deny /sys/kernel/security/** rwklx,

  # allow processes within the container to trace each other,
  # provided all other LSM and yama setting allow it.
  ptrace (trace,tracedby,read,readby) peer={{NAME}},
  # Same stacked-label peer as the signal rule above.
  ptrace (trace,tracedby,read,readby) peer={{NAME}}//&unconfined,
}
`)
	b.WriteString(profile)
	return b.String()
}

// appArmorMacroExists reports whether containerd would find the named AppArmor
// include or ABI macro under root's /etc/apparmor.d.
func appArmorMacroExists(root, name string) bool {
	_, err := os.Stat(filepath.Join(rootOr(root), appArmorDir, name))
	return err == nil
}

// Reload reloads the profile text when present and the parser exists; without
// the parser it retires any bridge left behind so no drop-in names it.
func Reload(ctx context.Context, opts Options) error {
	root := rootOr(opts.Root)
	if !parserInstalled(root) {
		_, err := remove(ctx, opts)
		return err
	}
	profilePath := filepath.Join(root, profileFile)
	if _, err := os.Stat(profilePath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("stat %s: %w", profilePath, err)
	}
	if err := runHost(ctx, opts, "apparmor_parser", "-r", "-K", profilePath); err != nil {
		return fmt.Errorf("reload AppArmor profile %s: %w", profilePath, err)
	}
	return nil
}

// Remove deletes the drop-in and profile file, daemon-reloads and tries a
// best-effort profile unload when the parser exists.
func Remove(ctx context.Context, opts Options) error {
	_, err := remove(ctx, opts)
	return err
}

func remove(ctx context.Context, opts Options) (bool, error) {
	root := rootOr(opts.Root)
	changed := false
	var reloadErr error
	dropInPath := filepath.Join(root, dropInFile)
	removedDropIn, err := removeFile(dropInPath)
	if err != nil {
		return false, fmt.Errorf("remove %s: %w", dropInPath, err)
	}
	if removedDropIn {
		changed = true
		// Removes the drop-in directory only when it is empty.
		_ = os.Remove(filepath.Dir(dropInPath)) //nolint:forbidigo // the box-owned drop-in directory under /etc, root's
		if err := runHost(ctx, opts, "systemctl", "daemon-reload"); err != nil {
			reloadErr = fmt.Errorf("systemctl daemon-reload: %w", err)
		}
	}
	profilePath := filepath.Join(root, profileFile)
	if _, err := os.Stat(profilePath); err == nil {
		// Unload before deleting: apparmor_parser reads the profile file to find
		// the name to remove, and a busy profile is best-effort. Without the
		// parser the file still goes; nothing can reload it at boot anyway.
		if parserInstalled(root) {
			_ = runHost(ctx, opts, "apparmor_parser", "-R", profilePath)
		}
		if _, err := removeFile(profilePath); err != nil {
			return changed, errors.Join(reloadErr, fmt.Errorf("remove %s: %w", profilePath, err))
		}
		changed = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return changed, errors.Join(reloadErr, fmt.Errorf("stat %s: %w", profilePath, err))
	}
	return changed, reloadErr
}

// writeIfChanged writes path atomically when its bytes differ, creating the
// box-owned parent directory when needed.
func writeIfChanged(path, contents string) (bool, error) {
	data := []byte(contents)
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return false, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:forbidigo // box-owned host paths under /etc, root's
		return false, err
	}
	if err := atomicfile.Write(path, data, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// removeFile removes path and reports whether it was there; missing is fine.
func removeFile(path string) (bool, error) {
	if err := os.Remove(path); err != nil { //nolint:forbidigo // box-owned host paths under /etc, root's
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// runHostInput runs one command with stdin through the caller's runner or
// this host.
func runHostInput(ctx context.Context, opts Options, input, name string, args ...string) error {
	if opts.RunInput != nil {
		return opts.RunInput(ctx, input, name, args...)
	}
	if opts.Run != nil {
		return fmt.Errorf("run %s with input: Options.RunInput is nil (Options.Run cannot carry stdin)", name)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if said := strings.TrimSpace(string(out)); said != "" {
			return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, said)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// runHost runs one command through the caller's runner or this host.
func runHost(ctx context.Context, opts Options, name string, args ...string) error {
	if opts.Run != nil {
		return opts.Run(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		if said := strings.TrimSpace(string(out)); said != "" {
			return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, said)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}
