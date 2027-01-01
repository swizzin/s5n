package hostguard

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type fakeProc struct {
	procs map[int]Process
	// gone are pids whose name reads fail: exited between the two reads.
	gone map[int]bool
}

func (f fakeProc) PIDs() ([]int, error) {
	var out []int
	for pid := range f.procs {
		out = append(out, pid)
	}
	for pid := range f.gone {
		out = append(out, pid)
	}
	return out, nil
}

func (f fakeProc) Process(pid int) (Process, error) {
	if f.gone[pid] {
		return Process{}, fs.ErrNotExist
	}
	p, ok := f.procs[pid]
	if !ok {
		return Process{}, errors.New("no such process")
	}
	return p, nil
}

const k0sCgroup = "/system.slice/k0scontroller.service"

func TestTrustedUIDs(t *testing.T) {
	const session = "/user.slice/user-1001.slice/session-4.scope"
	const pod = "/kubepods/besteffort/pod1f0c/8a61"
	k0s := map[int]Process{
		1:   {Comm: "systemd", Cgroup: "/init.scope"},
		100: {Comm: "k0s", Cgroup: k0sCgroup},
		101: {Comm: "kine", UID: 973, Cgroup: k0sCgroup},
		102: {Comm: "kube-apiserver", UID: 973, Cgroup: k0sCgroup},
		103: {Comm: "kube-scheduler", UID: 972, Cgroup: k0sCgroup},
		104: {Comm: "containerd-shim", Cgroup: k0sCgroup},
	}
	for _, tc := range []struct {
		name string
		base map[int]Process
		more []Process
		want []int
	}{
		{"k0s", k0s, nil, []int{0, 972, 973}},
		{"names the kernel cuts short", k0s, []Process{{"kube-controller", 971, k0sCgroup}, {"konnectivity-se", 974, k0sCgroup}}, []int{0, 971, 972, 973, 974}},
		{"a user's session", k0s, []Process{{"kine", 1001, session}, {"kube-apiserver", 1001, session}}, []int{0, 972, 973}},
		{"a pod", k0s, []Process{{"etcd", 1001, pod}}, []int{0, 972, 973}},
		{"another service", k0s, []Process{{"etcd", 1001, "/system.slice/cron.service"}}, []int{0, 972, 973}},
		{"k0s's cgroup name below a user's", k0s, []Process{{"etcd", 1001, session + k0sCgroup}}, []int{0, 972, 973}},
		{"below k0s's cgroup", k0s, []Process{{"etcd", 1001, k0sCgroup + "/app"}}, []int{0, 972, 973}},
		{"another process of k0s's service", k0s, []Process{{"sh", 1001, k0sCgroup}}, []int{0, 972, 973}},
		{"a service for each component", nil, []Process{{"kube-apiserver", 990, "/system.slice/kube-apiserver.service"}, {"etcd", 991, "/system.slice/etcd.service"}}, []int{0, 990, 991}},
		{"an API server in a pod, as root", nil, []Process{{"kube-apiserver", 0, pod}, {"kube-apiserver", 1001, session}}, []int{0}},
		{"k3s", nil, []Process{{"k3s-server", 0, "/system.slice/k3s.service"}, {"kube-apiserver", 1001, session}}, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			procs := maps.Clone(tc.base)
			if procs == nil {
				procs = map[int]Process{}
			}
			for i, p := range tc.more {
				procs[1000+i] = p
			}
			got, err := TrustedUIDs(fakeProc{procs: procs}, false)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("TrustedUIDs = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestAnAPIServerBoxCannotConfirmIsAnError(t *testing.T) {
	got, err := TrustedUIDs(fakeProc{procs: map[int]Process{
		1: {Comm: "kube-apiserver", UID: 1234, Cgroup: "/kubepods/burstable/pod1f0c/8a61"},
	}}, false)
	if err == nil || !strings.Contains(err.Error(), "uid 1234") {
		t.Errorf("TrustedUIDs = %v, %v, want an error that names the uid", got, err)
	}
}

func TestK0sWithoutItsAPIServerIsAnError(t *testing.T) {
	got, err := TrustedUIDs(fakeProc{procs: map[int]Process{
		1: {Comm: "k0s", Cgroup: k0sCgroup},
		2: {Comm: "kube-scheduler", UID: 972, Cgroup: k0sCgroup},
		3: {Comm: "kube-apiserver", UID: 1001, Cgroup: "/user.slice"},
	}}, false)
	if err == nil || !strings.Contains(err.Error(), "isn't running") {
		t.Errorf("TrustedUIDs = %v, %v, want an error", got, err)
	}
}

func TestTrustedUIDsReadsThisHostsProcesses(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root is always trusted")
	}
	cmd := exec.Command("sh", "-c", "echo kine >/proc/self/comm; echo; read -r _")
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	ready, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if _, err := ready.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	p, err := LinuxProc{}.Process(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if p.Comm != "kine" || p.UID != os.Getuid() || !strings.HasPrefix(p.Cgroup, "/") {
		t.Fatalf("Process = %+v", p)
	}
	got, err := TrustedUIDs(LinuxProc{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got, os.Getuid()) {
		t.Errorf("TrustedUIDs = %v, which has this test's own uid", got)
	}
}

func TestAProcessThatExitsWhileItIsReadIsGone(t *testing.T) {
	sleep := exec.Command("sleep", "60")
	if err := sleep.Start(); err != nil {
		t.Skip(err)
	}
	dir, err := os.OpenRoot(filepath.Join("/proc", strconv.Itoa(sleep.Process.Pid)))
	_ = sleep.Process.Kill()
	_ = sleep.Wait()
	if err != nil {
		t.Skip(err)
	}
	defer dir.Close()
	if _, err := readProcess(dir); !errors.Is(gone(err), fs.ErrNotExist) {
		t.Errorf("readProcess = %v, want fs.ErrNotExist", err)
	}
}

func TestSystemdCgroup(t *testing.T) {
	for name, tc := range map[string]struct{ raw, want string }{
		"v2":     {"0::" + k0sCgroup + "\n", k0sCgroup},
		"v1":     {"5:cpu,cpuacct:/kubepods\n1:name=systemd:" + k0sCgroup + "\n", k0sCgroup},
		"hybrid": {"1:name=systemd:" + k0sCgroup + "\n0::/other\n", k0sCgroup},
		"none":   {"5:cpu,cpuacct:" + k0sCgroup + "\n", ""},
	} {
		if got := systemdCgroup(tc.raw); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestTrustedUIDsKeepsRootWhenNothingElseRuns(t *testing.T) {
	got, err := TrustedUIDs(fakeProc{procs: map[int]Process{1: {Comm: "systemd", UID: 0}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != 0 {
		t.Fatalf("TrustedUIDs = %v, want just root", got)
	}
}

func TestTrustedUIDsSkipsAProcessThatExited(t *testing.T) {
	got, err := TrustedUIDs(fakeProc{
		procs: map[int]Process{1: {Comm: "kube-apiserver", UID: 972, Cgroup: k0sCgroup}},
		gone:  map[int]bool{2: true, 3: true},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != 0 || got[1] != 972 {
		t.Fatalf("TrustedUIDs = %v, want root and the API server", got)
	}
}

func TestReadCommReportsAnExitedProcessAsGone(t *testing.T) {
	sleep := exec.Command("sleep", "60")
	if err := sleep.Start(); err != nil {
		t.Skipf("no process to end: %v", err)
	}
	comm, err := os.Open(filepath.Join("/proc", strconv.Itoa(sleep.Process.Pid), "comm"))
	if err != nil {
		_ = sleep.Process.Kill()
		_ = sleep.Wait()
		t.Skipf("no /proc: %v", err)
	}
	defer comm.Close()
	if err := sleep.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = sleep.Wait()
	if _, err := readComm(comm); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("readComm = %v, want fs.ErrNotExist", err)
	}
}
