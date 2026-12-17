package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A sandbox's processes are the host's, children of the driver's exec. A
// process an exec leaves running (a server started in the background) keeps
// its exec's process group. The driver tracks those groups in the slot's
// state, and stop and destroy end them, so that a warm slot's next claim
// finds nothing of the previous one running. A process that left its group
// (a new session) is not tracked.
//
// A group is named by its ID and the start times of the members seen when
// it was tracked: it is ended only while one of them still runs in it, so a
// process group ID the system reused for another program is never signalled.

type trackedGroup struct {
	Group   int           `json:"group"`
	Members []groupMember `json:"members"`
}

type groupMember struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

const groupsFile = "groups.json"

// processTable lists the host's processes: ID, group and start time.
func processTable(ctx context.Context) ([]processEntry, error) {
	ps := "/bin/ps"
	if _, err := os.Stat(ps); err != nil {
		if ps, err = exec.LookPath("ps"); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ps, "-A", "-o", "pid=", "-o", "pgid=", "-o", "lstart=")
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC"}
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseProcessTable(out), nil
}

type processEntry struct {
	PID, Group int
	Start      string
}

func parseProcessTable(out []byte) []processEntry {
	var entries []processEntry
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		group, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 1 || group <= 1 {
			continue
		}
		entries = append(entries, processEntry{PID: pid, Group: group, Start: strings.Join(fields[2:], " ")})
	}
	return entries
}

// trackGroup records a process group an exec left running.
func trackGroup(ctx context.Context, state string, group int) error {
	table, err := processTable(ctx)
	if err != nil {
		return err
	}
	tracked := trackedGroup{Group: group}
	for _, entry := range table {
		if entry.Group == group {
			tracked.Members = append(tracked.Members, groupMember{PID: entry.PID, Start: entry.Start})
		}
	}
	if len(tracked.Members) == 0 {
		return nil
	}
	unlock, err := lock(state)
	if err != nil {
		return err
	}
	defer unlock()
	groups, err := readGroups(state)
	if err != nil {
		return err
	}
	kept := groups[:0]
	for _, g := range groups {
		if g.Group != group {
			kept = append(kept, g)
		}
	}
	data, err := json.Marshal(append(kept, tracked))
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(state, groupsFile), data)
}

func readGroups(state string) ([]trackedGroup, error) {
	data, err := os.ReadFile(filepath.Join(state, groupsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var groups []trackedGroup
	if err := json.Unmarshal(data, &groups); err != nil {
		// A damaged record ends nothing, and is replaced.
		return nil, nil
	}
	return groups, nil
}

// endGroups kills the tracked groups that still run one of the members
// they were tracked with, and forgets every tracked group.
func endGroups(ctx context.Context, state string) error {
	unlock, err := lock(state)
	if err != nil {
		return err
	}
	defer unlock()
	groups, err := readGroups(state)
	if err != nil || len(groups) == 0 {
		return err
	}
	table, err := processTable(ctx)
	if err != nil {
		return err
	}
	running := map[groupMember]int{}
	for _, entry := range table {
		running[groupMember{PID: entry.PID, Start: entry.Start}] = entry.Group
	}
	for _, g := range groups {
		for _, member := range g.Members {
			if group, ok := running[member]; ok && group == g.Group {
				_ = syscall.Kill(-g.Group, syscall.SIGKILL)
				break
			}
		}
	}
	err = os.Remove(filepath.Join(state, groupsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
