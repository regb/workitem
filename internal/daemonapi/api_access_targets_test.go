package daemonapi_test

import v1 "github.com/regb/workitem/gen/wi/core/v1"

func itemAccessTarget(id string) *v1.AccessTarget {
	return &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: id}
}
