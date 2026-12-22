// Package slotagent is wi's presence in a slot that the host cannot reach
// directly: a container, a VM, a remote machine. `wi internal-slot-agent`
// runs in the slot over one long-lived exec of the slot's driver, and its
// stdio carries a slotchannel session with the runtime host on the daemon's
// machine. Through it the host runs processes in the slot, reaches Unix
// sockets in the slot, lets processes in the slot reach chosen sockets on
// the host, writes files, and mirrors a directory of the slot back to the
// host as it grows.
//
// Everything that comes out of a slot is untrusted. The host side bounds and
// checks every record it reads, accepts only the forwards it asked for, and
// writes mirrored files only under the directory it named.
package slotagent

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Stream kinds. The host opens exec, dial, listen, write and mirror; the
// slot agent opens forward, one per connection accepted by a listen.
const (
	// KindExec runs a process in the slot. The host writes an ExecRequest
	// line, then the process's stdin; closing its write side closes stdin,
	// and resetting the stream stops the process. The slot agent writes the
	// process's output and exit status as records.
	KindExec = "exec"
	// KindDial connects to the Unix socket Target in the slot.
	KindDial = "dial"
	// KindListen listens on the Unix socket Target in the slot until the
	// host ends the stream, and answers with one line once listening: "ok",
	// or the error. Each connection becomes a forward stream.
	KindListen = "listen"
	// KindForward carries one connection accepted by a listen; Target is the
	// listened path.
	KindForward = "forward"
	// KindWrite writes the stream's data to the file Target, mode 0600, and
	// answers with one line: "ok", or the error.
	KindWrite = "write"
	// KindMirror sends the files under the directory Target as they grow;
	// see mirror.go.
	KindMirror = "mirror"
	// KindKnown answers one line describing the files under the directory
	// Target, as a mirror's hello does; see copyin.go.
	KindKnown = "known"
	// KindEvents listens on the Unix socket Target in the slot for an agent
	// driver's events, takes each at once, and sends it to the host in
	// order; see events.go.
	KindEvents = "events"
)

// ExecRequest is a process to run in the slot.
type ExecRequest struct {
	Argv []string `json:"argv"`
	// Env is set over the slot agent's own environment, which is the slot's.
	Env map[string]string `json:"env,omitempty"`
	// PathPrepend are directories put first on the resulting PATH.
	PathPrepend []string `json:"path_prepend,omitempty"`
	Dir         string   `json:"dir,omitempty"`
	// DropOutput never makes the process wait for the host to take its
	// output: what does not fit in a buffer is dropped, and said to be. An
	// agent keeps working while the host is away.
	DropOutput bool `json:"drop_output,omitempty"`
	// Finally runs after the process ended, whatever ended it: it stops
	// what the process left outside its group.
	Finally []string `json:"finally,omitempty"`
}

// StoppedError reports a process the slot itself stopped, and why: the host
// did not come back to it.
type StoppedError struct{ Reason string }

func (e *StoppedError) Error() string { return e.Reason }

// AgentStopped tells an agent the slot stopped from one that failed.
func (e *StoppedError) AgentStopped() bool { return true }

// Output records on an exec stream, from the slot: a type byte, a 4-byte
// big-endian length, and the payload.
const (
	recordStdout byte = 1
	recordStderr byte = 2
	// recordExit carries the exit status as a 4-byte big-endian int32; -1
	// when the process ended without one (a signal).
	recordExit byte = 3
	// recordStopped precedes the exit of a process the slot stopped by
	// itself, and carries why.
	recordStopped byte = 4
)

const (
	// maxRequest bounds a request line, an exec request's environment
	// included.
	maxRequest = 4 << 20
	// maxRecord bounds one output record.
	maxRecord = 64 << 10
	// MaxWriteFile bounds a file written through the channel: as large as
	// a mirrored file, so that what came out of a slot can go back in.
	MaxWriteFile = MaxMirrorFile
)

// ErrUnknownForward reports a forward stream the host never asked for.
var ErrUnknownForward = errors.New("slot agent forwarded a socket the host did not listen on")

func writeRecord(w io.Writer, kind byte, payload []byte) error {
	var header [5]byte
	header[0] = kind
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
	if _, err := w.Write(append(header[:], payload...)); err != nil {
		return err
	}
	return nil
}

// readRecord reads one output record, refusing what a well-behaved slot
// agent never sends.
func readRecord(r io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	kind, size := header[0], binary.BigEndian.Uint32(header[1:])
	switch kind {
	case recordStdout, recordStderr, recordStopped:
		if size > maxRecord {
			return 0, nil, fmt.Errorf("slot agent output record of %d bytes is too large", size)
		}
	case recordExit:
		if size != 4 {
			return 0, nil, fmt.Errorf("slot agent exit record of %d bytes", size)
		}
	default:
		return 0, nil, fmt.Errorf("unknown slot agent record type %d", kind)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, fmt.Errorf("read slot agent record: %w", err)
	}
	return kind, payload, nil
}

// readLine reads one JSON line of at most limit bytes into value. It fails
// as soon as the line is too long, rather than waiting for its end.
func readLine(r *bufio.Reader, limit int, value any) error {
	var line []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			return err
		}
		if b == '\n' {
			break
		}
		if len(line) == limit {
			return fmt.Errorf("slot agent line is longer than %d bytes", limit)
		}
		line = append(line, b)
	}
	return json.Unmarshal(line, value)
}

func writeLine(w io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}
