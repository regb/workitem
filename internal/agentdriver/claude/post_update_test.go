package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
)

func TestPostUpdateStartupPrompt(t *testing.T) {
	// The report preserved text, not SGR attributes. Reconstruct Claude's dim
	// placeholder and test both normal and dim editor borders.
	data, err := os.ReadFile("testdata/post_update.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, screen := range []string{
		string(data),
		strings.ReplaceAll(string(data), "\x1b[2m────────────────────────────────────────\x1b[22m", "────────────────────────────────────────"),
		strings.ReplaceAll(string(data), "\x1b[2mTry \"refactor BUILD\"\x1b[22m", "\x1b[2mTry \"refactor\nBUILD\"\x1b[22m"),
	} {
		if text, err := editorText(screen); err != nil || text != "" {
			t.Fatalf("editor = %q, %v", text, err)
		}
		tmux := newFakeTmux(t, screen)
		tmux.react = tmux.echo
		s, _, events := testControls()
		s.input = tmux.input()
		c := control("startup", protocol.CommandPrompt, "Read this work item")
		if err := s.accept(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		s.hook("SessionStart", "")
		s.tick(context.Background(), time.Now().Add(time.Second))
		if tmux.count("paste-buffer") != 1 || tmux.count("send-keys") != 1 || s.pending == nil {
			t.Fatalf("prompt not delivered: %v %+v", tmux.calls, *events)
		}
		s.hook("UserPromptSubmit", promptDigest(c.Message))
		if state, _ := s.deliveryFacts(c); state != "confirmed" {
			t.Fatal(state)
		}
	}
	// The same screen must not drain the queue during an active turn.
	s, _, _ := testControls()
	busyPane := newFakeTmux(t, string(data))
	s.input = busyPane.input()
	if err := s.accept(context.Background(), control("busy", protocol.CommandPrompt, "work")); err != nil {
		t.Fatal(err)
	}
	s.hook("SessionStart", "")
	s.hook("UserPromptSubmit", promptDigest("operator prompt"))
	s.tick(context.Background(), time.Now().Add(time.Second))
	if len(busyPane.calls) != 0 {
		t.Fatal("inspected or typed during a busy turn", busyPane.calls)
	}
	// A matching unstyled draft must not be mistaken for the hint.
	draft := strings.ReplaceAll(string(data), "\x1b[2mTry \"refactor BUILD\"\x1b[22m", "Try \"refactor BUILD\"")
	for _, occupied := range []string{
		draft,
		strings.ReplaceAll(draft, "Try \"refactor BUILD\"", "\n  continuation draft"),
		strings.ReplaceAll(draft, "Try \"refactor BUILD\"", "No, exit\nYes, trust"),
	} {
		tmux := newFakeTmux(t, occupied)
		if err := tmux.input().Send(context.Background(), "work", false); failureCode(err) != "editor_not_empty" || tmux.count("paste-buffer") != 0 {
			t.Fatal(err, tmux.calls)
		}
	}
}

func TestPaneInspectionRecoveryAndRetryLimit(t *testing.T) {
	for _, operation := range []string{"display-message", "capture-pane"} {
		for _, recover := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/recover=%v", operation, recover), func(t *testing.T) {
				tmux := newFakeTmux(t, "───\n❯\n───")
				tmux.react = tmux.echo
				input := tmux.input()
				failures := 0
				input.run = func(ctx context.Context, r io.Reader, args ...string) (string, error) {
					if args[0] == operation && (!recover || failures == 0) {
						failures++
						return "", fmt.Errorf("inspection temporarily unavailable")
					}
					return tmux.run(ctx, r, args...)
				}
				s, _, events := testControls()
				s.input = input
				c := control("startup", protocol.CommandPrompt, "work")
				if err := s.accept(context.Background(), c); err != nil {
					t.Fatal(err)
				}
				s.hook("SessionStart", "")
				s.tick(context.Background(), time.Now().Add(time.Second))
				if state, reason := s.deliveryFacts(c); state != "queued" || reason != "queued_pane_unavailable" {
					t.Fatal(state, reason)
				}
				if tmux.count("paste-buffer") != 0 {
					t.Fatal("typed on failure")
				}
				for n := 0; n < 4; n++ {
					s.tick(context.Background(), time.Now().Add(2*time.Second))
				}
				if recover {
					if tmux.count("paste-buffer") != 1 || tmux.count("send-keys") != 1 {
						t.Fatal(tmux.calls)
					}
				} else {
					if failures != 4 || len(s.queue) != 0 || s.pending != nil {
						t.Fatal(failures, s.queue, s.pending)
					}
					if state, reason := s.deliveryFacts(c); state != "not_sent" || reason != "pane_unavailable" {
						t.Fatal(state, reason)
					}
					if (*events)[len(*events)-1].Type != protocol.EventCommandRejected {
						t.Fatal(*events)
					}
				}
			})
		}
	}
}

func TestTmuxFailureLogsCommandAndStderrWithoutInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'no server running on test socket' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	run := tmuxRunner(path, "/private/test.sock", &log)
	_, err := run(context.Background(), strings.NewReader("secret prompt"), "display-message", "-p", "-t", "%7")
	var exit interface{ ExitCode() int }
	if err == nil || !errors.As(err, &exit) {
		t.Fatal(err)
	}
	for _, want := range []string{"/private/test.sock", "display-message", "%7", "exit status 1", "no server running on test socket"} {
		if !strings.Contains(log.String(), want) || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q: %v / %s", want, err, &log)
		}
	}
	if strings.Contains(log.String(), "secret prompt") {
		t.Fatal("logged stdin")
	}
}
