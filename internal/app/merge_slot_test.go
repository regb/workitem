package app_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/app"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/lock"
)

type mergeSlotProbe struct {
	gitpkg.Client
	updates      []string
	refreshes    []string
	afterPublish func()
}

func (g *mergeSlotProbe) ReadTreeMergeUpdate(ctx context.Context, dir, old, next string) error {
	g.updates = append(g.updates, dir)
	return g.Client.ReadTreeMergeUpdate(ctx, dir, old, next)
}
func (g *mergeSlotProbe) UpdateIndexRefresh(ctx context.Context, dir string) error {
	g.refreshes = append(g.refreshes, dir)
	return g.Client.UpdateIndexRefresh(ctx, dir)
}
func (g *mergeSlotProbe) PublishMergeRefs(ctx context.Context, root, source, sourceOld, target, targetOld, next string) error {
	if err := g.Client.PublishMergeRefs(ctx, root, source, sourceOld, target, targetOld, next); err != nil {
		return err
	}
	if g.afterPublish != nil {
		g.afterPublish()
	}
	return nil
}

func TestMergeSlotUpdatesAndClaimFences(t *testing.T) {
	for _, changed := range []string{"none", "source", "target"} {
		t.Run(changed, func(t *testing.T) {
			a, targetPath, sourcePath, sourceID := setupMergeWorkItem(t)
			target, err := a.Store.FindByWorktree(targetPath)
			if err != nil {
				t.Fatal(err)
			}
			writeMergeFile(t, sourcePath, "feature.txt", "feature\n")
			writeMergeFile(t, targetPath, "target.txt", "target\n")
			runMergeGit(t, targetPath, "add", ".")
			runMergeGit(t, targetPath, "commit", "-m", "target advance")
			probe := &mergeSlotProbe{Client: gitpkg.New("git")}
			if changed != "none" {
				probe.afterPublish = func() {
					id := sourceID
					if changed == "target" {
						id = target.ID
					}
					m, err := a.Store.LoadManifest(id)
					if err != nil {
						t.Fatal(err)
					}
					m.Checkout.Claim.Generation++
					m.Checkout.ClaimGeneration = m.Checkout.Claim.Generation
					if err := a.Store.SaveManifest(t.Context(), m); err != nil {
						t.Fatal(err)
					}
				}
			}
			a.Git = probe
			result, err := a.MergeWorkItem(t.Context(), app.MergeOptions{Selector: sourceID})
			if changed == "none" {
				if err != nil || !result.TargetSynced {
					t.Fatal(result, err)
				}
				if len(probe.updates) != 2 || probe.updates[0] != sourcePath || probe.updates[1] != target.Checkout.Claim.Path || len(probe.refreshes) != 1 || probe.refreshes[0] != target.Checkout.Claim.Path {
					t.Fatal(probe)
				}
				if readMergeFile(t, sourcePath, "target.txt") != "target\n" || readMergeFile(t, targetPath, "feature.txt") != "feature\n" {
					t.Fatal("checkout updates missing")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "target published") || !result.TargetAdvanced || !result.Recorded || result.TargetSynced {
				t.Fatal(result, err)
			}
			if changed == "source" && len(probe.updates) != 0 {
				t.Fatal("stale source reached adapter", probe.updates)
			}
			if changed == "target" {
				if len(probe.updates) != 1 || len(probe.refreshes) != 0 {
					t.Fatal("stale target reached adapter", probe)
				}
				if _, err := os.Stat(filepath.Join(targetPath, "feature.txt")); !os.IsNotExist(err) {
					t.Fatal("stale target checkout was touched", err)
				}
			}
			if mergeGitOutput(t, targetPath, "rev-parse", "HEAD") != result.Commit {
				t.Fatal("publication rolled back")
			}
		})
	}
}

func TestMergeRefusesLockedTargetWithoutWaiting(t *testing.T) {
	a, targetPath, source, item := setupMergeWorkItem(t)
	target, err := a.Store.FindByWorktree(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := lock.AcquireOperation(t.Context(), a.Store.LockPath(target.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	before := mergeGitOutput(t, targetPath, "rev-parse", "HEAD")
	writeMergeFile(t, source, "feature.txt", "feature")
	result, err := a.MergeWorkItem(t.Context(), app.MergeOptions{Selector: item})
	if err == nil || !strings.Contains(err.Error(), "target item is busy") || result.TargetAdvanced {
		t.Fatal(result, err)
	}
	if mergeGitOutput(t, targetPath, "rev-parse", "HEAD") != before {
		t.Fatal("locked target moved")
	}
}

func TestMergeRefusesUnregisteredRepository(t *testing.T) {
	a, _, _, item := setupMergeWorkItem(t)
	m, err := a.Store.LoadManifest(item)
	if err != nil {
		t.Fatal(err)
	}
	m.Repository.ID = ""
	// Legacy references do not bind the claim to a registered repository.
	m.Checkout.Claim.RepositoryKey = "legacy"
	if err := a.Store.SaveManifest(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"", "main"} {
		_, err = a.MergeWorkItem(t.Context(), app.MergeOptions{Selector: item, Target: target})
		if err == nil || !strings.Contains(err.Error(), "registered repository") {
			t.Fatal(target, err)
		}
	}
}
