package main

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// A grant made with --for ends on its own: wi access shows when, and once it
// has passed the entry is gone. Without --for or --until it lasts until
// revoked, as it says.
func TestCLIAccessGrantExpiresEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "test", "--from", f.source, "--local")
	repo := added.Repository.Id
	var a, b v1.CreateItemResponse
	f.json(&a, "new", "--repo", repo, "--title", "Asker")
	f.json(&b, "new", "--repo", repo, "--title", "Other")

	usage := func(args ...string) {
		t.Helper()
		out, err := f.command(append([]string{"access", "grant", "--item", a.Item.Id, "--on", b.Item.Id, "--level", "message"}, args...)...)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("wi access grant %v: %v\n%s", args, err, out)
		}
	}
	usage("--for", "0s")
	usage("--for", "soon")
	usage("--until", "2000-01-01T00:00:00Z")
	usage("--for", "1h", "--until", "2999-01-01T00:00:00Z")

	if out := string(f.run("access", "grant", "--item", a.Item.Id, "--on", b.Item.Id, "--level", "message", "--for", "3s")); !strings.Contains(out, "may message item "+b.Item.Id+", until 20") {
		t.Fatalf("grant: %s", out)
	}
	if out := string(f.run("access")); !strings.Contains(out, "message\tuntil 20") {
		t.Fatalf("list: %s", out)
	}
	var listed v1.ListAccessResponse
	f.json(&listed, "access")
	if len(listed.Entries) != 1 || listed.Entries[0].ExpiresAt == nil {
		t.Fatalf("listed: %s", listed.String())
	}
	time.Sleep(time.Until(listed.Entries[0].ExpiresAt.AsTime()))
	f.json(&listed, "access")
	if len(listed.Entries) != 0 {
		t.Fatalf("an expired grant is listed: %s", listed.String())
	}

	if out := string(f.run("access", "grant", "--item", a.Item.Id, "--on", b.Item.Id, "--level", "view")); !strings.Contains(out, "until revoked") {
		t.Fatalf("a grant without expiry: %s", out)
	}
}
