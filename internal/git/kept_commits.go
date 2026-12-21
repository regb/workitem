package git

import (
	"context"
	"fmt"
	"strings"
)

// KeptRef is the private ref that keeps reachable a commit an item's
// checkout was left on, detached, when no other ref of the store reaches
// it.
func KeptRef(item, commit string) string { return "refs/wi/kept/" + item + "/" + commit }

// StoreReachesCommit reports whether a branch, tag, remote-tracking ref,
// kept ref or pin of the store reaches commit, which the store has. Refs
// that come and go with a claim (a slot's quarantine refs) or a worktree's
// HEAD do not count.
func (c Client) StoreReachesCommit(ctx context.Context, store, commit string) (bool, error) {
	if !ValidCommitSHA(commit) {
		return false, fmt.Errorf("a full commit ID is required, not %q", commit)
	}
	out, err := c.storeOutput(ctx, store, "rev-list", "--max-count=1", commit, "--not", "--branches", "--tags", "--remotes", "--glob=refs/wi/kept/*", "--glob=refs/wi/pins/*")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "", nil
}

// KeepCommit points ref, which must not exist or must already name commit,
// at commit in the store. It never moves a ref.
func (c Client) KeepCommit(ctx context.Context, store, ref, commit string) error {
	if err := c.UpdateStoreRefs(ctx, store, []RefUpdate{{Ref: ref, New: commit, Old: RefAbsent}}); err != nil {
		if current, e := c.StoreRef(ctx, store, ref); e == nil && current == commit {
			return nil
		}
		return err
	}
	return nil
}
