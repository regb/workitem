package daemonapi

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/model"
)

const (
	// commandTimeout and maxCommandTimeout bound how long a command runs.
	commandTimeout    = 5 * time.Minute
	maxCommandTimeout = time.Hour
	// commandOutputTail is how much of a command's output its job keeps.
	commandOutputTail = 64 << 10
	// commandOutputEvery is how often its job's log tail follows the output.
	commandOutputEvery = 250 * time.Millisecond
)

// RunCommand runs as the item, without starting its agent.
func (s *Server) RunCommand(ctx context.Context, req *connect.Request[v1.RunCommandRequest]) (*connect.Response[v1.RunCommandResponse], error) {
	return s.runCommand(ctx, req.Msg, false)
}

func (s *Server) RunCommandAsMe(ctx context.Context, req *connect.Request[v1.RunCommandAsMeRequest]) (*connect.Response[v1.RunCommandAsMeResponse], error) {
	r := req.Msg
	out, err := s.runCommand(ctx, &v1.RunCommandRequest{ItemId: r.ItemId, Command: r.Command, TimeoutSeconds: r.TimeoutSeconds}, true)
	if err != nil {
		return nil, err
	}
	return response(&v1.RunCommandAsMeResponse{Job: out.Msg.Job}, nil)
}

func (s *Server) runCommand(ctx context.Context, r *v1.RunCommandRequest, asMe bool) (*connect.Response[v1.RunCommandResponse], error) {
	click := model.ActingOrigin(ctx)
	if strings.TrimSpace(r.Command) == "" {
		return nil, invalid("command is required")
	}
	if len(r.Command) > 64<<10 {
		return nil, invalid("command is at most 64 KiB")
	}
	timeout := commandTimeout
	if r.TimeoutSeconds > 0 {
		timeout = min(time.Duration(r.TimeoutSeconds)*time.Second, maxCommandTimeout)
	}
	item, err := s.requireActive(ctx, r.ItemId)
	if err != nil {
		return nil, rpcError(err)
	}
	// The operator's powers never enter a slot that encloses its processes.
	if c := item.Checkout.Claim; asMe && c != nil && c.Enclosed() {
		return nil, precondition("a command cannot run as you in a sandboxed slot; run it as the item")
	}
	job := s.startJobKey(ctx, "run_command", "run_command:"+id(), r.ItemId, "", func(ctx context.Context, j *jobRun) error {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		ranAs := model.ItemPrincipal(r.ItemId)
		if asMe {
			ranAs = click.Actor
		}
		j.change(func(job *v1.Job) {
			job.CommandExecution = &v1.CommandExecution{ClickedBy: click.Actor, RanAs: ranAs, Command: r.Command}
		})
		credentialFile := ""
		if !asMe {
			snapshot, _ := j.snapshot()
			path, revoke, err := s.issueCommandCredential(r.ItemId, snapshot.Id, click)
			if err != nil {
				return err
			}
			defer revoke()
			credentialFile = path
		}
		j.phase("running")
		out := &outputTail{job: j}
		code, err := s.App.RunCommand(ctx, resolve(r.ItemId), r.Command, out, credentialFile)
		out.flush()
		s.noticeRan(click, r.ItemId, r.Command, asMe, code, err, ctx.Err(), timeout, out.text())
		if ctx.Err() == context.Canceled {
			return ctx.Err()
		}
		if c := item.Checkout.Claim; !asMe && c != nil && c.Enclosed() {
			// Nothing runs as the operator in such a slot.
			if note := app.SandboxRefusal(item, out.text()); note != "" && (err != nil || code != 0) {
				out.note(note)
			}
		} else if !asMe && (err != nil || code != 0) {
			out.note("If this command needs operator access, use Run as me and confirm the command. It was not retried.")
		}
		if err != nil {
			return err
		}
		if ctx.Err() == context.DeadlineExceeded {
			out.note("stopped after " + timeout.String())
		}
		j.change(func(job *v1.Job) { job.Result = &v1.Job_Command{Command: &v1.CommandResult{ExitCode: int32(code)}} })
		return nil
	})
	return response(&v1.RunCommandResponse{Job: job}, nil)
}

// outputTail keeps the end of a command's output as its job's log tail,
// updating the job at most every commandOutputEvery.
type outputTail struct {
	mu    sync.Mutex
	job   *jobRun
	tail  []byte
	saved time.Time
}

func (o *outputTail) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tail = append(o.tail, p...)
	if extra := len(o.tail) - commandOutputTail; extra > 0 {
		o.tail = append([]byte(nil), o.tail[extra:]...)
	}
	if time.Since(o.saved) >= commandOutputEvery {
		o.save()
	}
	return len(p), nil
}

func (o *outputTail) save() {
	o.saved = time.Now()
	o.job.logTail(string(o.tail))
}

func (o *outputTail) flush() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.save()
}

func (o *outputTail) text() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return string(o.tail)
}

// noticeRan tells the item's agent that a command from its reply ran, and
// how it ended, so it carries on without being told by hand.
func (s *Server) noticeRan(click model.Origin, itemID, command string, asMe bool, code int, err, stopped error, timeout time.Duration, output string) {
	ending := fmt.Sprintf("It exited with status %d.", code)
	switch {
	case stopped == context.Canceled:
		ending = "It was stopped before it finished."
	case err != nil:
		ending = "It did not run: " + err.Error() + "."
	case stopped == context.DeadlineExceeded:
		ending = "It was stopped after " + timeout.String() + "."
	}
	ranAs := "your item, with your access"
	if asMe {
		ranAs = "themselves, with their own access"
	}
	who := s.someone(s.ctx, itemID, click.Actor)
	s.noticeFact(click, itemID, noticeRan, ranText(who, ranAs, command, ending, output))
}

// note adds a line of wi's own to the output.
func (o *outputTail) note(line string) {
	_, _ = o.Write([]byte("\n[wi: " + line + "]\n"))
	o.flush()
}
