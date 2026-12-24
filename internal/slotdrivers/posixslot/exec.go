package posixslot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/regb/workitem/internal/slotdrivers/ttysession"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
)

// stopGrace bounds how long stopping a process in the slot may take.
const stopGrace = 10 * time.Second

// Exec is one exec of a driver that reaches its slot through a command-line
// client. Killing such a client does not stop the process in the slot, so
// the process starts as a script that records its process ID in the slot,
// and becomes the requested process: a cancelled exec is stopped by its
// record, with a script of its own.
//
// The script and the request's variables reach the slot in one of two ways,
// neither of which shows a value on a command line, where other users see it:
//
//   - carried: the client passes variables by name from its own environment
//     (docker exec --env NAME). The script is an argument.
//   - sent ahead: for a client that passes no variables (ssh, kubectl exec).
//     The script, values included, is the first line of the client's stdin;
//     with a terminal, which is the process's stdin from its start, it is
//     first written to a file in the slot, which removes itself.
type Exec struct {
	Request slotprotocol.ExecRequest
	Stdio   slotprotocol.Stdio

	// Records is the directory in the slot for the records of execs. The
	// driver makes it when it creates the slot.
	Records string
	// Guard is shell code run in the slot before the process starts and
	// again once it is recorded: it prints why and returns nonzero when the
	// slot runs nothing. A driver whose slot is stopped by a mark tests the
	// mark here, and makes it before it looks for processes, so that an
	// exec racing the stop is refused or ended. Empty when the client itself
	// refuses.
	Guard string
	// Dir is where the script goes before it becomes the process; empty
	// when the client does.
	Dir string
	// Carried: the client carries the variables CarriedEnv returns.
	Carried bool

	// Client prepares the client running argv in the slot. The caller sets
	// its streams, and calls release once it exited.
	Client func(ctx context.Context, argv []string) (cmd *exec.Cmd, release func(), err error)
	// Script runs one of the driver's own scripts in the slot, and returns
	// what it printed.
	Script func(ctx context.Context, stdin io.Reader, script string, args ...string) (string, error)
	// Confirmed: the client's exit status does not tell the process's from
	// a failure of its own, so the slot reports it: on stderr (see
	// Confirmation) or, with a terminal, in a file. Failure is then called
	// only for a client that ended without the process's status.
	Confirmed bool
	// Failure returns the driver's failure behind a client's nonzero exit
	// status, or nil when the status is the process's. stderr is the end of
	// the client's, when KeepStderr or Confirmed ask for it.
	Failure    func(status int, stderr string) error
	KeepStderr bool
	// ClientGrace bounds waiting for the client to exit once the process of
	// a cancelled exec was stopped.
	ClientGrace time.Duration
}

// Run runs the exec and returns the process's exit status.
func (x Exec) Run(ctx context.Context) (int, error) {
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return 0, err
	}
	id := hex.EncodeToString(nonce[:])
	record := x.Records + "/" + id
	stop := func(script string) {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGrace)
		defer cancel()
		_, _ = x.Script(stopCtx, nil, script, record)
	}
	last := &tail{limit: 4 << 10}
	stdout, stderr := x.Stdio.Stdout, x.Stdio.Stderr
	report := ""
	var confirmation *Confirmation
	switch {
	case x.Confirmed && x.Request.TTY:
		// What the process writes comes on the client's stdout; its stderr
		// is the client's own.
		report, stderr = `echo "$wi_s" > `+Quote(record+".status"), last
	case x.Confirmed:
		confirmation = NewConfirmation(id, stderr)
		report, stderr = confirmation.Report(), confirmation
	case x.KeepStderr && !x.Request.TTY:
		if stderr = io.Writer(last); x.Stdio.Stderr != nil {
			stderr = io.MultiWriter(last, x.Stdio.Stderr)
		}
	}
	script, stdin := x.script(record, report), x.Stdio.Stdin
	var argv []string
	written := false
	switch {
	case x.Carried:
		argv = append([]string{"/bin/sh", "-c", script, "sh"}, x.Request.Argv...)
	case x.Request.TTY:
		if _, err := x.Script(ctx, strings.NewReader(`rm -f "$0"`+"\n"+script+"\n"), x.guard("exit 1")+`umask 077; mkdir -p "$1" && cat > "$2.sh"`, x.Records, record); err != nil {
			return 0, err
		}
		argv, written = []string{"/bin/sh", record + ".sh"}, true
	default:
		argv = LineReader
		line := strings.NewReader(OneLine(script))
		if stdin == nil {
			stdin = line
		} else {
			stdin = io.MultiReader(line, stdin)
		}
	}
	cmd, release, err := x.Client(ctx, argv)
	if err != nil {
		if written {
			stop(cancelScript)
		}
		return 0, err
	}
	defer release()
	if x.Request.TTY {
		// The client relays the terminal's size changes only if it hears of
		// them: a terminal that is no process's yet becomes its own.
		cmd.SysProcAttr = ttysession.Attr(x.Stdio.Stdin)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := Start(cmd, stdin); err != nil {
		if written {
			stop(cancelScript)
		}
		return 0, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	// A client may wait for whatever holds the process's output open. What
	// the process left running is to end with it, so it is not waited for.
	var ended <-chan struct{}
	if confirmation != nil && x.Request.StopProcessGroup {
		ended = confirmation.Seen()
	}
	stopped := false
	for exited := false; !exited; {
		select {
		case err = <-done:
			exited = true
		case <-ended:
			stop(StopScript)
			ended, stopped = nil, true
		case <-ctx.Done():
			stop(cancelScript)
			select {
			case <-done:
			case <-time.After(x.ClientGrace):
				_ = cmd.Process.Kill()
				<-done
			}
			return 0, ctx.Err()
		}
	}
	// The client may die of the same signal that cancelled ctx: the process
	// in the slot still needs stopping.
	if ctx.Err() != nil {
		stop(cancelScript)
		return 0, ctx.Err()
	}
	// A client that failed may not have run a script written ahead, which
	// holds the exec's variables.
	unread := func() {
		if written {
			stop(`rm -f "$1.sh"`)
		}
	}
	status := 0
	var exit *exec.ExitError
	switch {
	case x.Confirmed:
		said, known := last.String(), false
		if confirmation != nil {
			status, known = confirmation.Status()
			said = confirmation.Said()
		} else {
			status, known = x.recorded(ctx, record)
		}
		if !known {
			unread()
			if failure := x.Failure(cmd.ProcessState.ExitCode(), said); failure != nil {
				return 0, failure
			}
			return 0, fmt.Errorf("the client ended without the process's exit status: %s", said)
		}
		err = nil
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		status = exit.ExitCode()
		if failure := x.Failure(status, last.String()); failure != nil {
			unread()
			return 0, failure
		}
		err = nil
	}
	if x.Request.StopProcessGroup && !stopped {
		stop(StopScript)
	}
	return status, err
}

// recorded is the exit status the slot has of a confirmed exec with a
// terminal.
func (x Exec) recorded(ctx context.Context, record string) (int, bool) {
	ctx, cancel := context.WithTimeout(ctx, stopGrace)
	defer cancel()
	out, err := x.Script(ctx, nil, `[ -f "$1.status" ] || exit 0; cat "$1.status"; rm -f "$1.status"`, record)
	if err != nil {
		return 0, false
	}
	status, err := strconv.Atoi(strings.TrimSpace(out))
	return status, err == nil && status >= 0
}

func (x Exec) guard(refuse string) string {
	if x.Guard == "" {
		return ""
	}
	return "wi_guard() {\n" + x.Guard + "\n}\nwi_guard || " + refuse + "\n"
}

// script records the process ID in record.pid, so that the exec can be
// stopped, and becomes the requested process. It first drops the records of
// processes that have exited and left nothing in their group. The record is made before the guard and the
// cancel mark are looked at, and a stop or a cancel marks before it reads
// the record: an exec racing one is refused or stopped.
//
// With a report, code that ends the script by telling the process's exit
// status, the script stays as the process's parent. It is still the one
// recorded, and leads the group, so what stops the process reaches both. It
// takes signals without dying of them, so that it always has the status to
// report, and is there as long as the process is.
func (x Exec) script(record, report string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "wi_d=%s wi_f=%s.pid wi_path=$PATH\nPATH=%s\n", Quote(x.Records), Quote(record), SystemPath)
	b.WriteString(x.guard("exit 255"))
	b.WriteString(`mkdir -p "$wi_d" 2>/dev/null
for wi_p in "$wi_d"/*.pid; do
  [ -f "$wi_p" ] || continue
  wi_n=; { read -r wi_n < "$wi_p"; } 2>/dev/null
  [ -n "$wi_n" ] && ! kill -0 "$wi_n" 2>/dev/null && ! kill -0 "-$wi_n" 2>/dev/null && rm -f "$wi_p"
done
echo $$ > "$wi_f"
`)
	if x.Guard != "" {
		b.WriteString(`wi_guard || { rm -f "$wi_f"; exit 255; }` + "\n")
	}
	b.WriteString(`[ ! -e "$wi_f.cancel" ] || { rm -f "$wi_f" "$wi_f.cancel"; exit 255; }` + "\n")
	if x.Dir != "" {
		fmt.Fprintf(&b, "cd %s || exit 255\n", Quote(x.Dir))
	}
	b.WriteString("PATH=$wi_path\nunset wi_d wi_f wi_path wi_p wi_n\n")
	for _, key := range sortedKeys(x.Request.Env) {
		if x.Carried {
			fmt.Fprintf(&b, "export %s=\"$%s%s\"; unset %s%s\n", key, envPrefix, key, envPrefix, key)
		} else {
			fmt.Fprintf(&b, "export %s=%s\n", key, Quote(x.Request.Env[key]))
		}
	}
	if !x.Carried {
		b.WriteString("set -- " + QuoteAll(x.Request.Argv) + "\n")
	}
	command := `exec "$@"`
	if x.Request.Argv0 != "" {
		// exec -a is not POSIX sh; bash, dash and busybox sh have it.
		command = fmt.Sprintf(`exec -a %s "$@"`, Quote(x.Request.Argv0))
	}
	if report == "" {
		b.WriteString(command)
	} else {
		// A subshell has the signals' default actions again. What the shell
		// itself says of a process that a signal ended is not the process's.
		fmt.Fprintf(&b, "trap : HUP INT QUIT TERM\nexec 3>&2 2>/dev/null\n( exec 2>&3 3>&-; %s )\nwi_s=$?\nexec 2>&3 3>&-\n%s", command, report)
	}
	return b.String()
}

// envPrefix carries variables through a client's environment under names it
// ignores; the script restores their names. Passing HOME or DOCKER_HOST
// directly would reconfigure the client itself.
const envPrefix = "WI_SLOT_ENV_"

// CarriedEnv returns the names a client that carries variables is told to
// pass to the slot, and its own environment, base with their values added.
func CarriedEnv(base []string, env map[string]string) (names, environment []string) {
	environment = WithoutPrefix(base, envPrefix)
	for _, key := range sortedKeys(env) {
		names = append(names, envPrefix+key)
		environment = append(environment, envPrefix+key+"="+env[key])
	}
	return names, environment
}

func sortedKeys(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// StopScript ends the process recorded in the file $1.pid (its group when it
// leads one), escalating to SIGKILL after a grace period.
const StopScript = `p=$(cat "$1.pid" 2>/dev/null) || exit 0
case $p in ''|*[!0-9]*) exit 0 ;; esac
[ "$p" -gt 1 ] || exit 0
kill -TERM "-$p" 2>/dev/null || kill -TERM "$p" 2>/dev/null || exit 0
i=0; while kill -0 "$p" 2>/dev/null && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done
kill -KILL "-$p" 2>/dev/null || kill -KILL "$p" 2>/dev/null
rm -f "$1.pid"`

// cancelScript stops the exec recorded in $1.pid, or has it refused if it has
// not started: the mark is made before the record is read. A script written
// ahead that never ran is removed, as it holds the exec's variables.
const cancelScript = `[ -d "${1%/*}" ] || exit 0
rm -f "$1.sh"
[ -f "$1.pid" ] || : > "$1.pid.cancel"
[ -f "$1.pid" ] || exit 0
rm -f "$1.pid.cancel"
` + StopScript

// Quote quotes a value for a POSIX shell.
func Quote(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }

// QuoteAll quotes values as the words of a command.
func QuoteAll(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = Quote(value)
	}
	return strings.Join(quoted, " ")
}

// LineReader is the command that runs a script sent ahead: it reads one line
// of its stdin and runs it. What follows the line is the process's stdin: a
// shell reads a line from a pipe byte by byte, and takes nothing after it.
var LineReader = []string{"/bin/sh", "-c", `IFS= read -r h; eval "$h"`}

// OneLine is a script as LineReader runs it.
func OneLine(script string) string {
	return `nl=$(printf '\nx'); nl=${nl%x}; eval ` + strings.ReplaceAll(Quote("unset h nl\n"+script), "\n", `'"$nl"'`) + "\n"
}

// tail keeps the last bytes written to it.
type tail struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if extra := len(t.data) - t.limit; extra > 0 {
		t.data = append([]byte(nil), t.data[extra:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.data))
}
