package tmux_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/tmux"
)

func TestSlotShellStartsBeforeInspectingNewServerAndWrapsSessionDefault(t *testing.T) {
	original := "printf '%s' 'custom command'; exec /bin/sh"
	r := &recordingRunner{errs: []error{errors.New("no server running: exit status 1")}, outs: [][]byte{nil, nil, []byte("\n"), []byte(original + "\n")}}
	c := tmux.Client{Runner: r}
	prefix := []string{"/wi", "internal-slot-shell", "--item", "item", "--claim", "claim", "--generation", "1"}
	created, err := c.EnsureSession(context.Background(), tmux.SessionSpec{Name: "session", CWD: "/checkout", ShellCommand: prefix})
	if err != nil || !created {
		t.Fatalf("created=%v err=%v", created, err)
	}
	if r.calls[1].Args[0] != "new-session" || !reflect.DeepEqual(r.calls[1].Args[8:], prefix) {
		t.Fatalf("first server command=%v", r.calls[1].Args)
	}
	var saved, wrapper string
	for _, call := range r.calls {
		if len(call.Args) == 5 && call.Args[0] == "set-option" {
			switch call.Args[3] {
			case "@wi-original-default-command":
				saved = call.Args[4]
			case "default-command":
				wrapper = call.Args[4]
			}
		}
		if call.Args[0] == "new-window" && len(call.Args) != 7 {
			t.Fatalf("new window must inherit wrapped default: %v", call.Args)
		}
	}
	if saved != original || !strings.HasPrefix(wrapper, "exec /wi internal-slot-shell") {
		t.Fatalf("original=%q wrapper=%q", saved, wrapper)
	}
}

func TestSlotShellReuseDoesNotCaptureItsOwnWrapper(t *testing.T) {
	prefix := []string{"/wi", "internal-slot-shell"}
	wrapper := "exec /wi internal-slot-shell"
	r := &recordingRunner{outs: [][]byte{nil, []byte(wrapper + "\n"), []byte(wrapper + "\n")}}
	c := tmux.Client{Runner: r}
	if _, err := c.EnsureSession(context.Background(), tmux.SessionSpec{Name: "session", CWD: "/checkout", ShellCommand: prefix}); err != nil {
		t.Fatal(err)
	}
	for _, call := range r.calls {
		if len(call.Args) > 3 && call.Args[0] == "set-option" && call.Args[3] == "@wi-original-default-command" {
			t.Fatal("captured wrapper as original shell command")
		}
	}
}

func TestSlotShellReadsTmuxSettingsFromItsPane(t *testing.T) {
	r := &recordingRunner{outs: [][]byte{[]byte("/custom/shell\n"), []byte("custom\ncommand\n")}}
	c := tmux.Client{Runner: r}
	shell, command, err := c.ShellSettings(context.Background(), "%7")
	if err != nil || shell != "/custom/shell" || command != "custom\ncommand" {
		t.Fatalf("shell=%q command=%q err=%v", shell, command, err)
	}
	if !strings.Contains(r.calls[1].Args[4], "@wi-original-default-command") {
		t.Fatalf("settings bypass original command: %v", r.calls[1].Args)
	}
}
