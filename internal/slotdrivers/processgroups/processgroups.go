// Package processgroups tracks the processes of slots whose execs run on the
// host, so that stopping a slot ends them.
//
// Each exec leads a process group, and a process it leaves running (a server
// started in the background) keeps that group. A driver tracks the group
// when the exec starts, settles it when the exec exits, and ends the tracked
// groups when the slot is stopped or destroyed. A process that left its
// group (a new session) is not tracked.
//
// A group is named by its ID and the start times of the members seen when it
// was recorded: it is ended only while one of them still runs in it, so a
// process group ID the system reused for another program is never signalled.
package processgroups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/regb/workitem/internal/process"
)

const (
	groupsFile = "groups.json"
	lockFile   = "groups.lock"
	// endTimeout bounds waiting for killed groups to be gone.
	endTimeout = 5 * time.Second
)

type group struct {
	Group   int      `json:"group"`
	Members []member `json:"members"`
}

type member struct {
	PID     int    `json:"pid"`
	Started uint64 `json:"started"`
}

// Track records in dir the process group led by leader, a child of this
// process it has not waited for yet. dir is the driver's own state for the
// slot. A driver then checks that the slot was not stopped meanwhile: a stop
// marks the slot before it ends the groups, so one of the two sees the other.
func Track(dir string, leader int) error {
	info, err := process.New().Info(leader)
	if err != nil {
		return err
	}
	// Only a track makes files: a slot being destroyed gets none from the
	// execs its destroy ended.
	file, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	file.Close()
	return update(dir, leader, []member{{PID: leader, Started: info.StartTime}})
}

// Settle records what the group's exec, which has exited, left running, and
// forgets the group when that is nothing.
func Settle(dir string, leader int) error {
	var members []member
	if syscall.Kill(-leader, 0) == nil {
		table, err := process.New().List()
		if err != nil {
			return err
		}
		for _, info := range table {
			if info.PGRP == leader && info.State != "Z" {
				members = append(members, member{PID: info.PID, Started: info.StartTime})
			}
		}
	}
	return update(dir, leader, members)
}

// update replaces the record of one group; no members removes it.
func update(dir string, id int, members []member) error {
	unlock, err := lock(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	groups, err := read(dir)
	if err != nil {
		return err
	}
	kept := []group{}
	for _, g := range groups {
		if g.Group != id {
			kept = append(kept, g)
		}
	}
	if len(members) > 0 {
		kept = append(kept, group{Group: id, Members: members})
	}
	return write(dir, kept)
}

// End kills the tracked groups that still run one of the members they were
// recorded with, waits until they are gone, and forgets them.
func End(ctx context.Context, dir string) error {
	unlock, err := lock(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	groups, err := read(dir)
	if err != nil || len(groups) == 0 {
		return err
	}
	table, err := process.New().List()
	if err != nil {
		return err
	}
	killed := map[int]bool{}
	for _, g := range groups {
		for _, m := range g.Members {
			if info, ok := table[m.PID]; ok && info.StartTime == m.Started && info.PGRP == g.Group && g.Group > 1 {
				_ = syscall.Kill(-g.Group, syscall.SIGKILL)
				killed[g.Group] = true
				break
			}
		}
	}
	for deadline := time.Now().Add(endTimeout); len(killed) > 0; {
		if table, err = process.New().List(); err != nil {
			return err
		}
		left := map[int]bool{}
		for _, info := range table {
			if killed[info.PGRP] && info.State != "Z" {
				left[info.PGRP] = true
			}
		}
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d process groups of the slot do not end", len(left))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return write(dir, nil)
}

func read(dir string) ([]group, error) {
	file, err := os.OpenFile(filepath.Join(dir, groupsFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var groups []group
	if err := json.NewDecoder(file).Decode(&groups); err != nil {
		// A damaged record ends nothing, and is replaced.
		return nil, nil
	}
	return groups, nil
}

func write(dir string, groups []group) error {
	path := filepath.Join(dir, groupsFile)
	if len(groups) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(groups)
	if err != nil {
		return err
	}
	temporary := path + ".new"
	_ = os.Remove(temporary)
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// lock serializes changes to a slot's groups across processes. No lock file
// means that nothing was tracked.
func lock(dir string) (func(), error) {
	file, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN); file.Close() }, nil
}
