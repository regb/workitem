package slotagent

import (
	"fmt"
	"io"
	"sync"
)

// maxHeldOutput is how much output of a process that never waits is kept
// for a host that is away.
const maxHeldOutput = 1 << 20

// droppingOutput passes a process's output on without making it wait: what
// does not fit is dropped, and counted.
type droppingOutput struct {
	mu      sync.Mutex
	cond    *sync.Cond
	held    []heldOutput
	size    int
	dropped int
	closed  bool
	done    chan struct{}
}

type heldOutput struct {
	to   io.Writer
	data []byte
}

func newDroppingOutput() *droppingOutput {
	o := &droppingOutput{done: make(chan struct{})}
	o.cond = sync.NewCond(&o.mu)
	go o.pass()
	return o
}

type droppingWriter struct {
	output *droppingOutput
	to     io.Writer
}

func (o *droppingOutput) writer(to io.Writer) io.Writer { return droppingWriter{o, to} }

func (w droppingWriter) Write(p []byte) (int, error) {
	o := w.output
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.size+len(p) > maxHeldOutput {
		o.dropped += len(p)
		return len(p), nil
	}
	if o.dropped > 0 {
		note := fmt.Sprintf("\n[wi: %d bytes of output were dropped here while the host was away]\n", o.dropped)
		o.held = append(o.held, heldOutput{w.to, []byte(note)})
		o.dropped = 0
	}
	o.held = append(o.held, heldOutput{w.to, append([]byte(nil), p...)})
	o.size += len(p)
	o.cond.Signal()
	return len(p), nil
}

func (o *droppingOutput) pass() {
	defer close(o.done)
	for {
		o.mu.Lock()
		for len(o.held) == 0 && !o.closed {
			o.cond.Wait()
		}
		if len(o.held) == 0 {
			o.mu.Unlock()
			return
		}
		next := o.held[0]
		o.held = o.held[1:]
		o.mu.Unlock()
		_, _ = next.to.Write(next.data)
		o.mu.Lock()
		o.size = max(o.size-len(next.data), 0)
		o.mu.Unlock()
	}
}

// close waits until what is held was passed on.
func (o *droppingOutput) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	o.cond.Signal()
	<-o.done
}
