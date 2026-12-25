package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// Finding a repository by name or ID reads no Git configuration: it used to
// look up the upstream of every repository, archived ones too. A list that
// shows upstreams looks each up once.
func TestCLISelectorsLookUpNoUpstreams(t *testing.T) {
	f := newBinaryFixture(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	// Every Git process the daemon starts is logged.
	bin, log := filepath.Join(f.root, "bin"), filepath.Join(f.root, "git.log")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\necho \"$@\" >> '" + log + "'\nexec '" + git + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	f.run("daemon", "stop")
	for i, entry := range f.env {
		if strings.HasPrefix(entry, "PATH=") {
			f.env[i] = "PATH=" + bin + string(os.PathListSeparator) + strings.TrimPrefix(entry, "PATH=")
		}
	}
	f.run("daemon", "start")

	origin := filepath.Join(f.root, "origin.git")
	for _, args := range [][]string{{"clone", "-q", "--bare", f.source, origin}, {"-C", f.source, "remote", "add", "origin", origin}} {
		if out, err := exec.Command(git, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	ids := map[string]string{}
	for _, name := range []string{"one", "two", "old"} {
		var added v1.AddRepositoryResponse
		f.json(&added, "repo", "add", name, "--from", f.source)
		ids[name] = added.Repository.Id
	}
	f.run("repo", "archive", "old")

	// lookups counts the Git processes that read upstreams while run does.
	lookups := func(run func()) (configs, refs int) {
		t.Helper()
		if err := os.WriteFile(log, nil, 0600); err != nil {
			t.Fatal(err)
		}
		run()
		out, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(out), " config "), strings.Count(string(out), "%(upstream)")
	}
	for _, selector := range []string{"one", ids["two"], "old"} {
		if configs, refs := lookups(func() { f.run("list", "--repo", selector) }); configs+refs != 0 {
			t.Fatalf("wi list --repo %s read %d configurations and %d upstream refs", selector, configs, refs)
		}
	}
	var listed v1.ListRepositoriesResponse
	configs, refs := lookups(func() { f.json(&listed, "repo", "list") })
	if len(listed.Repositories) != 2 || configs != 2 || refs != 2 {
		t.Fatalf("wi repo list of %d repositories read %d configurations and %d upstream refs", len(listed.Repositories), configs, refs)
	}
	for _, repository := range listed.Repositories {
		if repository.Upstream.GetUrl() != origin {
			t.Fatalf("listed without its upstream: %v", repository)
		}
	}
}
