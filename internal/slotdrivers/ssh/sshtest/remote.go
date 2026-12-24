package sshtest

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Remote is a machine that outlives the process that started it, to try a
// real agent on: a container, and a bridge in a process of its own that
// takes orders on a socket. Its files, a key among them, are in Dir.
type Remote struct {
	// Dir holds the key, the known hosts, the bridge's socket and its log.
	Dir string
	// Port is the bridge's port on 127.0.0.1.
	Port int
}

const (
	// remoteContainer is its container; there is one on a host.
	remoteContainer = "wi-ssh-remote"
	remoteLabel     = "wi.sshremote=1"
)

func (r Remote) file(name string) string { return filepath.Join(r.Dir, name) }

// Machine describes the remote to the ssh slot driver.
func (r Remote) Machine() map[string]any {
	return map[string]any{"host": "127.0.0.1", "port": r.Port, "user": "box", "identity_file": r.file("id"), "known_hosts": r.file("known_hosts"), "ssh_config": "/dev/null"}
}

// Up starts the remote from image, or completes one that is partly up: a
// stopped container keeps its files, and is started again.
func (r Remote) Up(ctx context.Context, image string) error {
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(r.file("id")); errors.Is(err, os.ErrNotExist) {
		if _, err := output(exec.CommandContext(ctx, "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", remoteContainer, "-f", r.file("id"))); err != nil {
			return err
		}
	}
	key, err := os.ReadFile(r.file("id.pub"))
	if err != nil {
		return err
	}
	exists, err := remoteExists(ctx)
	if err != nil {
		return err
	}
	if exists {
		_, err = output(docker(ctx, "start", remoteContainer))
	} else {
		if _, err := output(docker(ctx, "image", "inspect", "--format", "{{.Id}}", image)); err != nil {
			return fmt.Errorf("no image %s: %w", image, err)
		}
		// This start.sh, not the image's, which may be older.
		var script []byte
		if script, err = files.ReadFile("start.sh"); err != nil {
			return err
		}
		_, err = output(docker(ctx, "run", "--detach", "--name", remoteContainer, "--label", remoteLabel, "--env", "LIFETIME=0", "--env", "AUTHORIZED_KEY="+strings.TrimSpace(string(key)), "--publish", "127.0.0.1::22", "--entrypoint", "/bin/sh", image, "-c", string(script)))
	}
	if err != nil {
		return err
	}
	// Docker chooses a port at each start; the bridge's stays.
	address, err := output(docker(ctx, "port", remoteContainer, "22/tcp"))
	if err != nil {
		return err
	}
	address, _, _ = strings.Cut(address, "\n")
	if err := waitForServer(address, func() []byte {
		out, _ := docker(ctx, "logs", remoteContainer).CombinedOutput()
		return out
	}); err != nil {
		return err
	}
	hostKey, err := output(docker(ctx, "exec", remoteContainer, "cat", "/etc/ssh/ssh_host_ed25519_key.pub"))
	if err != nil {
		return err
	}
	fields := strings.Fields(hostKey)
	if len(fields) < 2 {
		return fmt.Errorf("unexpected host key %q", hostKey)
	}
	if err := os.WriteFile(r.file("known_hosts"), []byte(fmt.Sprintf("[127.0.0.1]:%d %s %s\n", r.Port, fields[0], fields[1])), 0o600); err != nil {
		return err
	}
	return r.startBridge(address)
}

// startBridge replaces the bridge's process.
func (r Remote) startBridge(target string) error {
	if _, err := r.Order("stop"); err == nil {
		time.Sleep(200 * time.Millisecond)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(r.file("bridge.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(self, "--dir", r.Dir, "--port", strconv.Itoa(r.Port), "bridge", target)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := r.Order("status"); err == nil {
			return cmd.Process.Release()
		}
		if time.Now().After(deadline) {
			said, _ := os.ReadFile(r.file("bridge.log"))
			return fmt.Errorf("the bridge did not start: %s", bytes.TrimSpace(said))
		}
	}
}

// ServeBridge is the bridge's process: it relays to target and takes orders
// until told to stop.
func (r Remote) ServeBridge(target string) error {
	bridge, err := ListenBridge(fmt.Sprintf("127.0.0.1:%d", r.Port), target)
	if err != nil {
		return err
	}
	defer bridge.Close()
	socket := r.file("bridge.sock")
	_ = os.Remove(socket)
	orders, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer orders.Close()
	state := "up"
	for {
		conn, err := orders.Accept()
		if err != nil {
			return err
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		order, _ := bufio.NewReader(conn).ReadString('\n')
		order = strings.TrimSpace(order)
		answer := ""
		switch order {
		case "kill":
			bridge.Kill()
			answer = "every connection was reset; new ones are relayed"
		case "outage":
			bridge.Outage()
			state = "outage"
			answer = "nothing crosses until restore"
		case "restore":
			bridge.Restore()
			state = "up"
			answer = "the network is back"
		case "status", "stop":
			answer = state
		default:
			answer = "unknown order " + order
		}
		_, _ = fmt.Fprintln(conn, answer)
		_ = conn.Close()
		if order == "stop" {
			return nil
		}
	}
}

// Order gives the bridge an order: kill, outage, restore, status or stop.
func (r Remote) Order(order string) (string, error) {
	conn, err := net.DialTimeout("unix", r.file("bridge.sock"), time.Second)
	if err != nil {
		return "", fmt.Errorf("the remote's bridge is not running: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintln(conn, order); err != nil {
		return "", err
	}
	answer, err := bufio.NewReader(conn).ReadString('\n')
	return strings.TrimSpace(answer), err
}

// Down removes the remote: its bridge, its container with the slots in it,
// and its files.
func (r Remote) Down(ctx context.Context) error {
	_, _ = r.Order("stop")
	exists, err := remoteExists(ctx)
	if err != nil {
		return err
	}
	if exists {
		if _, err := output(docker(ctx, "rm", "--force", remoteContainer)); err != nil {
			return err
		}
	}
	for _, name := range []string{"id", "id.pub", "known_hosts", "bridge.sock", "bridge.log"} {
		if err := os.Remove(r.file(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_ = os.Remove(r.Dir)
	return nil
}

// remoteExists finds the remote's container, running or not, by its label.
func remoteExists(ctx context.Context) (bool, error) {
	out, err := output(docker(ctx, "ps", "--all", "--quiet", "--filter", "label="+remoteLabel, "--filter", "name=^"+remoteContainer+"$"))
	return out != "", err
}

func output(cmd *exec.Cmd) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s: %w: %s", filepath.Base(cmd.Path), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
