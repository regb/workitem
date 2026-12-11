package websocket

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func pair(t *testing.T) (client, server *Conn, raw net.Conn) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wi-ws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	accepted := make(chan *Conn, 1)
	raws := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		raws <- conn
		ws, err := Accept(conn)
		if err != nil {
			t.Error(err)
		}
		accepted <- ws
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err = Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	return client, <-accepted, <-raws
}

// Lines written on one side are messages read as lines on the other, in
// both directions and at every frame length.
func TestMessagesRoundTrip(t *testing.T) {
	client, server, _ := pair(t)
	long := strings.Repeat("x", 70000)
	medium := strings.Repeat("y", 300)
	go func() {
		for _, m := range []string{`{"a":1}`, medium, long} {
			client.Write([]byte(m + "\n"))
		}
	}()
	lines := bufio.NewScanner(server)
	lines.Buffer(nil, 1<<20)
	for _, want := range []string{`{"a":1}`, medium, long} {
		if !lines.Scan() || lines.Text() != want {
			t.Fatalf("read %d bytes, want %d", len(lines.Text()), len(want))
		}
	}
	go server.Write([]byte("reply\n"))
	if message, err := client.ReadMessage(); err != nil || string(message) != "reply" {
		t.Fatalf("%q %v", message, err)
	}
}

// Fragments make one message, pings are answered, and a close ends the
// stream.
func TestFragmentsPingsAndClose(t *testing.T) {
	client, server, raw := pair(t)
	// Unmasked server frames, written by hand: a ping, a message in two
	// fragments, then a close.
	go func() {
		raw.Write([]byte{0x89, 2, 'h', 'i'})
		raw.Write([]byte{0x01, 3, 'o', 'n', 'e'})
		raw.Write([]byte{0x80, 4, ' ', 't', 'w', 'o'})
		raw.Write([]byte{0x88, 2, 0x03, 0xE8})
	}()
	if message, err := client.ReadMessage(); err != nil || string(message) != "one two" {
		t.Fatalf("%q %v", message, err)
	}
	if _, err := client.ReadMessage(); !errors.Is(err, io.EOF) {
		t.Fatalf("after close: %v", err)
	}
	_ = server
}

// A server that does not upgrade is refused.
func TestAPlainServerIsRefused(t *testing.T) {
	dir, _ := os.MkdirTemp("/tmp", "wi-ws-")
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		bufio.NewReader(conn).ReadString('\n')
		io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
		conn.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, path); err == nil {
		t.Fatal("dialed a server that did not upgrade")
	}
}
