package slotprotocol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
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
// stdio and, for exec, the request on RequestFD, and returns the exit status.
func Run(ctx context.Context, driver Driver, args []string) int {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	var execRequest io.Reader
	if len(args) == 1 && args[0] == OperationExec {
		// Close the request descriptor before running anything, so the
		// process in the slot does not inherit it.
		file := os.NewFile(RequestFD, "slot exec request")
		data, err := io.ReadAll(io.LimitReader(file, MaxRequest+1))
		_ = file.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "read exec request from file descriptor %d: %v\n", RequestFD, err)
			return ExitDriverFailure
		}
		execRequest = bytes.NewReader(data)
	}
	return Serve(ctx, driver, args, execRequest, Stdio{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
}

// Serve runs one operation, named by args[0], and returns the exit status.
// execRequest is the content of RequestFD, used only by exec.
func Serve(ctx context.Context, driver Driver, args []string, execRequest io.Reader, stdio Stdio) int {
	if len(args) != 1 {
		fmt.Fprintf(stdio.Stderr, "usage: DRIVER <operation>\n")
		return 2
	}
	operation := args[0]
	if operation == OperationExec {
		if execRequest == nil {
			execRequest = bytes.NewReader(nil)
		}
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
	// A request is answered in its own version; describe, in one we speak.
	version := request.ProtocolVersion
	if !Speaks(version) {
		version = Version
	}
	response := Response{ProtocolVersion: version}
	err = nil
	switch operation {
	case OperationDescribe:
		description := driver.Describe()
		description.Protocols = Versions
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
		response = Response{ProtocolVersion: version, Error: err.Error()}
	}
	return reply(stdio, response)
}

func serveExec(ctx context.Context, driver Driver, input io.Reader, stdio Stdio) int {
	encoded, err := io.ReadAll(io.LimitReader(input, MaxRequest+1))
	if err != nil || len(encoded) > MaxRequest {
		fmt.Fprintln(stdio.Stderr, "exec request exceeds limit or could not be read")
		return ExitDriverFailure
	}
	var request Request
	if err := json.Unmarshal(encoded, &request); err != nil {
		fmt.Fprintf(stdio.Stderr, "read exec request from file descriptor %d: %v\n", RequestFD, err)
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

// StartExec starts cmd, a driver invoked for exec, and writes the encoded
// exec Request to it on RequestFD. cmd must not have ExtraFiles of its own.
// Call the returned wait instead of cmd.Wait: it also ends the write, should
// the driver exit without reading the whole request.
func StartExec(cmd *exec.Cmd, encoded []byte) (wait func() error, err error) {
	if len(cmd.ExtraFiles) != 0 {
		return nil, fmt.Errorf("exec request descriptor is already in use")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{reader}
	err = cmd.Start()
	_ = reader.Close()
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	written := make(chan struct{})
	go func() {
		defer close(written)
		_, _ = writer.Write(encoded)
		_ = writer.Close()
	}()
	return func() error {
		err := cmd.Wait()
		// A driver that exits early leaves a descendant or nobody holding
		// the read end; closing ours unblocks the write either way.
		_ = writer.Close()
		<-written
		return err
	}, nil
}
