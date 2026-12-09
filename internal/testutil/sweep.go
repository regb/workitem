package testutil

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/regb/workitem/internal/privateprocess"
	"github.com/regb/workitem/internal/process"
)

// supervisorFile, in an isolated root, names the process that supervises
// the run using it: its pid and start time.
const supervisorFile = "supervisor"

// recordSupervisor writes the calling process into root as its supervisor.
func recordSupervisor(root string) error {
	info, err := process.New().Info(os.Getpid())
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, supervisorFile), []byte(fmt.Sprintf("%d %d\n", os.Getpid(), info.StartTime)), 0o600)
}

// SweepStaleRoots cleans up the isolated roots under parent whose supervisor
// is gone: a run killed outright (a timeout, a closed terminal) never runs
// its cleanup, and leaves its daemons, agents and tmux servers running. It
// stops the processes running the root's executables and their descendants,
// the tmux servers on the root's sockets, and removes the root. A root
// without a supervisor file is left alone: a run may be starting in it.
func SweepStaleRoots(parent string, report io.Writer) {
	roots, _ := filepath.Glob(filepath.Join(parent, "wi-tests-*"))
	inspector := process.New()
	for _, root := range roots {
		if !ownedPrivateDir(root) || supervisorAlive(inspector, root) {
			continue
		}
		killTmuxServers(root)
		if err := privateprocess.Cleanup(root, report); err != nil {
			fmt.Fprintf(report, "sweep %s: %v\n", root, err)
			continue
		}
		_ = os.RemoveAll(root)
	}
}

// ownedPrivateDir reports a directory, not a link, that only the caller may use.
func ownedPrivateDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// supervisorAlive reports whether root's run may still be going: its
// supervisor runs, or the root does not say which process it is.
func supervisorAlive(inspector process.Inspector, root string) bool {
	data, err := os.ReadFile(filepath.Join(root, supervisorFile))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 {
		return true
	}
	pid, perr := strconv.Atoi(fields[0])
	start, serr := strconv.ParseUint(fields[1], 10, 64)
	if perr != nil || serr != nil || pid <= 0 {
		return true
	}
	info, err := inspector.Info(pid)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	return info.State != "Z" && info.StartedAs(start)
}

// killTmuxServers stops the tmux servers listening on sockets under root,
// each by its own socket: they run the system's tmux, so the process
// cleanup, which goes by executable, does not see them.
func killTmuxServers(root string) {
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		// tmux's own (TMUX_TMPDIR/tmux-UID/NAME) and wi's private ones
		// (tmux-*.sock); never the daemon's, which would not answer tmux.
		tmuxSocket := strings.HasPrefix(filepath.Base(filepath.Dir(path)), "tmux-") || strings.HasPrefix(filepath.Base(path), "tmux-")
		if entry.Type()&os.ModeSocket == 0 || !tmuxSocket {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "tmux", "-S", path, "kill-server")
		cmd.Env = withoutTmux(os.Environ())
		_ = cmd.Run()
		return nil
	})
}

func withoutTmux(env []string) []string {
	out := env[:0:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, "TMUX=") && !strings.HasPrefix(entry, "TMUX_PANE=") {
			out = append(out, entry)
		}
	}
	return out
}
