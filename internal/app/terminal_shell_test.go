package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
)

func TestSlotShellFencesClaimBeforeStartingAndUsesCheckout(t *testing.T) {
	a, store, m := newCoreTestApp(t, time.Now(), model.StateActive, false)
	m.Checkout.Claim.Path = t.TempDir()
	if err := store.SaveManifest(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	claim := m.Checkout.Claim
	for _, stale := range []struct {
		id         string
		generation uint64
	}{{"another-claim", claim.Generation}, {claim.ID, claim.Generation + 1}} {
		err := a.ShellExec(t.Context(), m.ID, stale.id, stale.generation, "/bin/sh", "touch should-not-run")
		if !errors.Is(err, apperr.Stale) {
			t.Fatalf("stale shell claim: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(claim.Path, "should-not-run")); !os.IsNotExist(err) {
		t.Fatalf("stale shell executed: %v", err)
	}
	if err := a.ShellExec(t.Context(), m.ID, claim.ID, claim.Generation, "/bin/sh", "printf slot > shell-cwd.txt"); err != nil {
		t.Fatal(err)
	}
	var exited interface{ ExitCode() int }
	if err := a.ShellExec(t.Context(), m.ID, claim.ID, claim.Generation, "/bin/sh", "exit 7"); !errors.As(err, &exited) || exited.ExitCode() != 7 {
		t.Fatalf("shell exit status changed: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(claim.Path, "shell-cwd.txt"))
	if err != nil || string(content) != "slot" {
		t.Fatalf("shell did not use slot: %q %v", content, err)
	}
}
