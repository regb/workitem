package daemonapi

import (
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/model"
)

func itemUpstream(u *model.ItemUpstream) *v1.ItemUpstream {
	if u.Empty() {
		return nil
	}
	if u.ItemID != "" {
		return &v1.ItemUpstream{Target: &v1.ItemUpstream_ItemId{ItemId: u.ItemID}}
	}
	return &v1.ItemUpstream{Target: &v1.ItemUpstream_Branch{Branch: u.Branch}}
}
func upstreamModel(u *v1.ItemUpstream) (*model.ItemUpstream, error) {
	if u == nil {
		return nil, nil
	}
	value := &model.ItemUpstream{}
	switch target := u.Target.(type) {
	case *v1.ItemUpstream_ItemId:
		if !model.ValidID(target.ItemId) {
			return nil, invalid("upstream requires a valid item ID")
		}
		value.ItemID = target.ItemId
	case *v1.ItemUpstream_Branch:
		if target.Branch == "" {
			return nil, invalid("upstream branch cannot be empty")
		}
		value.Branch = target.Branch
	}
	return value, nil
}
