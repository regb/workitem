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
			file, err := filepath.Rel(root, pkg.Fset.Position(expr.Pos()).Filename)
			if err != nil {
				t.Fatal(err)
			}
			file = filepath.ToSlash(file)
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
