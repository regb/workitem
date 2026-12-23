package kubernetes

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeVariable makes the test binary stand in for kubectl, with a cluster
// in the directory it names.
const fakeVariable = "WI_TEST_FAKE_KUBECTL"

// fake is a cluster of files: its pods, what it is told to do wrong, and
// every command and manifest it was given.
type fake struct{ dir string }

func (f fake) file(name string) string { return filepath.Join(f.dir, name) }

func newFake(t *testing.T) (fake, Driver, map[string]any) {
	t.Helper()
	// Not under the test's own directory, whose path may be too long for
	// the sockets of what runs in a slot.
	dir, err := os.MkdirTemp("", "wik")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// A slot's processes report their directory without links.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	f := fake{dir}
	for _, name := range []string{"pods", "volume"} {
		if err := os.Mkdir(f.file(name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client := f.file("kubectl")
	// A Nix shell's DEVELOPER_DIR, which no pod has, breaks macOS's git.
	script := fmt.Sprintf("#!/bin/sh\nunset DEVELOPER_DIR SDKROOT\n%s='%s' exec '%s' \"$@\"\n", fakeVariable, dir, self)
	if err := os.WriteFile(client, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	d := Driver{volume: f.file("volume"), waits: &waits{start: 5 * time.Second, schedule: 200 * time.Millisecond, retry: 200 * time.Millisecond, silence: 200 * time.Millisecond, delete: 5 * time.Second, poll: 10 * time.Millisecond}}
	return f, d, map[string]any{"image": "box:1", "context": "ctx", "namespace": "ns", "kubectl": client}
}

// set tells the cluster how to behave; see serveFake.
func (f fake) set(t *testing.T, name, value string) {
	t.Helper()
	if err := os.WriteFile(f.file(name), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f fake) unset(name string) { _ = os.Remove(f.file(name)) }

func (f fake) read(name string) string {
	data, _ := os.ReadFile(f.file(name))
	return string(data)
}

func (f fake) pods() []string {
	found, _ := filepath.Glob(f.file("pods/*"))
	return found
}

// change edits the only pod.
func (f fake) change(t *testing.T, edit func(object)) {
	t.Helper()
	files := f.pods()
	if len(files) != 1 {
		t.Fatalf("pods: %v", files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var p object
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	edit(p)
	data, _ = json.Marshal(p)
	if err := os.WriteFile(files[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// serveFake is the client. The files that steer it: "unreachable" fails
// every request, "refuse" every create, with their text; "status" is the
// status of a new pod instead of a running one; "lost" ends every exec's
// client without its process's end; "stuck" keeps deleted pods.
func serveFake(dir string, args []string) int {
	f := fake{dir}
	log, err := os.OpenFile(f.file("log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	line, _ := json.Marshal(args)
	_, _ = log.Write(append(line, '\n'))
	_ = log.Close()
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, format+"\n", a...)
		return 1
	}
	flags := map[string]string{}
	var words, command []string
	for i, arg := range args {
		if arg == "--" {
			command = args[i+1:]
			break
		}
		if name, value, _ := strings.Cut(arg, "="); strings.HasPrefix(name, "--") {
			flags[name] = value
		} else {
			words = append(words, arg)
		}
	}
	if len(words) > 1 && words[0] == "config" {
		fmt.Println(`{"current-context":"current","contexts":[{"name":"current","context":{"namespace":"theirs"}}]}`)
		return 0
	}
	if text := f.read("unreachable"); text != "" {
		return fail("E1223 10:00:00.000000    1 memcache.go:265] couldn't get current server API group list\n%s", text)
	}
	load := func(file string) (p object) {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil
		}
		if json.Unmarshal(data, &p) != nil {
			return nil
		}
		return p
	}
	switch words[0] {
	case "create":
		body, _ := io.ReadAll(os.Stdin)
		_ = os.WriteFile(f.file("manifest"), body, 0o600)
		if text := f.read("refuse"); text != "" {
			return fail("%s", text)
		}
		var p object
		if err := json.Unmarshal(body, &p); err != nil {
			return fail("error: %v", err)
		}
		meta := p["metadata"].(object)
		name := meta["name"].(string)
		file := f.file("pods/" + name)
		if _, err := os.Stat(file); err == nil {
			return fail(`Error from server (AlreadyExists): error when creating "STDIN": pods %q already exists`, name)
		}
		meta["uid"] = fmt.Sprintf("uid-%d", time.Now().UnixNano())
		p["status"] = json.RawMessage(runningStatus)
		if text := f.read("status"); text != "" {
			p["status"] = json.RawMessage(text)
		}
		data, _ := json.Marshal(p)
		_ = os.WriteFile(file, data, 0o600)
		fmt.Println("pod/" + name)
		if text := f.read("unanswered"); text != "" {
			return fail("%s", text)
		}
		return 0
	case "get":
		items := []object{}
		if words[1] == "events" {
			if text := f.read("events"); text != "" {
				_ = json.Unmarshal([]byte(text), &items)
			}
		} else {
			for _, file := range f.pods() {
				p := load(file)
				if p == nil {
					continue
				}
				meta := p["metadata"].(object)
				if key, value, ok := strings.Cut(flags["--selector"], "="); ok && meta["labels"].(object)[key] != value {
					continue
				}
				if _, value, ok := strings.Cut(flags["--field-selector"], "="); ok && meta["name"] != value {
					continue
				}
				items = append(items, p)
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(object{"kind": "List", "items": items})
		return 0
	case "delete":
		var options struct {
			Preconditions struct{ UID string }
		}
		_ = json.NewDecoder(os.Stdin).Decode(&options)
		name := filepath.Base(flags["--raw"])
		p := load(f.file("pods/" + name))
		if p == nil {
			return fail("Error from server (NotFound): pods %q not found", name)
		}
		if p["metadata"].(object)["uid"] != options.Preconditions.UID {
			return fail("Error from server (Conflict): the UID in the precondition does not match")
		}
		if f.read("stuck") == "" {
			_ = os.Remove(f.file("pods/" + name))
		}
		return 0
	case "exec":
		if load(f.file("pods/"+words[1])) == nil {
			return fail("Error from server (NotFound): pods %q not found", words[1])
		}
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if _, tty := flags["--tty"]; tty {
			// The terminal is this process's session's already.
			cmd.SysProcAttr = nil
		}
		if err := cmd.Start(); err != nil {
			return fail("error: %v", err)
		}
		if text := f.read("lost"); text != "" {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			return fail("%s", text)
		}
		var exit *exec.ExitError
		if err := cmd.Wait(); errors.As(err, &exit) {
			code := exit.ExitCode()
			if code < 0 {
				code = 137
			}
			fmt.Fprintf(os.Stderr, "command terminated with exit code %d\n", code)
			return code
		}
		return 0
	}
	return fail("error: unknown command %q", words)
}

const runningStatus = `{"phase":"Running","containerStatuses":[{"name":"slot","state":{"running":{}}}]}`
