// Command directory exposes the non-isolating directory driver for API tests.
// It appends every exec's argv to ExecLog in the configured directory, so a
// test can tell that a process ran through the driver rather than on the host.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/slotdrivers/directory"
	"github.com/regb/workitem/internal/slotdrivers/ttysession"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// ExecLog matches apitest.DirectoryExecLog.
const ExecLog = "exec.log"

// HostileGit, an executable at a slot's root, replaces git for every
// command the daemon runs in the slot as git itself (not Git run by its
// scripts): a test's stand-in for a slot that replaced its Git. It matches
// apitest.DirectoryHostileGit.
const HostileGit = "hostile-git"

// Unreachable matches apitest.DirectoryUnreachable.
const Unreachable = "unreachable"

type logged struct{ directory.Driver }

func (d logged) Exec(ctx context.Context, raw, handle json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	var config directory.Config
	if json.Unmarshal(raw, &config) == nil && filepath.IsAbs(config.Dir) {
		if file, err := os.OpenFile(filepath.Join(config.Dir, ExecLog), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600); err == nil {
			fmt.Fprintln(file, strings.Join(request.Argv, " "))
			file.Close()
		}
	}
	if _, err := os.Stat(filepath.Join(config.Dir, Unreachable)); config.Dir != "" && err == nil {
		return 0, fmt.Errorf("the slot is out of reach")
	}
	if len(request.Argv) > 0 && filepath.Base(request.Argv[0]) == "git" && request.Dir != "" {
		for _, dir := range []string{request.Dir, filepath.Dir(request.Dir)} {
			candidate := filepath.Join(dir, HostileGit)
			if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o100 != 0 {
				request.Argv = append([]string{candidate}, request.Argv[1:]...)
				break
			}
		}
	}
	return d.Driver.Exec(ctx, raw, handle, request, stdio)
}

// relayed is the driver as one whose slots cannot share the host's
// sockets or paths, as a container's or a VM's cannot: wi reaches its agents
// through a slot agent. It matches apitest.DirectoryRelayed.
type relayed struct{ logged }

func (relayed) Describe() slotprotocol.Description {
	d := directory.Driver{}.Describe()
	d.Capabilities.Sockets, d.Capabilities.Mount, d.Capabilities.TTY = false, false, true
	return d
}

// Exec gives processes a home of the slot's, as a container's image does.
func (d relayed) Exec(ctx context.Context, raw, handle json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	var config directory.Config
	if json.Unmarshal(raw, &config) == nil && filepath.IsAbs(config.Dir) {
		if _, set := request.Env["HOME"]; !set {
			home := filepath.Join(config.Dir, "home")
			_ = os.MkdirAll(home, 0o700)
			if request.Env == nil {
				request.Env = map[string]string{}
			}
			request.Env["HOME"] = home
		}
	}
	if request.TTY {
		return terminal(ctx, request, stdio)
	}
	return d.logged.Exec(ctx, raw, handle, request, stdio)
}

// terminal runs a process on the caller's terminal, which the directory
// driver does not.
func terminal(ctx context.Context, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	cmd := exec.CommandContext(ctx, request.Argv[0], request.Argv[1:]...)
	if request.Argv0 != "" {
		cmd.Args[0] = request.Argv0
	}
	cmd.Dir, cmd.Env = request.Dir, []string{}
	for name, value := range request.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdio.Stdin, stdio.Stdout, stdio.Stderr
	cmd.SysProcAttr = ttysession.Attr(stdio.Stdin)
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// ephemeral is the relayed driver as one whose slots last for one claim and
// may be lost at any time, as a cluster's pods. It matches
// apitest.DirectoryEphemeral.
type ephemeral struct{ relayed }

func (ephemeral) Describe() slotprotocol.Description {
	d := relayed{}.Describe()
	d.Capabilities.Persistent, d.Capabilities.Stop = false, false
	return d
}

func (d ephemeral) Status(ctx context.Context, raw, handle json.RawMessage) (slotprotocol.Status, error) {
	status, err := d.relayed.Status(ctx, raw, handle)
	if err == nil && status.State == slotprotocol.StateMissing {
		status.Message = "evicted by the test"
	}
	return status, err
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "--ephemeral" {
		slotprotocol.Main(context.Background(), ephemeral{}, args[1:])
		return
	}
	if len(args) > 0 && args[0] == "--relayed" {
		slotprotocol.Main(context.Background(), relayed{}, args[1:])
		return
	}
	slotprotocol.Main(context.Background(), logged{}, args)
}
