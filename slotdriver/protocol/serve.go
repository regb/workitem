package slotprotocol

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// Driver is what a Go slot driver implements; Serve adapts it to the process
// contract. Every call receives the slot profile's config.
type Driver interface {
	Describe() Description
	ValidateConfig(ctx context.Context, config json.RawMessage) error
	Create(ctx context.Context, config json.RawMessage, request CreateRequest) (Slot, error)
	Status(ctx context.Context, config json.RawMessage, handle json.RawMessage) (Status, error)
	Start(ctx context.Context, config json.RawMessage, handle json.RawMessage) error
	Stop(ctx context.Context, config json.RawMessage, handle json.RawMessage) error
	Destroy(ctx context.Context, config json.RawMessage, handle json.RawMessage) error
	List(ctx context.Context, config json.RawMessage, owner string) ([]Slot, error)
	// Exec runs a process in the slot with the given stdio and returns its
	// exit status. An error means the driver failed, not the process. When
	// ctx is cancelled, Exec stops the process in the slot before returning.
	Exec(ctx context.Context, config json.RawMessage, handle json.RawMessage, request ExecRequest, stdio Stdio) (int, error)
}

type Stdio struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Main runs a driver as the current process and exits with its status.
// SIGTERM and SIGINT cancel the operation's context, so Exec can stop the
// process in the slot before the driver exits.
func Main(ctx context.Context, driver Driver, args []string) {
	os.Exit(Run(ctx, driver, args))
}

// Run is Main without exiting: it serves one operation with the process's
// stdio and environment and returns the exit status.
func Run(ctx context.Context, driver Driver, args []string) int {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return Serve(ctx, driver, args, os.Getenv(RequestEnv), Stdio{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
}

// Serve runs one operation, named by args[0], and returns the exit status.
// execRequest is the RequestEnv value, used only by exec.
func Serve(ctx context.Context, driver Driver, args []string, execRequest string, stdio Stdio) int {
	if len(args) != 1 {
		fmt.Fprintf(stdio.Stderr, "usage: DRIVER <operation>\n")
		return 2
	}
	operation := args[0]
	if operation == OperationExec {
		return serveExec(ctx, driver, execRequest, stdio)
	}
	var request Request
	// Control requests have no streams and must contain exactly one JSON value.
	data, err := io.ReadAll(io.LimitReader(stdio.Stdin, MaxRequest+1))
	if err != nil || len(data) > MaxRequest {
		return reply(stdio, Response{ProtocolVersion: Version, Error: "control request exceeds limit or could not be read"})
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return reply(stdio, Response{ProtocolVersion: Version, Error: fmt.Sprintf("read %s request: %v", operation, err)})
	}
	if request.Operation != operation {
		return reply(stdio, Response{ProtocolVersion: Version, Error: fmt.Sprintf("request operation %q does not match %q", request.Operation, operation)})
	}
	if err := request.Validate(); err != nil {
		return reply(stdio, Response{ProtocolVersion: Version, Error: err.Error()})
	}
	response := Response{ProtocolVersion: Version}
	err = nil
	switch operation {
	case OperationDescribe:
		description := driver.Describe()
		response.Description = &description
	case OperationConfigValidate:
		err = driver.ValidateConfig(ctx, request.Config)
	case OperationCreate:
		var slot Slot
		slot, err = driver.Create(ctx, request.Config, *request.Create)
		response.Slot = &slot
	case OperationStatus:
		var status Status
		status, err = driver.Status(ctx, request.Config, request.Handle)
		response.Status = &status
	case OperationStart:
		err = driver.Start(ctx, request.Config, request.Handle)
	case OperationStop:
		err = driver.Stop(ctx, request.Config, request.Handle)
	case OperationDestroy:
		err = driver.Destroy(ctx, request.Config, request.Handle)
	case OperationList:
		response.Slots, err = driver.List(ctx, request.Config, request.Owner)
		if response.Slots == nil {
			response.Slots = []Slot{}
		}
	}
	if err != nil {
		response = Response{ProtocolVersion: Version, Error: err.Error()}
	}
	return reply(stdio, response)
}

func serveExec(ctx context.Context, driver Driver, encoded string, stdio Stdio) int {
	if len(encoded) > MaxExecRequest {
		fmt.Fprintln(stdio.Stderr, "exec request exceeds limit")
		return ExitDriverFailure
	}
	var request Request
	if err := json.Unmarshal([]byte(encoded), &request); err != nil {
		fmt.Fprintf(stdio.Stderr, "read exec request from %s: %v\n", RequestEnv, err)
		return ExitDriverFailure
	}
	if request.Operation != OperationExec {
		fmt.Fprintf(stdio.Stderr, "request operation %q is not exec\n", request.Operation)
		return ExitDriverFailure
	}
	if err := request.Validate(); err != nil {
		fmt.Fprintln(stdio.Stderr, err)
		return ExitDriverFailure
	}
	code, err := driver.Exec(ctx, request.Config, request.Handle, *request.Exec, stdio)
	if err != nil {
		fmt.Fprintln(stdio.Stderr, err)
		return ExitDriverFailure
	}
	return code
}

func reply(stdio Stdio, response Response) int {
	if err := json.NewEncoder(stdio.Stdout).Encode(response); err != nil {
		fmt.Fprintf(stdio.Stderr, "write response: %v\n", err)
		return 1
	}
	if response.Error != "" {
		return 1
	}
	return 0
}
