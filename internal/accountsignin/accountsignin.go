// Package accountsignin runs an agent's own sign-in command for a person
// who finishes it in a browser elsewhere: in a pseudo-terminal, since some
// sign-ins (Pi's, Claude's setup-token) need one, reading from its output
// the link to open, the device code to enter there and whether it asks for
// a code back, and from a setup-token's output the token it prints.
//
// The output is the agent's screen and may hold a credential: it is kept
// only in memory, bounded, and never logged or returned whole.
package accountsignin

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// maxOutput bounds the output a session keeps.
const maxOutput = 256 << 10

// Spec is the sign-in command to run.
type Spec struct {
	// Command is the executable and its arguments.
	Command []string
	// Env is the command's whole environment.
	Env []string
	// Dir is its working directory: never a checkout.
	Dir string
}

// Screen is what a sign-in's output asks of the person, and a token it
// printed.
type Screen struct {
	// URL is the sign-in page to open, on a host of the agent's provider.
	URL string
	// UserCode is a device code to enter on that page.
	UserCode string
	// AcceptsCode says the command waits for a code pasted back.
	AcceptsCode bool
	// Token is a Claude setup-token the command printed.
	Token string
}

// signInHosts are the hosts a sign-in link may be on.
var signInHosts = []string{"claude.ai", "claude.com", "platform.claude.com", "console.anthropic.com", "auth.openai.com", "chatgpt.com"}

var (
	osc8      = regexp.MustCompile(`\x1b\]8;[^;\x07\x1b]*;([^\x07\x1b]*)(?:\x07|\x1b\\)`)
	osc       = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	csiMove   = regexp.MustCompile(`\x1b\[[0-9;]*[GC]`)
	csi       = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[ -/]*[@-~]`)
	escape    = regexp.MustCompile(`\x1b[@-_]?`)
	link      = regexp.MustCompile(`https://[^\s"'<>\x00-\x1f]+`)
	deviceRe  = regexp.MustCompile(`\b[A-Z0-9]{4}-[A-Z0-9]{4,5}\b`)
	tokenRe   = regexp.MustCompile(`sk-ant-oat01-[A-Za-z0-9_-]{20,}`)
	pasteCode = regexp.MustCompile(`(?i)paste\s+(?:the\s+)?(?:authentication\s+)?code`)
)

// Text is the output as plain text: escape sequences removed, a cursor
// move forward read as a space, since some screens use one between words.
func Text(output []byte) string {
	s := string(output)
	s = osc.ReplaceAllString(s, "")
	s = csiMove.ReplaceAllString(s, " ")
	s = csi.ReplaceAllString(s, "")
	s = escape.ReplaceAllString(s, "")
	return strings.ReplaceAll(s, "\r", "")
}

// Parse reads what a sign-in's output asks of the person.
func Parse(output []byte) Screen {
	screen := Screen{}
	// A terminal link carries the whole URL, which the screen may wrap.
	links := []string{}
	for _, m := range osc8.FindAllSubmatch(output, -1) {
		links = append(links, string(m[1]))
	}
	text := Text(output)
	links = append(links, link.FindAllString(text, -1)...)
	for _, candidate := range links {
		if signInLink(candidate) {
			screen.URL = candidate
			break
		}
	}
	if screen.URL != "" {
		after := text[max(0, strings.Index(text, "https://")):]
		if code := deviceRe.FindString(after); code != "" {
			screen.UserCode = code
		}
	}
	screen.AcceptsCode = pasteCode.MatchString(text)
	screen.Token = tokenRe.FindString(text)
	return screen
}

// signInLink reports whether a link is an https page of a provider's
// sign-in host, without credentials in it.
func signInLink(raw string) bool {
	if len(raw) > 4096 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return slices.ContainsFunc(signInHosts, func(h string) bool { return host == h || strings.HasSuffix(host, "."+h) })
}

// Session is a running sign-in.
type Session struct {
	cmd *exec.Cmd
	// tty is the terminal's master; tty's slave stays open here too, so
	// that what the command writes as it exits is not lost (macOS drops a
	// terminal's unread output once its last slave closes).
	tty, slave *os.File
	mu         sync.Mutex
	out        []byte
	last       time.Time
	seen       chan struct{}
	done       chan struct{}
	err        error
}

// drained is how long a session waits, after its command exits, for the
// output it wrote last.
const drained = 200 * time.Millisecond

// Start runs a sign-in in a pseudo-terminal wide enough that a link or a
// token is not wrapped, in its own session.
func Start(spec Spec) (*Session, error) {
	if len(spec.Command) == 0 {
		return nil, errors.New("no sign-in command")
	}
	tty, slave, err := pty.Open()
	if err != nil {
		return nil, err
	}
	if err := pty.Setsize(tty, &pty.Winsize{Rows: 60, Cols: 400}); err != nil {
		tty.Close()
		slave.Close()
		return nil, err
	}
	cmd := exec.Command(spec.Command[0], spec.Command[1:]...)
	cmd.Env, cmd.Dir = spec.Env, spec.Dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		tty.Close()
		slave.Close()
		return nil, err
	}
	s := &Session{cmd: cmd, tty: tty, slave: slave, seen: make(chan struct{}, 1), done: make(chan struct{})}
	go s.read()
	go s.wait()
	return s, nil
}

func (s *Session) read() {
	buf := make([]byte, 4096)
	for {
		n, err := s.tty.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.out = append(s.out, buf[:n]...)
			if len(s.out) > maxOutput {
				s.out = s.out[len(s.out)-maxOutput:]
			}
			s.last = time.Now()
			s.mu.Unlock()
			select {
			case s.seen <- struct{}{}:
			default:
			}
		}
		if err != nil {
			return
		}
	}
}

// wait waits for the command, then for its last output to be read.
func (s *Session) wait() {
	err := s.cmd.Wait()
	for {
		s.mu.Lock()
		quiet := time.Since(s.last)
		s.mu.Unlock()
		if quiet >= drained {
			break
		}
		time.Sleep(drained - quiet)
	}
	s.err = err
	close(s.done)
}

// Output is a copy of the output so far.
func (s *Session) Output() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.out)
}

// Seen signals new output.
func (s *Session) Seen() <-chan struct{} { return s.seen }

// Done is closed when the command has exited.
func (s *Session) Done() <-chan struct{} { return s.done }

// Err is the command's exit, once Done.
func (s *Session) Err() error { return s.err }

// Answer types a code and Enter.
func (s *Session) Answer(code string) error {
	_, err := s.tty.Write([]byte(code + "\r"))
	return err
}

// Stop ends the command's process group, gently then for good, and
// waits for it.
func (s *Session) Stop() {
	select {
	case <-s.done:
	default:
		if s.cmd.Process != nil {
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGTERM)
			select {
			case <-s.done:
			case <-time.After(3 * time.Second):
				_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
				<-s.done
			}
		}
	}
	_ = s.slave.Close()
	_ = s.tty.Close()
}

// Run runs a command to its end, for a sign-in's check, with a timeout.
func Run(ctx context.Context, spec Spec, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, spec.Command[0], spec.Command[1:]...)
	cmd.Env, cmd.Dir = spec.Env, spec.Dir
	out, err := cmd.Output()
	if len(out) > maxOutput {
		out = out[:maxOutput]
	}
	return out, err
}
