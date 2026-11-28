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
