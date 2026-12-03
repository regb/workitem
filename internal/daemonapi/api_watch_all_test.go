package daemonapi_test

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
)

// The dashboard watches every item: a watch that names no item is allowed,
// for the operator, the web and an agent, which hears only of items it may
// view.
func TestWatchWithoutAnItem(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	item := newItem(t, f, f.Repository(t, "test"), "an item")
	agent, _ := f.AgentClients(t, item.Id)
	for name, clients := range map[string]interface {
		Watch(context.Context, *connect.Request[v1.WatchRequest]) (*connect.ServerStreamForClient[v1.WatchResponse], error)
	}{"operator": f.Clients.Events, "web": f.WebClients(t).Events, "agent": agent.Events} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		stream, err := clients.Watch(ctx, connect.NewRequest(&v1.WatchRequest{}))
		if err != nil {
			cancel()
			t.Fatalf("%s: %v", name, err)
		}
		if !stream.Receive() {
			t.Errorf("%s: watch without an item ended: %v", name, stream.Err())
		}
		stream.Close()
		cancel()
	}
}
