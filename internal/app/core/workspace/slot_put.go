package workspace

import (
	"context"
	"io/fs"

	"github.com/regb/workitem/internal/workspacefiles"
)

// MaxUploadBytes allows repository configuration and certificates, not data.
const MaxUploadBytes = workspacefiles.MaxUploadBytes

// Put uploads a bounded regular file relative to the current checkout. Pinned
// directory descriptors reject symlinks, including a concurrent substitution.
// Atomic replacement also avoids writing through hard links to host files.
func (s *hostSlot) Put(ctx context.Context, path string, content []byte, mode fs.FileMode) error {
	if _, err := s.current(ctx); err != nil {
		return err
	}
	return workspacefiles.Put(ctx, s.Path(), path, content, mode)
}
