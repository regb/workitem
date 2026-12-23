package agentdriver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/regb/workitem/agentdriver/protocol"
)

// driverBootstrapTimeout bounds a driver's launch handshake. A driver that
// exits first fails it at once. Tests shorten it.
var driverBootstrapTimeout = driverprotocol.StartTimeout

// Executor runs the driver in its claimed slot. The runtime host retains
// bootstrap, event and control socket ownership.
type Executor func(context.Context, string, []string, []string) error

type executorKey struct{}

// WithExecutor supplies checkout-side process execution without coupling the
// runtime host to workspace policy.
func WithExecutor(ctx context.Context, execute Executor) context.Context {
	return context.WithValue(ctx, executorKey{}, execute)
}

// exitedReplyGrace is how long the reply of a driver that exited is awaited.
const exitedReplyGrace = 200 * time.Millisecond

type launchRewriteKey struct{}

// WithLaunchRewrite has Run give the driver rewrite(request) instead of
// request: a driver in a slot the host cannot reach sees the slot's paths
// for the runtime's sockets, log and conversation, while Run keeps serving
// its bootstrap socket on the host. A rewrite that fails stops the driver.
func WithLaunchRewrite(ctx context.Context, rewrite func(driverprotocol.LaunchRequest) (driverprotocol.LaunchRequest, error)) context.Context {
	return context.WithValue(ctx, launchRewriteKey{}, rewrite)
}

// Run starts one trusted driver process and supplies its launch request over a
// private bootstrap socket. Standard input and output remain attached so TUI
// drivers can hand them to their backend.
func Run(ctx context.Context, path string, args []string, request driverprotocol.LaunchRequest, env []string, onReady func(driverprotocol.Ready) error) error {
	if path == "" {
		return fmt.Errorf("agent driver executable is required")
	}
	bootstrapPath := filepath.Join(filepath.Dir(request.Runtime.ControlSocketPath), "driver.sock")
	if request.Runtime.ControlSocketPath == "" {
		return fmt.Errorf("agent driver bootstrap requires a runtime socket path")
	}
	server, err := driverprotocol.Listen(bootstrapPath)
	if err != nil {
		return fmt.Errorf("listen for agent driver: %w", err)
	}
	defer server.Close()

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	execute, _ := ctx.Value(executorKey{}).(Executor)
	if execute == nil {
		execute = func(ctx context.Context, path string, args, env []string) error {
			cmd := exec.CommandContext(ctx, path, args...)
			cmd.Dir = request.Runtime.CWD
			cmd.Env = env
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			return cmd.Run()
		}
	}
	readyCtx, cancelReady := context.WithTimeout(runCtx, driverBootstrapTimeout)
	defer cancelReady()
	done := make(chan error, 1)
	go func() {
		done <- execute(runCtx, path, args, withDriverBootstrapSocket(env, bootstrapPath))
		// What the driver said before it exited may still be unread.
		time.AfterFunc(exitedReplyGrace, cancelReady)
	}()
	stop := func(err error) error {
		cancelRun()
		<-done
		return err
	}
	served := request
	if rewrite, _ := ctx.Value(launchRewriteKey{}).(func(driverprotocol.LaunchRequest) (driverprotocol.LaunchRequest, error)); rewrite != nil {
		var err error
		if served, err = rewrite(request); err != nil {
			cancelReady()
			return stop(err)
		}
	}
	ready, handshakeErr := server.ServeOnce(readyCtx, served)
	cancelReady()
	if handshakeErr != nil {
		// A driver that said why it refuses is not reported by its exit code.
		var rejected *driverprotocol.RejectedError
		if errors.As(handshakeErr, &rejected) {
			return stop(handshakeErr)
		}
		// Execution may have failed before opening the bootstrap socket. Its
		// result is queued before cancelReady wakes ServeOnce; do not replace
		// a missing executable or a stale slot fence with context.Canceled.
		select {
		case err := <-done:
			if err != nil {
				return fmt.Errorf("start agent driver %s: %w", filepath.Base(path), err)
			}
			return handshakeErr
		default:
			// The socket's own deadline may pass just before the context's.
			if errors.Is(readyCtx.Err(), context.DeadlineExceeded) || errors.Is(handshakeErr, os.ErrDeadlineExceeded) {
				handshakeErr = fmt.Errorf("agent driver %s did not answer within %s: %w", filepath.Base(path), driverBootstrapTimeout, handshakeErr)
			}
			return stop(handshakeErr)
		}
	}
	switch request.Runtime.Mode {
	case driverprotocol.ModeTUI:
		if !ready.Capabilities.NativeTUI {
			return stop(fmt.Errorf("agent driver %q does not support TUI mode", request.Driver))
		}
	case driverprotocol.ModeHeadless:
		if !ready.Capabilities.Headless {
			return stop(fmt.Errorf("agent driver %q does not support headless mode", request.Driver))
		}
	default:
		return stop(fmt.Errorf("unsupported runtime mode %q", request.Runtime.Mode))
	}
	if len(request.Skills) > 0 && !ready.Capabilities.BundledSkills {
		fmt.Fprintf(os.Stderr, "warning: agent driver %s does not support bundled skills\n", request.Driver)
	}
	if onReady != nil {
		if err := onReady(ready); err != nil {
			return stop(err)
		}
	}
	if err := <-done; err != nil {
		return fmt.Errorf("agent driver %s: %w", filepath.Base(path), err)
	}
	return nil
}

func RunOperation(ctx context.Context, path string, args []string, request driverprotocol.Request, env []string) (driverprotocol.Response, error) {
	if path == "" {
		return driverprotocol.Response{}, fmt.Errorf("agent driver executable is required")
	}
	dir, err := os.MkdirTemp("", "wi-driver-")
	if err != nil {
		return driverprotocol.Response{}, err
	}
	defer os.RemoveAll(dir)
	bootstrapPath := filepath.Join(dir, "driver.sock")
	server, err := driverprotocol.Listen(bootstrapPath)
	if err != nil {
		return driverprotocol.Response{}, fmt.Errorf("listen for agent driver: %w", err)
	}
	defer server.Close()
	cmd := exec.CommandContext(ctx, path, args...)
	// Short-lived operations may spawn auxiliary model processes. Cancel the
	// operation's own process group, never a primary runtime's process group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = withDriverBootstrapSocket(env, bootstrapPath)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return driverprotocol.Response{}, fmt.Errorf("start agent driver %s: %w", filepath.Base(path), err)
	}
	response, operationErr := server.ServeRequestOnce(ctx, request)
	if operationErr != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	waitErr := cmd.Wait()
	if operationErr != nil {
		return response, operationErr
	}
	if waitErr != nil {
		return response, fmt.Errorf("agent driver %s: %w", filepath.Base(path), waitErr)
	}
	return response, nil
}

func withDriverBootstrapSocket(env []string, path string) []string {
	key := driverprotocol.BootstrapSocketEnv + "="
	result := make([]string, 0, len(env)+1)
	for _, value := range env {
		if len(value) >= len(key) && value[:len(key)] == key {
			continue
		}
		result = append(result, value)
	}
	return append(result, key+path)
}
