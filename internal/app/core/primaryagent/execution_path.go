package primaryagent

import (
	"path/filepath"
	"strings"

	"github.com/regb/workitem/internal/model"
)

// ExecutionCWD keeps a runtime anchored to the item's current checkout.
func ExecutionCWD(m model.Manifest, checkoutPath string) string {
	if path := strings.TrimSpace(checkoutPath); m.Checkout.Present() && path != "" {
		return path
	}
	return m.Repository.OperationalRoot()
}

func (s *Service) checkoutPath(m model.Manifest) string {
	if s.CheckoutPath == nil {
		return ""
	}
	return s.CheckoutPath(m)
}

// checkoutHostPath falls back to the slot path when composition supplies no
// host path, as in tests of host slots, where the two are equal.
func (s *Service) checkoutHostPath(m model.Manifest) string {
	if s.CheckoutHostPath == nil {
		return s.checkoutPath(m)
	}
	return s.CheckoutHostPath(m)
}

func CheckoutContainsPath(checkoutPath, candidate string) bool {
	checkoutPath = strings.TrimSpace(checkoutPath)
	candidate = strings.TrimSpace(candidate)
	if checkoutPath == "" || candidate == "" {
		return false
	}
	root, err := filepath.Abs(checkoutPath)
	if err != nil {
		return false
	}
	path, err := filepath.Abs(candidate)
	if err != nil {
		return false
	}
	// Native backends may report the physical CWD (e.g. /private/tmp on
	// macOS), while a managed claim retains the operator's logical path.
	// Existing symlinks also must not make an outside path appear contained.
	if physical, err := filepath.EvalSymlinks(root); err == nil {
		root = physical
	}
	if physical, err := filepath.EvalSymlinks(path); err == nil {
		path = physical
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
