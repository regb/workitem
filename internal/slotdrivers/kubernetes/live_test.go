package kubernetes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/regb/workitem/internal/slotdrivers/kubernetes/kubetest"
	slotprotocol "github.com/regb/workitem/slotdriver/protocol"
	"github.com/regb/workitem/slotdriver/slotdrivertest"
)

func TestLiveConformance(t *testing.T) {
	t.Parallel()
	for _, image := range []string{kubetest.Image, kubetest.RootImage} {
		t.Run(image, func(t *testing.T) {
			t.Parallel()
			c := kubetest.Start(t)
			namespace := c.Namespace(t)
			config := c.Config(namespace)
			config["image"] = image
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			slotdrivertest.Run(t, slotdrivertest.Suite{Command: []string{self}, Config: encode(t, config), Env: append(os.Environ(), serveVariable+"=live")})
			if left := c.Pods(t, namespace); len(left) != 0 {
				t.Fatalf("left %v", left)
			}
		})
	}
}

// liveSlot is a slot in a namespace of the test's own.
type liveSlot struct {
	*kubetest.Cluster
	namespace string
	config    json.RawMessage
	slotprotocol.Slot
}

func newLiveSlot(t *testing.T) liveSlot {
	t.Helper()
	t.Parallel()
	c := kubetest.Start(t)
	namespace := c.Namespace(t)
	config := c.JSON(namespace)
	return liveSlot{c, namespace, config, create(t, Driver{}, config, "one")}
}

func (s liveSlot) exec(ctx context.Context, script string, env map[string]string, stdio slotprotocol.Stdio) (int, error) {
	return Driver{}.Exec(ctx, s.config, s.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", script}, Env: env, TTY: stdio.Stdin != nil && isTerminal(stdio.Stdin)}, stdio)
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	_, err := pty.GetsizeFull(f)
	return err == nil
}

func (s liveSlot) output(t *testing.T, script string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, err := s.exec(t.Context(), script, nil, slotprotocol.Stdio{Stdout: &stdout, Stderr: &stderr})
	if err != nil || code != 0 {
		t.Fatalf("%s: %d, %v, %s", script, code, err, stderr.String())
	}
	return stdout.String()
}

func (s liveSlot) until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// What the pod gives the processes of a slot, and that they are reaped.
func TestLivePod(t *testing.T) {
	s := newLiveSlot(t)
	if got := s.output(t, `id -un; [ ! -e /var/run/secrets/kubernetes.io ] && echo no token; grep NoNewPrivs /proc/self/status`); got != "box\nno token\nNoNewPrivs:\t1\n" {
		t.Errorf("%q", got)
	}
	s.output(t, `(sleep 0.2 &) ; (sleep 0.3 &)`)
	time.Sleep(time.Second)
	if got := s.output(t, `ps -o stat,comm | grep '^Z' || true`); got != "" {
		t.Errorf("not reaped: %q", got)
	}
	status := Driver{}
	if got, err := status.Status(t.Context(), s.config, s.Handle); err != nil || got.State != slotprotocol.StateRunning {
		t.Errorf("%+v, %v", got, err)
	}
	// Kubernetes' own words, for an image it cannot run.
	config := s.Config(s.namespace)
	for image, want := range map[string]string{"wi-kubetest:none": "ErrImageNeverPull", "Not An Image": "InvalidImageName"} {
		config["image"] = image
		if _, err := status.Create(t.Context(), encode(t, config), slotprotocol.CreateRequest{SlotID: "bad", Owner: "o"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", image, err)
		}
	}
	config = s.Config(s.namespace)
	config["cpus"] = 1000
	d := Driver{waits: &waits{start: time.Minute, schedule: 2 * time.Second, retry: time.Second, silence: 5 * time.Second, delete: time.Minute, poll: 200 * time.Millisecond}}
	if _, err := d.Create(t.Context(), encode(t, config), slotprotocol.CreateRequest{SlotID: "big", Owner: "o"}); err == nil || !strings.Contains(err.Error(), "Insufficient cpu") {
		t.Errorf("unschedulable: %v", err)
	}
	config = s.Config(s.namespace)
	config["storage"], config["storage_limit"] = "1Pi", "1Pi"
	if _, err := d.Create(t.Context(), encode(t, config), slotprotocol.CreateRequest{SlotID: "vast", Owner: "o"}); err == nil || !strings.Contains(err.Error(), "Insufficient ephemeral-storage") {
		t.Errorf("without the storage: %v", err)
	}
	config["storage"], config["storage_limit"] = "10Mi", "1Gi"
	fits, err := d.Create(t.Context(), encode(t, config), slotprotocol.CreateRequest{SlotID: "fits", Owner: "o"})
	if err != nil {
		t.Fatalf("with the storage: %v", err)
	}
	if err := d.Destroy(t.Context(), encode(t, config), fits.Handle); err != nil {
		t.Fatal(err)
	}
	s.Kubectl(t, "--namespace", s.namespace, "create", "quota", "small", "--hard=pods=1")
	s.until(t, "the quota", func() bool {
		return s.Kubectl(t, "--namespace", s.namespace, "get", "quota", "small", "--output=jsonpath={.status.used.pods}") == "1"
	})
	if _, err := d.Create(t.Context(), s.config, slotprotocol.CreateRequest{SlotID: "over", Owner: "o"}); err == nil || !strings.Contains(err.Error(), "exceeded quota") {
		t.Errorf("over the quota: %v", err)
	}
	if left := s.Pods(t, s.namespace); len(left) != 1 {
		t.Errorf("failed creates left pods: %v", left)
	}
}

func TestLiveStreams(t *testing.T) {
	s := newLiveSlot(t)
	data := make([]byte, 20<<20)
	random := rand.NewChaCha8([32]byte{1})
	_, _ = random.Read(data)
	var stdout, stderr bytes.Buffer
	code, err := s.exec(t.Context(), "tee /dev/stderr; exit 1", nil, slotprotocol.Stdio{Stdin: bytes.NewReader(data), Stdout: &stdout, Stderr: &stderr})
	if err != nil || code != 1 {
		t.Fatalf("%d, %v", code, err)
	}
	want := sha256.Sum256(data)
	if sha256.Sum256(stdout.Bytes()) != want || sha256.Sum256(stderr.Bytes()) != want {
		t.Fatalf("%d bytes became %d and %d", len(data), stdout.Len(), stderr.Len())
	}
	if code, err := s.exec(t.Context(), "kill -KILL $$", nil, slotprotocol.Stdio{}); err != nil || code != 137 {
		t.Errorf("killed: %d, %v", code, err)
	}
	// What a process leaves running goes with its group, though it keeps the
	// output open.
	began := time.Now()
	code, err = Driver{}.Exec(t.Context(), s.config, s.Handle, slotprotocol.ExecRequest{Argv: []string{"sh", "-c", "sleep 613 & exit 4"}, StopProcessGroup: true}, slotprotocol.Stdio{Stdout: io.Discard, Stderr: io.Discard})
	if err != nil || code != 4 || time.Since(began) > 15*time.Second {
		t.Errorf("%d, %v after %s", code, err, time.Since(began))
	}
	if got := s.output(t, "ps -o args | grep '[s]leep 613' || true"); got != "" {
		t.Errorf("still runs: %q", got)
	}
}

func TestLiveTerminal(t *testing.T) {
	s := newLiveSlot(t)
	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer tty.Close()
	_ = pty.Setsize(tty, &pty.Winsize{Rows: 33, Cols: 101})
	go func() { _, _ = io.Copy(io.Discard, master) }()
	resized := make(chan struct{})
	go func() {
		defer close(resized)
		for range 100 {
			if s.output(t, "cat first 2>/dev/null || true") != "" {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = pty.Setsize(tty, &pty.Winsize{Rows: 44, Cols: 102})
	}()
	code, err := s.exec(t.Context(), `i=0
# kubectl sends the first size once the process runs.
while [ $i -lt 100 ] && [ "$(stty size)" != "33 101" ]; do sleep 0.1; i=$((i+1)); done
echo "$SECRET $(stty size)" > first; i=0
while [ $i -lt 100 ]; do [ "$(stty size)" = "44 102" ] && exit 3; sleep 0.1; i=$((i+1)); done; exit 9`, map[string]string{"SECRET": "a b"}, slotprotocol.Stdio{Stdin: tty, Stdout: tty, Stderr: tty})
	<-resized
	if first := s.output(t, "cat first"); err != nil || code != 3 || first != "a b 33 101\n" {
		t.Fatalf("%d, %v, %q", code, err, first)
	}
}

// Nothing of a process's environment is on a command line, in a file or in
// the pod's description, and cancelling ends the process.
func TestLiveSecretsAndCancel(t *testing.T) {
	s := newLiveSlot(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer tty.Close()
	go func() { _, _ = io.Copy(io.Discard, master) }()
	done := make(chan error, 2)
	for _, stdio := range []slotprotocol.Stdio{{Stdout: io.Discard, Stderr: io.Discard}, {Stdin: tty, Stdout: tty, Stderr: tty}} {
		go func() {
			_, err := s.exec(ctx, "exec sleep 614", map[string]string{"SECRET": "hush-hush"}, stdio)
			done <- err
		}()
	}
	s.until(t, "the processes", func() bool { return s.output(t, "ps -o args | grep -c '[s]leep 614' || true") == "2\n" })
	if got := s.output(t, "ps -o args | grep '[h]ush-hush'; grep -r '[h]ush-hush' /wi; true"); got != "" {
		t.Errorf("visible in the slot: %q", got)
	}
	if strings.Contains(s.Kubectl(t, "--namespace", s.namespace, "get", "pods,events", "--output=json"), "hush") {
		t.Error("visible in the cluster")
	}
	cancel()
	for range 2 {
		select {
		case err := <-done:
			if err != context.Canceled {
				t.Error(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("a cancelled exec goes on")
		}
	}
	if got := s.output(t, "ps -o args | grep '[s]leep 614' || true"); got != "" {
		t.Errorf("cancelled processes still run: %q", got)
	}
}

// A lost connection is the client's failure, never a status of the
// process's, and an unreachable cluster is an error, never a missing slot.
func TestLiveConnectionLoss(t *testing.T) {
	s := newLiveSlot(t)
	stdin, hold := io.Pipe()
	defer hold.Close()
	result := make(chan error, 1)
	go func() {
		code, err := s.exec(t.Context(), "cat; true", nil, slotprotocol.Stdio{Stdin: stdin, Stdout: io.Discard, Stderr: io.Discard})
		t.Logf("ended with %d, %v", code, err)
		result <- err
	}()
	s.until(t, "the process", func() bool { return strings.Contains(s.output(t, "ps -o args"), "cat; true") })
	s.Kill()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("a lost connection passed for the process's end")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the exec outlived its connection")
	}
	if got := s.output(t, "echo back"); got != "back\n" {
		t.Fatalf("after the loss: %q", got)
	}
	s.Close()
	d := Driver{}
	if status, err := d.Status(t.Context(), s.config, s.Handle); err == nil || status.State != "" {
		t.Errorf("unreachable: %+v, %v", status, err)
	}
	if err := d.Destroy(t.Context(), s.config, s.Handle); err == nil {
		t.Error("destroyed in an unreachable cluster")
	}
	if code, err := s.exec(t.Context(), "true", nil, slotprotocol.Stdio{}); err == nil {
		t.Errorf("exec in an unreachable cluster: %d", code)
	}
}

// Real ways for a pod to end: its container's death, and an eviction.
func TestLiveGone(t *testing.T) {
	s := newLiveSlot(t)
	d := Driver{}
	missing := func(handle json.RawMessage) string {
		t.Helper()
		var status slotprotocol.Status
		s.until(t, "the slot missing", func() bool {
			var err error
			if status, err = d.Status(t.Context(), s.config, handle); err != nil {
				t.Fatal(err)
			}
			return status.State == slotprotocol.StateMissing
		})
		t.Logf("%s", status.Message)
		return status.Message
	}
	s.Kubectl(t, "--namespace", s.namespace, "exec", "wi-one", "--", "sh", "-c", "kill -TERM $(pgrep -o -f 'sleep 86400' | head -1)")
	missing(s.Handle)
	if err := d.Destroy(t.Context(), s.config, s.Handle); err != nil {
		t.Error(err)
	}
	evicted := create(t, d, s.config, "two")
	s.Evict(t, s.namespace, "wi-two")
	if got := missing(evicted.Handle); !strings.Contains(got, "EvictionByEvictionAPI") && !strings.Contains(got, "no longer exists") {
		t.Errorf("evicted: %q", got)
	}
	if err := d.Destroy(t.Context(), s.config, evicted.Handle); err != nil {
		t.Error(err)
	}
	if left := s.Pods(t, s.namespace); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// The rights the documentation asks for are enough, in a namespace that
// enforces the baseline Pod Security level.
func TestLiveRights(t *testing.T) {
	t.Parallel()
	c := kubetest.Start(t)
	namespace := c.Namespace(t)
	c.Kubectl(t, "label", "namespace", namespace, "pod-security.kubernetes.io/enforce=baseline")
	in := func(args ...string) string {
		return c.Kubectl(t, append([]string{"--namespace", namespace}, args...)...)
	}
	in("create", "serviceaccount", "wi")
	in("create", "role", "pods", "--resource=pods", "--verb=create,get,list,delete")
	in("create", "role", "exec", "--resource=pods/exec", "--verb=create,get")
	for _, role := range []string{"pods", "exec"} {
		in("create", "rolebinding", role, "--role="+role, "--serviceaccount="+namespace+":wi")
	}
	c.Token(t, in("create", "token", "wi"))
	config := c.JSON(namespace)
	d := Driver{}
	slot := create(t, d, config, "one")
	if code, err := d.Exec(t.Context(), config, slot.Handle, slotprotocol.ExecRequest{Argv: []string{"true"}}, slotprotocol.Stdio{}); err != nil || code != 0 {
		t.Errorf("%d, %v", code, err)
	}
	if found, err := d.List(t.Context(), config, "me@here"); err != nil || len(found) != 1 {
		t.Errorf("%v, %v", found, err)
	}
	if err := d.Destroy(t.Context(), config, slot.Handle); err != nil {
		t.Error(err)
	}
}
