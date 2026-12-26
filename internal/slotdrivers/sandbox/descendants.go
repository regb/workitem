package sandbox

import (
	"os"
	"strconv"
	"strings"
)

// descendants lists the processes below pid, from Linux's /proc; elsewhere
// it finds none.
func descendants(pid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, entry := range entries {
		id, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		// PID (COMMAND) STATE PARENT ...: the command may hold anything.
		_, rest, _ := strings.Cut(string(stat[strings.LastIndexByte(string(stat), ')')+1:]), " ")
		fields := strings.Fields(rest)
		if len(fields) < 2 {
			continue
		}
		if parent, err := strconv.Atoi(fields[1]); err == nil {
			children[parent] = append(children[parent], id)
		}
	}
	var out []int
	for pending := children[pid]; len(pending) > 0; pending = pending[1:] {
		out = append(out, pending[0])
		pending = append(pending, children[pending[0]]...)
	}
	return out
}
