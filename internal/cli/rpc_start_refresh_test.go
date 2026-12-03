package cli

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

func TestStartRefreshReachesAPI(t *testing.T) {
	for _, refresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "original", true: "refresh"}[refresh], func(t *testing.T) {
			f := newClientFixture(t)
			var created v1.CreateItemResponse
			f.decode(t, f.run(t, "new", "--repo", f.repo, "--title", "refresh", "--json"), &created)
			captured := false
			f.cfg.API.Lifecycle = captureLifecycle{LifecycleServiceClient: f.cfg.API.Lifecycle, start: func(_ context.Context, r *connect.Request[v1.StartItemRequest]) (*connect.Response[v1.StartItemResponse], error) {
				captured = true
				if r.Msg.Start.Refresh != refresh {
					t.Fatalf("start: %v", r.Msg)
				}
				return connect.NewResponse(&v1.StartItemResponse{Item: created.Item}), nil
			}}
			args := []string{"start", created.Item.Id, "--json"}
			if refresh {
				args = append(args, "--refresh")
			}
			f.run(t, args...)
			if !captured {
				t.Fatal("start not called")
			}
		})
	}
}
