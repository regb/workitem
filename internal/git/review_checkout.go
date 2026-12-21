package git

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// Capture authority comes from the claim's path and registered repository, not
// the immutable item branch specification. Do not follow a replaced .git into
// a different repository or treat a nested directory as the claimed checkout.
func (c Client) ValidateReviewCheckout(ctx context.Context, repository, checkout string) error {
	expected, err := filepath.EvalSymlinks(repository)
	if err != nil {
		return err
	}
	claimed, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return err
	}
	common, top, err := c.reviewCheckoutDirs(ctx, checkout)
	if err != nil {
		return err
	}
	actual, err := filepath.EvalSymlinks(common)
	if err != nil {
		return err
	}
	if top == "" {
		out, err := c.snapshotCommand(ctx, checkout, "", nil, "rev-parse", "--show-toplevel")
		if err != nil {
			return err
		}
		top = strings.TrimSpace(string(out))
	}
	root, err := filepath.EvalSymlinks(top)
	if err != nil {
		return err
	}
	if filepath.Clean(actual) != filepath.Clean(expected) || filepath.Clean(root) != filepath.Clean(claimed) {
		return errors.New("claimed checkout does not belong to the registered review repository")
	}
	return nil
}

// reviewCheckoutDirs asks for the checkout's common Git directory and its top
// level in one process. When that call fails or prints anything unexpected,
// it asks for the common directory alone and returns an empty top level, so
// the caller asks for that next, as two separate calls would, with their
// errors in their order.
func (c Client) reviewCheckoutDirs(ctx context.Context, checkout string) (string, string, error) {
	out, err := c.snapshotCommand(ctx, checkout, "", nil, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel")
	if err == nil {
		lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(lines) == 2 && strings.TrimSpace(lines[0]) != "" && strings.TrimSpace(lines[1]) != "" {
			return strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]), nil
		}
	}
	out, err = c.snapshotCommand(ctx, checkout, "", nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(string(out)), "", nil
}
