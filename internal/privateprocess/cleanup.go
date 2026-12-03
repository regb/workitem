// Package privateprocess cleans up executables in an exclusively owned directory.
package privateprocess

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/regb/workitem/internal/process"
)

// Cleanup stops processes executing files inside root and their observed
// descendants. The caller must exclusively own root. Never pass a shared build
// directory. Executable paths and start identities are rechecked before each
// signal; argv text and process names are not evidence of ownership.
func Cleanup(root string, report io.Writer) error {
	return cleanup(root, report, false, 3)
}

// CleanupTest also selects descendants of the calling test process. Some test
// helpers re-execute the Go test binary, which lives outside the private root.
// Call only at the end of TestMain, after all tests and their cleanup finished.
func CleanupTest(root string, report io.Writer) error {
	return cleanup(root, report, true, 3)
}

func cleanup(root string, report io.Writer, includeChildren bool, attempts int) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) == string(filepath.Separator) {
		return fmt.Errorf("cleanup needs an absolute private directory: %q", root)
	}
	originalRoot := filepath.Clean(root)
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	inspector := process.New()
	table, err := inspector.List()
	if err != nil {
		return err
	}
	type identity struct {
		info process.Info
		exe  string
	}
	targets := map[int]identity{}
	// Exclude this process and its ancestors even if the caller placed its
	// own test executable in the root.
	excluded := map[int]bool{}
	for pid := os.Getpid(); pid > 0 && !excluded[pid]; {
		excluded[pid] = true
		pid = table[pid].PPID
	}
	for pid, info := range table {
		if excluded[pid] || info.State == "Z" {
			continue
		}
		exe, err := inspector.Executable(pid)
		if err != nil {
			continue
		}
		canonical, err := filepath.EvalSymlinks(exe)
		inside := strings.HasPrefix(canonical, root+string(filepath.Separator))
		if err != nil {
			// The fixture may already have removed its binary. Retain both
			// spellings of macOS's /tmp -> /private/tmp directory alias.
			inside = strings.HasPrefix(exe, root+string(filepath.Separator)) || strings.HasPrefix(exe, originalRoot+string(filepath.Separator))
		}
		if inside {
			targets[pid] = identity{info, exe}
		}
	}
	if includeChildren {
		for pid, info := range table {
			if info.PPID == os.Getpid() && !excluded[pid] && info.State != "Z" {
				if exe, err := inspector.Executable(pid); err == nil {
					targets[pid] = identity{info, exe}
				}
			}
		}
	}
	// Capture descendants before stopping their parents. A child may run a
	// shared executable, but must have an observed parent in our private tree.
	for changed := true; changed; {
		changed = false
		for pid, info := range table {
			if _, ok := targets[pid]; ok || excluded[pid] || info.State == "Z" {
				continue
			}
			if _, ok := targets[info.PPID]; !ok {
				continue
			}
			if exe, err := inspector.Executable(pid); err == nil {
				targets[pid] = identity{info, exe}
				changed = true
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}
	if attempts == 0 {
		return fmt.Errorf("private processes keep appearing under %s: %v", root, targets)
	}
	fmt.Fprintf(report, "cleaning up %d private processes under %s\n", len(targets), root)
	unverified := map[int]identity{}
	alive := func(pid int, original identity) bool {
		current, err := inspector.Info(pid)
		if os.IsNotExist(err) || err == nil && (current.State == "Z" || !current.StartedAs(original.info.StartTime)) {
			delete(unverified, pid)
			return false
		}
		if err != nil {
			unverified[pid] = original
			return false
		}
		exe, err := inspector.Executable(pid)
		if err != nil || exe != original.exe {
			unverified[pid] = original
			return false // Refuse to signal without verifying the executable.
		}
		delete(unverified, pid)
		return true
	}
	verificationError := func() error {
		for pid, original := range unverified {
			current, err := inspector.Info(pid)
			if os.IsNotExist(err) || err == nil && (current.State == "Z" || !current.StartedAs(original.info.StartTime)) {
				continue
			}
			return fmt.Errorf("cannot verify cleanup of private process %d, original executable %q", pid, original.exe)
		}
		return nil
	}
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		for pid, original := range targets {
			if alive(pid, original) {
				if err := syscall.Kill(pid, signal); err != nil && err != syscall.ESRCH {
					return fmt.Errorf("signal leaked process %d: %w", pid, err)
				}
			}
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			for pid, original := range targets {
				if !alive(pid, original) {
					// macOS can stop exposing procargs while a process is
					// exiting but before ps removes it. Keep polling rather
					// than signalling an unverified process or failing early.
					if _, pending := unverified[pid]; !pending {
						delete(targets, pid)
					}
				}
			}
			if len(targets) == 0 {
				if err := verificationError(); err != nil {
					return err
				}
				// Re-scan before removing the root. A daemon can have launched
				// another private host while the first snapshot was being read.
				return cleanup(root, report, includeChildren, attempts-1)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	if err := verificationError(); err != nil {
		return err
	}
	return fmt.Errorf("%d private processes survived cleanup under %s: %v", len(targets), root, targets)
}
