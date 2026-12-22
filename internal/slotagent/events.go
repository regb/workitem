package slotagent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/slotchannel"
)

// An agent's driver gives an event only a moment to be taken, and does not
// repeat one that was not. The slot agent takes them in the host's place,
// and keeps them until the host is there: a turn that ended while it was
// away is still told, once, and in order.
//
// On an events stream the slot agent answers one line, "ok" or the error,
// then writes one event per line. The host writes an eventRefusal once it
// refuses the driver for good, which the driver's next event then hears.

const (
	// maxHeldEvents bounds the events kept for the host. Beyond it, those
	// that later ones make obsolete go first.
	maxHeldEvents = 10000
	maxEvent      = 2 << 20
	// drainWait bounds how long the last events have to arrive.
	drainWait = 10 * time.Second
)

type eventRefusal struct {
	Refused string `json:"refused"`
}

type heldEvents struct {
	mu     sync.Mutex
	cond   *sync.Cond
	events []driverprotocol.RuntimeEvent
	ended  bool
}

// passing reports the events that only describe a moment of a turn.
func passing(event driverprotocol.RuntimeEvent) bool {
	switch event.Type {
	case driverprotocol.EventMessageDelta, driverprotocol.EventToolStarted, driverprotocol.EventToolUpdated, driverprotocol.EventToolCompleted, driverprotocol.EventQueueChanged, driverprotocol.EventRuntimeStatus:
		return true
	}
	return false
}

func (h *heldEvents) add(event driverprotocol.RuntimeEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) >= maxHeldEvents {
		oldest := max(slices.IndexFunc(h.events, passing), 0)
		h.events = slices.Delete(h.events, oldest, oldest+1)
	}
	h.events = append(h.events, event)
	h.cond.Broadcast()
}

func (h *heldEvents) next() (driverprotocol.RuntimeEvent, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(h.events) == 0 && !h.ended {
		h.cond.Wait()
	}
	if len(h.events) == 0 {
		return driverprotocol.RuntimeEvent{}, false
	}
	event := h.events[0]
	h.events = h.events[1:]
	return event, true
}

func (h *heldEvents) end() {
	h.mu.Lock()
	h.ended = true
	h.mu.Unlock()
	h.cond.Broadcast()
}

// serveEvents runs in the slot.
func serveEvents(ctx context.Context, stream *slotchannel.Stream) {
	defer stream.Close()
	server, err := driverprotocol.ListenEvents(stream.Target)
	if _, werr := io.WriteString(stream, answerLine(err)+"\n"); werr != nil || err != nil {
		if server != nil {
			_ = server.Close()
		}
		return
	}
	defer os.Remove(stream.Target)
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	var mu sync.Mutex
	refused := ""
	go func() {
		// The host ending the stream, or the session, stops listening.
		defer server.Close()
		reader := bufio.NewReader(stream)
		for {
			var refusal eventRefusal
			if err := readLine(reader, 64<<10, &refusal); err != nil {
				return
			}
			mu.Lock()
			refused = refusal.Refused
			mu.Unlock()
		}
	}()
	held := &heldEvents{}
	held.cond = sync.NewCond(&held.mu)
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for {
			event, ok := held.next()
			if !ok || writeLine(stream, event) != nil {
				return
			}
		}
	}()
	for request := range server.Requests() {
		mu.Lock()
		reason := refused
		mu.Unlock()
		if reason != "" {
			request.Respond(&driverprotocol.EventRejectedError{Message: reason})
			continue
		}
		held.add(request.Event)
		request.Respond(nil)
	}
	held.end()
	<-sent
}

// Events has the slot agent take an agent driver's events on the Unix
// socket path in the slot, and hands each to handle, one after another and
// once each, until the returned stop is called, which first lets those the
// slot agent already took arrive. An error of handle refuses
// the driver: its later events are refused with it.
func (c *Client) Events(path string, handle func(driverprotocol.RuntimeEvent) error) (stop func(), err error) {
	stream, err := c.session.Open(KindEvents, path)
	if err != nil {
		return nil, err
	}
	answer, err := readAnswer(stream)
	if err == nil && answer != "ok" {
		err = errors.New(answer)
	}
	if err != nil {
		_ = stream.Close()
		return nil, fmt.Errorf("listen for events on %s in the slot: %w", path, err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader := bufio.NewReaderSize(stream, 64<<10)
		for {
			var event driverprotocol.RuntimeEvent
			if err := readLine(reader, maxEvent, &event); err != nil {
				_ = stream.Close()
				return
			}
			if err := handle(event); err != nil {
				reason := strings.TrimSpace(err.Error())
				_ = writeLine(stream, eventRefusal{Refused: reason[:min(len(reason), 4096)]})
			}
		}
	}()
	return func() {
		// The slot agent then takes no more, and sends what it kept.
		_ = stream.CloseWrite()
		wait := drainWait
		if !c.Attached() {
			wait = 0
		}
		select {
		case <-done:
		case <-time.After(wait):
		}
		_ = stream.Close()
		<-done
	}, nil
}
