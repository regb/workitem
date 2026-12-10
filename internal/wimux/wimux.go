// Package wimux is the tmux client of wi. It enters the terminals the daemon
// reports for TUI agents and navigates between items by attention. Like the
// web client it reaches wi through the generated API clients only: it never
// starts the daemon, runs use cases, or reads wi's storage.
package wimux

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitransport"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/xdg"
)

const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// Config is one wimux invocation. The function fields are client-side
// seams for tests: terminal detection, running tmux, and the item picker.
type Config struct {
	Stdout io.Writer
	Stderr io.Writer
	Stdin  io.Reader
	CWD    string
	Env    map[string]string
	API    *apitransport.Clients
	// Interactive reports whether a terminal can be attached.
	Interactive func() bool
	// RunTmux runs tmux with these arguments on the caller's terminal.
	RunTmux func(context.Context, []string) error
	// Pick runs the item picker with these arguments and returns the chosen
	// item ID; ok is false when the operator cancelled.
	Pick func(ctx context.Context, args []string) (id string, ok bool, err error)
}

type usageErr struct{ err error }

func (e usageErr) Error() string { return e.err.Error() }

// Main connects to the running daemon and runs one command.
func Main(ctx context.Context, args []string) int {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	cfg := Config{Stdout: os.Stdout, Stderr: os.Stderr, Stdin: os.Stdin, Env: env}
	filtered, _ := extractJSON(args)
	if len(filtered) == 0 || filtered[0] == "help" || wantsHelp(filtered) {
		return Run(ctx, args, cfg)
	}
	clients, err := connectDaemon(ctx, env)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wimux:", err)
		return exitError
	}
	defer clients.Close()
	cfg.API = clients
	cfg.CWD, _ = os.Getwd()
	return Run(ctx, args, cfg)
}

// connectDaemon reaches the daemon of the caller's data root, or the socket
// WI_API_SOCKET names. Starting the daemon is wi's job, not a client's.
func connectDaemon(ctx context.Context, env map[string]string) (*apitransport.Clients, error) {
	paths, err := xdg.FromEnv()
	if err != nil {
		return nil, err
	}
	socket := strings.TrimSpace(env[credential.APISocketVariable])
	if socket == "" {
		socket, err = apitransport.SocketPath(paths.RuntimeDir, paths.DataRoot)
		if err != nil {
			return nil, err
		}
	} else if !filepath.IsAbs(socket) {
		return nil, errors.New(credential.APISocketVariable + " must be absolute")
	}
	clients, err := apitransport.NewClients(socket, credential.ForProcess(env, paths.DataRoot))
	if err != nil {
		return nil, err
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	info, err := clients.System.GetInfo(probe, connect.NewRequest(&v1.GetInfoRequest{}))
	if err != nil {
		clients.Close()
		return nil, fmt.Errorf("the wi daemon is not reachable (start it with: wi daemon start): %w", err)
	}
	if !strings.HasPrefix(info.Msg.ApiVersion, "1.") {
		clients.Close()
		return nil, fmt.Errorf("unsupported daemon API version: %s", info.Msg.ApiVersion)
	}
	return clients, nil
}

// Run runs one command with a prepared configuration.
func Run(ctx context.Context, args []string, cfg Config) int {
	if cfg.Stdout == nil {
		cfg.Stdout = io.Discard
	}
	if cfg.Stderr == nil {
		cfg.Stderr = io.Discard
	}
	if cfg.Stdin == nil {
		cfg.Stdin = strings.NewReader("")
	}
	if cfg.Env == nil {
		cfg.Env = map[string]string{}
	}
	args, jsonOut := extractJSON(args)
	if len(args) == 0 {
		printHelp(cfg.Stdout, "")
		return exitOK
	}
	if args[0] == "help" || wantsHelp(args) {
		topic := ""
		for _, arg := range args {
			if arg != "help" && !strings.HasPrefix(arg, "-") {
				topic = arg
				break
			}
		}
		if !printHelp(cfg.Stdout, topic) {
			fmt.Fprintf(cfg.Stderr, "wimux: unknown command %q\n", topic)
			return exitUsage
		}
		return exitOK
	}
	if cfg.API == nil {
		fmt.Fprintln(cfg.Stderr, "wimux: daemon API is not configured")
		return exitError
	}
	var err error
	switch args[0] {
	case "switch":
		err = runSwitch(ctx, args[1:], cfg, jsonOut)
	case "next":
		err = runNext(ctx, args[1:], cfg, jsonOut)
	default:
		err = usageErr{fmt.Errorf("unknown command %q; run wimux help", args[0])}
	}
	if err == nil {
		return exitOK
	}
	fmt.Fprintln(cfg.Stderr, "wimux:", describe(err))
	var usage usageErr
	if errors.As(err, &usage) {
		return exitUsage
	}
	return exitError
}

// describe drops Connect's code prefix: the daemon's message is the error.
func describe(err error) string {
	var failure *connect.Error
	if errors.As(err, &failure) && failure.Message() != "" {
		return failure.Message()
	}
	return err.Error()
}

func extractJSON(args []string) ([]string, bool) {
	out := make([]string, 0, len(args))
	jsonOut := false
	for _, arg := range args {
		if arg == "--json" {
			jsonOut = true
			continue
		}
		out = append(out, arg)
	}
	return out, jsonOut
}

func wantsHelp(args []string) bool {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { printHelp(stderr, name) }
	return fs
}

// parse accepts flags before or after positional arguments.
func parse(fs *flag.FlagSet, args []string) error {
	flags, positional := []string{}, []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		flags = append(flags, arg)
		name := strings.TrimLeft(strings.SplitN(arg, "=", 2)[0], "-")
		if f := fs.Lookup(name); f != nil && !strings.Contains(arg, "=") {
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); (!ok || !b.IsBoolFlag()) && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		}
	}
	if err := fs.Parse(append(append(flags, "--"), positional...)); err != nil {
		return usageErr{err}
	}
	return nil
}

type repeatFlag []string

func (r *repeatFlag) String() string     { return strings.Join(*r, ",") }
func (r *repeatFlag) Set(s string) error { *r = append(*r, s); return nil }

func clientID(cfg Config) string {
	if id := cfg.Env["WI_CLIENT_ID"]; id != "" {
		return id
	}
	return "wimux"
}

// request marks a call as a plain command-line client's.
func request[T any](cfg Config, msg *T) *connect.Request[T] {
	req := connect.NewRequest(msg)
	req.Header().Set("Wi-Client-Id", clientID(cfg))
	req.Header().Set("Wi-Client-Kind", "cli")
	return req
}

// terminalRequest marks a call as a terminal controller's, which needs the
// agent's TUI rather than its structured channel.
func terminalRequest[T any](cfg Config, msg *T) *connect.Request[T] {
	req := request(cfg, msg)
	req.Header().Set("Wi-Client-Kind", "terminal")
	return req
}

func emit(cfg Config, msg proto.Message) error {
	data, err := (protojson.MarshalOptions{UseProtoNames: true, Indent: "  "}).Marshal(msg)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cfg.Stdout, string(data))
	return err
}

// resolve turns a selector into an item ID. An empty selector means the
// current item: WI_ID, which every pane of an item's session carries, or
// the item whose checkout holds the working directory.
func resolve(ctx context.Context, cfg Config, selector string) (string, error) {
	if selector == "" {
		selector = strings.TrimSpace(cfg.Env["WI_ID"])
	}
	value, err := cfg.API.Items.ResolveItem(ctx, request(cfg, &v1.ResolveItemRequest{Selector: selector, Path: cfg.CWD}))
	if err != nil {
		return "", err
	}
	return value.Msg.ItemId, nil
}

func waitJob(ctx context.Context, cfg Config, job *v1.Job) error {
	if job == nil {
		return nil
	}
	stream, err := cfg.API.Jobs.WatchJob(ctx, request(cfg, &v1.WatchJobRequest{JobId: job.Id}))
	if err != nil {
		return err
	}
	defer stream.Close()
	for stream.Receive() {
		switch latest := stream.Msg().Job; latest.State {
		case v1.JobState_JOB_STATE_SUCCEEDED:
			return nil
		case v1.JobState_JOB_STATE_FAILED, v1.JobState_JOB_STATE_CANCELLED:
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("job %s: %s", latest.Id, latest.Error))
		}
	}
	if err := stream.Err(); err != nil {
		return err
	}
	return errors.New("job stream ended before a terminal snapshot")
}

// pickCancelled is the exit code of `wi pick` when the operator cancels.
const pickCancelled = 130

// pick chooses an item with wi's picker. The picker is wi's: wimux runs
// `wi pick` and reads the ID it prints, as any script would.
func pick(ctx context.Context, cfg Config, args []string) (string, bool, error) {
	if cfg.Pick != nil {
		return cfg.Pick(ctx, args)
	}
	executable := strings.TrimSpace(cfg.Env["WIMUX_WI"])
	if executable == "" {
		executable = "wi"
	}
	command := exec.CommandContext(ctx, executable, append([]string{"pick"}, args...)...)
	command.Stdin = cfg.Stdin
	var out bytes.Buffer
	command.Stdout = &out
	// The picker draws on the terminal, and wi reports its own failures.
	command.Stderr = cfg.Stderr
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if exit.ExitCode() == pickCancelled {
				return "", false, nil
			}
			return "", false, errors.New("the picker failed")
		}
		return "", false, fmt.Errorf("the picker needs wi on PATH (or WIMUX_WI): %w", err)
	}
	id := strings.TrimSpace(out.String())
	if id == "" {
		return "", false, nil
	}
	return id, true, nil
}
