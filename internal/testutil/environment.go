package testutil

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/regb/workitem/internal/privateprocess"
)

const testProcessRoot = "WI_TEST_PROCESS_ROOT"

// IsolatedEnvironment removes live context and puts filesystem namespaces under root.
func IsolatedEnvironment(base []string, root string) []string {
	env := []string{}
	for _, entry := range privateprocess.Environment(base, root) {
		if !strings.HasPrefix(entry, "EMAIL=") {
			env = append(env, entry)
		}
	}
	// Git's last resort for a commit's email, below any configuration: on
	// a host without a domain it cannot guess one, and wi's commits fail.
	return append(env, "EMAIL=wi-tests@example.invalid", testProcessRoot+"="+root)
}

// RunIsolatedTests is a TestMain guard against accidental use of an operator's
// data root or sockets. The outer process supervises a private executable copy
// so even a test timeout or panic cannot bypass cleanup. Explicit helper-process
// children reuse the parent's namespace and do not start another supervisor.
func RunIsolatedTests(run func() int) (code int) {
	if _, ok := isolatedRoot(); ok {
		return run()
	}
	// Clean up after earlier runs that were killed before their own cleanup.
	SweepStaleRoots("/tmp", os.Stderr)
	root, err := os.MkdirTemp("/tmp", "wi-tests-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolate tests:", err)
		return 1
	}
	defer func() {
		if err := privateprocess.CleanupTest(root, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "isolated tests: process cleanup failed:", err)
			// Preserve evidence and executable files when cleanup cannot finish.
			code = 1
			return
		}
		_ = os.RemoveAll(root)
	}()
	if err := recordSupervisor(root); err != nil {
		fmt.Fprintln(os.Stderr, "isolate tests:", err)
		return 1
	}
	for _, part := range []string{"home", "data", "config", "cache", "state", "run", "pi", "tmux"} {
		if err := os.Mkdir(filepath.Join(root, part), 0700); err != nil {
			fmt.Fprintln(os.Stderr, "isolate tests:", err)
			return 1
		}
	}
	// Commits need an identity: without one Git guesses it from the user and
	// host names, and refuses when the host has no domain. A repository's
	// own configuration still overrides this one.
	if err := os.WriteFile(filepath.Join(root, "home", ".gitconfig"), []byte("[user]\n\tname = wi tests\n\temail = wi-tests@example.invalid\n"), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "isolate tests:", err)
		return 1
	}
	// Preserve only the shared Go compiler/module caches, not installation
	// destinations. This keeps real-binary tests offline after changing HOME.
	if output, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE").Output(); err == nil {
		values := strings.Split(strings.TrimSpace(string(output)), "\n")
		if len(values) == 2 {
			for i, key := range []string{"GOCACHE", "GOMODCACHE"} {
				if os.Getenv(key) == "" && filepath.IsAbs(values[i]) {
					_ = os.Setenv(key, values[i])
				}
			}
		}
	}
	// os.Environ users and implicitly inherited subprocess environments must
	// see the same isolation as commands with explicit test environments.
	env := IsolatedEnvironment(os.Environ(), root)
	os.Clearenv()
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintln(os.Stderr, "isolate tests:", err)
			return 1
		}
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolate tests:", err)
		return 1
	}
	binary := filepath.Join(root, "test-runner")
	if err := privateprocess.CopyExecutable(self, binary); err != nil {
		fmt.Fprintln(os.Stderr, "isolate tests:", err)
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	child := exec.CommandContext(ctx, binary, os.Args[1:]...)
	child.Env = os.Environ()
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := child.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() > 0 {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, "isolated test runner:", err)
		return 1
	}
	return 0
}

// isolatedRoot reports the private root RunIsolatedTests created for this test
// process (or its helper-process parent), if there is one.
func isolatedRoot() (string, bool) {
	root := os.Getenv(testProcessRoot)
	if !filepath.IsAbs(root) || !strings.HasPrefix(filepath.Base(root), "wi-tests-") {
		return "", false
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", false
	}
	return root, true
}

// IsolatedRoot is the private root RunIsolatedTests created for this test
// process, if there is one. Files under it are removed when the process's
// tests end.
func IsolatedRoot() (string, bool) { return isolatedRoot() }
