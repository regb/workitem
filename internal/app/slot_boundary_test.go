package app_test

import (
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
	"CommitAll": 3, "CommitAllExcept": 4, "ReadTreeMergeUpdate": 4,
	"RebaseOnto": 3, "ValidateReviewCheckout": 3,
	"CaptureReviewSnapshot": 4, "CaptureReviewSnapshotExcluding": 5,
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
