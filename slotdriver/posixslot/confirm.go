package posixslot

import (
	"bytes"
	"io"
	"strconv"
	"sync"
)

// Confirmation reads a process's exit status from the slot itself, for a
// client whose own exit status does not tell it: kubectl exec exits 1 when
// it fails, as a process may, and says nothing sure of a connection that
// ended early. The script running the process ends with Report, which writes
// a mark and the status to stderr. Confirmation is the client's stderr: it
// passes on what the process wrote, takes the mark out with what the client
// adds after it, and has the status. A client that exits without the mark
// failed, or lost the process.
type Confirmation struct {
	mark []byte
	out  io.Writer
	said tail

	mu sync.Mutex
	// held may be the beginning of the mark.
	held   []byte
	marked bool
	digits []byte
	status int
	done   bool
	seen   chan struct{}
}

// NewConfirmation confirms by a mark made of nonce, which the process does
// not know, and passes the rest of stderr to out, if any.
func NewConfirmation(nonce string, out io.Writer) *Confirmation {
	return &Confirmation{mark: []byte("wi-exit-" + nonce + ":"), out: out, said: tail{limit: 4 << 10}, seen: make(chan struct{})}
}

// Report is shell code that ends a script with the status in wi_s, and
// reports it.
func (c *Confirmation) Report() string {
	return `printf '%s%d\n' ` + Quote(string(c.mark)) + ` "$wi_s" >&2; exit "$wi_s"`
}

func (c *Confirmation) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.marked {
		c.read(p)
		return len(p), nil
	}
	data := append(c.held, p...)
	c.held = nil
	if i := bytes.Index(data, c.mark); i >= 0 {
		c.pass(data[:i])
		c.marked = true
		c.read(data[i+len(c.mark):])
		return len(p), nil
	}
	keep := min(len(data), len(c.mark)-1)
	for ; keep > 0 && !bytes.HasSuffix(data, c.mark[:keep]); keep-- {
	}
	c.pass(data[:len(data)-keep])
	c.held = append([]byte(nil), data[len(data)-keep:]...)
	return len(p), nil
}

// pass gives the caller what the process wrote. A caller that takes no more
// does not keep the status from being read.
func (c *Confirmation) pass(p []byte) {
	if len(p) == 0 {
		return
	}
	_, _ = c.said.Write(p)
	if c.out != nil {
		_, _ = c.out.Write(p)
	}
}

func (c *Confirmation) read(p []byte) {
	if c.done {
		return
	}
	line, _, whole := bytes.Cut(p, []byte("\n"))
	if c.digits = append(c.digits, line...); !whole {
		return
	}
	status, err := strconv.Atoi(string(c.digits))
	c.done, c.status = true, status
	if err != nil || status < 0 {
		c.status = -1
	}
	close(c.seen)
}

// Seen is closed once the process has ended and its status is known.
func (c *Confirmation) Seen() <-chan struct{} { return c.seen }

// Status is the process's exit status, if it arrived. Call it, and Said,
// once the client exited.
func (c *Confirmation) Status() (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.marked {
		c.pass(c.held)
		c.held = nil
	}
	return c.status, c.done && c.status >= 0
}

// Said is the end of stderr but the mark: when there is no status, why.
func (c *Confirmation) Said() string { return c.said.String() }
