package sshtest

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func echoServer(t *testing.T) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(conn, conn); _ = conn.Close() }()
		}
	}()
	return listener.Addr().String()
}

func TestBridge(t *testing.T) {
	b, err := NewBridge(echoServer(t))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	dial := func() (net.Conn, *bufio.Reader) {
		conn, err := net.Dial("tcp", b.listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn, bufio.NewReader(conn)
	}
	say := func(conn net.Conn, line string) {
		if _, err := io.WriteString(conn, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(conn net.Conn, r *bufio.Reader, line string) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if got, err := r.ReadString('\n'); err != nil || got != line+"\n" {
			t.Fatalf("read %q, %v; want %q", got, err, line)
		}
	}
	silent := func(conn net.Conn, r *bufio.Reader) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		if _, err := r.Peek(1); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("an outage let something through: %v", err)
		}
	}
	first, firstReader := dial()
	say(first, "one")
	expect(first, firstReader, "one")

	b.Outage()
	say(first, "two")
	during, duringReader := dial()
	say(during, "three")
	silent(first, firstReader)
	silent(during, duringReader)
	b.Restore()
	expect(first, firstReader, "two")
	expect(during, duringReader, "three")

	b.Kill()
	_ = first.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := firstReader.ReadByte(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a killed connection read %v", err)
	}
	after, afterReader := dial()
	say(after, "four")
	expect(after, afterReader, "four")
}
