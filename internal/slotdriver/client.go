// Package slotdriver runs slot drivers for the daemon: the host side of
// slotdriver/protocol.
package slotdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// Client invokes one slot driver with one slot profile's config.
type Client struct {
	// Driver names the driver in errors.
	Driver string
	Path   string
	Args   []string
	// Env is the driver's environment; nil means the daemon's.
	Env    []string
	Config json.RawMessage
}

// Default bounds for operations that do not stream. Create may pull images.
const (
	shortTimeout  = 30 * time.Second
	createTimeout = 10 * time.Minute
	// cancelGrace is how long a cancelled driver has to clean up.
	cancelGrace = 2 * time.Second
)

// ExecError is a driver's own failure to run a process in a slot, as opposed
// to the process exiting unsuccessfully.
type ExecError struct {
	Driver string
	Stderr string
}

func (e *ExecError) Error() string {
	message := strings.TrimSpace(e.Stderr)
	if message == "" {
		message = "failed"
	}
	return fmt.Sprintf("slot driver %q exec: %s", e.Driver, message)
}

func (c Client) Describe(ctx context.Context) (slotprotocol.Description, error) {
	response, err := c.call(ctx, shortTimeout, slotprotocol.Request{Operation: slotprotocol.OperationDescribe})
	if err != nil {
		return slotprotocol.Description{}, err
	}
	if response.Description == nil {
		return slotprotocol.Description{}, c.errorf("omitted its description")
	}
	d := *response.Description
	if d.Name == "" {
		return d, c.errorf("omitted its name")
	}
	switch d.Kind {
	case "host", "sandbox", "container", "vm", "remote":
	default:
		return d, c.errorf("reported unknown slot kind %q", d.Kind)
	}
	switch d.Capabilities.Isolation {
	case "none", "process", "container", "vm":
	default:
		return d, c.errorf("reported unknown isolation %q", d.Capabilities.Isolation)
	}
	return d, nil
}

func (c Client) ValidateConfig(ctx context.Context) error {
	_, err := c.call(ctx, shortTimeout, slotprotocol.Request{Operation: slotprotocol.OperationConfigValidate})
	return err
}

func (c Client) Create(ctx context.Context, request slotprotocol.CreateRequest) (slotprotocol.Slot, error) {
	response, err := c.call(ctx, createTimeout, slotprotocol.Request{Operation: slotprotocol.OperationCreate, Create: &request})
	if err != nil {
		return slotprotocol.Slot{}, err
	}
	if response.Slot == nil || len(response.Slot.Handle) == 0 || bytes.Equal(bytes.TrimSpace(response.Slot.Handle), []byte("null")) {
		return slotprotocol.Slot{}, c.errorf("created a slot without a handle")
	}
	if !filepath.IsAbs(response.Slot.Root) || strings.ContainsRune(response.Slot.Root, 0) {
		return slotprotocol.Slot{}, c.errorf("reported slot root %q, which is not absolute", response.Slot.Root)
	}
	if response.Slot.Platform.OS == "" || response.Slot.Platform.Arch == "" {
		return slotprotocol.Slot{}, c.errorf("did not report the slot platform")
	}
	if err := response.Slot.Platform.Validate(); err != nil {
		return slotprotocol.Slot{}, c.errorf("%v", err)
	}
	return *response.Slot, nil
}

func (c Client) Status(ctx context.Context, handle json.RawMessage) (slotprotocol.Status, error) {
	response, err := c.call(ctx, shortTimeout, slotprotocol.Request{Operation: slotprotocol.OperationStatus, Handle: handle})
	if err != nil {
		return slotprotocol.Status{}, err
	}
	if response.Status == nil {
		return slotprotocol.Status{}, c.errorf("omitted the slot status")
	}
	switch response.Status.State {
	case slotprotocol.StateRunning, slotprotocol.StateStopped, slotprotocol.StateMissing:
	default:
		return slotprotocol.Status{}, c.errorf("reported unknown slot state %q", response.Status.State)
	}
	return *response.Status, nil
}

func (c Client) Start(ctx context.Context, handle json.RawMessage) error {
	_, err := c.call(ctx, createTimeout, slotprotocol.Request{Operation: slotprotocol.OperationStart, Handle: handle})
	return err
}

func (c Client) Stop(ctx context.Context, handle json.RawMessage) error {
	_, err := c.call(ctx, createTimeout, slotprotocol.Request{Operation: slotprotocol.OperationStop, Handle: handle})
	return err
}

func (c Client) Destroy(ctx context.Context, handle json.RawMessage) error {
	_, err := c.call(ctx, createTimeout, slotprotocol.Request{Operation: slotprotocol.OperationDestroy, Handle: handle})
	return err
}

func (c Client) List(ctx context.Context, owner string) ([]slotprotocol.Slot, error) {
	response, err := c.call(ctx, shortTimeout, slotprotocol.Request{Operation: slotprotocol.OperationList, Owner: owner})
	if err != nil {
		return nil, err
	}
	return response.Slots, nil
}

// ExecCommand is a driver process prepared to run one request in a slot. Its
// request reaches the driver on slotprotocol.RequestFD once it starts, so
// start it with Start or Run, not through Cmd.
type ExecCommand struct {
	Cmd     *exec.Cmd
	request []byte
	wait    func() error
}

// Start starts the driver and sends it the request.
func (e *ExecCommand) Start() error {
	wait, err := slotprotocol.StartExec(e.Cmd, e.request)
	if err != nil {
		return err
	}
	e.wait = wait
	return nil
}

// Wait waits for a started driver to exit.
func (e *ExecCommand) Wait() error {
	if e.wait == nil {
		return errors.New("slot exec was not started")
	}
	return e.wait()
}

// Run starts the driver and waits for it to exit.
func (e *ExecCommand) Run() error {
	if err := e.Start(); err != nil {
		return err
	}
	return e.Wait()
}

// Command prepares a driver process running request in the slot. The caller
// wires its stdio and runs it; an exit status of ExitDriverFailure is the
// driver's own failure.
func (c Client) Command(ctx context.Context, handle json.RawMessage, request slotprotocol.ExecRequest) (*ExecCommand, error) {
	encoded, err := json.Marshal(slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Config: c.config(), Handle: handle, Exec: &request})
	if err != nil {
		return nil, err
	}
	if err := (slotprotocol.Request{ProtocolVersion: slotprotocol.Version, Operation: slotprotocol.OperationExec, Handle: handle, Exec: &request}).Validate(); err != nil {
		return nil, err
	}
	if len(encoded) > slotprotocol.MaxRequest {
		return nil, fmt.Errorf("slot exec request is %d bytes, more than %d: the command's environment or arguments are too large", len(encoded), slotprotocol.MaxRequest)
	}
	cmd, err := c.command(ctx, slotprotocol.OperationExec)
	if err != nil {
		return nil, err
	}
	if request.TTY {
		// A terminal process must stay in the foreground process group to
		// read from its terminal; it is cancelled alone.
		cmd.SysProcAttr = nil
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	}
	return &ExecCommand{Cmd: cmd, request: encoded}, nil
}

// Run runs a process in the slot to completion and returns its exit status.
// It returns an *ExecError when the driver itself failed.
func (c Client) Run(ctx context.Context, handle json.RawMessage, request slotprotocol.ExecRequest, stdin io.Reader, stdout io.Writer) (int, error) {
	return c.Exec(ctx, handle, request, slotprotocol.Stdio{Stdin: stdin, Stdout: stdout})
}

// Output runs a process in the slot and returns its stdout (at most 16 MiB),
// failing unless it exits successfully; the failure carries what it printed
// on stderr.
func (c Client) Output(ctx context.Context, handle json.RawMessage, request slotprotocol.ExecRequest, stdin io.Reader) ([]byte, error) {
	var stdout bytes.Buffer
	limited := &limitedWriter{w: &stdout, n: 16 << 20}
	if err := c.OutputTo(ctx, handle, request, stdin, limited); err != nil {
		return stdout.Bytes(), err
	}
	if limited.dropped {
		return nil, fmt.Errorf("%s printed more than 16 MiB in the slot", filepath.Base(request.Argv[0]))
	}
	return stdout.Bytes(), nil
}

// OutputTo runs a process in the slot with its stdout written to w, failing
// unless it exits successfully; the failure carries what it printed on
// stderr.
func (c Client) OutputTo(ctx context.Context, handle json.RawMessage, request slotprotocol.ExecRequest, stdin io.Reader, w io.Writer) error {
	cmd, err := c.Command(ctx, handle, request)
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Cmd.Stdin, cmd.Cmd.Stdout, cmd.Cmd.Stderr = stdin, w, &limitedWriter{w: &stderr, n: 64 << 10}
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	detail := strings.TrimSpace(stderr.String())
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit) && exit.ExitCode() == slotprotocol.ExitDriverFailure:
		return &ExecError{Driver: c.Driver, Stderr: detail}
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		message := fmt.Sprintf("%s exited with status %d in the slot", filepath.Base(request.Argv[0]), exit.ExitCode())
		if detail != "" {
			message += ": " + detail
		}
		return errors.New(message)
	case ctx.Err() != nil:
		return ctx.Err()
	default:
		return fmt.Errorf("run slot driver %q: %w", c.Driver, err)
	}
}

// Exec adapts the executable client to the protocol's streaming stdio shape.
func (c Client) Exec(ctx context.Context, handle json.RawMessage, request slotprotocol.ExecRequest, stdio slotprotocol.Stdio) (int, error) {
	cmd, err := c.Command(ctx, handle, request)
	if err != nil {
		return 0, err
	}
	var stderr bytes.Buffer
	w := io.Writer(&limitedWriter{w: &stderr, n: 64 << 10})
	if stdio.Stderr != nil {
		w = io.MultiWriter(stdio.Stderr, w)
	}
	cmd.Cmd.Stdout, cmd.Cmd.Stderr = stdio.Stdout, w
	feed := func() {}
	if _, file := stdio.Stdin.(*os.File); file || stdio.Stdin == nil {
		cmd.Cmd.Stdin = stdio.Stdin
	} else {
		// Fed apart from the command, so that its exit is seen though the
		// reader has more to give, or never ends.
		pipe, err := cmd.Cmd.StdinPipe()
		if err != nil {
			return 0, err
		}
		feed = func() {
			_, _ = io.Copy(pipe, stdio.Stdin)
			_ = pipe.Close()
		}
	}
	if err = cmd.Start(); err == nil {
		go feed()
		err = cmd.Wait()
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if exit.ExitCode() == slotprotocol.ExitDriverFailure {
			return exit.ExitCode(), &ExecError{Driver: c.Driver, Stderr: stderr.String()}
		}
		if exit.ExitCode() >= 0 {
			return exit.ExitCode(), nil
		}
	}
	return 0, err
}

func (c Client) config() json.RawMessage {
	if len(c.Config) == 0 {
		return json.RawMessage(`{}`)
	}
	return c.Config
}

func (c Client) command(ctx context.Context, operation string) (*exec.Cmd, error) {
	if c.Path == "" {
		return nil, fmt.Errorf("slot driver %q has no executable", c.Driver)
	}
	args := append(append([]string(nil), c.Args...), operation)
	cmd := exec.CommandContext(ctx, c.Path, args...)
	// Cancel the driver's whole process group, since drivers wrap platform
	// CLIs: SIGTERM lets an exec driver stop the process in the slot, then
	// SIGKILL ends any processes remaining in the driver group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		// WaitDelay kills only the leader. Escalate the whole group, including
		// descendants of a driver that ignores SIGTERM.
		time.Sleep(cancelGrace)
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return err
	}
	cmd.WaitDelay = cancelGrace
	cmd.Env = c.Env
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	return cmd, nil
}

func (c Client) call(ctx context.Context, timeout time.Duration, request slotprotocol.Request) (slotprotocol.Response, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	request.ProtocolVersion = slotprotocol.Version
	request.Config = c.config()
	if err := request.Validate(); err != nil {
		return slotprotocol.Response{}, err
	}
	input, err := json.Marshal(request)
	if err != nil {
		return slotprotocol.Response{}, err
	}
	cmd, err := c.command(ctx, request.Operation)
	if err != nil {
		return slotprotocol.Response{}, err
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdin = bytes.NewReader(input)
	output := &limitedWriter{w: &stdout, n: 4 << 20}
	cmd.Stdout = output
	cmd.Stderr = &limitedWriter{w: &stderr, n: 64 << 10}
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return slotprotocol.Response{}, fmt.Errorf("slot driver %q %s: %w", c.Driver, request.Operation, ctx.Err())
	}
	if output.dropped {
		return slotprotocol.Response{}, c.errorf("response exceeds 4 MiB")
	}
	var response slotprotocol.Response
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &response); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if runErr != nil && detail != "" {
			return slotprotocol.Response{}, fmt.Errorf("slot driver %q %s: %v: %s", c.Driver, request.Operation, runErr, detail)
		}
		return slotprotocol.Response{}, fmt.Errorf("slot driver %q %s: invalid response: %v", c.Driver, request.Operation, err)
	}
	if response.ProtocolVersion != slotprotocol.Version {
		return slotprotocol.Response{}, fmt.Errorf("slot driver %q speaks protocol %d, wi speaks %d", c.Driver, response.ProtocolVersion, slotprotocol.Version)
	}
	if response.Error != "" {
		return response, fmt.Errorf("slot driver %q %s: %s", c.Driver, request.Operation, response.Error)
	}
	if runErr != nil {
		return response, fmt.Errorf("slot driver %q %s: %w", c.Driver, request.Operation, runErr)
	}
	return response, nil
}

func (c Client) errorf(format string, args ...any) error {
	return fmt.Errorf("slot driver %q "+format, append([]any{c.Driver}, args...)...)
}

// limitedWriter keeps the first n bytes and discards the rest, so a
// misbehaving driver cannot fill the daemon's memory.
type limitedWriter struct {
	w       io.Writer
	n       int64
	dropped bool
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		l.dropped = l.dropped || len(p) > 0
		return len(p), nil
	}
	keep := p
	if int64(len(keep)) > l.n {
		keep = keep[:l.n]
		l.dropped = true
	}
	written, err := l.w.Write(keep)
	l.n -= int64(written)
	if err != nil {
		return written, err
	}
	return len(p), nil
}
