package driverprotocol

import (
	"context"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/regb/workitem/internal/testutil"
)

type bootstrapReadObserver struct {
	net.Conn
	once    sync.Once
	reading chan struct{}
}

func (c *bootstrapReadObserver) Read(p []byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	return c.Conn.Read(p)
}

type bootstrapAcceptObserver struct {
	net.Listener
	reading chan struct{}
}

func (l bootstrapAcceptObserver) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &bootstrapReadObserver{Conn: conn, reading: l.reading}, nil
}

func TestBootstrapCancellationInterruptsAcceptAndPartialHello(t *testing.T) {
	for _, partial := range []bool{false, true} {
		name := "accept"
		if partial {
			name = "partial hello"
		}
		t.Run(name, func(t *testing.T) {
			server, err := Listen(filepath.Join(testutil.ShortTempDir(t), "bootstrap.sock"))
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			reading := make(chan struct{})
			if partial {
				server.listener = bootstrapAcceptObserver{Listener: server.listener, reading: reading}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := server.ServeRequestOnce(ctx, Request{}); done <- err }()
			if partial {
				conn, err := net.Dial("unix", server.path)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if _, err := conn.Write([]byte(`{"protocol_version":`)); err != nil {
					t.Fatal(err)
				}
				select {
				case <-reading:
				case <-time.After(time.Second):
					t.Fatal("bootstrap did not read hello")
				}
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("canceled bootstrap succeeded")
				}
			case <-time.After(time.Second):
				t.Fatal("canceled bootstrap did not stop")
			}
		})
	}
}
