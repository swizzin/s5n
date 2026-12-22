package hostguard

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// ControlPlane is the comm of every process the guard trusts besides root: the
// API server dials webhooks and metrics in the pod network, and the rest are the
// control plane's own components on the distributions box runs. Names, not
// paths: comm is what /proc keeps.
var ControlPlane = []string{
	"kube-apiserver",
	"kube-controller-manager",
	"kube-scheduler",
	"kine",
	"etcd",
	"konnectivity-server",
}

// Process is one entry of the process table: its name and its owner.
type Process struct {
	Comm string
	UID  int
}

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

func (p LinuxProc) root() string {
	if p.Root == "" {
		return "/proc"
	}
	return p.Root
}

// PIDs is every numeric directory under /proc.
func (p LinuxProc) PIDs() ([]int, error) {
	dir, err := os.Open(p.root())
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

// Process reads one process's comm and the uid that owns its /proc entry.
func (p LinuxProc) Process(pid int) (Process, error) {
	dir := filepath.Join(p.root(), strconv.Itoa(pid))
	comm, err := os.Open(filepath.Join(dir, "comm"))
	if err != nil {
		return Process{}, err
	}
	defer comm.Close()
	raw, err := readComm(comm)
	if err != nil {
		return Process{}, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return Process{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Process{}, fmt.Errorf("%s: no owner", dir)
	}
	return Process{Comm: strings.TrimSpace(string(raw)), UID: int(stat.Uid)}, nil
}

// readComm reports a process that exited after its comm was opened as gone: the
// kernel answers that read with ESRCH (fs/proc/base.c:1753 at v6.12).
func readComm(comm io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(comm)
	if errors.Is(err, syscall.ESRCH) {
		return nil, fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return raw, err
}

// TrustedUIDs is root and every uid running one of ControlPlane: the numbers the
// rule carries, never the names.
func TrustedUIDs(proc Proc) ([]int, error) {
	pids, err := proc.PIDs()
	if err != nil {
		return nil, fmt.Errorf("read the process table: %w", err)
	}
	trusted := map[int]bool{0: true}
	for _, pid := range pids {
		p, err := proc.Process(pid)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				// Exited between the two reads: the name of a pid is not a fact
				// box can wait for.
				continue
			}
			return nil, fmt.Errorf("read process %d: %w", pid, err)
		}
		if isControlPlane(p.Comm) {
			trusted[p.UID] = true
		}
	}
	out := make([]int, 0, len(trusted))
	for uid := range trusted {
		out = append(out, uid)
	}
	sort.Ints(out)
	return out, nil
}

func isControlPlane(comm string) bool {
	for _, name := range ControlPlane {
		if comm == name {
			return true
		}
	}
	return false
}
