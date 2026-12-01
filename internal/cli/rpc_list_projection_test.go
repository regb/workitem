package cli

import (
	"bytes"
	"context"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitransport"
	"github.com/regb/workitem/internal/config"
)

func TestListInspectsOnlyWhenExplicit(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		inspect bool
	}{{nil, false}, {[]string{"--inspect"}, true}, {[]string{"--inspect", "--no-agent"}, false}, {[]string{"--state", "closed", "--inspect"}, true}} {
		t.Run(stringArgs(tc.args), func(t *testing.T) {
			var request *v1.ListItemsRequest
			output := new(bytes.Buffer)
			cfg := Config{API: &apitransport.Clients{Items: captureItems{list: func(_ context.Context, r *connect.Request[v1.ListItemsRequest]) (*connect.Response[v1.ListItemsResponse], error) {
				request = r.Msg
				return connect.NewResponse(&v1.ListItemsResponse{}), nil
			}}}, Stdout: output, Stderr: output, Env: map[string]string{}}
			if err := rpcList(t.Context(), tc.args, cfg, true); err != nil {
				t.Fatal(err)
			}
			if request == nil || request.Inspect != tc.inspect {
				t.Fatal(request)
			}
		})
	}
}

func TestWorkListUsesResponseWithoutRPCs(t *testing.T) {
	cfg := config.Default()
	result, _, err := rpcWorkList(t.Context(), Config{GlobalConfig: &cfg}, &v1.ListItemsResponse{DeepWorkActive: 3, Items: []*v1.ItemSummary{{Id: "one", RepositoryId: "repo", RepositoryName: "registry name", State: v1.ItemState_ITEM_STATE_BACKLOG}}}, "active", false)
	if err != nil {
		t.Fatal(err)
	}
	if result.DeepWork.Active != 3 || len(result.Sections.Backlog) != 1 || result.Sections.Backlog[0].Repository != "registry name" {
		t.Fatal(result)
	}
}

func stringArgs(args []string) string {
	if len(args) == 0 {
		return "default"
	}
	return args[0]
}
