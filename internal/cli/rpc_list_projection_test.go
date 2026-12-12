package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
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

// wi next ranks the daemon's observations unless asked to inspect first: a
// live inspection of every active item is too slow for navigation.
func TestNextInspectsOnlyWhenExplicit(t *testing.T) {
	for _, inspect := range []bool{false, true} {
		var request *v1.ListItemsRequest
		stop := errors.New("listed")
		cfg := Config{API: &apitransport.Clients{Items: captureItems{list: func(_ context.Context, r *connect.Request[v1.ListItemsRequest]) (*connect.Response[v1.ListItemsResponse], error) {
			request = r.Msg
			return nil, stop
		}}}, Stdout: new(bytes.Buffer), Stderr: new(bytes.Buffer), Env: map[string]string{}}
		if err := rpcNext(t.Context(), cfg, nextOptions{inspect: inspect}, true); !errors.Is(err, stop) {
			t.Fatal(err)
		}
		if request == nil || request.Inspect != inspect || request.Order != v1.ListOrder_LIST_ORDER_ATTENTION {
			t.Fatalf("inspect %v: %v", inspect, request)
		}
	}
}

func TestListQueryOptions(t *testing.T) {
	for _, tc := range []struct {
		sort string
		want v1.ListOrder
	}{
		{"attention", v1.ListOrder_LIST_ORDER_ATTENTION},
		{"created", v1.ListOrder_LIST_ORDER_CREATED},
		{"created-desc", v1.ListOrder_LIST_ORDER_CREATED_DESC},
		{"updated", v1.ListOrder_LIST_ORDER_UPDATED},
	} {
		t.Run(tc.sort, func(t *testing.T) {
			var request *v1.ListItemsRequest
			out := new(bytes.Buffer)
			defaults := config.Default()
			defaults.List.Labels = []string{"+from-config"}
			cfg := Config{API: &apitransport.Clients{Items: captureItems{list: func(_ context.Context, r *connect.Request[v1.ListItemsRequest]) (*connect.Response[v1.ListItemsResponse], error) {
				request = r.Msg
				return connect.NewResponse(&v1.ListItemsResponse{NextPageToken: "NA"}), nil
			}}}, Stdout: out, Stderr: out, Env: map[string]string{"WI_LIST_LABELS": "-worker,+from-env"}, GlobalConfig: &defaults}
			args := []string{"--sort", tc.sort, "--include-delegations", "--limit", "2", "--page-token", "Mg", "--all", "--label", "!", "--label", "worker"}
			if err := rpcList(t.Context(), args, cfg, true); err != nil {
				t.Fatal(err)
			}
			if request == nil || request.Order != tc.want || !request.IncludeDelegations || request.PageSize != 2 || request.PageToken != "Mg" || request.ClosedLimit != ^uint32(0) {
				t.Fatal(request)
			}
			if len(request.LabelRules) != 1 || request.LabelRules[0].GetRequire() != "worker" {
				t.Fatal(request.LabelRules)
			}
			if !strings.Contains(out.String(), `"next_page_token"`) || strings.Contains(out.String(), "More items") {
				t.Fatalf("JSON output = %s", out)
			}
		})
	}
}

func TestListRejectsInvalidOptions(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--include-delegations", "--delegated-by", "owner"}, "--include-delegations conflicts with --delegated-by"},
		{[]string{"--sort", "bogus"}, "unknown --sort"},
		{[]string{"--limit", "4294967296"}, "--limit must be at most"},
	} {
		t.Run(tc.args[0], func(t *testing.T) {
			err := rpcList(t.Context(), tc.args, Config{Stderr: new(bytes.Buffer)}, true)
			var usage usageErr
			if !errors.As(err, &usage) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want usage error containing %q", err, tc.want)
			}
		})
	}
}

func TestWorkListUsesResponseWithoutRPCs(t *testing.T) {
	cfg := config.Default()
	result, _, _ := rpcWorkList(Config{GlobalConfig: &cfg}, &v1.ListItemsResponse{DeepWorkActive: 3, Items: []*v1.ItemSummary{{Id: "one", RepositoryId: "repo", RepositoryName: "registry name", State: v1.ItemState_ITEM_STATE_BACKLOG}}}, "active", false, true)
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
