package hostguard

import (
	"errors"
	"io/fs"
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

func TestTrustedUIDsAreRootAndTheControlPlane(t *testing.T) {
	got, err := TrustedUIDs(fakeProc{procs: map[int]Process{
		1:   {Comm: "k0s", UID: 0},
		100: {Comm: "kine", UID: 973},
		101: {Comm: "kube-apiserver", UID: 973},
		102: {Comm: "kube-scheduler", UID: 972},
		103: {Comm: "kubelet", UID: 0},
		104: {Comm: "bash", UID: 1000},
		105: {Comm: "etcd", UID: 1001},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []int{0, 972, 973, 1001}
	if len(got) != len(want) {
		t.Fatalf("TrustedUIDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("TrustedUIDs[%d] = %d, want %d", i, got[i], want[i])
		}
	}
}

func TestTrustedUIDsKeepsRootWhenNothingElseRuns(t *testing.T) {
	got, err := TrustedUIDs(fakeProc{procs: map[int]Process{1: {Comm: "systemd", UID: 0}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != 0 {
		t.Fatalf("TrustedUIDs = %v, want just root", got)
	}
}

func TestTrustedUIDsSkipsAProcessThatExited(t *testing.T) {
	got, err := TrustedUIDs(fakeProc{
		procs: map[int]Process{1: {Comm: "kube-scheduler", UID: 972}},
		gone:  map[int]bool{2: true, 3: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != 0 || got[1] != 972 {
		t.Fatalf("TrustedUIDs = %v, want root and the scheduler", got)
	}
}
