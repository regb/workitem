package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/regb/workitem/internal/nofollow"
)

type LaunchSpec struct {
	Path    string
	Args    []string
	CWD     string
	Env     []string
	LogPath string
}

type Launcher interface {
	Start(spec LaunchSpec) (int, error)
}

type ExecLauncher struct{}

func (ExecLauncher) Start(spec LaunchSpec) (int, error) {
	if spec.Path == "" {
		return 0, fmt.Errorf("agent runtime executable path is required")
	}
	cmd := exec.Command(spec.Path, spec.Args...)
	cmd.Dir = spec.CWD
	cmd.Env = spec.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdin, err := os.Open(os.DevNull)
	if err != nil {
		return 0, err
	}
	defer stdin.Close()
	cmd.Stdin = stdin
	var log *os.File
	if spec.LogPath != "" {
		if err := os.MkdirAll(filepath.Dir(spec.LogPath), 0o700); err != nil {
			return 0, err
		}
		log, err = nofollow.OpenLog(spec.LogPath)
		if err != nil {
			return 0, err
		}
		defer log.Close()
		cmd.Stdout = log
		cmd.Stderr = log
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	// The host runs in its own session, but this process stays its parent:
	// wait for it, so that a host that exits is reaped rather than left a
	// zombie until this process ends.
	go func() { _ = cmd.Wait() }()
	return cmd.Process.Pid, nil
}
