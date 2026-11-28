package app_test

import (
	"go/types"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// These callers are migrated in milestone 2. Files routed in milestone 1
// must not return here. Tests are not loaded: fixture paths are not adapters.
var claimPathExceptions = map[string]bool{
	"internal/app/adapter/tmux/terminal/service.go":    true,
	"internal/app/agent_conversation.go":               true,
	"internal/app/agent_environment.go":                true,
	"internal/app/agent_project_trust.go":              true,
	"internal/app/agent_runtime.go":                    true,
	"internal/app/attached_copies.go":                  true,
	"internal/app/core/primaryagent/conversation.go":   true,
	"internal/app/core/primaryagent/execution_path.go": true,
	"internal/app/core/primaryagent/observation.go":    true,
	"internal/app/integration_merge.go":                true,
	"internal/app/repository_files.go":                 true,
	"internal/app/review.go":                           true,
	"internal/app/review_records.go":                   true,
	"internal/app/usecase_shelve_archive.go":           true,
	"internal/app/workspace_setup.go":                  true,
	"internal/coordinator/external_observer.go":        true,
	"internal/coordinator/notes.go":                    true,
	"internal/daemonapi/server.go":                     true,
	"internal/model/manifest.go":                       true,
	"internal/store/store.go":                          true,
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
