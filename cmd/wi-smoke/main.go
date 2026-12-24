// wi-smoke runs a command with a disposable copy of an item's private wi build.
// It is installed only alongside private builds, never into the shared GOBIN.
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/regb/workitem/internal/privateprocess"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: /path/to/wi/builds/ITEM/bin/wi-smoke COMMAND [ARG...]")
		return 2
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	self, err = filepath.EvalSymlinks(self)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	bin := filepath.Dir(self)
	builds := filepath.Dir(filepath.Dir(bin))
	if filepath.Base(bin) != "bin" || filepath.Base(builds) != "builds" || filepath.Base(filepath.Dir(builds)) != "wi" {
		fmt.Fprintln(os.Stderr, "wi-smoke must run from an item's private wi/builds/ITEM/bin directory")
		return 1
	}
	root, err := os.MkdirTemp("/tmp", "wi-smoke-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return runInRoot(root, bin, args)
}

func runInRoot(root, bin string, args []string) (code int) {
	defer func() {
		if err := privateprocess.Cleanup(root, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "wi-smoke: cleanup failed; preserving", root, err)
			code = 1
			return
		}
		_ = os.RemoveAll(root)
	}()
	// Copy rather than execute the build in place. Concurrent smoke tests of
	// the same build then have different kernel executable paths, so cleanup
	// cannot select another smoke test's daemon or runtime hosts.
	for _, part := range []string{"bin", "home", "data", "config", "cache", "state", "run", "pi", "tmux", "go"} {
		if err := os.Mkdir(filepath.Join(root, part), 0700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	// The builds for other platforms go with wi: its slots run them.
	for _, name := range []string{"wi", "wi-github", "wi-usage", "wi-linux-arm64", "wi-linux-amd64", "wi-darwin-arm64"} {
		err := privateprocess.CopyExecutable(filepath.Join(bin, name), filepath.Join(root, "bin", name))
		if os.IsNotExist(err) && name != "wi" {
			continue
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	env := privateprocess.Environment(os.Environ(), root)
	path := filepath.Join(root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	for i, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			env[i] = "PATH=" + path
		}
	}
	fmt.Fprintln(os.Stderr, "wi-smoke: isolated root", root)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	command := args[0]
	if !strings.ContainsRune(command, filepath.Separator) {
		for _, dir := range filepath.SplitList(path) {
			candidate := filepath.Join(dir, command)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
				command = candidate
				break
			}
		}
	}
	cmd := exec.CommandContext(ctx, command, args[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "wi-smoke:", err)
		code = 1
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
			code = exit.ExitCode()
		}
	}
	// Ask this namespace's daemon to shut down first. An absent daemon is
	// normal. Cleanup also handles detached hosts and unresponsive processes.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	stop := exec.CommandContext(stopCtx, filepath.Join(root, "bin", "wi"), "daemon", "stop")
	stop.Env = env
	_ = stop.Run()
	return code
}
