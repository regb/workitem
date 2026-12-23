package apitest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/regb/workitem/internal/testutil"
)

// Binaries are a wi executable and the fake pi driver, built from this
// checkout for tests that run real processes. They are private to the test
// process and never installed.
type Binaries struct {
	// Wi is the wi executable: a daemon's runtime hosts run it.
	Wi string
	// Driver is the fake pi driver (internal/apitest/driver).
	Driver string
}

var built struct {
	once     sync.Once
	binaries Binaries
	err      error
}

// Build builds wi and the fake driver once per test process, inside the
// private root testutil.RunIsolatedTests made for it, which removes them when
// the tests end. Its TestMain must use RunIsolatedTests.
func Build(t testing.TB) Binaries {
	t.Helper()
	built.once.Do(func() {
		var paths []string
		paths, built.err = build("./cmd/wi", "./internal/apitest/driver")
		if built.err == nil {
			built.binaries = Binaries{Wi: paths[0], Driver: paths[1]}
		}
	})
	if built.err != nil {
		t.Fatal(built.err)
	}
	return built.binaries
}

var commands struct {
	sync.Mutex
	built map[string]*command
}

type command struct {
	once sync.Once
	path string
	err  error
}

// Command builds the main package pkg, a path from the repository root such
// as "./cmd/wi-github", once per test process, as Build does, and returns its
// executable.
func Command(t testing.TB, pkg string) string {
	t.Helper()
	commands.Lock()
	if commands.built == nil {
		commands.built = map[string]*command{}
	}
	c := commands.built[pkg]
	if c == nil {
		c = &command{}
		commands.built[pkg] = c
	}
	commands.Unlock()
	c.once.Do(func() {
		var paths []string
		if paths, c.err = build(pkg); c.err == nil {
			c.path = paths[0]
		}
	})
	if c.err != nil {
		t.Fatal(c.err)
	}
	return c.path
}

// build builds main packages into a new private directory, in one go build
// so that they share its work, and returns their executables.
func build(pkgs ...string) ([]string, error) {
	root, ok := testutil.IsolatedRoot()
	if !ok {
		return nil, fmt.Errorf("apitest builds need a TestMain that uses testutil.RunIsolatedTests")
	}
	dir, err := os.MkdirTemp(root, "bin-")
	if err != nil {
		return nil, err
	}
	_, file, _, _ := runtime.Caller(0)
	cmd := exec.Command("go", append([]string{"build", "-o", dir + string(filepath.Separator)}, pkgs...)...)
	cmd.Dir = filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build %v: %v\n%s", pkgs, err, out)
	}
	paths := make([]string, len(pkgs))
	for i, pkg := range pkgs {
		paths[i] = filepath.Join(dir, filepath.Base(pkg))
	}
	return paths, nil
}

// BuildFor also builds Build's binaries for another platform, next to them
// and named as wi looks for them (wi-linux-arm64), once per test process.
func BuildFor(t testing.TB, goos, goarch string) {
	t.Helper()
	b := Build(t)
	foreign.Lock()
	defer foreign.Unlock()
	platform := goos + "-" + goarch
	if foreign.built[platform] {
		return
	}
	_, file, _, _ := runtime.Caller(0)
	for output, pkg := range map[string]string{b.Wi: "./cmd/wi", b.Driver: "./internal/apitest/driver"} {
		cmd := exec.Command("go", "build", "-o", output+"-"+platform, pkg)
		cmd.Dir = filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s for %s: %v\n%s", pkg, platform, err, out)
		}
	}
	if foreign.built == nil {
		foreign.built = map[string]bool{}
	}
	foreign.built[platform] = true
}

var foreign struct {
	sync.Mutex
	built map[string]bool
}

// DirectoryExecLog is the file in a directory profile's configured directory
// where ./internal/apitest/directory records the argv of every exec.
const DirectoryExecLog = "exec.log"

// DirectoryUnreachable, a file in a directory profile's configured
// directory, makes every exec of its slots fail while it exists, as those of
// a machine the network lost.
const DirectoryUnreachable = "unreachable"

// DirectoryRelayed, the directory test driver's first argument, makes it
// describe slots that cannot share the host's sockets or paths, as a
// container's cannot: wi reaches their agents through a slot agent.
const DirectoryRelayed = "--relayed"

// DirectoryEphemeral makes it, besides, one whose slots last for one claim
// and may be lost at any time.
const DirectoryEphemeral = "--ephemeral"

// DirectoryHostileGit, an executable at a directory slot's root, stands in
// for git in every git command the daemon runs in that slot (see the
// directory test driver).
const DirectoryHostileGit = "hostile-git"
