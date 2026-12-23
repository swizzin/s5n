package update

import (
	"os"
	"strconv"
	"strings"
)

// stoppedByMark is beside stoppedMark and names the box process that stopped the app, so
// status can tell a copy that is running from one a killed run left (#557).
const stoppedByMark = "box.s5n/stopped-by"

// processID names one process for good: this boot, its pid and its start time, field 22 of
// https://man7.org/linux/man-pages/man5/proc_pid_stat.5.html. Empty when it isn't running.
func processID(pid string) string {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return ""
	}
	return strings.TrimSpace(string(boot)) + "." + pid + "." + fields[19]
}

func thisProcess() string { return processID(strconv.Itoa(os.Getpid())) }

func stillRunning(id string) bool {
	parts := strings.Split(id, ".")
	if len(parts) != 3 {
		return false
	}
	if _, err := strconv.ParseUint(parts[1], 10, 32); err != nil {
		return false
	}
	return processID(parts[1]) == id
}
