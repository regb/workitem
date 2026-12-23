// Package leftovers ends what an item's agent and commands left running on
// this host once the item gives up its worktree: a development server started
// in the background, still holding its port.
//
// wi sets Variable to the workspace claim's ID in the environment of the
// agent, the setup commands and the commands it runs for an item, and what
// they start inherits it. A process is the claim's when its environment holds
// that ID; its working directory is never a reason, since a person's editor
// or shell may be there. A person's terminals do not get the variable.
//
// The kernel may hide a process's environment (macOS hides that of Apple's
// own programs, such as /bin/sh). Such a process is the claim's only when a
// parent or a member of its process group is.
package leftovers

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/regb/workitem/internal/process"
)

// Variable marks an item's processes with its workspace claim's ID.
const Variable = "WI_CLAIM_ID"

const (
	termGrace = 3 * time.Second
	killGrace = 2 * time.Second
	poll      = 50 * time.Millisecond
)

// table is what selection reads of the host's processes.
type table struct {
	processes map[int]process.Info
	// environment reads a variable of a process; known is false when the
	// kernel does not show the process's environment.
	environment func(pid int) (value string, known bool)
	// command reads a process's executable name and arguments.
	command func(pid int) (name string, args []string)
	self    int
	// selfMarked: this process itself carries the claim's ID, so what it
	// starts for its own purposes does too.
	selfMarked bool
}

func readTable(claim string) (table, error) {
	inspector := process.New()
	processes, err := inspector.List()
	if err != nil {
		return table{}, err
	}
	return table{
		processes: processes,
		environment: func(pid int) (string, bool) {
			value, err := inspector.EnvironmentVariable(pid, Variable)
			return value, err == nil
		},
		command: func(pid int) (string, []string) {
			info, err := inspector.Info(pid)
			if err != nil {
				return "", nil
			}
			name := info.Command
			if path, err := inspector.Executable(pid); err == nil {
				name = filepath.Base(path)
			}
			return name, info.Cmdline
		},
		self:       os.Getpid(),
		selfMarked: os.Getenv(Variable) == claim,
	}, nil
}

// service reports a process that serves more than the item, whoever started
// it: a tmux server, whose panes may be a person's, the daemon, wi web, or
// the host of an agent.
func service(name string, args []string) bool {
	names := []string{unwrapped(name)}
	if len(args) > 0 {
		names = append(names, unwrapped(filepath.Base(args[0])))
	}
	for _, name := range names {
		if name == "tmux" || strings.HasPrefix(name, "tmux:") || strings.HasPrefix(name, "wi-web") {
			return true
		}
	}
	return slices.Contains(names, "wi") && len(args) > 1 && (args[1] == "daemon" || args[1] == "web" || args[1] == "agent")
}

// unwrapped is the name of a program Nix wrapped as .NAME-wrapped.
func unwrapped(name string) string {
	if inner, ok := strings.CutSuffix(name, "-wrapped"); ok {
		return strings.TrimPrefix(inner, ".")
	}
	return name
}

// selectClaim returns the processes of the claim.
func (t table) selectClaim(claim string) []process.Info {
	hidden := map[int]bool{}
	chosen := map[int]bool{}
	for pid, info := range t.processes {
		if pid <= 1 || info.State == "Z" {
			continue
		}
		value, known := t.environment(pid)
		switch {
		case !known:
			hidden[pid] = true
		case value == claim:
			chosen[pid] = true
		}
	}
	if len(chosen) == 0 {
		return nil
	}
	// Protected: this process, services, and what services started.
	services := map[int]bool{}
	isService := func(pid int) bool {
		is, seen := services[pid]
		if !seen {
			is = service(t.command(pid))
			services[pid] = is
		}
		return is
	}
	protected := func(pid int) bool {
		for steps := 0; pid > 1 && steps < 1000; steps++ {
			if pid == t.self {
				// What this process runs for the item is the item's.
				return steps == 0 || t.selfMarked
			}
			if isService(pid) {
				return true
			}
			pid = t.processes[pid].PPID
		}
		return false
	}
	for pid := range chosen {
		if protected(pid) {
			delete(chosen, pid)
		}
	}
	for grown := true; grown; {
		grown = false
		groups := map[int]bool{}
		for pid := range chosen {
			groups[t.processes[pid].PGRP] = true
		}
		for pid := range hidden {
			info := t.processes[pid]
			if (chosen[info.PPID] || info.PGRP > 1 && groups[info.PGRP]) && !protected(pid) {
				chosen[pid], grown = true, true
				delete(hidden, pid)
			}
		}
	}
	selected := make([]process.Info, 0, len(chosen))
	for pid := range chosen {
		selected = append(selected, t.processes[pid])
	}
	slices.SortFunc(selected, func(a, b process.Info) int { return cmp.Compare(a.PID, b.PID) })
	return selected
}

type identity struct {
	pid     int
	started uint64
}

// End ends the claim's processes, with SIGTERM and after a grace period
// SIGKILL, and returns warnings: what it ended, by command name, and what it
// could not. It waits until they are gone, so that their ports are free.
func End(ctx context.Context, claim string) []string {
	if claim == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), termGrace+killGrace+10*time.Second)
	defer cancel()
	names := map[identity]string{}
	termed := map[identity]bool{}
	var left []process.Info
	start := time.Now()
	for {
		// Read again each time: a process may start others as it ends.
		processes, err := readTable(claim)
		if err != nil {
			return append(report(names, nil), "could not look for processes the item left running: "+err.Error())
		}
		left = processes.selectClaim(claim)
		// A hidden process whose marked relative has ended is followed by
		// what is known of it already.
		known := map[int]bool{}
		for _, info := range left {
			known[info.PID] = true
		}
		for id := range names {
			if info, ok := processes.processes[id.pid]; ok && !known[id.pid] && info.StartTime == id.started && info.State != "Z" {
				left = append(left, info)
			}
		}
		elapsed := time.Since(start)
		if len(left) == 0 || elapsed > termGrace+killGrace || ctx.Err() != nil {
			break
		}
		for _, info := range left {
			id := identity{info.PID, info.StartTime}
			if _, seen := names[id]; !seen {
				name, _ := processes.command(info.PID)
				if name == "" {
					name = info.Command
				}
				names[id] = name
			}
			// The ID may have passed to another program since the table was
			// read.
			current, err := process.New().Info(info.PID)
			if err != nil || current.StartTime != info.StartTime {
				continue
			}
			switch {
			case elapsed > termGrace:
				_ = syscall.Kill(info.PID, syscall.SIGKILL)
			case !termed[id]:
				termed[id] = true
				_ = syscall.Kill(info.PID, syscall.SIGTERM)
			}
		}
		time.Sleep(poll)
	}
	return report(names, left)
}

func report(names map[identity]string, left []process.Info) []string {
	running := map[identity]bool{}
	for _, info := range left {
		running[identity{info.PID, info.StartTime}] = true
	}
	var ended, stuck []string
	for id, name := range names {
		if running[id] {
			stuck = append(stuck, fmt.Sprintf("%s (process %d)", name, id.pid))
		} else {
			ended = append(ended, name)
		}
	}
	var warnings []string
	if len(ended) > 0 {
		warnings = append(warnings, "ended processes the item left running: "+counted(ended))
	}
	if len(stuck) > 0 {
		slices.Sort(stuck)
		warnings = append(warnings, "could not end processes the item left running: "+strings.Join(stuck, ", "))
	}
	return warnings
}

// counted lists names once each, with how many there were.
func counted(names []string) string {
	slices.Sort(names)
	var out []string
	for i := 0; i < len(names); {
		j := i
		for j < len(names) && names[j] == names[i] {
			j++
		}
		if entry := names[i]; j-i > 1 {
			out = append(out, fmt.Sprintf("%s (%d)", entry, j-i))
		} else {
			out = append(out, entry)
		}
		i = j
	}
	return strings.Join(out, ", ")
}
