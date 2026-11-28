package workspace

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/model"
)

func processTestSlot(t *testing.T) Slot {
	t.Helper()
	m := model.Manifest{ID: "item", Checkout: model.Checkout{Claim: &model.WorkspaceClaim{ID: "claim", Generation: 1, Path: t.TempDir()}}}
	slot, err := NewSlots(nil, func(context.Context, contract.ResolveOptions) (model.Manifest, error) { return m, nil }).Slot(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	return slot
}

func TestHostExecPreservesRuntimeProcessGroupAndArgv0(t *testing.T) {
	slot := processTestSlot(t)
	for _, inherit := range []bool{false, true} {
		var out bytes.Buffer
		code, err := slot.Exec(t.Context(), ExecRequest{Argv: []string{"/bin/sh", "-c", `printf '%s\n' "$0"; ps -o pgid= -p $$`}, Argv0: "-slot-shell", InheritProcessGroup: inherit, Stdout: &out})
		if code != 0 || err != nil {
			t.Fatalf("exec=%d %v", code, err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 2 || lines[0] != "-slot-shell" {
			t.Fatalf("output=%q", out.String())
		}
		pgid, err := strconv.Atoi(strings.TrimSpace(lines[1]))
		if err != nil {
			t.Fatal(err)
		}
		if (pgid == syscall.Getpgrp()) != inherit {
			t.Fatalf("inherit=%v child pgid=%d host=%d", inherit, pgid, syscall.Getpgrp())
		}
	}
}

func TestHostTerminalExecClosesBlockedInput(t *testing.T) {
	slot := processTestSlot(t)
	input, writer := io.Pipe()
	defer writer.Close()
	defer input.Close()
	done := make(chan error, 1)
	go func() {
		_, err := slot.Exec(t.Context(), ExecRequest{Argv: []string{"/bin/sh", "-c", "exit 0"}, Terminal: &TerminalSize{Rows: 24, Columns: 80}, Stdin: input})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("terminal input copy outlived command")
	}
	if _, err := writer.Write([]byte("after exit")); err != io.ErrClosedPipe {
		t.Fatalf("input not closed: %v", err)
	}
}

func TestHostTerminalExecRejectsUnstoppableInput(t *testing.T) {
	slot := processTestSlot(t)
	_, err := slot.Exec(t.Context(), ExecRequest{Argv: []string{"/bin/sh"}, Terminal: &TerminalSize{}, Stdin: strings.NewReader("input")})
	if err == nil {
		t.Fatal("terminal accepted input that cannot be stopped")
	}
}
