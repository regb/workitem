package ssh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Claiming a slot and reading its checkout run many short commands. They
// share connections to the machine: OpenSSH masters, each of its own
// session, which leave once unused for sharedPersist. Any wi process may
// start one, and none owns it: when it dies, the next command starts
// another. A server takes few sessions on one connection (10 by default),
// so each has sharedSessions places, held as file locks by the commands
// using it: a process that dies frees its own.

const (
	sharedSessions    = 8
	sharedConnections = 16
)

// sharedPersist is how long, in seconds, an unused shared connection stays.
const sharedPersist = "60"

// connect takes a place on a shared connection to the machine, starting one
// if needed, and returns its control socket. It returns "" where this host
// cannot hold one, or all are taken.
func (d Driver) connect(ctx context.Context, client string, config Config) (string, func(), error) {
	nothing := func() {}
	dir, ok := sharedDirectory()
	if !ok {
		return "", nothing, nil
	}
	args := config.arguments()
	hash := sha256.Sum256([]byte(strings.Join(append(append([]string{client, os.Getenv("HOME"), os.Getenv("SSH_AUTH_SOCK")}, args...), config.Host), "\x00")))
	name := filepath.Join(dir, hex.EncodeToString(hash[:8]))
	for i := range sharedConnections {
		socket := fmt.Sprintf("%s-%d", name, i)
		for place := range sharedSessions {
			held, err := tryLock(fmt.Sprintf("%s.%d", socket, place))
			if err != nil {
				return "", nothing, err
			}
			if held == nil {
				continue
			}
			if err := d.ensure(ctx, client, config, socket); err != nil {
				_ = held.Close()
				return "", nothing, err
			}
			return socket, func() { _ = held.Close() }, nil
		}
	}
	return "", nothing, nil
}

// ensure starts the shared connection of a control socket unless it is live.
func (d Driver) ensure(ctx context.Context, client string, config Config, socket string) error {
	if alive(socket) {
		return nil
	}
	asked := time.Now()
	lock, err := lockFile(ctx, socket+".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if alive(socket) {
		return nil
	}
	// Those waiting for the same machine share its failure, rather than
	// each waiting for its own.
	failure := socket + ".failed"
	if info, err := os.Stat(failure); err == nil && info.ModTime().After(asked) {
		if data, err := os.ReadFile(failure); err == nil {
			return &connectionError{config.Host, string(data)}
		}
	}
	_ = os.Remove(failure)
	_ = os.Remove(socket)
	// Its diagnostics are read only when it fails: have them all.
	args := append([]string{"-o", "LogLevel=INFO"}, config.arguments()...)
	args = append(args, "-M", "-N", "-f", "-o", "ControlPersist="+sharedPersist, "-o", "ControlPath="+socket, "--", config.Host)
	cmd := exec.CommandContext(ctx, client, args...)
	cmd.Env = d.environment()
	// Not of the caller's session or group: what ends the caller leaves the
	// connection to the others using it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// The master may keep stderr open once in the background.
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		_ = os.WriteFile(failure, []byte(detail), 0o600)
		return &connectionError{config.Host, detail}
	}
	return nil
}

// alive reports a shared connection whose master answers on its socket.
func alive(socket string) bool {
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// sharedDirectory is where this user's shared connections have their
// sockets: under /tmp, since their addresses are limited to about 100 bytes
// and a home directory may be long. It must be this user's alone.
func sharedDirectory() (string, bool) {
	dir := fmt.Sprintf("/tmp/wi-ssh-%d", os.Getuid())
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return "", false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return dir, ok && int(stat.Uid) == os.Getuid()
}

// tryLock locks a file, or returns nil when another holds it. Closing the
// file releases it.
func tryLock(name string) (*os.File, error) {
	file, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err == nil {
		return file, nil
	}
	_ = file.Close()
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil, nil
	}
	return nil, err
}

func lockFile(ctx context.Context, name string) (*os.File, error) {
	for {
		file, err := tryLock(name)
		if file != nil || err != nil {
			return file, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
