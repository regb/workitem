package app_test

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// Only record storage remains exempt. Operational readers must use slots.
// Tests are not loaded: fixture paths are not adapters.
var claimPathExceptions = map[string]bool{
	"internal/model/manifest.go": true, // Record representation and presence.
	"internal/store/store.go":    true, // Persistence validation and path lookup.
}

// Checkout-only adapter methods and their arity, including context and directory.
// Repository operations such as DiffNameOnly and ref publication stay in app.
var checkoutGitMethodParams = map[string]int{
	"ListFiles": 2, "WorktreeSnapshot": 2, "StatusPorcelain": 2,
	"CurrentBranch": 2, "UntrackedFiles": 2, "StatusPaths": 2,
	"EnsureClean": 2, "EnsureNoUnmerged": 2, "IgnoredPaths": 2,
	"UpdateIndexRefresh": 2, "EnsureNoOperationInProgress": 3,
	"CommitAll": 3, "CommitAllExcept": 4, "AmendAllExcept": 4, "ReadTreeMergeUpdate": 4,
	"RebaseOnto": 3, "ValidateReviewCheckout": 3,
	"CaptureReviewSnapshot": 4, "CaptureReviewSnapshotExcluding": 5,
}

// Every use of the in-slot path outside workspace policy has been classified.
// Counts are per function so a new use, even in one of these files, needs review.
// Host consumers must use HostPath without adding an exception here.
var slotPathUses = map[string]int{
	"internal/daemonapi/slots.go:checkoutPath":                  1, // API path is the checkout as the agent sees it; host_path is separate.
	"internal/coordinator/external_observer.go:checkoutKey":     1, // Identity key for matching checkout observations, not host I/O.
	"internal/app/run_command.go:RunCommand":                    1, // WI_WORKTREE in the executed command's environment.
	"internal/app/workspace_setup.go:setupClaim":                1, // Setup log describes the in-slot checkout.
	"internal/app/agent_runtime_relayed.go:rewrite":             1, // A relayed driver's working directory, in its slot.
	"internal/app/agent_runtime_relayed.go:environment":         1, // WI_WORKTREE for a relayed agent, in its slot.
	"internal/app/agent_runtime_relayed.go:execRelayed":         1, // A relayed driver's working directory, in its slot.
	"internal/app/agent_relayed_tui.go:execRelayedTUI":          1, // A relayed TUI driver's working directory, in its slot.
	"internal/app/agent_runtime_relayed.go:runRelayedCommand":   1, // A relayed command's working directory, in its slot.
	"internal/app/agent_environment.go:slotCheckoutEnvironment": 1, // WI_WORKTREE for the .envrc loaded in the slot.
	"internal/app/workspace_setup.go:runSetupHooks":             3, // WI_WORKTREE and its slot-name derivatives.
	"internal/app/agent_checkout.go:checkoutPath":               1, // The agent's working directory and conversation directory.
	"internal/app/agent_checkout.go:checkoutSnapshot":           1, // The checkout the snapshot describes.
	"internal/app/agent_project_trust.go:agentProjectTrusted":   1, // The agent's directory in a host slot, equal to the host path.
	"internal/app/integration_merge.go:MergeWorkItem":           1, // The checkout where the merge's Git checks run.
}

// Every use of the host path outside workspace policy has been classified as
// a host consumer, which must tolerate an empty path: a slot need not have a
// host-visible checkout. A reader meaning the path processes in the slot see
// must use Path instead.
var hostPathUses = map[string]int{
	"internal/daemonapi/slots.go:checkoutHostPath":              1, // API host_path.
	"internal/coordinator/external_observer.go:observeWorktree": 1, // Projected host checkout, matched against host observations.
	"internal/app/agent_checkout.go:checkoutHostPath":           1, // Tmux, agent supervisors and direnv, by their callers.
	"internal/app/terminal_shell.go:ShellExec":                  1, // A tmux pane's host directory relative to the checkout.
	"internal/app/start_refresh.go:RefreshItemStart":            1, // Host stat against Git's worktree list.
	"internal/app/repository_files.go:SyncRepositoryFiles":      1, // Host worktrees holding repository files.
	"internal/app/workspace_setup.go:runSetupHooks":             2, // Direnv's checkout and boundary, read on the host.
}

func TestWorkspaceClaimPathBoundary(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := packages.Load(&packages.Config{Dir: root, Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo}, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("load packages for claim path boundary")
	}
	found := map[string]bool{}
	pathUses, hostUses := map[string]int{}, map[string]int{}
	for _, pkg := range pkgs {
		if pkg.TypesInfo == nil {
			continue
		}
		for expr, selection := range pkg.TypesInfo.Selections {
			obj := selection.Obj()
			file, err := filepath.Rel(root, pkg.Fset.Position(expr.Pos()).Filename)
			if err != nil {
				t.Fatal(err)
			}
			file = filepath.ToSlash(file)
			if _, method := obj.(*types.Func); method && obj.Name() == "HostPath" && obj.Pkg() != nil && (obj.Pkg().Path() == "github.com/regb/workitem/internal/app/core/workspace" || obj.Pkg().Path() == "github.com/regb/workitem/internal/coordinator") && !strings.HasPrefix(file, "internal/app/core/workspace/") {
				key := file + ":" + enclosingFunction(pkg, expr.Pos(), expr.End())
				hostUses[key]++
				if hostPathUses[key] == 0 {
					t.Errorf("%s: classify slot.HostPath as a host consumer, or use Path for the path in the slot", pkg.Fset.Position(expr.Pos()))
				}
			}
			if _, method := obj.(*types.Func); method && obj.Name() == "Path" && obj.Pkg() != nil && (obj.Pkg().Path() == "github.com/regb/workitem/internal/app/core/workspace" || obj.Pkg().Path() == "github.com/regb/workitem/internal/coordinator") && !strings.HasPrefix(file, "internal/app/core/workspace/") {
				key := file + ":" + enclosingFunction(pkg, expr.Pos(), expr.End())
				pathUses[key]++
				if slotPathUses[key] == 0 {
					t.Errorf("%s: classify slot.Path as an in-slot path or use HostPath for a host consumer", pkg.Fset.Position(expr.Pos()))
				}
			}
			if strings.HasPrefix(file, "internal/app/") && !strings.HasPrefix(file, "internal/app/core/workspace/") && checkoutGitMethodParams[obj.Name()] != 0 {
				// Slot operations omit the checkout directory argument. Git
				// ports, including local interfaces, retain that argument.
				sig, ok := obj.Type().(*types.Signature)
				if ok && !sig.Variadic() && sig.Params().Len() == checkoutGitMethodParams[obj.Name()] {
					t.Errorf("%s: checkout Git operation %s must go through workspace.Slot", pkg.Fset.Position(expr.Pos()), obj.Name())
				}
			}
			if obj.Name() != "Path" || obj.Pkg() == nil || obj.Pkg().Path() != "github.com/regb/workitem/internal/model" {
				continue
			}
			claim := obj.Pkg().Scope().Lookup("WorkspaceClaim").Type().Underlying().(*types.Struct)
			isClaimPath := false
			for i := 0; i < claim.NumFields(); i++ {
				if claim.Field(i) == obj {
					isClaimPath = true
					break
				}
			}
			if !isClaimPath {
				continue
			}
			if strings.HasPrefix(file, "internal/app/core/workspace/") {
				continue
			}
			found[file] = true
			if !claimPathExceptions[file] {
				t.Errorf("%s: claim.Path must go through workspace.Slot", pkg.Fset.Position(expr.Pos()))
			}
		}
	}
	for key, count := range hostPathUses {
		if hostUses[key] != count {
			t.Errorf("%s: got %d slot.HostPath reads, want %d classified uses; review new uses or remove stale exceptions", key, hostUses[key], count)
		}
	}
	for key, count := range slotPathUses {
		if pathUses[key] != count {
			t.Errorf("%s: got %d slot.Path reads, want %d classified uses; review new uses or remove stale exceptions", key, pathUses[key], count)
		}
	}
	var stale []string
	for file := range claimPathExceptions {
		if !found[file] {
			stale = append(stale, file)
		}
	}
	sort.Strings(stale)
	for _, file := range stale {
		t.Errorf("remove unused claim.Path exception %s", file)
	}
}

func enclosingFunction(pkg *packages.Package, pos, end token.Pos) string {
	for _, syntax := range pkg.Syntax {
		for _, decl := range syntax.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Pos() <= pos && end <= fn.End() {
				return fn.Name.Name
			}
		}
	}
	return ""
}
