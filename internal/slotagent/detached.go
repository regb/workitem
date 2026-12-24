package slotagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/slotchannel"
	"github.com/regb/workitem/internal/slotlink"
)

// The slot agent is a process of its own session in the slot: it outlives
// the exec that started it, and with it the connection to the host. The host
// reaches it through a relay, `attach`, which an exec of the slot's driver
// runs and which only carries bytes between its stdio and the slot agent's
// socket. When that exec dies, the host runs another; meanwhile the agent
// works on, and what it has for the host waits.
//
// A slot agent owns one directory, holding its socket, its lock and what
// the host puts there (a credential, the agent's sockets). It removes the
// directory when it ends, and ends when the directory is taken from it: a
// slot claimed again removes what the claim before left.

const (
	agentSocket = "agent.sock"
	agentLock   = "agent.lock"
	agentLog    = "agent.log"
	// CredentialName is the file of a slot agent's directory holding the
	// credential the host gave it, which goes once nobody came back.
	CredentialName = "credential"
	// orphanLinger is how long a slot agent that stopped its processes
	// waits to tell the host.
	orphanLinger = 7 * 24 * time.Hour
	// startWait bounds a slot agent's start.
	startWait = driverprotocol.StartTimeout
	// replaceWait is how long a slot agent told to end has.
	replaceWait = 10 * time.Second
)

// serveDetached runs the slot agent of dir until the host ends the session,
// or something in the slot ends it.
func serveDetached(ctx context.Context, dir, session string, orphanTimeout time.Duration, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
	defer stop()
	signal.Ignore(syscall.SIGHUP)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := lockAgent(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, agentSocket)
	listener, err := listenSocket(socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	created, err := os.Stat(socket)
	if err != nil {
		return err
	}

	orphaned := make(chan struct{})
	host := &presence{orphaned: orphaned, reason: fmt.Sprintf("the slot stopped the agent: the host was out of reach for %s", orphanTimeout)}
	// The host has the same time to come the first time as to come back.
	var mu sync.Mutex
	since := time.Now()
	away := true
	link := slotlink.New(slotlink.Options{Session: session, OnState: func(lost error) {
		mu.Lock()
		defer mu.Unlock()
		away, since = lost != nil, time.Now()
		if lost != nil {
			fmt.Fprintf(stderr, "%s the host is out of reach: %v\n", time.Now().UTC().Format(time.RFC3339), lost)
		}
	}})
	host.wait = link.WaitAttached
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = link.Attach(conn) }()
		}
	}()
	go func() {
		ticker := time.NewTicker(min(2*time.Second, max(orphanTimeout/4, 50*time.Millisecond)))
		defer ticker.Stop()
		orphan := false
		for {
			select {
			case <-link.Done():
				return
			case <-ctx.Done():
				_ = link.End("it was stopped")
				return
			case <-ticker.C:
			}
			if info, err := os.Stat(socket); err != nil || !os.SameFile(info, created) {
				_ = link.End("its files were removed from the slot")
				return
			}
			mu.Lock()
			gone := time.Duration(0)
			if away {
				gone = time.Since(since)
			}
			mu.Unlock()
			if gone >= orphanTimeout && !orphan {
				orphan = true
				fmt.Fprintf(stderr, "%s %s\n", time.Now().UTC().Format(time.RFC3339), host.reason)
				_ = os.Remove(filepath.Join(dir, CredentialName))
				close(orphaned)
			}
			if orphan && gone >= orphanTimeout+orphanLinger {
				_ = link.Close()
				return
			}
		}
	}()
	// Not ctx: a slot agent told to end first ends its link, which ends the
	// session and stops the processes.
	return serve(context.WithoutCancel(ctx), slotchannel.New(link, link, link, false), host)
}

// lockAgent takes the directory's lock, held while its slot agent lives,
// and records its process.
func lockAgent(dir string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(dir, agentLock), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("a slot agent already serves %s: %w", dir, err)
	}
	if err := file.Truncate(0); err != nil {
		_ = file.Close()
		return nil, err
	}
	if _, err := file.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// running returns the process of the slot agent serving dir, or 0.
func running(dir string) int {
	file, err := os.OpenFile(filepath.Join(dir, agentLock), os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return 0
	}
	defer file.Close()
	if unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil {
		return 0
	}
	data, _ := io.ReadAll(io.LimitReader(file, 32))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return max(pid, 0)
}

// replaceOthers ends the slot agents of dir's siblings, whose host died
// without ending them, and removes what they left.
func replaceOthers(dir string) {
	siblings, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "*"))
	for _, sibling := range siblings {
		if sibling == dir {
			continue
		}
		if pid := running(sibling); pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
			for deadline := time.Now().Add(replaceWait); running(sibling) == pid; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					// Its processes are of its session no more than it is of
					// ours: they end with its removal of the directory only if
					// it does; the slot's next stop ends the rest.
					_ = syscall.Kill(pid, syscall.SIGKILL)
					time.Sleep(100 * time.Millisecond)
					break
				}
			}
		}
		_ = os.RemoveAll(sibling)
	}
}

// startDetached starts the slot agent of dir in a session of its own, and
// waits until it answers.
func startDetached(dir, session string, orphanTimeout time.Duration) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, agentLog), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(self, Command, "serve", "--dir", dir, "--orphan-timeout", orphanTimeout.String())
	cmd.Env = append(os.Environ(), SessionVariable+"="+session)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	for deadline := time.Now().Add(startWait); ; time.Sleep(10 * time.Millisecond) {
		if conn, err := net.Dial("unix", filepath.Join(dir, agentSocket)); err == nil {
			_ = conn.Close()
			return nil
		}
		select {
		case err := <-exited:
			said, _ := os.ReadFile(filepath.Join(dir, agentLog))
			return fmt.Errorf("the slot agent did not start: %v: %s", err, strings.TrimSpace(string(said)))
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			return errors.New("the slot agent did not start in time")
		}
	}
}

// relay carries bytes between the host, on stdin and stdout, and the slot
// agent of dir. It answers in the place of one that is gone.
func relay(dir string, stdin io.Reader, stdout io.Writer) error {
	conn, err := net.Dial("unix", filepath.Join(dir, agentSocket))
	if err != nil {
		reason := "it is not running: the slot was restarted, or it was stopped"
		if _, statErr := os.Stat(filepath.Join(dir, agentLock)); statErr == nil {
			reason = "it died, or the slot was restarted"
		}
		return slotlink.Refuse(stdout, reason)
	}
	defer conn.Close()
	ended := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(conn, stdin)
		// The host went. What it said last still arrives, and stdout may
		// never take more: do not wait for it long.
		_ = conn.(*net.UnixConn).CloseWrite()
		time.Sleep(time.Second)
		ended <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(stdout, conn)
		// The slot agent ended. Its files, a credential among them, are gone
		// once this exec is over.
		for deadline := time.Now().Add(3 * time.Second); running(dir) != 0 && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		ended <- struct{}{}
	}()
	<-ended
	return nil
}
