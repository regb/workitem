package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/regb/workitem/agentdriver/drivertest"
	protocol "github.com/regb/workitem/agentdriver/protocol"
)

// screen is the terminal a test gives Codex's TUI: what it types, and
// what the TUI shows.
type screen struct {
	in    *os.File
	mu    sync.Mutex
	shown bytes.Buffer
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shown.Write(p)
}

func (s *screen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shown.String()
}

func (s *screen) typeLine(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(s.in, line+"\n"); err != nil {
		t.Fatal(err)
	}
}

func (s *screen) waitFor(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(s.text(), want); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the TUI never showed %q:\n%s", want, s.text())
		}
	}
}

// useScreen gives the TUIs the test starts a terminal of the test's.
func useScreen(t *testing.T) *screen {
	// A file, as a terminal is: the TUI reads it directly.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s := &screen{in: w}
	previous := tuiStdio
	tuiStdio = func() (io.Reader, io.Writer, io.Writer) { return r, s, s }
	t.Cleanup(func() { tuiStdio = previous; w.Close(); r.Close() })
	return s
}

func TestTUIRuntimeConformance(t *testing.T) {
	useScreen(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	config, _ := json.Marshal(Config{Executable: fakeCodex(t)})
	drivertest.RunRuntime(t, drivertest.RuntimeSuite{Driver: Name, Mode: protocol.ModeTUI, Config: config, Launch: func(ctx context.Context, r protocol.LaunchRequest, reply func(protocol.Ready) error) error {
		c, err := parseConfig(r.Config)
		if err != nil {
			return err
		}
		return launch(ctx, r, c, reply)
	}})
}

func startTUIRuntime(t *testing.T, locator string) (*harness, *screen) {
	t.Helper()
	s := useScreen(t)
	config := Config{Executable: fakeCodex(t), Sandbox: defaultSandbox, Approval: defaultApprove}
	h := startRuntime(t, config, locator, map[string]string{homeVariable: t.TempDir()}, func(r *protocol.LaunchRequest) {
		r.Runtime.Mode = protocol.ModeTUI
		r.Runtime.LogPath = filepath.Join(t.TempDir(), "runtime.log")
	})
	return h, s
}

// In a terminal, Codex's TUI and wi are two clients of one app server: wi
// keeps structured control, and what the person types in the TUI is the
// conversation's too.
func TestTUIRuntime(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("CODEX_FAKE_LOG", log)
	locator := filepath.Join(t.TempDir(), "conversation", locatorName)
	h, s := startTUIRuntime(t, locator)
	caps := h.ready.Capabilities
	if !caps.NativeTUI || caps.Headless || caps.Control != protocol.ControlStructured || !caps.Steering || !caps.Answer {
		t.Fatalf("capabilities: %+v", caps)
	}
	binding, _, _ := readSidecar(filepath.Dir(locator))
	s.waitFor(t, "Resumed "+binding.ThreadID)

	// wi's prompt shows in the TUI.
	h.must(protocol.CommandPrompt, "hello", nil)
	h.wait(settled)
	s.waitFor(t, "Codex: Echo: hello")
	if got := h.last(); !strings.HasSuffix(got, "Echo: hello") {
		t.Fatalf("reply: %s", got)
	}

	// What the person types is a turn wi follows.
	s.typeLine(t, "typed")
	h.wait(settled)
	if messages := h.history(); len(messages) < 2 || summary(messages[len(messages)-2]) != "user: typed" || !strings.HasSuffix(summary(messages[len(messages)-1]), "Echo: typed") {
		t.Fatalf("typed turn: %v", messages)
	}

	// wi steers a turn the person started.
	s.typeLine(t, "hold")
	h.wait(func(e protocol.RuntimeEvent) bool {
		return e.Type == protocol.EventRuntimeStatus && e.ReasonCode == "active_turn"
	})
	time.Sleep(200 * time.Millisecond)
	h.must(protocol.CommandSteer, "steered", nil)
	h.wait(settled)
	s.waitFor(t, "Codex: Echo: steered")

	// A model chosen in the TUI is reported as the runtime's setting.
	s.typeLine(t, "/model gpt-deep")
	s.typeLine(t, "model")
	h.wait(settled)
	changed := h.find(func(e protocol.RuntimeEvent) bool {
		return e.Type == protocol.EventSettingsChanged && e.Settings[protocol.SettingModel] != ""
	})
	if changed.Settings[protocol.SettingModel] != "gpt-deep" {
		t.Fatalf("settings: %v", changed.Settings)
	}

	// Leaving the TUI ends the runtime, with the conversation saved.
	s.typeLine(t, "/quit")
	select {
	case err := <-h.done:
		if err != nil {
			t.Fatalf("runtime after the TUI quit: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the runtime outlived its TUI")
	}
	if got := h.last(); got != "assistant: Model: gpt-deep " {
		t.Fatalf("saved conversation ends with %q", got)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "listen ") || !strings.Contains(string(calls), `tui {"args":["`+binding.ThreadID+`","--remote","unix://`) {
		t.Fatalf("calls: %s", calls)
	}

	// The next runtime resumes the thread in a new TUI.
	h2, s2 := startTUIRuntime(t, locator)
	s2.waitFor(t, "Resumed "+binding.ThreadID)
	h2.must(protocol.CommandPrompt, "again", nil)
	h2.wait(settled)
	s2.waitFor(t, "Codex: Echo: again")
	// Stopping the runtime closes its TUI.
	h2.shutdown()
}

// A TUI that fails fails the runtime.
func TestATUIFailureFailsTheRuntime(t *testing.T) {
	h, s := startTUIRuntime(t, filepath.Join(t.TempDir(), locatorName))
	s.waitFor(t, "Resumed ")
	s.typeLine(t, "/fail")
	select {
	case err := <-h.done:
		if err == nil || !strings.Contains(err.Error(), "TUI exited") {
			t.Fatalf("runtime: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the runtime outlived its TUI")
	}
	h.find(func(e protocol.RuntimeEvent) bool { return e.Type == protocol.EventRuntimeFailed })
}
