package workspace

import (
	"context"
	"github.com/regb/workitem/internal/model"
	"os"
	"strings"
)

func inspectStatus(ctx context.Context, git Git, m model.Manifest) (StatusResult, error) {
	res := StatusResult{WorkItemID: m.ID, State: m.State, Checkout: m.Checkout, Manifest: m, Warnings: []string{}}
	res.Git.ExpectedBranch = ExpectedBranch(m)
	if !m.Checkout.Present() || m.Checkout.Claim == nil || m.Checkout.Claim.Path == "" {
		res.Warnings = append(res.Warnings, "checkout is absent")
		return res, nil
	}
	if _, e := os.Stat(m.Checkout.Claim.Path); e != nil {
		// Mutations previously called Git directly. Preserve that error even
		// when the read-only status view can only report an unavailable path.
		_, res.Git.BranchError = git.CurrentBranch(ctx, m.Checkout.Claim.Path)
		res.Warnings = append(res.Warnings, "checkout path is unavailable: "+e.Error())
		return res, nil
	}
	if b, e := git.CurrentBranch(ctx, m.Checkout.Claim.Path); e == nil {
		res.Git.CurrentBranch = b
		res.Git.BranchMatches = res.Git.ExpectedBranch != "" && b == res.Git.ExpectedBranch
		res.Git.BranchMismatch = res.Git.ExpectedBranch != "" && b != res.Git.ExpectedBranch
	} else {
		res.Git.BranchError = e
		res.Warnings = append(res.Warnings, "could not inspect checkout branch: "+e.Error())
	}
	if h, e := git.Head(ctx, m.Checkout.Claim.Path); e == nil {
		res.Git.CurrentHead = h
	} else {
		res.Warnings = append(res.Warnings, "could not resolve checkout HEAD: "+e.Error())
	}
	if x, e := git.StatusPorcelain(ctx, m.Checkout.Claim.Path); e == nil {
		res.Git.StatusPorcelain = x
		res.Git.Dirty = strings.TrimSpace(x) != ""
	} else {
		res.Git.StatusError = e
		res.Warnings = append(res.Warnings, "could not inspect checkout status: "+e.Error())
	}
	return res, nil
}
