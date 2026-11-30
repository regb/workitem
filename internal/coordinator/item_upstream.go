package coordinator

import (
	"context"

	"github.com/regb/workitem/internal/apperr"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
)

// upstreamManifestLookup resolves against the coordinator's transaction snapshot.
func upstreamManifestLookup(items []model.Manifest) func(string) (model.Manifest, bool) {
	byID := make(map[string]model.Manifest, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	return func(id string) (model.Manifest, bool) { item, ok := byID[id]; return item, ok }
}

func (s *Server) validateUpstreamBranch(ctx context.Context, m model.Manifest) error {
	if m.Upstream.Empty() || m.Upstream.Branch == "" {
		return nil
	}
	source, err := s.database.RepositorySource(ctx, RepositorySourceRequest{Selector: m.Repository.ID, MetadataOnly: true, SkipLabels: true})
	if err != nil {
		return err
	}
	exists, err := gitpkg.New("git").BranchExists(ctx, source.GitDir, m.Upstream.Branch)
	if err != nil {
		return err
	}
	if !exists {
		return apperr.Invalidf("upstream branch %q does not exist in the repository store", m.Upstream.Branch)
	}
	return nil
}
func (s *Server) validateUpstreamEdit(ctx context.Context, c ManifestCommand) error {
	if c.Type != CommandEdit || c.Edit == nil || c.Edit.Upstream == nil {
		return nil
	}
	canonical, err := s.database.CanonicalManifest(c.ItemID)
	if err != nil {
		return err
	}
	canonical.Manifest.Upstream = c.Edit.Upstream
	return s.validateUpstreamBranch(ctx, canonical.Manifest)
}
