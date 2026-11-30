package cli

import (
	"context"
	"strings"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// Item selectors take precedence over branch names. Prefixing with branch:
// disambiguates a branch with the same name as an item.
func rpcUpstream(ctx context.Context, cfg Config, value string) (*v1.ItemUpstream, error) {
	if value == "" {
		return nil, nil
	}
	if strings.HasPrefix(value, "branch:") {
		return &v1.ItemUpstream{Target: &v1.ItemUpstream_Branch{Branch: strings.TrimPrefix(value, "branch:")}}, nil
	}
	selector := strings.TrimPrefix(value, "item:")
	item, err := rpcSelect(ctx, cfg, selector)
	if err == nil {
		return &v1.ItemUpstream{Target: &v1.ItemUpstream_ItemId{ItemId: item}}, nil
	}
	if strings.HasPrefix(value, "item:") || connect.CodeOf(err) != connect.CodeNotFound {
		return nil, err
	}
	return &v1.ItemUpstream{Target: &v1.ItemUpstream_Branch{Branch: value}}, nil
}
