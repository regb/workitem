package workspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunIsolatedTests(m.Run)) }

type slotGit struct {
	fakeGit
	commits int
}

func (g *slotGit) ListFiles(context.Context, string) ([]string, error) {
	return []string{"file.txt", "report.pdf"}, nil
}
func (g *slotGit) CommitAll(context.Context, string, string) (string, error) {
	g.commits++
	return "commit", nil
}

func TestHostSlotOperationsAndFences(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	for name, content := range map[string]string{"file.txt": "old", "report.pdf": "%PDF-1.7\nbody"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	claim := model.WorkspaceClaim{ID: "claim", Generation: 1, Path: dir}
	m := model.Manifest{ID: "item", State: model.StateActive, Checkout: model.Checkout{Specification: model.CheckoutSpecification{Branch: "wi/item-1"}, Claim: &claim}}
	current := m
	git := &slotGit{}
	resolveCalls := 0
	slots := NewSlots(git, func(_ context.Context, opts contract.ResolveOptions) (model.Manifest, error) {
		resolveCalls++
		if opts.Selector != m.ID {
			t.Fatalf("resolved %q instead of item %q", opts.Selector, m.ID)
		}
		return current, nil
	})
	absent := m
	absent.Checkout.Claim = nil
	if _, err := slots.Slot(ctx, absent); err == nil {
		t.Fatal("absent claim accepted")
	}
	slot, err := slots.Slot(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if slot.Path() != dir || slot.HostPath() != dir {
		t.Fatal("slot did not use the resolved manifest path")
	}
	paths, truncated, err := slot.List(ctx)
	if err != nil || truncated || len(paths) != 2 {
		t.Fatalf("list %v %v %v", paths, truncated, err)
	}
	file, err := slot.Read(ctx, "file.txt")
	if err != nil || file.Content != "old" {
		t.Fatalf("read %+v %v", file, err)
	}
	if resolveCalls != 0 {
		t.Fatal("slot acquisition or reads re-resolved an item")
	}
	saved, err := slot.Save(ctx, "file.txt", "new", file.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if data, _, err := slot.ReadDocument(ctx, "report.pdf"); err != nil || !bytes.HasPrefix(data, []byte("%PDF")) {
		t.Fatalf("document %q %v", data, err)
	}
	if paths, err := slot.Search(ctx, ""); err != nil || len(paths) != 2 {
		t.Fatalf("search %v %v", paths, err)
	}
	if status, err := slot.Status(ctx); err != nil || !status.Git.Dirty || !status.Git.BranchMatches {
		t.Fatalf("status %+v %v", status, err)
	}
	if commit, err := slot.CommitAll(ctx, "message"); err != nil || commit != "commit" {
		t.Fatalf("commit %q %v", commit, err)
	}
	var out bytes.Buffer
	code, err := slot.Exec(ctx, ExecRequest{Argv: []string{"/bin/sh", "-c", "printf '%s' \"$VALUE\"; exit 3"}, Environment: []string{"VALUE=slot"}, Stdout: &out})
	if err != nil || code != 3 || out.String() != "slot" {
		t.Fatalf("exec %d %q %v", code, out.String(), err)
	}
	out.Reset()
	code, err = slot.Exec(ctx, ExecRequest{Argv: []string{"/bin/sh", "-c", "test -t 1 && stty size && echo terminal"}, Stdout: &out, Terminal: &TerminalSize{Rows: 24, Columns: 80}})
	if err != nil || code != 0 || (!strings.Contains(out.String(), "terminal") || !strings.Contains(out.String(), "24 80")) {
		t.Fatalf("terminal %d %q %v", code, out.String(), err)
	}
	cancelled, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	probe := filepath.Join(dir, "surviving-child")
	code, err = slot.Exec(cancelled, ExecRequest{Argv: []string{"/bin/sh", "-c", `(sleep 0.4; echo survived > "$PROBE") & wait`}, Environment: append(os.Environ(), "PROBE="+probe), Stdout: &out, Stderr: &out})
	if err != nil || code != -1 || time.Since(start) > 3*time.Second {
		t.Fatalf("cancel %d %v", code, err)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(probe); !os.IsNotExist(err) {
		t.Fatal("cancelled exec left its child running")
	}
	for _, replacement := range []*model.WorkspaceClaim{nil, {ID: "replacement", Generation: 1, Path: dir}, {ID: "claim", Generation: 2, Path: dir}} {
		current.Checkout.Claim = replacement
		// Acquiring from an already-resolved, stale manifest is read-only.
		// The mutation itself must catch release, replacement or regeneration.
		before := resolveCalls
		slot, err := slots.Slot(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := slot.Read(ctx, "file.txt"); err != nil {
			t.Fatal(err)
		}
		if resolveCalls != before {
			t.Fatal("slot acquisition or read consulted current state")
		}
		if _, err := slot.Save(ctx, "file.txt", "bad", saved.SHA256); !errors.Is(err, apperr.Stale) {
			t.Fatalf("stale save: %v", err)
		}
		if _, err := slot.CommitAll(ctx, "bad"); !errors.Is(err, apperr.Stale) {
			t.Fatalf("stale commit: %v", err)
		}
		if _, err := slot.Exec(ctx, ExecRequest{Argv: []string{"/bin/sh", "-c", "touch stale"}}); !errors.Is(err, apperr.Stale) {
			t.Fatalf("stale exec: %v", err)
		}
		if _, err := slot.Read(ctx, "file.txt"); err != nil {
			t.Fatalf("read should not fence: %v", err)
		}
	}
	if git.commits != 1 {
		t.Fatalf("stale commit reached git: %d", git.commits)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale")); !os.IsNotExist(err) {
		t.Fatal("stale exec ran")
	}
}
