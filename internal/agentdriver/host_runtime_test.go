package agentdriver

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/testutil"
)

func TestRunPreservesExecutorStartupError(t *testing.T) {
	failure := errors.New("workspace claim changed before execution")
	ctx := WithExecutor(t.Context(), func(context.Context, string, []string, []string) error { return failure })
	err := Run(ctx, "missing-driver", nil, driverprotocol.LaunchRequest{Runtime: driverprotocol.Runtime{ControlSocketPath: filepath.Join(testutil.ShortTempDir(t), "control.sock")}}, nil, nil)
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "start agent driver") {
		t.Fatalf("startup error lost: %v", err)
	}
}

func TestRunUsesExecutorForBothModes(t *testing.T) {
	for _, mode := range []driverprotocol.Mode{driverprotocol.ModeTUI, driverprotocol.ModeHeadless} {
		t.Run(string(mode), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			finish := make(chan struct{})
			executed := false
			ctx = WithExecutor(ctx, func(ctx context.Context, path string, args, env []string) error {
				executed = true
				if path != "slot-driver" || len(args) != 1 || args[0] != "arg" {
					return errors.New("executor argv changed")
				}
				var socket string
				for _, entry := range env {
					if strings.HasPrefix(entry, driverprotocol.BootstrapSocketEnv+"=") {
						socket = strings.TrimPrefix(entry, driverprotocol.BootstrapSocketEnv+"=")
					}
				}
				launch, ready, err := driverprotocol.Connect(ctx, socket, driverprotocol.Hello{ProtocolVersion: driverprotocol.Version, Driver: "test"})
				if err != nil {
					return err
				}
				if launch.Runtime.Mode != mode {
					return errors.New("mode changed")
				}
				if err := ready(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, Capabilities: driverprotocol.Capabilities{NativeTUI: true, Headless: true}}); err != nil {
					return err
				}
				select {
				case <-finish:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			ready := false
			err := Run(ctx, "slot-driver", []string{"arg"}, driverprotocol.LaunchRequest{Driver: "test", Runtime: driverprotocol.Runtime{Mode: mode, ControlSocketPath: filepath.Join(testutil.ShortTempDir(t), "control.sock")}}, nil, func(driverprotocol.Ready) error {
				ready = true
				close(finish)
				return nil
			})
			if err != nil || !ready || !executed {
				t.Fatalf("err=%v ready=%v executed=%v", err, ready, executed)
			}
		})
	}
}

// A driver has the whole start's allowance to answer, and one that exits
// first fails at once.
func TestRunBoundsBootstrap(t *testing.T) {
	if driverBootstrapTimeout != driverprotocol.StartTimeout {
		t.Fatalf("bootstrap allows %s of a start's %s", driverBootstrapTimeout, driverprotocol.StartTimeout)
	}
	request := func() driverprotocol.LaunchRequest {
		return driverprotocol.LaunchRequest{Driver: "test", Runtime: driverprotocol.Runtime{Mode: driverprotocol.ModeHeadless, ControlSocketPath: filepath.Join(testutil.ShortTempDir(t), "control.sock")}}
	}
	exits := WithExecutor(t.Context(), func(context.Context, string, []string, []string) error { return errors.New("exit status 3") })
	began := time.Now()
	if err := Run(exits, "slot-driver", nil, request(), nil, nil); err == nil || !strings.Contains(err.Error(), "exit status 3") || time.Since(began) > 5*time.Second {
		t.Fatalf("a driver that exits: %v after %s", err, time.Since(began))
	}
	driverBootstrapTimeout = 50 * time.Millisecond
	defer func() { driverBootstrapTimeout = driverprotocol.StartTimeout }()
	silent := WithExecutor(t.Context(), func(ctx context.Context, _ string, _, _ []string) error { <-ctx.Done(); return ctx.Err() })
	if err := Run(silent, "slot-driver", nil, request(), nil, nil); err == nil || !strings.Contains(err.Error(), "did not answer within 50ms") {
		t.Fatalf("a silent driver: %v", err)
	}
}

func TestRunCancelsExecutorAfterRejectedReady(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	stopped := make(chan struct{})
	ctx = WithExecutor(ctx, func(ctx context.Context, _ string, _ []string, env []string) error {
		defer close(stopped)
		var socket string
		for _, entry := range env {
			if strings.HasPrefix(entry, driverprotocol.BootstrapSocketEnv+"=") {
				socket = strings.TrimPrefix(entry, driverprotocol.BootstrapSocketEnv+"=")
			}
		}
		_, ready, err := driverprotocol.Connect(ctx, socket, driverprotocol.Hello{ProtocolVersion: driverprotocol.Version, Driver: "test"})
		if err != nil {
			return err
		}
		if err := ready(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version}); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})
	err := Run(ctx, "slot-driver", nil, driverprotocol.LaunchRequest{Driver: "test", Runtime: driverprotocol.Runtime{Mode: driverprotocol.ModeTUI, ControlSocketPath: filepath.Join(testutil.ShortTempDir(t), "control.sock")}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "does not support TUI") {
		t.Fatalf("err=%v", err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("executor survived rejection")
	}
}

// A driver that refuses to launch and exits at once is reported by what it
// said, not by its exit.
func TestRunReportsWhyADriverRefused(t *testing.T) {
	for range 50 {
		ctx := WithExecutor(t.Context(), func(ctx context.Context, _ string, _, env []string) error {
			var socket string
			for _, entry := range env {
				if value, ok := strings.CutPrefix(entry, driverprotocol.BootstrapSocketEnv+"="); ok {
					socket = value
				}
			}
			_, reply, err := driverprotocol.ConnectRequest(ctx, socket, driverprotocol.Hello{ProtocolVersion: driverprotocol.Version, Driver: "test"})
			if err != nil {
				return err
			}
			_ = reply(driverprotocol.Response{ProtocolVersion: driverprotocol.Version, Error: "no login"})
			return errors.New("exit 1")
		})
		err := Run(ctx, "driver", nil, driverprotocol.LaunchRequest{Driver: "test", Runtime: driverprotocol.Runtime{Mode: driverprotocol.ModeHeadless, ControlSocketPath: filepath.Join(testutil.ShortTempDir(t), "control.sock")}}, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "no login") {
			t.Fatalf("the reason was lost: %v", err)
		}
	}
}
