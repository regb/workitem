package setup_test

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
	"github.com/regb/workitem/internal/plugin"
	"github.com/regb/workitem/internal/plugins/setup"
	"github.com/regb/workitem/internal/repofiles"
	"github.com/regb/workitem/internal/testutil"
)

// repository makes a bare store whose main branch holds .config/wi.toml
// (when config is set), and a linked worktree on a feature branch.
func repository(t *testing.T, config, featureConfig string) (store, worktree string) {
	t.Helper()
	root := t.TempDir()
	files := func(content string) map[string]string {
		if content == "" {
			return nil
		}
		return map[string]string{".config/wi.toml": content}
	}
	store = testutil.GitStore(t, root, testutil.GitBranch{Name: "main", Files: files(config)}, testutil.GitBranch{Name: "feature", Files: files(featureConfig)})
	worktree = filepath.Join(root, "slot-0001")
	testutil.GitWorktree(t, store, worktree, "feature")
	return store, worktree
}

func run(t *testing.T, store, worktree, filesDir string, settings map[string]any) (string, []string, error) {
	t.Helper()
	log := &bytes.Buffer{}
	request := plugin.SetupRequest{
		Subject:        plugin.Subject{CheckoutPath: "/not/a/host/checkout"},
		RepositoryRoot: store, DefaultBranch: "main", FilesDir: filesDir,
		Environment: map[string]string{"PATH": os.Getenv("PATH"), "WI_ID": "item", "WI_WORKTREE": worktree}, Log: log,
		Exec: slotExec(worktree),
		Put: func(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
			full := filepath.Join(worktree, path)
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				return err
			}
			return os.WriteFile(full, data, mode)
		},
	}
	warnings, err := setup.New().SetupCheckout(context.Background(), request, settings)
	return log.String(), warnings, err
}

func TestTheConfiguredCommandRunsWithTheFiles(t *testing.T) {
	store, worktree := repository(t, "", "")
	filesDir := filepath.Join(t.TempDir(), "files")
	if _, err := repofiles.Put(filesDir, "template.env", []byte("A=1\n")); err != nil {
		t.Fatal(err)
	}
	log, _, err := run(t, store, worktree, filesDir, map[string]any{"run": `test -d "$WI_FILES" && test -z "$(git status --porcelain)" && cp "$WI_FILES/template.env" .env && echo "set up $WI_ID in $(pwd)"`})
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if content, _ := os.ReadFile(filepath.Join(worktree, ".env")); string(content) != "A=1\n" {
		t.Fatalf(".env = %q", content)
	}
	if !strings.Contains(log, "set up item in") {
		t.Fatalf("log =\n%s", log)
	}
	if _, _, err := run(t, store, worktree, filesDir, map[string]any{"run": "echo broken; exit 3"}); err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("failure = %v", err)
	}
	if _, _, err := run(t, store, worktree, filesDir, map[string]any{"run": "sleep 5", "timeout_seconds": int64(1)}); err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("timeout = %v", err)
	}
	if staged, _ := filepath.Glob(filepath.Join(worktree, ".wi-setup-files-*")); len(staged) != 0 {
		t.Fatalf("staged files survived success, failure or timeout: %v", staged)
	}
}

func TestADeclaredCommandRunsOnlyWhenTrusted(t *testing.T) {
	store, worktree := repository(t, "[workspace.setup]\nrun = \"touch from-main\"\n", "[workspace.setup]\nrun = \"touch from-feature\"\n")
	_, warnings, err := run(t, store, worktree, "", map[string]any{"trust": "never"})
	if err != nil || len(warnings) != 1 || !strings.Contains(warnings[0], "not run") {
		t.Fatalf("untrusted: %v, %v", warnings, err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "from-main")); !os.IsNotExist(err) {
		t.Fatal("an untrusted declaration ran")
	}
	if _, _, err := run(t, store, worktree, "", map[string]any{"trust": "always"}); err != nil {
		t.Fatal(err)
	}
	// The default branch decides, never the checked-out branch.
	if _, err := os.Stat(filepath.Join(worktree, "from-main")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(worktree, "from-feature")); !os.IsNotExist(err) {
		t.Fatal("the branch's declaration ran")
	}
}

func slotExec(dir string) func(context.Context, contract.ExecRequest) (int, error) {
	return func(ctx context.Context, req contract.ExecRequest) (int, error) {
		cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
		cmd.Dir, cmd.Env = dir, req.Environment
		cmd.Stdout, cmd.Stderr = req.Stdout, req.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), nil
		}
		return 0, err
	}
}

func TestSetupUsesSlotExecution(t *testing.T) {
	var log bytes.Buffer
	calls := 0
	store, _ := repository(t, "", "")
	request := plugin.SetupRequest{
		RepositoryRoot: store,
		FilesDir:       t.TempDir(), Log: &log,
		Put:         func(context.Context, string, []byte, fs.FileMode) error { return nil },
		Environment: map[string]string{"WI_ID": "item", "WI_WORKTREE": "/inside/slot"},
		Exec: func(ctx context.Context, req contract.ExecRequest) (int, error) {
			if req.Argv[0] != "/bin/sh" {
				return 0, nil
			}
			calls++
			if len(req.Argv) != 3 || req.Argv[0] != "/bin/sh" || req.Argv[2] != "echo slot" || req.Stdout != &log || req.Stderr != &log {
				t.Fatalf("exec request: %+v", req)
			}
			found := false
			for _, entry := range req.Environment {
				if strings.HasPrefix(entry, "WI_FILES=") {
					found = true
					if !strings.HasPrefix(entry, "WI_FILES=/inside/slot/.wi-setup-files-") {
						t.Fatal(entry)
					}
				}
			}
			if !found {
				t.Fatal("missing staged files")
			}
			return 3, nil
		},
	}
	_, err := setup.New().SetupCheckout(t.Context(), request, map[string]any{"run": "echo slot"})
	if calls != 1 || err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatal(calls, err)
	}
}
