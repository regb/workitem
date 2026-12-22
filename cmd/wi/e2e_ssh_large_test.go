package main

import (
	"bufio"
	"fmt"
	"io"
	"math/rand"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/slotdrivers/ssh/sshtest"
)

// largeHistory writes a git fast-import stream of a repository of files
// text files whose history of commits changes six of them each.
func largeHistory(w io.Writer, files, commits int) error {
	r := rand.New(rand.NewSource(1))
	words := make([]string, 20000)
	for i := range words {
		word := make([]byte, 3+r.Intn(9))
		for j := range word {
			word[j] = byte('a' + r.Intn(26))
		}
		words[i] = string(word)
	}
	out := bufio.NewWriterSize(w, 1<<20)
	change := func(i int) {
		var text strings.Builder
		for range 10 + r.Intn(80) {
			for range 9 {
				text.WriteString(words[r.Intn(len(words))])
				text.WriteByte(' ')
			}
			text.WriteByte('\n')
		}
		fmt.Fprintf(out, "M 100644 inline src/m%02d/p%02d/file%d.txt\ndata %d\n%s\n", i%97, i/97%41, i, text.Len(), text.String())
	}
	for c := range commits {
		message := fmt.Sprintf("change %d", c)
		fmt.Fprintf(out, "commit refs/heads/main\nmark :%d\ncommitter T <t@example.invalid> %d +0000\ndata %d\n%s\n", c+1, 1600000000+c*3600, len(message), message)
		if c == 0 {
			for i := range files {
				change(i)
			}
			continue
		}
		fmt.Fprintf(out, "from :%d\n", c)
		for range 6 {
			change(r.Intn(files))
		}
	}
	return out.Flush()
}

// TestCLISSHLargeRepository measures what a large repository costs on a
// remote machine: 40,000 files, 6,000 commits, 170 MB packed. It checks only
// what must hold on any machine, and logs the times:
//
//	SLOTDRIVER_LIVE=ssh,large go test ./cmd/wi -run TestCLISSHLargeRepository -v
func TestCLISSHLargeRepository(t *testing.T) {
	if !sshtest.Live("large") {
		t.Skipf("set %s=ssh,large to measure a large repository over SSH", sshtest.LiveVariable)
	}
	f := newRemoteFixture(t)
	source := filepath.Join(f.root, "large.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", source).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	imported := exec.Command("git", "--git-dir", source, "fast-import", "--quiet")
	stdin, err := imported.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := imported.Start(); err != nil {
		t.Fatal(err)
	}
	if err := largeHistory(stdin, 40000, 6000); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	if err := imported.Wait(); err != nil {
		t.Fatal(err)
	}
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "large", "--from", source, "--local")
	took := func(what string, do func()) time.Duration {
		began := time.Now()
		do()
		elapsed := time.Since(began)
		t.Logf("%-46s %6.2fs", what, elapsed.Seconds())
		return elapsed
	}
	claim := func(title string) string {
		var created v1.CreateItemResponse
		f.json(&created, "new", "--repo", added.Repository.Id, "--title", title, "--place", "remote")
		id := created.Item.Id
		f.run("state", "set", "active", "--item", id)
		took(title, func() {
			if out, err := f.commandWithin(5*time.Minute, "workspace", "ensure", id); err != nil {
				t.Fatalf("claim: %v %s", err, out)
			}
		})
		return id
	}
	inSlot := func(id, command string) {
		running, err := f.clients.Workspaces.RunCommand(t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: id, Command: command, TimeoutSeconds: 60}))
		if err != nil {
			t.Fatal(err)
		}
		if job := apitest.Wait(t, f.clients, running.Msg.Job); job.GetCommand().GetExitCode() != 0 {
			t.Fatalf("%s: %v", command, job)
		}
	}
	export := func(what, id string) {
		took(what, func() {
			if out, err := f.commandWithin(2*time.Minute, "review", "checkpoint", "--item", id); err != nil {
				t.Fatalf("export: %v %s", err, out)
			}
		})
	}
	first := claim("claim: seed a new slot")
	inSlot(first, "echo one > src/m00/p00/file0.txt")
	export("export: first, one file changed", first)
	inSlot(first, "echo two > src/m00/p00/file0.txt")
	export("export: one file changed", first)
	inSlot(first, "for i in 1 2 3; do echo $i > src/m0$i/p00/file$i.txt; done; echo new > new.txt")
	export("export: four files changed", first)
	export("export: nothing changed", first)
	inSlot(first, "git checkout -q . && rm new.txt")
	took("release: park the slot", func() { f.run("workspace", "release", first) })
	second := claim("claim: reuse the parked slot")
	inSlot(second, "test -z \"$(git status --porcelain)\"")
}
