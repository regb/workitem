package files_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/regb/workitem/internal/app/contract"
	"github.com/regb/workitem/internal/app/core/workspace"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/plugins/files"
	"github.com/regb/workitem/internal/repofiles"
	"github.com/regb/workitem/internal/testutil"
)

// checkout makes a bare store with one linked worktree, as wi's slots are.
func checkout(t *testing.T, tracked ...string) (store, worktree string) {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{"README": "tracked\n"}
	for _, p := range tracked {
		files[p] = "tracked\n"
	}
	store, worktree = testutil.GitStore(t, root, testutil.GitBranch{Name: "main", Files: files}), filepath.Join(root, "slot-0001")
	testutil.GitWorktree(t, store, worktree, "main")
	return store, worktree
}

func run(t *testing.T, store, worktree, filesDir string, settings map[string]any, claim string) ([]string, error) {
	t.Helper()
	m := model.Manifest{ID: "test-item", Checkout: model.Checkout{Claim: &model.WorkspaceClaim{ID: claim, Generation: 1, Path: worktree}}}
	slots := workspace.NewSlots(struct{ workspace.SlotGit }{}, func(context.Context, contract.ResolveOptions) (model.Manifest, error) { return m, nil })
	slot, err := slots.Slot(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	request := plugin.SetupRequest{Subject: plugin.Subject{CheckoutPath: "/not/host/visible", ClaimID: claim}, RepositoryRoot: store, FilesDir: filesDir, Log: &bytes.Buffer{}}
	request.Put = slot.(interface {
		Put(context.Context, string, []byte, fs.FileMode) error
	}).Put
	request.Environment = map[string]string{"PATH": os.Getenv("PATH")}
	request.Exec = func(ctx context.Context, req contract.ExecRequest) (int, error) {
		cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
		cmd.Dir, cmd.Env = worktree, req.Environment
		cmd.Stdin, cmd.Stdout, cmd.Stderr = req.Stdin, req.Stdout, req.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), nil
		}
		return 0, err
	}
	return files.New().SetupCheckout(context.Background(), request, settings)
}

func status(t *testing.T, worktree string) string {
	t.Helper()
	return testutil.Git(t, "-C", worktree, "status", "--porcelain")
}

func TestFilesAreCopiedAndIgnored(t *testing.T) {
	store, worktree := checkout(t)
	filesDir := filepath.Join(t.TempDir(), "files")
	for p, content := range map[string]string{".env": "A=1\n", "certs/dev.pem": "pem", "local.json": "{}"} {
		if _, err := repofiles.Put(filesDir, p, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(store, "info", "exclude"), []byte("# mine\n*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	warnings, err := run(t, store, worktree, filesDir, map[string]any{"skip": []any{"local.json"}}, "c1")
	if err != nil || len(warnings) != 0 {
		t.Fatalf("setup: %v %v", warnings, err)
	}
	if content, _ := os.ReadFile(filepath.Join(worktree, ".env")); string(content) != "A=1\n" {
		t.Fatalf(".env = %q", content)
	}
	if _, err := os.Stat(filepath.Join(worktree, "certs", "dev.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "local.json")); !os.IsNotExist(err) {
		t.Fatalf("skipped file copied: %v", err)
	}
	if s := status(t, worktree); s != "" {
		t.Fatalf("copies make the checkout dirty:\n%s", s)
	}
	exclude, _ := os.ReadFile(filepath.Join(store, "info", "exclude"))
	if !strings.HasPrefix(string(exclude), "# mine\n*.log\n") || !strings.Contains(string(exclude), "/.env\n/certs/dev.pem\n/local.json\n") {
		t.Fatalf("exclude =\n%s", exclude)
	}

	// The next claim of the slot gets the stored content back, and loses
	// copies of files since removed, but not an edited one.
	if err := os.WriteFile(filepath.Join(worktree, ".env"), []byte("edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := repofiles.Remove(filesDir, "certs/dev.pem"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, store, worktree, filesDir, nil, "c2"); err != nil {
		t.Fatal(err)
	}
	if content, _ := os.ReadFile(filepath.Join(worktree, ".env")); string(content) != "A=1\n" {
		t.Fatalf(".env = %q", content)
	}
	if _, err := os.Stat(filepath.Join(worktree, "certs", "dev.pem")); !os.IsNotExist(err) {
		t.Fatalf("removed file kept: %v", err)
	}
	exclude, _ = os.ReadFile(filepath.Join(store, "info", "exclude"))
	if strings.Contains(string(exclude), "dev.pem") {
		t.Fatalf("exclude keeps a removed file:\n%s", exclude)
	}
}

func TestATrackedFileShadowsTheCopy(t *testing.T) {
	store, worktree := checkout(t, ".env")
	filesDir := filepath.Join(t.TempDir(), "files")
	if _, err := repofiles.Put(filesDir, ".env", []byte("A=1\n")); err != nil {
		t.Fatal(err)
	}
	warnings, err := run(t, store, worktree, filesDir, nil, "c1")
	if err != nil || len(warnings) != 1 || !strings.Contains(warnings[0], "shadowed") {
		t.Fatalf("warnings = %v, %v", warnings, err)
	}
	if content, _ := os.ReadFile(filepath.Join(worktree, ".env")); string(content) != "tracked\n" {
		t.Fatalf("tracked .env replaced: %q", content)
	}
}

func TestACopyNeverFollowsASymlink(t *testing.T) {
	store, worktree := checkout(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(worktree, "config")); err != nil {
		t.Fatal(err)
	}
	filesDir := filepath.Join(t.TempDir(), "files")
	if _, err := repofiles.Put(filesDir, "config/secret", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, store, worktree, filesDir, nil, "c1"); err == nil {
		t.Fatal("copied through a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "secret")); !os.IsNotExist(err) {
		t.Fatalf("wrote outside the checkout: %v", err)
	}
}

func TestFilesRequireSlotCapabilities(t *testing.T) {
	_, err := files.New().SetupCheckout(t.Context(), plugin.SetupRequest{}, nil)
	if err == nil || !strings.Contains(err.Error(), "capabilities") {
		t.Fatal(err)
	}
}
