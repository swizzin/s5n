package procid

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestRunningIsOneProcess(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	id := Of(pid)
	if id == "" || !Running(id) || !Running(This()) {
		t.Fatalf("a running process %q reads as ended", id)
	}
	parts := strings.Split(id, ".")
	for name, other := range map[string]string{
		"another boot":     "0." + parts[1] + "." + parts[2],
		"a reused pid":     parts[0] + "." + parts[1] + ".1",
		"no id":            "",
		"a path for a pid": parts[0] + ".../self." + parts[2],
	} {
		if Running(other) {
			t.Errorf("%s: %q reads as running", name, other)
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if Running(id) {
		t.Error("a killed process reads as running")
	}
}
