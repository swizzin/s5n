package hostguard

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

var controlPlane = []string{
	apiServer,
	"kube-controller-manager",
	"kube-scheduler",
	"kine",
	"etcd",
	"konnectivity-server",
}

const apiServer = "kube-apiserver"

// k0s starts each of them as its own child, in its service's cgroup:
// https://github.com/k0sproject/k0s/blob/v1.37.4+k0s.0/pkg/supervisor/supervisor.go#L255
const k0sService = "k0scontroller.service"

// Process is one entry of the process table: its name, its owner and its cgroup.
type Process struct {
	Comm   string
	UID    int
	Cgroup string
}

func (p Process) controlPlane() bool {
	service, ok := strings.CutPrefix(p.Cgroup, "/system.slice/")
	return ok && slices.ContainsFunc(controlPlane, func(name string) bool {
		return p.Comm == commOf(name) && (service == k0sService || service == name+".service")
	})
}

// The kernel keeps 15 bytes of a name:
// https://github.com/torvalds/linux/blob/v6.12/include/linux/sched.h#L306
func commOf(name string) string { return name[:min(len(name), 15)] }

// Proc is the process table, read through a seam so a test needs no /proc and
// box never depends on this host's processes being the cluster's.
type Proc interface {
	// PIDs lists the process table's numeric entries.
	PIDs() ([]int, error)
	// Process reads one entry; a process that has exited is reported as gone.
	Process(pid int) (Process, error)
}

// LinuxProc reads /proc; Root is "" for this host's.
type LinuxProc struct{ Root string }

func (l LinuxProc) root() string {
	if l.Root == "" {
		return "/proc"
	}
	return l.Root
}

// PIDs is every numeric directory under /proc.
func (l LinuxProc) PIDs() ([]int, error) {
	dir, err := os.Open(l.root())
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, name := range names {
		if pid, err := strconv.Atoi(name); err == nil && pid > 0 {
			out = append(out, pid)
		}
	}
	return out, nil
}

func (l LinuxProc) Process(pid int) (Process, error) {
	dir, err := os.OpenRoot(filepath.Join(l.root(), strconv.Itoa(pid)))
	if err != nil {
		return Process{}, err
	}
	defer dir.Close()
	p, err := readProcess(dir)
	return p, gone(err)
}

func readProcess(dir *os.Root) (Process, error) {
	comm, err := readProc(dir, "comm")
	if err != nil {
		return Process{}, err
	}
	cgroup, err := readProc(dir, "cgroup")
	if err != nil {
		return Process{}, err
	}
	info, err := dir.Stat(".")
	if err != nil {
		return Process{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Process{}, fmt.Errorf("%s: no owner", dir.Name())
	}
	return Process{Comm: strings.TrimSpace(comm), UID: int(stat.Uid), Cgroup: systemdCgroup(cgroup)}, nil
}

func readProc(dir *os.Root, name string) (string, error) {
	f, err := dir.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := readComm(f)
	return string(raw), err
}

// systemd's own hierarchy is "0::" on cgroup v2 and "name=systemd" before it:
// https://man7.org/linux/man-pages/man7/cgroups.7.html
func systemdCgroup(raw string) string {
	var unified string
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.SplitN(line, ":", 3)
		if len(fields) != 3 {
			continue
		}
		switch {
		case fields[1] == "name=systemd":
			return fields[2]
		case fields[0] == "0" && fields[1] == "":
			unified = fields[2]
		}
	}
	return unified
}

// readComm reports a process that exited after its comm was opened as gone: the
// kernel answers that read with ESRCH (fs/proc/base.c:1753 at v6.12).
func readComm(comm io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(comm)
	return raw, gone(err)
}

func gone(err error) error {
	if errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return err
}

// TrustedUIDs is root and every uid the cluster's own control plane runs as.
func TrustedUIDs(proc Proc, k0s bool) ([]int, error) {
	pids, err := proc.PIDs()
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	trusted := []int{0}
	unproven, found := 0, false
	for _, pid := range pids {
		p, err := proc.Process(pid)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read process %d: %w", pid, err)
		}
		k0s = k0s || p.Cgroup == "/system.slice/"+k0sService
		switch {
		case p.controlPlane():
			trusted = append(trusted, p.UID)
			found = found || p.Comm == apiServer
		case p.UID == 0 && (p.Comm == apiServer || p.Comm == "k3s-server"):
			found = true
		case p.Comm == apiServer:
			unproven = p.UID
		}
	}
	if !found && k0s {
		return nil, fmt.Errorf("%s isn't running", apiServer)
	}
	if !found && unproven != 0 {
		return nil, fmt.Errorf("can't confirm that %s (uid %d) belongs to the cluster", apiServer, unproven)
	}
	slices.Sort(trusted)
	return slices.Compact(trusted), nil
}
