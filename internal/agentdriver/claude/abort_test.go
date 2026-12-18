package claude

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	protocol "github.com/regb/workitem/agentdriver/protocol"
)

func TestAbortInterruptsOnceClearsQueueAndConfirmsSettlement(t *testing.T) {
	s, input, events := testControls()
	ctx := context.Background()
	s.hook("SessionStart", "")
	s.hook("UserPromptSubmit", "")
	follow := control("follow", protocol.CommandFollowUp, "private follow-up")
	if err := s.accept(ctx, follow); err != nil {
		t.Fatal(err)
	}
	abort := control("abort", protocol.CommandAbort, "")
	if err := s.accept(ctx, abort); err != nil {
		t.Fatal(err)
	}
	if len(s.queue) != 0 || s.seen[follow.ID].err == nil || input.interrupts != 1 || s.aborting == nil || !s.busy {
		t.Fatalf("state=%+v input=%+v", s, input)
	}
	if err := s.accept(ctx, abort); err != nil {
		t.Fatal(err)
	}
	if input.interrupts != 1 {
		t.Fatal("abort retry sent another Escape")
	}
	if err := s.accept(ctx, control("other-abort", protocol.CommandAbort, "")); err == nil {
		t.Fatal("allowed concurrent interrupt")
	}
	if err := s.accept(ctx, control("work", protocol.CommandSteer, "work")); err == nil {
		t.Fatal("accepted new work before abort confirmation")
	}
	s.hook("PostToolUseFailure", "")
	if s.aborting == nil {
		t.Fatal("tool failure incorrectly confirmed settled turn")
	}
	s.hook("Stop", "")
	if s.aborting != nil || s.busy {
		t.Fatal("abort not settled")
	}
	last := (*events)[len(*events)-1]
	if last.Type != protocol.EventCommandAccepted || last.CommandID != abort.ID {
		t.Fatal(last)
	}
	s.tick(ctx, time.Now().Add(time.Second))
	if len(input.messages) != 0 {
		t.Fatal("aborted follow-up was delivered")
	}
	if err := s.accept(ctx, follow); err == nil {
		t.Fatal("cancelled follow-up retry was accepted")
	}
}
func TestIdleAndStartupAbortAreLocalNoops(t *testing.T) {
	for _, ready := range []bool{false, true} {
		s, input, _ := testControls()
		if ready {
			s.hook("SessionStart", "")
		}
		if err := s.accept(context.Background(), control("queued", protocol.CommandFollowUp, "later")); err != nil {
			t.Fatal(err)
		}
		if err := s.accept(context.Background(), control("abort", protocol.CommandAbort, "")); err != nil {
			t.Fatal(err)
		}
		if len(s.queue) != 0 || input.interrupts != 0 || s.aborting != nil {
			t.Fatalf("%+v", s)
		}
	}
}
func TestAbortPendingSubmissionAndUncertainTimeout(t *testing.T) {
	s, input, events := testControls()
	s.hook("SessionStart", "")
	s.inputReadyAt = time.Time{}
	ctx := context.Background()
	if err := s.accept(ctx, control("prompt", protocol.CommandPrompt, "work")); err != nil {
		t.Fatal(err)
	}
	input.err = fmt.Errorf("tmux delivery uncertain")
	c := control("abort", protocol.CommandAbort, "")
	if err := s.accept(ctx, c); err == nil {
		t.Fatal("lost interrupt error")
	}
	if s.pending != nil || s.seen["prompt"].err == nil {
		t.Fatal("left pending input after abort")
	}
	s.tick(ctx, time.Now().Add(time.Minute))
	if s.aborting != nil || s.ready {
		t.Fatal("assumed unconfirmed abort settled")
	}
	if err := s.accept(ctx, c); err == nil {
		t.Fatal("retry lost uncertain outcome")
	}
	if input.interrupts != 1 {
		t.Fatal("retried Escape")
	}
	last := (*events)[len(*events)-1]
	if last.CommandID != c.ID || last.Type != protocol.EventCommandRejected {
		t.Fatal(last)
	}
}
func TestAbortValidationAndRuntimeExit(t *testing.T) {
	s, input, _ := testControls()
	ctx := context.Background()
	s.hook("SessionStart", "")
	s.hook("PreToolUse", "")
	c := control("guard", protocol.CommandAbort, "")
	c.RequireIdle = true
	if err := s.accept(ctx, c); err == nil {
		t.Fatal("ignored idle requirement")
	}
	c.RequireIdle = false
	c.Message = "text"
	if err := s.accept(ctx, c); err == nil {
		t.Fatal("accepted abort body")
	}
	c.Message = ""
	c.Images = []protocol.ImageContent{{Data: "private"}}
	if err := s.accept(ctx, c); err == nil {
		t.Fatal("accepted abort image")
	}
	c.Images = nil
	if err := s.accept(ctx, c); err != nil {
		t.Fatal(err)
	}
	s.close()
	if s.seen[c.ID].err == nil || s.aborting != nil || input.interrupts != 1 {
		t.Fatal("lost exit outcome")
	}
}
func TestTmuxInterruptSendsSingleEscapeAndPreservesDrafts(t *testing.T) {
	tmux := newFakeTmux(t, "history\n───\n❯ \n───\nfooter")
	input := tmux.input()
	if err := input.Interrupt(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, call := range tmux.calls {
		if strings.HasPrefix(call, "send-keys") && call != "send-keys -t %7 Escape" {
			t.Fatal(call)
		}
	}
	if tmux.count("send-keys") != 1 {
		t.Fatal(tmux.calls)
	}
	tmux.calls = nil
	tmux.screen = "───\n❯ existing draft\n───"
	if err := input.Interrupt(context.Background()); err == nil {
		t.Fatal("interrupted draft or modal UI")
	}
	if tmux.count("send-keys") != 0 {
		t.Fatal("sent Escape over draft")
	}
	tmux.meta = "%99|1|0|0|0"
	if err := input.Interrupt(context.Background()); err == nil {
		t.Fatal("interrupted replacement pane")
	}
}

// An abort whose Escape never reached Claude, as when its editor is not
// visible, is not left awaiting confirmation: a later abort is tried, not
// refused as already pending.
func TestUndeliveredAbortDoesNotBlockLaterAborts(t *testing.T) {
	s, input, events := testControls()
	ctx := context.Background()
	s.hook("SessionStart", "")
	s.hook("PreToolUse", "")
	input.err = beforeInputError{editorNotVisible{}}
	first := control("abort-1", protocol.CommandAbort, "")
	err := s.accept(ctx, first)
	if err == nil || !strings.Contains(err.Error(), "not delivered") {
		t.Fatalf("err = %v, want the abort reported undelivered", err)
	}
	if s.aborting != nil {
		t.Fatal("an undelivered abort was left awaiting confirmation")
	}
	if last := (*events)[len(*events)-1]; last.Type != protocol.EventCommandRejected || last.CommandID != first.ID {
		t.Fatal(last)
	}
	if phase, reason := s.deliveryFacts(first); phase != "not_sent" || reason != "editor_not_visible" {
		t.Fatalf("facts = %s/%s", phase, reason)
	}
	input.err = nil
	second := control("abort-2", protocol.CommandAbort, "")
	if err := s.accept(ctx, second); err != nil {
		t.Fatalf("a later abort was refused: %v", err)
	}
	if input.interrupts != 2 || s.aborting == nil {
		t.Fatalf("interrupts=%d aborting=%v", input.interrupts, s.aborting)
	}
}

// The terminal input reports an interrupt it refused before sending any key
// as such, so the controls do not await its confirmation.
func TestTmuxInterruptRefusedBeforeInput(t *testing.T) {
	tmux := newFakeTmux(t, "a dialog, no editor")
	err := tmux.input().Interrupt(context.Background())
	var untouched beforeInputError
	if !errors.As(err, &untouched) || failureCode(err) != "editor_not_visible" || tmux.count("send-keys") != 0 {
		t.Fatalf("err = %v, calls %v", err, tmux.calls)
	}
}
