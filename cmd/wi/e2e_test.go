package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/apitransport"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/testutil"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type binaryFixture struct {
	root, wi, driver, source, socket string
	env                              []string
	clients                          *apitransport.Clients
	t                                *testing.T
}

func newBinaryFixture(t *testing.T) *binaryFixture {
	t.Helper()
	return newBinaryFixtureWith(t, false)
}

// newBinaryFixtureWith also configures the test driver as driver claude,
// through a link named claude-driver, when claude is set.
func newBinaryFixtureWith(t *testing.T, claude bool) *binaryFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("real-binary API smoke test")
	}
	// Inside the isolated root: a run killed before its cleanup leaves the
	// fixture to the next run's sweep of that root.
	root := testutil.ShortTempDir(t)
	binaries := apitest.Build(t)
	f := &binaryFixture{root: root, wi: binaries.Wi, driver: binaries.Driver, source: filepath.Join(root, "source"), t: t}
	t.Cleanup(func() {
		if f.clients != nil {
			f.clients.Close()
		}
		cmd := exec.Command(f.wi, "daemon", "stop")
		cmd.Env = f.env
		cmd.Dir = root
		_ = cmd.Run()
		// The fixture's own tmux server, which TUI agents started, outlives
		// the daemon; left running, each run keeps its terminals until the
		// machine has none. Its socket is the fixture's alone.
		if f.env != nil {
			socket := filepath.Join(root, "tmux", fmt.Sprintf("tmux-%d", os.Getuid()), "default")
			tmux := exec.Command("tmux", "-S", socket, "kill-server")
			tmux.Env = f.env
			_ = tmux.Run()
		}
		time.Sleep(150 * time.Millisecond)
	})
	f.env = testutil.IsolatedEnvironment(os.Environ(), root)
	for _, part := range []string{"home", "data", "config/wi", "cache", "state", "run", "pi", "tmux", "source"} {
		if err := os.MkdirAll(filepath.Join(root, part), 0700); err != nil {
			t.Fatal(err)
		}
	}
	// wi's own commits need a name, which Git takes from the user's account
	// where it has one: a CI runner's has none.
	if err := os.WriteFile(filepath.Join(root, "home", ".gitconfig"), []byte("[user]\n\tname = wi tests\n\temail = wi-tests@example.invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config := "[drivers.pi]\ncommand = " + fmt.Sprintf("%q", f.driver) + "\n"
	if claude {
		link := filepath.Join(root, "claude-driver")
		if err := os.Symlink(f.driver, link); err != nil {
			t.Fatal(err)
		}
		config += "[drivers.claude]\ncommand = " + fmt.Sprintf("%q", link) + "\n"
	}
	if err := os.WriteFile(filepath.Join(root, "config", "wi", "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-b", "main"}, {"config", "user.name", "API smoke"}, {"config", "user.email", "test@example.invalid"}, {"commit", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", append([]string{"-C", f.source}, args...)...)
		cmd.Env = f.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	f.run("list", "--json") // Read-only commands also exercise isolated daemon autostart.
	f.run("daemon", "start")
	f.socket, _ = coordinator.SocketPath(filepath.Join(root, "run"), filepath.Join(root, "data", "wi"))
	var err error
	f.clients, err = apitransport.NewClients(f.socket, credential.Source(credential.OperatorFile(filepath.Join(root, "data", "wi")), credential.Operator))
	if err != nil {
		t.Fatal(err)
	}
	// Stop only runtimes created by this fixture. TMUX_TMPDIR is isolated too.
	t.Cleanup(func() {
		if f.clients == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		items, err := f.clients.Items.ListItems(ctx, connect.NewRequest(&v1.ListItemsRequest{States: []v1.ItemState{1, 2, 3}}))
		if err == nil {
			for _, item := range items.Msg.Items {
				_, _ = f.clients.Agents.StopAgent(ctx, connect.NewRequest(&v1.StopAgentRequest{ItemId: item.Id, Force: true, ConfirmAttachedTerminal: true}))
			}
		}
	})
	return f
}
func (f *binaryFixture) command(args ...string) ([]byte, error) {
	return f.commandWithin(30*time.Second, args...)
}
func (f *binaryFixture) commandWithin(limit time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.wi, args...)
	cmd.Env = f.env
	cmd.Dir = f.root
	return cmd.CombinedOutput()
}
func (f *binaryFixture) run(args ...string) []byte {
	f.t.Helper()
	out, err := f.command(args...)
	if err != nil {
		logs, _ := filepath.Glob(filepath.Join(f.root, "state", "wi", "*", "daemon.log"))
		runtimeLogs, _ := filepath.Glob(filepath.Join(f.root, "state", "wi", "*", "items", "*", "runtimes", "*", "*.log"))
		logs = append(logs, runtimeLogs...)
		for _, path := range logs {
			data, _ := os.ReadFile(path)
			f.t.Logf("daemon log: %s", data)
		}
		f.t.Fatalf("wi %v: %v\n%s", args, err, out)
	}
	return out
}
func (f *binaryFixture) json(msg proto.Message, args ...string) {
	f.t.Helper()
	out := f.run(append(args, "--json")...)
	if err := protojson.Unmarshal(out, msg); err != nil {
		f.t.Fatalf("wi %v API JSON: %v\n%s", args, err, out)
	}
}

// idle waits for the agent to end its turn, and for the capture of its work
// that follows, during which wi refuses to merge.
func (f *binaryFixture) idle(item string) *v1.Agent {
	f.t.Helper()
	agent := apitest.WaitIdle(f.t, f.clients, item)
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		got, err := f.clients.Items.GetItem(f.t.Context(), connect.NewRequest(&v1.GetItemRequest{ItemId: item}))
		if err != nil {
			f.t.Fatal(err)
		}
		if !got.Msg.Observation.GetCapturing() {
			return agent
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("the capture of %s did not end", item)
		}
	}
}
func (f *binaryFixture) historyReady(item string, count int) {
	f.t.Helper()
	apitest.WaitHistory(f.t, f.clients, item, count)
}

func TestCLIUpstreamMerge(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "test", "--from", f.source, "--local")
	var parent, child v1.CreateItemResponse
	f.json(&parent, "new", "--repo", added.Repository.Id, "--title", "Parent")
	ensure := func(item string) *v1.Item {
		t.Helper()
		if _, err := f.clients.Items.SetItemState(t.Context(), connect.NewRequest(&v1.SetItemStateRequest{ItemId: item, State: v1.ItemState_ITEM_STATE_ACTIVE})); err != nil {
			t.Fatal(err)
		}
		workspace, err := f.clients.Workspaces.EnsureWorkspace(t.Context(), connect.NewRequest(&v1.EnsureWorkspaceRequest{ItemId: item}))
		if err != nil {
			t.Fatal(err)
		}
		apitest.Wait(t, f.clients, workspace.Msg.Job)
		var got v1.GetItemResponse
		f.json(&got, "show", item)
		return got.Item
	}
	p := parent.Item
	f.json(&child, "new", "--repo", added.Repository.Id, "--title", "Child", "--upstream", p.Slug)
	if child.Item.Upstream.GetItemId() != p.Id || child.Item.CreatedFromCommit != p.CreatedFromCommit {
		t.Fatal(child.String())
	}
	c := ensure(child.Item.Id)
	var pending v1.GetItemResponse
	f.json(&pending, "show", c.Id)
	if pending.Item.Upstream.GetItemId() != p.Id || pending.Ahead != nil || pending.Behind != nil {
		t.Fatal(pending.String())
	}
	if out, err := f.command("merge", "--item", c.Id, "--local"); err == nil || !strings.Contains(string(out), "start the upstream item first") {
		t.Fatalf("unstarted upstream: %v %s", err, out)
	}
	p = ensure(p.Id)
	if err := os.WriteFile(filepath.Join(c.Checkout.Claim.Path, "child.txt"), []byte("child\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out := string(f.run("show", c.Id)); !strings.Contains(out, "Upstream (merges into):") || !strings.Contains(out, p.Id) || !strings.Contains(out, "Compared with: "+p.Checkout.Branch) {
		t.Fatal(out)
	}
	f.run("merge", "--item", c.Id, "--local")
	if _, err := os.Stat(filepath.Join(p.Checkout.Claim.Path, "child.txt")); err != nil {
		t.Fatal("child did not merge into parent:", err)
	}
	f.run("merge", "--item", p.Id, "--local")
	cmd := exec.Command("git", "-C", p.Checkout.Claim.Path, "show", "main:child.txt")
	cmd.Env = f.env
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "child\n" {
		t.Fatalf("parent merge: %v %s", err, out)
	}
	f.run("edit", "--item", c.Id, "--upstream", "main")
	var shown v1.GetItemResponse
	f.json(&shown, "show", c.Id)
	if shown.Item.Upstream.GetBranch() != "main" {
		t.Fatal(shown.String())
	}
	f.run("edit", "--item", c.Id, "--no-upstream")
	f.json(&shown, "show", c.Id)
	if shown.Item.Upstream != nil {
		t.Fatal("upstream not cleared")
	}
}

func TestCLIItemAboutSurvivesDaemonRestart(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "test", "--from", f.source, "--local")
	var target v1.CreateItemResponse
	f.json(&target, "new", "--repo", added.Repository.Id, "--title", "Target")
	path := filepath.Join(f.root, "review.md")
	if err := os.WriteFile(path, []byte("---\ntitle: Review\n---\nReview {{target.id}}"), 0600); err != nil {
		t.Fatal(err)
	}
	f.run("prompt", "add", "review", "--file", path)
	_, refusal := f.clients.Items.CreateItem(context.Background(), connect.NewRequest(&v1.CreateItemRequest{AboutItemId: target.Item.Id, PromptTemplate: &v1.PromptTemplateUse{Name: "review"}}))
	if connect.CodeOf(refusal) != connect.CodeInvalidArgument || !strings.Contains(refusal.Error(), "merge request or a captured revision") {
		t.Fatalf("missing revision: %v", refusal)
	}
	f.run("state", "set", "active", "--item", target.Item.Id)
	f.run("workspace", "ensure", target.Item.Id)
	var workspace v1.GetWorkspaceResponse
	f.json(&workspace, "workspace", "status", target.Item.Id)
	claim := workspace.Checkout.Claim
	captured, err := f.clients.Reviews.CaptureReviewRevision(context.Background(), connect.NewRequest(&v1.CaptureReviewRevisionRequest{ItemId: target.Item.Id, CaptureId: "about-snapshot", ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation}))
	if err != nil {
		t.Fatal(err)
	}
	var head v1.CreateItemResponse
	f.json(&head, "new", "--about", target.Item.Id, "--prompt-template", "review")
	var snapshot v1.CreateItemResponse
	f.json(&snapshot, "new", "--about", target.Item.Id, "--prompt-template", "review")
	if snapshot.Item.About.GetRevision() != captured.Msg.Revision.Id || snapshot.Item.CreatedFromCommit != captured.Msg.Revision.Commit {
		t.Fatalf("snapshot about: %v", snapshot.Item)
	}
	f.run("daemon", "stop")
	f.run("daemon", "start")
	for _, item := range []*v1.Item{head.Item, snapshot.Item} {
		var shown v1.GetItemResponse
		f.json(&shown, "show", item.Id)
		if shown.Item.About.GetItemId() != target.Item.Id || shown.Item.About.GetRevision() != item.About.Revision {
			t.Fatalf("about after restart: %v", shown.Item.About)
		}
		out := string(f.run("show", item.Id))
		if !strings.Contains(out, "About item: "+target.Item.Id) || item.About.Revision != "" && !strings.Contains(out, "About revision: "+item.About.Revision) {
			t.Fatalf("show about: %s", out)
		}
	}
	list, err := f.clients.Items.ListItems(context.Background(), connect.NewRequest(&v1.ListItemsRequest{AboutItemId: target.Item.Id}))
	if err != nil || len(list.Msg.Items) != 2 {
		t.Fatalf("open about list after restart: %v %v", list, err)
	}
}

func TestCLIListFactoryQuery(t *testing.T) {
	f := newBinaryFixture(t)
	addRepo := func(name string) string {
		var added v1.AddRepositoryResponse
		f.json(&added, "repo", "add", name, "--from", f.source, "--local")
		return added.Repository.Id
	}
	factory, other := addRepo("factory"), addRepo("other")
	create := func(repo, title, label string) *v1.Item {
		var created v1.CreateItemResponse
		f.json(&created, "new", "--repo", repo, "--title", title, "--label", label)
		return created.Item
	}
	oldest := create(factory, "first worker", "worker")
	delegate := create(factory, "second worker", "worker")
	active := create(factory, "active worker", "worker")
	closed := create(factory, "closed worker", "worker")
	create(factory, "worker", "worker-extra") // Title and partial label matches do not count.
	create(other, "other worker", "worker")
	if _, err := f.clients.Items.UpdateItem(t.Context(), connect.NewRequest(&v1.UpdateItemRequest{ItemId: delegate.Id, Owner: "item:" + oldest.Id})); err != nil {
		t.Fatal(err)
	}
	f.run("state", "set", "active", "--item", active.Id)
	f.run("close", closed.Id, "--resolution", "completed")
	// Change update order without changing creation order.
	f.run("edit", "--item", oldest.Id, "--label", "touched")
	f.env = append(f.env, "WI_LIST_LABELS=-worker,+absent")

	list := func(args ...string) *v1.ListItemsResponse {
		t.Helper()
		var listed v1.ListItemsResponse
		f.json(&listed, append([]string{"list", "--label", "!", "--label", "worker"}, args...)...)
		return &listed
	}
	assertIDs := func(listed *v1.ListItemsResponse, want ...*v1.Item) {
		t.Helper()
		var ids, expected []string
		for _, row := range listed.Items {
			ids = append(ids, row.Id)
		}
		for i, item := range want {
			expected = append(expected, item.Id)
			if i < len(listed.Items) && !proto.Equal(listed.Items[i].CreatedAt, item.CreatedAt) {
				t.Fatalf("created_at for %s = %v, want %v", item.Id, listed.Items[i].CreatedAt, item.CreatedAt)
			}
		}
		if !slices.Equal(ids, expected) {
			t.Fatalf("listed %v, want %v", ids, expected)
		}
	}
	var inherited v1.ListItemsResponse
	f.json(&inherited, "list", "--repo", factory, "--include-delegations", "--label", "worker")
	assertIDs(&inherited) // The CLI's worker rule overrides -worker, but +absent still applies.
	assertIDs(list("--repo", "factory", "--state", "backlog"), oldest)
	assertIDs(list("--repo", "factory", "--delegated-by", oldest.Id), delegate)
	for _, repo := range []string{"factory", factory} {
		query := []string{"--repo", repo, "--include-delegations"}
		backlogQuery := append(slices.Clone(query), "--state", "backlog")
		backlog := append(slices.Clone(backlogQuery), "--sort", "created")
		assertIDs(list(backlog...), oldest, delegate)
		first := list(append(slices.Clone(backlog), "--limit", "1")...)
		assertIDs(first, oldest)
		if first.NextPageToken == "" {
			t.Fatal("first page has no token")
		}
		last := list(append(slices.Clone(backlog), "--limit", "1", "--page-token", first.NextPageToken)...)
		assertIDs(last, delegate)
		if last.NextPageToken != "" {
			t.Fatalf("last page has token %q", last.NextPageToken)
		}
		assertIDs(list(append(slices.Clone(query), "--closed")...), closed)
		assertIDs(list(append(slices.Clone(query), "--all", "--sort", "created-desc")...), closed, active, delegate, oldest)
		assertIDs(list(append(slices.Clone(backlogQuery), "--sort", "updated")...), oldest, delegate)
	}
	args := []string{"list", "--repo", factory, "--all", "--include-delegations", "--label", "!", "--label", "worker", "--sort", "created"}
	out := string(f.run(args...))
	lastPos := -1
	for _, name := range []string{oldest.Slug, delegate.Slug, active.Slug, closed.Title} {
		pos := strings.Index(out, name)
		if pos <= lastPos {
			t.Fatalf("text list is missing %s or showing it out of order:\n%s", name, out)
		}
		lastPos = pos
	}
	if out := f.run(append(args, "--limit", "1")...); !strings.Contains(string(out), "More items: repeat this query with --page-token ") {
		t.Fatalf("text page has no continuation notice:\n%s", out)
	}
}

// TestCLIAPIEndToEnd proves what only the real binary can: daemon autostart,
// one CLI walk that starts an agent and sends to it, the agent credential
// files, the socket speaking Connect to curl, TUI agents in tmux, and a
// daemon restart keeping state. Behaviour reachable through the API is
// tested in internal/daemonapi.
func TestCLIAPIEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "test", "--from", f.source, "--local")
	repo := added.Repository.Id
	var created v1.CreateItemResponse
	f.json(&created, "new", "--repo", repo, "--title", "API backlog")
	item := created.Item.Id
	var listed v1.ListItemsResponse
	f.json(&listed, "list")
	if len(listed.Items) != 1 || listed.Items[0].Id != item {
		t.Fatal(listed.String())
	}
	for _, args := range [][]string{{"info", "socket"}, {"info", "config-file"}, {"list", "--ids", "--no-agent"}, {"repo", "show", repo}} {
		if len(f.run(args...)) == 0 {
			t.Fatalf("missing human output: %v", args)
		}
	}
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", repo, "--title", "API fake agent", "--start", "--agent-mode", "headless", "--prompt", "first prompt")
	agentItem := started.Item.Id
	f.historyReady(agentItem, 2)
	first := f.idle(agentItem)
	if start := started.Job.GetAgentStart(); started.Job.GetState() != v1.JobState_JOB_STATE_SUCCEEDED || start.GetGeneration() != first.Generation || start.GetMode() != v1.AgentMode_AGENT_MODE_HEADLESS {
		t.Fatal("start result", started.Job.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), apitest.AgentWait)
	defer cancel()
	send := exec.CommandContext(ctx, f.wi, "send", "--item", agentItem, "--stdin")
	send.Env = f.env
	send.Dir = f.root
	send.Stdin = strings.NewReader("second prompt")
	if out, err := send.CombinedOutput(); err != nil || !strings.Contains(string(out), "sent to") {
		t.Fatalf("send: %v %s", err, out)
	}
	f.historyReady(agentItem, 4)
	f.idle(agentItem)
	// Keep a copy of the agent's credential: its file goes with the runtime.
	running, _ := filepath.Glob(filepath.Join(f.root, "state", "wi", "*", "items", agentItem, "runtimes", "*", "credential"))
	if len(running) != 1 {
		t.Fatalf("the agent's credential: %v", running)
	}
	staleCopy := filepath.Join(f.root, "stale-credential")
	if data, err := os.ReadFile(running[0]); err != nil || os.WriteFile(staleCopy, data, 0o600) != nil {
		t.Fatalf("copy credential: %v", err)
	}
	// The item moves to another profile of its driver only while no agent
	// runs for it.
	f.run("agent", "profile", "put", "pi-second", "--driver", "pi")
	if out, err := f.command("agent", "profile", "set", "--item", agentItem, "pi-second"); err == nil || !strings.Contains(string(out), "running") {
		t.Fatalf("moved a running agent: %v %s", err, out)
	}
	f.run("agent", "runtime", "stop", "--item", agentItem, "--force")
	var moved v1.SetAgentProfileResponse
	f.json(&moved, "agent", "profile", "set", "--item", agentItem, "pi-second", "reasoning=high")
	if moved.Item.GetAgentProfile() != "pi-second" || moved.Item.GetAgentSettings()["reasoning"] != "high" {
		t.Fatalf("agent profile set: %s", moved.String())
	}
	if out := f.run("agent", "profile", "set", "--item", agentItem, "pi-second", "reasoning="); !strings.Contains(string(out), "agent profile pi-second") || strings.Contains(string(out), "reasoning") {
		t.Fatalf("agent profile set output: %s", out)
	}
	if out, err := f.command("agent", "profile", "set", "--item", agentItem, "absent"); err == nil || !strings.Contains(string(out), "no agent profile absent") {
		t.Fatalf("moved to an absent profile: %v %s", err, out)
	}
	f.run("close", agentItem, "--resolution", "completed")
	// Direct curl proves the public socket speaks the declared Connect API,
	// to a caller presenting the operator's credential and to no other.
	operator, err := credential.Read(credential.OperatorFile(filepath.Join(f.root, "data", "wi")), credential.Operator)
	if err != nil {
		t.Fatal(err)
	}
	curl := func(headers ...string) ([]byte, error) {
		args := []string{"--silent", "--show-error", "--unix-socket", f.socket, "-H", "Content-Type: application/json", "-H", "Connect-Protocol-Version: 1", "--data", "{}"}
		for _, header := range headers {
			args = append(args, "-H", header)
		}
		cmd := exec.Command("curl", append(args, "http://localhost/wi.core.v1.SystemService/GetInfo")...)
		cmd.Env = f.env
		return cmd.CombinedOutput()
	}
	if out, err := curl("Authorization: Bearer " + operator.Token()); err != nil || !strings.Contains(string(out), `"api_version":"1.0"`) || !strings.Contains(string(out), `"principal":"user:operator"`) {
		t.Fatalf("curl Connect: %v %s", err, out)
	}
	if out, err := curl(); err != nil || !strings.Contains(string(out), `"unauthenticated"`) {
		t.Fatalf("curl without a credential: %v %s", err, out)
	}
	// An agent whose runtime has stopped is refused, and does not fall back
	// to acting as the operator.
	if gone, _ := filepath.Glob(filepath.Join(f.root, "state", "wi", "*", "items", agentItem, "runtimes", "*", "credential")); len(gone) != 0 {
		t.Fatalf("a stopped runtime's credential file remains: %v", gone)
	}
	cmd := exec.Command(f.wi, "list", "--json")
	cmd.Env = append(append([]string{}, f.env...), "WI_ITEM_CREDENTIAL_FILE="+staleCopy)
	cmd.Dir = f.root
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "no longer valid") {
		t.Fatalf("a stopped agent's credential: %v %s", err, out)
	}
	f.tui(repo)
	// A restarted daemon keeps its items and its finished jobs.
	f.run("daemon", "stop")
	f.run("daemon", "start")
	job, err := f.clients.Jobs.GetJob(context.Background(), connect.NewRequest(&v1.GetJobRequest{JobId: added.Job.Id}))
	if err != nil || job.Msg.Job.State != v1.JobState_JOB_STATE_SUCCEEDED {
		t.Fatalf("finished job after restart: %v %v", job, err)
	}
	f.json(&listed, "list")
	if len(listed.Items) != 1 || listed.Items[0].Id != item {
		t.Fatalf("items after restart: %s", listed.String())
	}
	f.web(repo, item)
}

// webHeaders sends what a tab sends with each call.
type webHeaders struct{ origin string }

func (h webHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Origin", h.origin)
	r.Header.Set("X-Wi-Client", "smoke-tab")
	return http.DefaultTransport.RoundTrip(r)
}

// webWatch follows the stream a tab opens for an item through wi web: it
// starts with where the change feed is, the unfinished jobs and the item's
// live content.
func (f *binaryFixture) webWatch(url, item string) {
	f.t.Helper()
	events := corev1connect.NewEventServiceClient(&http.Client{Transport: webHeaders{url}}, url)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stream, err := events.Watch(ctx, connect.NewRequest(&v1.WatchRequest{ItemId: item}))
	if err != nil {
		f.t.Fatal(err)
	}
	defer stream.Close()
	seen := map[string]bool{}
	for len(seen) < 3 && stream.Receive() {
		switch stream.Msg().Event.(type) {
		case *v1.WatchResponse_Changes:
			seen["changes"] = true
		case *v1.WatchResponse_Jobs:
			seen["jobs"] = stream.Msg().GetJobs().Snapshot || seen["jobs"]
		case *v1.WatchResponse_Content:
			seen["content"] = stream.Msg().GetContent().GetSnapshot() != nil || seen["content"]
		}
	}
	if !seen["changes"] || !seen["jobs"] || !seen["content"] {
		f.t.Fatalf("watch through wi web saw %v: %v", seen, stream.Err())
	}
}

func (f *binaryFixture) web(repo, item string) {
	f.t.Helper()
	log, err := os.Create(filepath.Join(f.root, "web.log"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer log.Close()
	cmd := exec.Command(f.wi, "web")
	cmd.Env = f.env
	cmd.Dir = f.root
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Signal(os.Interrupt); _ = cmd.Wait() }()
	pattern := regexp.MustCompile(`Serving (http://127\.0\.0\.1:\d+)`)
	url := ""
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(log.Name())
		match := pattern.FindStringSubmatch(string(data))
		if len(match) > 1 {
			url = match[1]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if url == "" {
		data, _ := os.ReadFile(log.Name())
		f.t.Fatalf("web did not start: %s", data)
	}
	curl := func(path string, body any) []byte {
		f.t.Helper()
		args := []string{"--fail", "--silent", "--show-error", "--max-time", "15"}
		if body != nil {
			data, _ := json.Marshal(body)
			args = append(args, "-H", "Origin: "+url, "-H", "Content-Type: application/json", "-H", "X-Wi-Client: smoke-tab", "--data", string(data))
		}
		args = append(args, url+path)
		command := exec.Command("curl", args...)
		command.Env = f.env
		out, err := command.CombinedOutput()
		if err != nil {
			f.t.Fatalf("curl %s: %v %s", path, err, out)
		}
		return out
	}
	for _, path := range []string{"/", "/items/" + item, "/settings/general", "/repositories/" + repo + "/settings/general"} {
		if !strings.Contains(strings.ToLower(string(curl(path, nil))), "<html") {
			f.t.Fatal("page missing HTML", path)
		}
	}
	if settings := curl("/wi.core.v1.AgentService/GetAgentSettings", map[string]string{"item_id": item}); !strings.Contains(string(settings), `"agent_profile"`) {
		f.t.Fatalf("item settings through wi web: %s", settings)
	}
	// The page calls the daemon's API through wi web, as a Connect client:
	// the dashboard, the conversation, and one stream for what changes.
	if list := curl("/wi.core.v1.ItemService/ListItems", map[string]any{"order": "LIST_ORDER_ATTENTION", "states": []string{"ITEM_STATE_ACTIVE", "ITEM_STATE_BACKLOG", "ITEM_STATE_CLOSED"}}); !strings.Contains(string(list), item) || !strings.Contains(string(list), `"section":"LIST_SECTION_`) {
		f.t.Fatalf("dashboard through wi web: %s", list)
	}
	if view := curl("/wi.core.v1.ViewService/GetItemView", map[string]string{"item_id": item}); !strings.Contains(string(view), item) {
		f.t.Fatalf("conversation through wi web: %s", view)
	}
	f.webWatch(url, item)
	if profiles := curl("/wi.core.v1.AgentProfileService/ListAgentProfiles", map[string]string{}); !strings.Contains(string(profiles), `"default_profile":"pi"`) {
		f.t.Fatalf("API through wi web: %s", profiles)
	}
	if repos := curl("/wi.core.v1.RepositoryService/ListRepositories", map[string]string{}); !strings.Contains(string(repos), repo) {
		f.t.Fatalf("repositories through wi web: %s", repos)
	}
	if setup := curl("/wi.core.v1.RepositoryService/GetCheckoutSetup", map[string]string{"repositoryId": repo}); !strings.Contains(string(setup), `"setup"`) {
		f.t.Fatalf("checkout setup through wi web: %s", setup)
	}
	curl("/wi.core.v1.ItemService/AddNote", map[string]string{"itemId": item, "text": "web RPC note"})
	curl("/wi.core.v1.ItemService/CreateItem", map[string]string{"repository_id": repo, "title": "Browser backlog", "description": "created through wi web", "request_id": "web-backlog-1"})
	// Sending from a tab starts this active, currently released item in the
	// daemon: the call answers with the job starting it.
	if sent := curl("/wi.core.v1.AgentService/SendMessage", map[string]string{"item_id": item, "text": "browser prompt", "delivery": "DELIVERY_PROMPT", "client_message_id": "web-message-1", "start_mode": "AGENT_MODE_HEADLESS"}); !strings.Contains(string(sent), `"job"`) {
		f.t.Fatalf("send to a released item: %s", sent)
	}
	f.historyReady(item, 2)
	f.idle(item)
	curl("/wi.core.v1.AgentService/UpdateAgentSettings", map[string]any{"item_id": item, "settings": map[string]string{"reasoning": "medium"}})
	f.idle(item)
	if view := curl("/wi.core.v1.ViewService/GetItemView", map[string]string{"item_id": item}); !strings.Contains(string(view), "Echo: browser prompt") {
		f.t.Fatalf("browser conversation: %s", view)
	}
	f.reviewWeb(item, url, curl)
	curl("/wi.core.v1.LifecycleService/CloseItem", map[string]any{"item_id": item, "resolution": "RESOLUTION_COMPLETED", "force": true})
}

// TestCLIDirectoryPlacementEndToEnd places an item on a profile of the
// directory test driver in worktree mode. Every process wi starts in the
// slot runs through the driver's exec: the agent, the run command and the
// checkout Git commands of commit and merge. The worktree is shared, so file
// access, status, snapshots and review capture run Git and file operations in
// the daemon on its host path. The item goes from creation through an agent's
// edit, capture, merge request and merge to close as a local item does.
func TestCLIDirectoryPlacementEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	directory := apitest.Command(t, "./internal/apitest/directory")
	f.run("daemon", "stop")
	configPath := filepath.Join(f.root, "config", "wi", "config.toml")
	file, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(file, "\n[slot_drivers.directory]\ncommand = [%q]\n", directory)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.run("daemon", "start")
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "placed", "--from", f.source, "--local")
	metadata := filepath.Join(f.root, "directory-slots")
	f.run("placement", "profile", "add", "test-directory", "--driver", "directory", "--set", "dir="+metadata)
	var doctor v1.CheckPlacementProfileResponse
	f.json(&doctor, "placement", "doctor", "test-directory")
	if doctor.Job.GetPlacementCheck() == nil || !doctor.Job.GetPlacementCheck().Ok {
		t.Fatal(doctor.String())
	}

	// The fake agent writes the file its prompt names, in its working directory.
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--title", "Directory work", "--place", "test-directory", "--start", "--agent-mode", "headless", "--prompt", "write file from-agent.txt")
	item := started.Item.Id
	f.historyReady(item, 2)
	f.idle(item)
	var shown v1.GetItemResponse
	f.json(&shown, "show", item)
	claim := shown.Item.Checkout.Claim
	placement := claim.GetPlacement()
	if placement.GetProfile() != "test-directory" || placement.GetDriver() != "directory" || placement.GetKind() != "host" || placement.GetIsolation() != "none" || placement.GetState() != "ready" || claim.GetHostPath() != claim.GetPath() {
		t.Fatal(shown.String())
	}
	if data, err := os.ReadFile(filepath.Join(claim.HostPath, "from-agent.txt")); err != nil || string(data) != "written by the agent\n" {
		t.Fatalf("agent edit: %q %v", data, err)
	}
	running, err := f.clients.Workspaces.RunCommand(t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: item, Command: "printf 'through slot driver\\n' > from-slot.txt", TimeoutSeconds: 10}))
	if err != nil {
		t.Fatal(err)
	}
	apitest.Wait(t, f.clients, running.Msg.Job)
	var captured v1.CaptureReviewRevisionResponse
	f.json(&captured, "review", "checkpoint", "--item", item, "--capture-id", "directory-capture")
	if captured.Revision == nil {
		t.Fatal(captured.String())
	}
	// The runtime's credential makes this an agent's merge request, not an
	// operator merge disguised as one.
	credentials, _ := filepath.Glob(filepath.Join(f.root, "state", "wi", "*", "items", item, "runtimes", "*", "credential"))
	if len(credentials) != 1 {
		t.Fatal(credentials)
	}
	request := exec.Command(f.wi, "merge", "--request", "--item", item, "--message", "Directory work", "--json")
	request.Env = append(append([]string(nil), f.env...), "WI_ITEM_CREDENTIAL_FILE="+credentials[0], "WI_ID="+item)
	request.Dir = f.root
	if out, err := request.CombinedOutput(); err != nil {
		t.Fatalf("request merge: %v %s", err, out)
	}
	var collected v1.CollectSlotsResponse
	f.json(&collected, "placement", "collect")
	if len(collected.Job.GetCollectSlots().GetDestroyed()) != 0 {
		t.Fatal("collected a claimed slot", collected.String())
	}
	f.idle(item)
	f.run("merge", "--item", item, "--local")
	for name, want := range map[string]string{"from-agent.txt": "written by the agent\n", "from-slot.txt": "through slot driver\n"} {
		check := exec.Command("git", "-C", claim.HostPath, "show", "main:"+name)
		check.Env = f.env
		if out, err := check.CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("merged %s: %v %q", name, err, out)
		}
	}

	// The agent and the run command ran through the driver.
	log, err := os.ReadFile(filepath.Join(metadata, apitest.DirectoryExecLog))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), f.driver) || !strings.Contains(string(log), "through slot driver") {
		t.Fatalf("driver exec log:\n%s", log)
	}

	// The run command and the merge reach the agent as notices, and a busy
	// agent refuses close: wait for both replies.
	f.historyReady(item, 6)
	f.idle(item)
	// Closing with --destroy destroys the slot instead of keeping it warm.
	f.run("close", item, "--resolution", "completed", "--destroy")
	f.json(&shown, "show", item)
	if shown.Item.State != v1.ItemState_ITEM_STATE_CLOSED || shown.Item.Checkout.Claim != nil {
		t.Fatal(shown.String())
	}
	entries, err := os.ReadDir(metadata)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("closed placement left slot %s", entry.Name())
		}
	}
}

// TestCLIDirectoryCloneEndToEnd places an item on a profile of the directory
// test driver in clone mode: the slot holds its own clone, seeded from a
// bundle, with no host worktree and no remote. A headless fake agent edits
// its checkout through the driver; files, uncommitted changes, commit,
// review capture, the agent's merge request and the owner's merge all reach
// the clone only through the slot, and commits cross to the store only as
// exports into the item's quarantine refs.
func TestCLIDirectoryCloneEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	directory := apitest.Command(t, "./internal/apitest/directory")
	f.run("daemon", "stop")
	configPath := filepath.Join(f.root, "config", "wi", "config.toml")
	file, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(file, "\n[slot_drivers.directory]\ncommand = [%q]\n", directory)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.run("daemon", "start")
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "cloned", "--from", f.source, "--local")
	metadata := filepath.Join(f.root, "clone-slots")
	f.run("placement", "profile", "add", "test-clone", "--driver", "directory", "--checkout-mode", "clone", "--set", "dir="+metadata)

	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--title", "Clone work", "--place", "test-clone", "--start", "--agent-mode", "headless", "--prompt", "write file from-agent.txt")
	item := started.Item.Id
	f.historyReady(item, 2)
	f.idle(item)
	var shown v1.GetItemResponse
	f.json(&shown, "show", item)
	claim := shown.Item.Checkout.Claim
	if claim.GetPlacement().GetCheckoutMode() != "clone" || claim.GetHostPath() != "" || filepath.Base(claim.GetPath()) != "checkout" {
		t.Fatal(shown.String())
	}
	// The agent wrote in its clone, which has no remote.
	if data, err := os.ReadFile(filepath.Join(claim.Path, "from-agent.txt")); err != nil || string(data) != "written by the agent\n" {
		t.Fatalf("agent edit: %q %v", data, err)
	}
	remotes := exec.Command("git", "-C", claim.Path, "remote")
	remotes.Env = f.env
	if out, err := remotes.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("clone remotes: %v %q", err, out)
	}
	// Files through the API read the slot.
	listed, err := f.clients.Workspaces.ListWorkspaceFiles(t.Context(), connect.NewRequest(&v1.ListWorkspaceFilesRequest{ItemId: item}))
	if err != nil || !strings.Contains(strings.Join(listed.Msg.Paths, " "), "from-agent.txt") {
		t.Fatal(listed, err)
	}
	running, err := f.clients.Workspaces.RunCommand(t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: item, Command: "printf 'through slot driver\\n' > from-slot.txt", TimeoutSeconds: 10}))
	if err != nil {
		t.Fatal(err)
	}
	apitest.Wait(t, f.clients, running.Msg.Job)
	var captured v1.CaptureReviewRevisionResponse
	f.json(&captured, "review", "checkpoint", "--item", item, "--capture-id", "clone-capture")
	if captured.Revision == nil {
		t.Fatal(captured.String())
	}
	changes, err := f.clients.Workspaces.GetUncommittedChanges(t.Context(), connect.NewRequest(&v1.GetUncommittedChangesRequest{ItemId: item}))
	if err != nil || changes.Msg.AsOf == nil || len(changes.Msg.Files) != 2 {
		t.Fatalf("changes: %v %v", changes, err)
	}
	credentials, _ := filepath.Glob(filepath.Join(f.root, "state", "wi", "*", "items", item, "runtimes", "*", "credential"))
	if len(credentials) != 1 {
		t.Fatal(credentials)
	}
	request := exec.Command(f.wi, "merge", "--request", "--item", item, "--message", "Clone work", "--json")
	request.Env = append(append([]string(nil), f.env...), "WI_ITEM_CREDENTIAL_FILE="+credentials[0], "WI_ID="+item)
	request.Dir = f.root
	if out, err := request.CombinedOutput(); err != nil {
		t.Fatalf("request merge: %v %s", err, out)
	}
	f.idle(item)
	f.run("merge", "--item", item, "--local")
	store, _ := filepath.Glob(filepath.Join(f.root, "data", "wi", "repositories", added.Repository.Id+"*"))
	if len(store) == 0 {
		t.Fatal("no store")
	}
	gitDir := store[0]
	if info, err := os.Stat(filepath.Join(gitDir, "git")); err == nil && info.IsDir() {
		gitDir = filepath.Join(gitDir, "git")
	}
	for name, want := range map[string]string{"from-agent.txt": "written by the agent\n", "from-slot.txt": "through slot driver\n"} {
		check := exec.Command("git", "--git-dir", gitDir, "show", "main:"+name)
		check.Env = f.env
		if out, err := check.CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("merged %s: %v %q", name, err, out)
		}
	}
	// The merged branch was imported into the clone.
	slotHead := exec.Command("git", "-C", claim.Path, "status", "--porcelain")
	slotHead.Env = f.env
	if out, err := slotHead.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("clone after merge: %v %q", err, out)
	}
	log, err := os.ReadFile(filepath.Join(metadata, apitest.DirectoryExecLog))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{f.driver, "through slot driver", "internal-slot-files", "bundle unbundle"} {
		if !strings.Contains(string(log), want) {
			t.Fatalf("driver exec log lacks %q:\n%s", want, log)
		}
	}
	f.historyReady(item, 6)
	f.idle(item)
	f.run("close", item, "--resolution", "completed", "--destroy")
	f.json(&shown, "show", item)
	if shown.Item.State != v1.ItemState_ITEM_STATE_CLOSED || shown.Item.Checkout.Claim != nil {
		t.Fatal(shown.String())
	}
	if _, err := os.Stat(claim.Path); !os.IsNotExist(err) {
		t.Fatalf("closed clone slot remains: %v", err)
	}
}

// relayedPlacement registers the directory slot driver as relayed, and a
// clone placement profile "test-relayed" on it, and adds a repository. It
// returns the repository and the directory of the slots' metadata.
func (f *binaryFixture) relayedPlacement() (string, string) {
	t := f.t
	t.Helper()
	directory := apitest.Command(t, "./internal/apitest/directory")
	f.run("daemon", "stop")
	configPath := filepath.Join(f.root, "config", "wi", "config.toml")
	file, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(file, "\n[slot_drivers.relayed]\ncommand = [%q, %q]\n", directory, apitest.DirectoryRelayed)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.run("daemon", "start")
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "relayed", "--from", f.source, "--local")
	// Unix socket addresses are short: the slot's sockets need a short root.
	short, err := os.MkdirTemp("/tmp", "wr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	metadata := filepath.Join(short, "s")
	f.run("placement", "profile", "add", "test-relayed", "--driver", "relayed", "--checkout-mode", "clone", "--set", "dir="+metadata)
	return added.Repository.Id, metadata
}

// A relayed agent, TUI or headless, may report its turn ended before its
// reply reaches the conversation, as Claude's Stop hook may: the item that
// messaged it still hears of the reply, not that the turn gave none.
func TestCLIRelayedReplyNoticeEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLIRelayedReplyNotice(t, mode) })
	}
}

func testCLIRelayedReplyNotice(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixture(t)
	repo, _ := f.relayedPlacement()
	var asker, answerer v1.CreateAndStartItemResponse
	f.json(&asker, "new", "--repo", repo, "--title", "Asker", "--start", "--agent-mode", "headless", "--prompt", "hello")
	f.json(&answerer, "new", "--repo", repo, "--title", "Late answerer", "--place", "test-relayed", "--start", "--agent-mode", mode, "--prompt", "hello")
	for _, item := range []string{asker.Item.Id, answerer.Item.Id} {
		f.historyReady(item, 2)
		f.idle(item)
	}
	if _, err := f.clients.Items.GrantAccess(t.Context(), connect.NewRequest(&v1.GrantAccessRequest{Subject: "item:" + asker.Item.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: answerer.Item.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})); err != nil {
		t.Fatal(err)
	}
	// The asker's wi sends it, as the asker's agent would.
	running, err := f.clients.Workspaces.RunCommand(t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: asker.Item.Id, Command: "wi send " + answerer.Item.Id + " 'late reply please'", TimeoutSeconds: 30}))
	if err != nil {
		t.Fatal(err)
	}
	if job := apitest.Wait(t, f.clients, running.Msg.Job); job.GetCommand().GetExitCode() != 0 {
		t.Fatalf("wi send as the asker: %v", job)
	}
	notice := ""
	for deadline := time.Now().Add(apitest.AgentWait); notice == ""; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no notice of the relayed turn")
		}
		history, err := f.clients.Agents.GetHistory(t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: asker.Item.Id}))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range history.Msg.Messages {
			var text strings.Builder
			for _, part := range m.Parts {
				text.WriteString(part.GetText())
			}
			if m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.Contains(text.String(), "finished its turn") && strings.Contains(text.String(), answerer.Item.Id) {
				notice = text.String()
			}
		}
	}
	if !strings.Contains(notice, "Its last reply:") || !strings.Contains(notice, "late reply please") || strings.Contains(notice, "did not reply") {
		t.Fatalf("the notice of the relayed turn: %s", notice)
	}
	f.idle(asker.Item.Id)
	f.idle(answerer.Item.Id)
}

// TestCLIRelayedEndToEnd places an item on a slot driver that shares no
// sockets with the host: the agent's driver runs in the slot under a slot
// agent, edits its clone, and its conversation comes back to the host; a
// command's wi reaches the daemon as the item through the relayed socket.
func TestCLIRelayedEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	repo, metadata := f.relayedPlacement()

	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", repo, "--title", "Relayed work", "--place", "test-relayed", "--start", "--agent-mode", "headless", "--prompt", "write file from-agent.txt")
	item := started.Item.Id
	f.historyReady(item, 2)
	f.idle(item)
	var shown v1.GetItemResponse
	f.json(&shown, "show", item)
	claim := shown.Item.Checkout.Claim
	if claim.GetPlacement().GetTransport() != "relayed" || claim.GetPlacement().GetCheckoutMode() != "clone" {
		t.Fatal(shown.String())
	}
	if data, err := os.ReadFile(filepath.Join(claim.Path, "from-agent.txt")); err != nil || string(data) != "written by the agent\n" {
		t.Fatalf("agent edit: %q %v", data, err)
	}
	running, err := f.clients.Workspaces.RunCommand(t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: item, Command: "wi show --json", TimeoutSeconds: 30}))
	if err != nil {
		t.Fatal(err)
	}
	job := apitest.Wait(t, f.clients, running.Msg.Job)
	if job.GetCommand().GetExitCode() != 0 || !strings.Contains(job.LogTail, item) {
		t.Fatalf("wi in the slot: %v", job)
	}
	log, err := os.ReadFile(filepath.Join(metadata, apitest.DirectoryExecLog))
	if err != nil || !strings.Contains(string(log), "internal-slot-agent") {
		t.Fatalf("no slot agent ran: %v\n%s", err, log)
	}
	// The agent hears of the command, through its relayed control socket.
	f.historyReady(item, 4)
	f.idle(item)
	// An answer that comes at once, from an agent the message starts, is
	// what --wait prints: the turn settles only after the host has it.
	for i := range 5 {
		f.run("agent", "runtime", "stop", "--item", item)
		message := fmt.Sprintf("quick %d", i)
		if out := string(f.run("send", item, "--wait", message)); !strings.Contains(out, "Echo: "+message) {
			t.Fatalf("send --wait printed %q", out)
		}
	}
}

// A profile's environment (wi env --place) reaches the commands of items a
// template places with it, and survives the profile being put again; a
// template's named environment applies over the repository's default.
func TestCLIPlacementEnvironmentEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "placed-env", "--from", f.source, "--local")
	f.run("placement", "profile", "add", "reviewer")
	if out := string(f.run("env", "set", "--place", "reviewer", "GH_CONFIG_DIR=/bot/gh", "EMPTY=")); strings.Contains(out, "/bot/gh") || !strings.Contains(out, "GH_CONFIG_DIR=[redacted]") {
		t.Fatalf("set --place prints the value:\n%s", out)
	}
	f.run("placement", "profile", "put", "reviewer", "--label", "Reviews", "--warm-limit", "2")
	if out := string(f.run("env", "show", "--place", "reviewer")); !strings.Contains(out, "GH_CONFIG_DIR=[redacted]") {
		t.Fatalf("placement environment:\n%s", out)
	}
	f.run("env", "set", "--repo", added.Repository.Id, "STAGE=dev", "PORT=1")
	f.run("env", "create", "review", "--repo", added.Repository.Id, "--description", "reviews")
	f.run("env", "set", "--env", "review", "--repo", added.Repository.Id, "STAGE=review")
	if out := string(f.run("env", "list", "--repo", added.Repository.Id)); !strings.Contains(out, "review — reviews") || !strings.Contains(out, "variables: STAGE") {
		t.Fatalf("env list:\n%s", out)
	}
	var listed v1.ListPlacementProfilesResponse
	f.json(&listed, "placement", "profile", "list")
	found := false
	for _, p := range listed.Profiles {
		if p.Name == "reviewer" {
			found = p.Environment["GH_CONFIG_DIR"] == "/bot/gh" && len(p.Environment) == 2 && p.GetWarmLimit() == 2 && p.WarmLimit != nil
		}
	}
	if !found {
		t.Fatal(listed.String())
	}
	template := filepath.Join(f.root, "review.md")
	if err := os.WriteFile(template, []byte("---\ntitle: Placed review\nplacement: reviewer\nenvironment: review\n---\nReview.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.run("prompt", "add", "placed-review", "--file", template)
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--prompt-template", "placed-review", "--start", "--agent-mode", "headless")
	item := started.Item.Id
	f.idle(item)
	var shown v1.GetItemResponse
	f.json(&shown, "show", item)
	if shown.Item.Checkout.Claim.GetPlacement().GetProfile() != "reviewer" || shown.Item.Environment != "review" {
		t.Fatal(shown.String())
	}
	if out := string(f.run("show", item)); !strings.Contains(out, "Environment: review (chosen by user:operator)") {
		t.Fatalf("show:\n%s", out)
	}
	if out := string(f.run("events", item)); !strings.Contains(out, "environment.delivered") {
		t.Fatalf("events:\n%s", out)
	}
	running, err := f.clients.Workspaces.RunCommand(t.Context(), connect.NewRequest(&v1.RunCommandRequest{ItemId: item, Command: `echo "gh=$GH_CONFIG_DIR stage=$STAGE port=$PORT"`, TimeoutSeconds: 10}))
	if err != nil {
		t.Fatal(err)
	}
	if job := apitest.Wait(t, f.clients, running.Msg.Job); !strings.Contains(job.LogTail, "gh=/bot/gh stage=review port=1") {
		t.Fatal(job.String())
	}
}

// Secrets are set from standard input and listed without values; a
// profile's environment gives their values to the agents it places, TUI or
// headless, and nothing the CLI shows, nor the tmux session, holds one.
func TestCLISecretsEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLISecrets(t, mode) })
	}
}

func testCLISecrets(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixture(t)
	value := fmt.Sprintf("sk-ant-oat01-e2e-%s-%d", mode, time.Now().UnixNano())
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "secrets", "--from", f.source, "--local")
	f.run("placement", "profile", "add", "keyed")
	f.run("env", "set", "--place", "keyed", "LOGIN_TOKEN", "--secret", "login")
	var listed v1.ListPlacementProfilesResponse
	f.json(&listed, "placement", "profile", "list")
	if !strings.Contains(listed.String(), "LOGIN_TOKEN") || !strings.Contains(string(f.run("placement", "profile", "list")), "login") {
		t.Fatal(listed.String())
	}
	// A value never comes from the command line.
	if out, err := f.command("secret", "set", "login", value); err == nil {
		t.Fatalf("set from argv: %s", out)
	}
	// Without its secret, the item's agent does not start, and says which.
	if out, err := f.command("new", "--repo", added.Repository.Id, "--title", "early", "--place", "keyed", "--start", "--agent-mode", mode); err == nil || !strings.Contains(string(out), "login") {
		t.Fatalf("start without the secret: %v\n%s", err, out)
	}

	set := exec.Command(f.wi, "secret", "set", "login")
	set.Env, set.Dir, set.Stdin = f.env, f.root, strings.NewReader(value+"\n")
	if out, err := set.CombinedOutput(); err != nil || strings.Contains(string(out), value) {
		t.Fatalf("set: %v\n%s", err, out)
	}
	if out := string(f.run("secret", "list")); !strings.Contains(out, "login") || strings.Contains(out, value) {
		t.Fatalf("list:\n%s", out)
	}
	var secrets v1.ListSecretsResponse
	f.json(&secrets, "secret", "list")
	if len(secrets.Secrets) != 1 || secrets.Secrets[0].Name != "login" || secrets.Secrets[0].SetAt == nil {
		t.Fatal(secrets.String())
	}

	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--title", "keyed", "--place", "keyed", "--start", "--agent-mode", mode, "--prompt", "run command env")
	item := started.Item.Id
	f.historyReady(item, 2)
	f.idle(item)
	history, err := f.clients.Agents.GetHistory(t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: item}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(history.Msg.String(), "LOGIN_TOKEN="+value) {
		t.Fatalf("the agent's environment lacks the secret:\n%s", history.Msg.String())
	}
	for _, args := range [][]string{{"show", item, "--json"}, {"events", item, "--json"}, {"agent", "status", "--item", item, "--json"}, {"placement", "profile", "list", "--json"}} {
		if out := string(f.run(args...)); strings.Contains(out, value) {
			t.Fatalf("wi %v shows the value:\n%s", args, out)
		}
	}
	if mode == "tui" {
		socket := filepath.Join(f.root, "tmux", fmt.Sprintf("tmux-%d", os.Getuid()), "default")
		for _, args := range [][]string{{"show-environment", "-g"}, {"list-sessions", "-F", "#{session_name}"}} {
			cmd := exec.Command("tmux", append([]string{"-S", socket}, args...)...)
			cmd.Env = f.env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("tmux %v: %v %s", args, err, out)
			}
			if strings.Contains(string(out), value) {
				t.Fatalf("tmux %v holds the value", args)
			}
			if args[0] == "list-sessions" {
				for _, session := range strings.Fields(string(out)) {
					show := exec.Command("tmux", "-S", socket, "show-environment", "-t", session)
					show.Env = f.env
					env, _ := show.CombinedOutput()
					if strings.Contains(string(env), value) {
						t.Fatalf("tmux session %s holds the value", session)
					}
				}
			}
		}
	}
	// Runtime logs and the daemon's records hold no value either.
	_ = filepath.WalkDir(f.root, func(p string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !entry.Type().IsRegular() || strings.Contains(p, string(filepath.Separator)+"sessions"+string(filepath.Separator)) || strings.Contains(p, string(filepath.Separator)+"secrets"+string(filepath.Separator)) {
			return nil
		}
		if data, err := os.ReadFile(p); err == nil && strings.Contains(string(data), value) {
			t.Errorf("%s holds the value", p)
		}
		return nil
	})
	f.run("secret", "delete", "login")
	if out := string(f.run("secret", "list")); !strings.Contains(out, "no secrets") {
		t.Fatalf("after delete:\n%s", out)
	}
}

// A repository variable can refer to a stored secret: list shows the
// reference, an agent's start fails with its name until it is set, and then
// the agent gets the value, which nothing the CLI shows, nor the tmux
// session, holds.
func TestCLIRepositorySecretEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLIRepositorySecret(t, mode) })
	}
}

func testCLIRepositorySecret(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixture(t)
	value := fmt.Sprintf("ghp-e2e-repository-%s-%d", mode, time.Now().UnixNano())
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "envsecret", "--from", f.source, "--local")
	repo := added.Repository.Id
	if out := string(f.run("env", "set", "--repo", repo, "PLAIN=visible")); strings.Contains(out, "visible") || !strings.Contains(out, "PLAIN=[redacted]") {
		t.Fatalf("set prints the value:\n%s", out)
	}
	f.run("env", "set", "--repo", repo, "GH_TOKEN", "--secret", "github")
	if out, err := f.command("env", "set", "--repo", repo, "A=1", "--secret", "github"); err == nil {
		t.Fatalf("--secret with KEY=VALUE accepted:\n%s", out)
	}
	if out := string(f.run("env", "show", "--repo", repo)); !strings.Contains(out, "GH_TOKEN -> secret github") || !strings.Contains(out, "PLAIN=[redacted]") {
		t.Fatalf("list:\n%s", out)
	}
	var environment v1.GetEnvironmentResponse
	f.json(&environment, "env", "show", "--repo", repo, "--show-values")
	if len(environment.Variables) != 2 || environment.Variables[1].Secret != "github" || environment.Variables[1].Value != "" {
		t.Fatal(environment.String())
	}
	if out, err := f.command("new", "--repo", repo, "--title", "early", "--start", "--agent-mode", mode); err == nil || !strings.Contains(string(out), "GH_TOKEN") || !strings.Contains(string(out), "github") {
		t.Fatalf("start without the secret: %v\n%s", err, out)
	}
	set := exec.Command(f.wi, "secret", "set", "github")
	set.Env, set.Dir, set.Stdin = f.env, f.root, strings.NewReader(value+"\n")
	if out, err := set.CombinedOutput(); err != nil {
		t.Fatalf("set: %v\n%s", err, out)
	}
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", repo, "--title", "keyed", "--start", "--agent-mode", mode, "--prompt", "run command env")
	item := started.Item.Id
	f.historyReady(item, 2)
	f.idle(item)
	history, err := f.clients.Agents.GetHistory(t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: item}))
	if err != nil {
		t.Fatal(err)
	}
	if text := history.Msg.String(); !strings.Contains(text, "GH_TOKEN="+value) || !strings.Contains(text, "PLAIN=visible") {
		t.Fatalf("the agent's environment lacks the variables:\n%s", text)
	}
	for _, args := range [][]string{{"show", item, "--json"}, {"events", item, "--json"}, {"env", "show", "--repo", repo, "--show-values", "--json"}} {
		if out := string(f.run(args...)); strings.Contains(out, value) {
			t.Fatalf("wi %v shows the value:\n%s", args, out)
		}
	}
	if mode == "tui" {
		socket := filepath.Join(f.root, "tmux", fmt.Sprintf("tmux-%d", os.Getuid()), "default")
		list := exec.Command("tmux", "-S", socket, "list-sessions", "-F", "#{session_name}")
		list.Env = f.env
		out, err := list.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux list-sessions: %v %s", err, out)
		}
		for _, session := range append(strings.Fields(string(out)), "-g") {
			args := []string{"-S", socket, "show-environment", "-t", session}
			if session == "-g" {
				args = []string{"-S", socket, "show-environment", "-g"}
			}
			show := exec.Command("tmux", args...)
			show.Env = f.env
			env, _ := show.CombinedOutput()
			if strings.Contains(string(env), value) || strings.Contains(string(env), "GH_TOKEN=") {
				t.Fatalf("tmux %s holds the secret:\n%s", session, env)
			}
		}
	}
	_ = filepath.WalkDir(f.root, func(p string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !entry.Type().IsRegular() || strings.Contains(p, string(filepath.Separator)+"sessions"+string(filepath.Separator)) || strings.Contains(p, string(filepath.Separator)+"secrets"+string(filepath.Separator)) {
			return nil
		}
		if data, err := os.ReadFile(p); err == nil && strings.Contains(string(data), value) {
			t.Errorf("%s holds the value", p)
		}
		return nil
	})
}

// Two Claude accounts each run an agent on the host, TUI or headless: a
// token given on standard input reaches only its account's agent, with a
// configuration directory of the account's own, and nothing the CLI shows,
// nor the tmux server, holds one. An agent whose account has no credential
// on its placement does not start, and the error names the command to run.
func TestCLIAccountsEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLIAccounts(t, mode) })
	}
}

func testCLIAccounts(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixtureWith(t, true)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "accounts", "--from", f.source, "--local")
	values := map[string]string{}
	for _, name := range []string{"second", "third"} {
		values[name] = fmt.Sprintf("sk-ant-oat01-e2e-%s-%s-%d", mode, name, time.Now().UnixNano())
		f.run("account", "add", "claude/"+name)
		f.run("agent", "profile", "put", "claude-"+name, "--driver", "claude", "--account", "claude/"+name)
	}
	// A token never comes from the command line.
	if out, err := f.command("account", "login", "claude/second", "--place", "local", values["second"]); err == nil {
		t.Fatalf("login from argv: %s", out)
	}
	if out, err := f.command("new", "--repo", added.Repository.Id, "--title", "early", "--agent", "claude-second", "--start", "--agent-mode", mode); err == nil || !strings.Contains(string(out), "wi account login claude/second --place local") {
		t.Fatalf("start without a credential: %v\n%s", err, out)
	}
	for _, name := range []string{"second", "third"} {
		login := exec.Command(f.wi, "account", "login", "claude/"+name, "--place", "local")
		login.Env, login.Dir, login.Stdin = f.env, f.root, strings.NewReader(values[name]+"\n")
		if out, err := login.CombinedOutput(); err != nil || strings.Contains(string(out), values[name]) {
			t.Fatalf("login: %v\n%s", err, out)
		}
	}
	if out := string(f.run("account", "list")); !strings.Contains(out, "claude/second") || !strings.Contains(out, "acct-claude-third-local") || !strings.Contains(out, "profiles claude-second") {
		t.Fatalf("list:\n%s", out)
	}
	var accounts v1.ListAccountsResponse
	f.json(&accounts, "account", "list")
	if len(accounts.Accounts) != 2 || !accounts.Accounts[0].Credentials[0].SecretSet {
		t.Fatal(accounts.String())
	}
	// An account a profile names is not removed.
	if out, err := f.command("account", "remove", "claude/second"); err == nil || !strings.Contains(string(out), "claude-second") {
		t.Fatalf("remove an account in use: %v\n%s", err, out)
	}

	items := map[string]string{}
	for _, name := range []string{"second", "third"} {
		var started v1.CreateAndStartItemResponse
		f.json(&started, "new", "--repo", added.Repository.Id, "--title", "on "+name, "--agent", "claude-"+name, "--start", "--agent-mode", mode, "--prompt", "run command env")
		items[name] = started.Item.Id
	}
	for name, item := range items {
		f.historyReady(item, 2)
		f.idle(item)
		history, err := f.clients.Agents.GetHistory(t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: item}))
		if err != nil {
			t.Fatal(err)
		}
		text := history.Msg.String()
		dir := filepath.Join(f.root, "state", "wi")
		if !strings.Contains(text, "CLAUDE_CODE_OAUTH_TOKEN="+values[name]) || !strings.Contains(text, "CLAUDE_CONFIG_DIR="+dir) || !strings.Contains(text, filepath.Join("accounts", "claude", name)) {
			t.Fatalf("account %s's agent environment:\n%s", name, text)
		}
		for other, value := range values {
			if other != name && strings.Contains(text, value) {
				t.Fatalf("account %s's agent has %s's token", name, other)
			}
		}
		for _, args := range [][]string{{"show", item, "--json"}, {"events", item, "--json"}, {"agent", "status", "--item", item, "--json"}, {"account", "list", "--json"}, {"agent", "profile", "list", "--json"}} {
			out := string(f.run(args...))
			for _, value := range values {
				if strings.Contains(out, value) {
					t.Fatalf("wi %v shows a token:\n%s", args, out)
				}
			}
		}
	}
	if mode == "tui" {
		socket := filepath.Join(f.root, "tmux", fmt.Sprintf("tmux-%d", os.Getuid()), "default")
		dump := []string{}
		for _, args := range [][]string{{"show-environment", "-g"}, {"list-sessions", "-F", "#{session_name}"}, {"list-panes", "-a", "-F", "#{pane_start_command}"}} {
			cmd := exec.Command("tmux", append([]string{"-S", socket}, args...)...)
			cmd.Env = f.env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("tmux %v: %v %s", args, err, out)
			}
			dump = append(dump, string(out))
			if args[0] == "list-sessions" {
				for _, session := range strings.Fields(string(out)) {
					show := exec.Command("tmux", "-S", socket, "show-environment", "-t", session)
					show.Env = f.env
					env, _ := show.CombinedOutput()
					dump = append(dump, string(env))
				}
			}
		}
		for _, value := range values {
			if strings.Contains(strings.Join(dump, "\n"), value) {
				t.Fatal("tmux holds a token")
			}
		}
	}
	// Runtime logs and the daemon's records hold no token either.
	_ = filepath.WalkDir(f.root, func(p string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !entry.Type().IsRegular() || strings.Contains(p, string(filepath.Separator)+"sessions"+string(filepath.Separator)) || strings.Contains(p, string(filepath.Separator)+"secrets"+string(filepath.Separator)) {
			return nil
		}
		if data, err := os.ReadFile(p); err == nil {
			for _, value := range values {
				if strings.Contains(string(data), value) {
					t.Errorf("%s holds a token", p)
				}
			}
		}
		return nil
	})
	for _, item := range items {
		f.run("agent", "runtime", "stop", "--item", item)
	}
	f.run("account", "logout", "claude/third", "--place", "local")
	if out := string(f.run("secret", "list")); strings.Contains(out, "acct-claude-third-local") || !strings.Contains(out, "acct-claude-second-local") {
		t.Fatalf("secrets after logout:\n%s", out)
	}
}

// Pi on an API-key account and on a ChatGPT login, TUI or headless: the key
// reaches only its agent's environment in its provider's variable; the
// login is made once by running Pi's own sign-in (here a stand-in pi on
// PATH) in a private temporary directory the CLI removes, then kept by the
// daemon, and the agent is told its path, never its content. Pi's agent
// directory is the account's own.
func TestCLIPiAccountsEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLIPiAccounts(t, mode) })
	}
}

func testCLIPiAccounts(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixtureWith(t, true)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "pi-accounts", "--from", f.source, "--local")
	key := fmt.Sprintf("sk-proj-e2e-%s-%d", mode, time.Now().UnixNano())
	refresh := fmt.Sprintf("rt-e2e-%s-%d", mode, time.Now().UnixNano())

	// A stand-in for Pi's device-code sign-in: it saves a ChatGPT login in
	// the agent directory it is given, and says where it saved it.
	bin := t.TempDir()
	trace := filepath.Join(t.TempDir(), "pi-login")
	script := "#!/bin/sh\n[ \"$*\" = \"auth login openai-codex --no-browser\" ] || exit 9\necho \"$PI_CODING_AGENT_DIR\" > " + trace + "\nprintf '%s' '{\"openai-codex\":{\"type\":\"oauth\",\"refresh\":\"" + refresh + "\",\"access\":\"at\",\"expires\":1}}' > \"$PI_CODING_AGENT_DIR/auth.json\"\necho 'Enter code ABCD-EFGH at the verification page'\n"
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	env := append([]string(nil), f.env...)
	for i, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			env[i] = "PATH=" + bin + string(os.PathListSeparator) + strings.TrimPrefix(entry, "PATH=")
		}
	}

	f.run("account", "add", "openai-api/api")
	f.run("account", "add", "chatgpt/work")
	f.run("agent", "profile", "put", "pi-api", "--driver", "pi", "--account", "openai-api/api")
	f.run("agent", "profile", "put", "pi-work", "--driver", "pi", "--account", "chatgpt/work")
	if out, err := f.command("agent", "profile", "put", "pi-claude", "--driver", "pi", "--account", "claude/x"); err == nil {
		t.Fatalf("a Pi profile named a Claude account: %s", out)
	}
	login := exec.Command(f.wi, "account", "login", "openai-api/api", "--place", "local")
	login.Env, login.Dir, login.Stdin = env, f.root, strings.NewReader(key+"\n")
	if out, err := login.CombinedOutput(); err != nil || strings.Contains(string(out), key) {
		t.Fatalf("API key login: %v\n%s", err, out)
	}
	if out, err := f.command("new", "--repo", added.Repository.Id, "--title", "early", "--agent", "pi-work", "--start", "--agent-mode", mode); err == nil || !strings.Contains(string(out), "wi account login chatgpt/work --place local") {
		t.Fatalf("start before signing in: %v\n%s", err, out)
	}
	login = exec.Command(f.wi, "account", "login", "chatgpt/work", "--place", "local", "--login")
	login.Env, login.Dir = env, f.root
	out, err := login.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ABCD-EFGH") || strings.Contains(string(out), refresh) {
		t.Fatalf("ChatGPT login: %v\n%s", err, out)
	}
	used, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strings.TrimSpace(string(used))); !os.IsNotExist(err) {
		t.Fatalf("the sign-in's temporary directory %s outlived it: %v", used, err)
	}
	var accounts v1.ListAccountsResponse
	f.json(&accounts, "account", "list")
	loginDir := ""
	for _, account := range accounts.Accounts {
		// The sign-in wi ran is Pi's, so the login is Pi's own.
		if account.Name == "chatgpt/work" && len(account.Credentials) == 1 && account.Credentials[0].LoginSet && account.Credentials[0].Driver == "pi" {
			loginDir = account.Credentials[0].LoginDir
		}
	}
	suffix := filepath.Join("logins", "local", "chatgpt", "work", "pi")
	if !strings.HasPrefix(loginDir, filepath.Join(f.root, "state", "wi")+string(filepath.Separator)) || !strings.HasSuffix(loginDir, string(filepath.Separator)+suffix) {
		t.Fatal(accounts.String())
	}
	stateRoot := strings.TrimSuffix(loginDir, string(filepath.Separator)+suffix)
	if out := string(f.run("account", "list")); !strings.Contains(out, "login "+loginDir) {
		t.Fatalf("list:\n%s", out)
	}

	items := map[string]string{}
	for _, profile := range []string{"pi-api", "pi-work"} {
		var started v1.CreateAndStartItemResponse
		f.json(&started, "new", "--repo", added.Repository.Id, "--title", "on "+profile, "--agent", profile, "--start", "--agent-mode", mode, "--prompt", "run command env")
		items[profile] = started.Item.Id
	}
	for profile, item := range items {
		f.historyReady(item, 2)
		f.idle(item)
		history, err := f.clients.Agents.GetHistory(t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: item}))
		if err != nil {
			t.Fatal(err)
		}
		text := history.Msg.String()
		switch profile {
		case "pi-api":
			if !strings.Contains(text, "OPENAI_API_KEY="+key) || !strings.Contains(text, "PI_CODING_AGENT_DIR="+filepath.Join(stateRoot, "accounts", "openai-api", "api", "pi")) || strings.Contains(text, "WI_ACCOUNT_LOGIN=") {
				t.Fatalf("API-key agent environment:\n%s", text)
			}
		case "pi-work":
			if strings.Contains(text, key) || !strings.Contains(text, "WI_ACCOUNT_LOGIN="+filepath.Join(loginDir, "auth.json")) || !strings.Contains(text, "PI_CODING_AGENT_DIR="+filepath.Join(stateRoot, "accounts", "chatgpt", "work", "pi")) {
				t.Fatalf("ChatGPT agent environment:\n%s", text)
			}
		}
		for _, args := range [][]string{{"show", item, "--json"}, {"events", item, "--json"}, {"agent", "status", "--item", item, "--json"}, {"account", "list", "--json"}} {
			out := string(f.run(args...))
			if strings.Contains(out, key) || strings.Contains(out, refresh) {
				t.Fatalf("wi %v shows a credential:\n%s", args, out)
			}
		}
	}
	// Only the secret store and the login directory hold a credential.
	_ = filepath.WalkDir(f.root, func(p string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !entry.Type().IsRegular() || strings.Contains(p, string(filepath.Separator)+"sessions"+string(filepath.Separator)) || strings.Contains(p, string(filepath.Separator)+"secrets"+string(filepath.Separator)) || strings.HasPrefix(p, loginDir+string(filepath.Separator)) {
			return nil
		}
		if data, err := os.ReadFile(p); err == nil && (strings.Contains(string(data), key) || strings.Contains(string(data), refresh)) {
			t.Errorf("%s holds a credential", p)
		}
		return nil
	})
	for _, item := range items {
		f.run("agent", "runtime", "stop", "--item", item)
	}
	f.run("account", "logout", "chatgpt/work", "--place", "local")
	if _, err := os.Stat(loginDir); !os.IsNotExist(err) {
		t.Fatalf("the login outlived logout: %v", err)
	}
}

// What an agent's turns use is counted once, through restarts of the agent
// and of the daemon and a rebuild, and shown with what its item delegated.
func TestCLITokenUsageEndToEnd(t *testing.T) {
	for _, mode := range []string{"headless", "tui"} {
		t.Run(mode, func(t *testing.T) { testCLITokenUsage(t, mode) })
	}
}

func testCLITokenUsage(t *testing.T, mode string) {
	if mode == "tui" {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux unavailable")
		}
	}
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "usage", "--from", f.source, "--local")
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--title", "Counted", "--start", "--agent-mode", mode, "--prompt", "one")
	item := started.Item.Id
	f.historyReady(item, 2)
	f.idle(item)
	// Each answer of the test agent uses 100 tokens in, 1000 cached and 10
	// out, at a cost of $0.002 by its own reckoning.
	counted := func(requests int64) *v1.ItemTokenUsage {
		t.Helper()
		deadline := time.Now().Add(apitest.AgentWait)
		for {
			var shown v1.GetItemResponse
			f.json(&shown, "show", item)
			own := shown.Usage.GetOwn()
			if own.GetRequests() == requests {
				if own.InputTokens != 100*requests || own.CacheReadTokens != 1000*requests || own.OutputTokens != 10*requests || own.AmountMicroUsd != 2000*requests || own.EstimatedMicroUsd != own.AmountMicroUsd {
					t.Fatalf("usage of %d requests: %v", requests, own)
				}
				return shown.Usage
			}
			if own.GetRequests() > requests || time.Now().After(deadline) {
				t.Fatalf("want %d requests: %v", requests, shown.Usage)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	counted(1)
	f.run("agent", "runtime", "stop", "--item", item)
	f.run("resume", item, "--agent-mode", mode)
	f.idle(item)
	f.run("send", item, "two")
	f.historyReady(item, 4)
	f.idle(item)
	counted(2)
	f.run("daemon", "stop")
	f.run("daemon", "start")
	counted(2)
	if out := string(f.run("usage", "rebuild")); !strings.Contains(out, "Counted 2 requests in 1 files of 1 items.") {
		t.Fatalf("rebuild: %s", out)
	}
	counted(2)

	var child v1.CreateItemResponse
	f.json(&child, "new", "--repo", added.Repository.Id, "--title", "Delegated")
	owner := "item:" + item
	if _, err := f.clients.Items.UpdateItem(t.Context(), connect.NewRequest(&v1.UpdateItemRequest{ItemId: child.Item.Id, ExpectedRevision: child.Item.Revision, Owner: owner})); err != nil {
		t.Fatal(err)
	}
	f.run("start", child.Item.Id, "--agent-mode", mode, "--prompt", "three")
	f.historyReady(child.Item.Id, 2)
	f.idle(child.Item.Id)
	deadline := time.Now().Add(apitest.AgentWait)
	for counted(2).Delegated.GetRequests() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("the delegation's usage was not counted")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if out := string(f.run("show", item)); !strings.Contains(out, "Usage: 200 in, 2k cached, 20 out, ≈ <$0.01 (+ 1 delegation ≈ <$0.01)\n") {
		t.Fatalf("show: %s", out)
	}
	if out := string(f.run("usage", "item", item, "--tree")); !strings.Contains(out, "test-model") || !strings.Contains(out, "Delegations (1)") || !strings.Contains(out, child.Item.Id+"  Delegated") {
		t.Fatalf("usage item: %s", out)
	}
	var stats v1.QueryTokenUsageResponse
	f.json(&stats, "usage", "stats", "--by", "item,model", "--repo", "usage", "--top", "1")
	if len(stats.Rows) != 1 || stats.RowCount != 2 || stats.Rows[0].Keys[0].Value != item || stats.Total.Requests != 3 || stats.Total.InputTokens != 300 {
		t.Fatalf("stats: %v", &stats)
	}
	if out := string(f.run("usage", "stats", "--by", "day")); !strings.Contains(out, time.Now().Format(time.DateOnly)) || !strings.Contains(out, "Total") {
		t.Fatalf("stats: %s", out)
	}

	// Nobody sets prices: they are the build's until the daemon syncs them.
	if out := string(f.run("usage", "prices")); !strings.Contains(out, "claude/claude-opus-5-5") || !strings.Contains(out, "Not synced yet") {
		t.Fatalf("prices: %s", out)
	}
	if out, err := f.command("usage", "prices", "set", "test/test-model", "--input", "10", "--output", "100"); err == nil {
		t.Fatalf("a price was set: %s", out)
	}
	catalog := httptest.NewServer(http.FileServer(http.Dir("../../internal/pricing/modelsdev/testdata")))
	defer catalog.Close()
	f.run("daemon", "stop")
	f.env = append(f.env, "WI_MODEL_PRICES_URL="+catalog.URL+"/catalog.json")
	f.run("daemon", "start")
	var prices v1.ListModelPricesResponse
	for deadline := time.Now().Add(10 * time.Second); prices.SyncedAt == nil; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the daemon did not sync model prices")
		}
		prices.Reset()
		f.json(&prices, "usage", "prices")
	}
	if prices.Source != catalog.URL+"/catalog.json" {
		t.Fatalf("source: %s", prices.Source)
	}
	if out := string(f.run("usage", "prices", "list")); !strings.Contains(out, "Last synced") {
		t.Fatalf("synced prices: %s", out)
	}
}

// TestCLIWarmCloneSlotEndToEnd releases a clone slot and claims it again
// for another item: the checkout is cleaned but the repository's keep
// paths, wi's files for the first item are gone, and the claim says what it
// removed. A fresh-slot item never shares its slot, release --destroy keeps
// the work and destroys the slot, and collect keeps warm slots unless their
// profile is named.
func TestCLIWarmCloneSlotEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	directory := apitest.Command(t, "./internal/apitest/directory")
	f.run("daemon", "stop")
	configPath := filepath.Join(f.root, "config", "wi", "config.toml")
	file, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(file, "\n[slot_drivers.directory]\ncommand = [%q]\n", directory)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	f.run("daemon", "start")
	for name, content := range map[string]string{".gitignore": "node_modules/\nbuild/\n", ".config/wi.toml": "[workspace]\nkeep = [\"node_modules\"]\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(f.source, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.source, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "configure"}} {
		cmd := exec.Command("git", append([]string{"-C", f.source}, args...)...)
		cmd.Env = f.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "warm", "--from", f.source, "--local")
	if out, err := f.command("placement", "profile", "add", "old", "--driver", "directory", "--checkout-mode", "clone", "--reuse", "slot"); err == nil {
		t.Fatalf("reuse is still a profile setting: %s", out)
	}
	f.run("placement", "profile", "add", "warm", "--driver", "directory", "--checkout-mode", "clone", "--set", "dir="+filepath.Join(f.root, "warm-slots"))
	claimOf := func(title string, flags ...string) (string, *v1.WorkspaceClaim) {
		var created v1.CreateItemResponse
		f.json(&created, append([]string{"new", "--repo", added.Repository.Id, "--title", title, "--place", "warm", "--json"}, flags...)...)
		f.run("state", "set", "active", "--item", created.Item.Id)
		f.run("workspace", "ensure", created.Item.Id)
		var shown v1.GetItemResponse
		f.json(&shown, "show", created.Item.Id)
		return created.Item.Id, shown.Item.Checkout.Claim
	}
	first, claim := claimOf("first")
	root := filepath.Dir(claim.Path)
	for _, name := range []string{filepath.Join(claim.Path, "node_modules", "kept"), filepath.Join(claim.Path, "build", "removed"), filepath.Join(root, "conversation", "copy")} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("first\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.run("workspace", "release", first)
	second, reused := claimOf("second")
	if reused.GetPlacement().GetSlotId() != claim.GetPlacement().GetSlotId() || reused.GetReuse().GetRemovedCount() != 1 {
		t.Fatalf("the warm slot was not reused clean: %v", reused)
	}
	if _, err := os.Stat(filepath.Join(claim.Path, "node_modules", "kept")); err != nil {
		t.Fatalf("kept path: %v", err)
	}
	for _, gone := range []string{filepath.Join(claim.Path, "build"), filepath.Join(root, "conversation")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s survived: %v", gone, err)
		}
	}
	if out := string(f.run("show", second)); !strings.Contains(out, "Reused slot: removed 1 untracked paths, kept node_modules") {
		t.Fatalf("show does not report the reuse:\n%s", out)
	}
	f.run("workspace", "release", second)
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }

	// A fresh-slot item gets a slot of its own, destroyed at release.
	fresh, own := claimOf("fresh", "--fresh-slot")
	if own.GetPlacement().GetSlotId() == claim.GetPlacement().GetSlotId() || own.GetReuse() != nil {
		t.Fatalf("a fresh-slot item took the warm slot: %v", own)
	}
	var shown v1.GetItemResponse
	f.json(&shown, "show", fresh)
	if !shown.Item.Checkout.GetFreshSlot() {
		t.Fatalf("the item does not record its fresh slot: %v", shown.Item.Checkout)
	}
	f.run("workspace", "release", fresh)
	if exists(filepath.Dir(own.Path)) || !exists(root) {
		t.Fatal("release kept the fresh slot, or destroyed the warm one")
	}

	// release --destroy keeps uncommitted work on the branch, then destroys.
	third, taken := claimOf("third")
	if taken.GetPlacement().GetSlotId() != claim.GetPlacement().GetSlotId() {
		t.Fatalf("the warm slot was not reused: %v", taken)
	}
	if err := os.WriteFile(filepath.Join(taken.Path, "work.txt"), []byte("unsaved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.run("workspace", "release", "--destroy", third)
	if exists(root) {
		t.Fatal("release --destroy kept the slot")
	}
	f.run("workspace", "ensure", third)
	f.json(&shown, "show", third)
	if again := shown.Item.Checkout.Claim; again.GetPlacement().GetSlotId() == taken.GetPlacement().GetSlotId() || !exists(filepath.Join(again.Path, "work.txt")) {
		t.Fatalf("the next claim did not get a new slot with the work: %v", again)
	}
	warm := filepath.Dir(shown.Item.Checkout.Claim.Path)
	f.run("workspace", "release", third)

	// collect keeps warm slots; collect --profile destroys them.
	f.run("placement", "collect")
	if !exists(warm) {
		t.Fatal("collect destroyed a warm slot")
	}
	var collected v1.CollectSlotsResponse
	f.json(&collected, "placement", "collect", "--profile", "warm", "--repo", "warm")
	if got := collected.Job.GetCollectSlots().GetDestroyed(); len(got) != 1 || exists(warm) {
		t.Fatalf("collect --profile destroyed %v; the warm slot remains: %t", got, exists(warm))
	}
}

// A follow-up sent while the agent works is held, and wi send --withdraw
// takes it back until the agent gets it; once delivered, it is refused.
func TestCLIWithdrawFollowUpEndToEnd(t *testing.T) {
	f := newBinaryFixture(t)
	var added v1.AddRepositoryResponse
	f.json(&added, "repo", "add", "withdraw", "--from", f.source, "--local")
	var started v1.CreateAndStartItemResponse
	f.json(&started, "new", "--repo", added.Repository.Id, "--title", "Queued", "--start", "--agent-mode", "headless", "--prompt", "hold on")
	item := started.Item.Id
	f.historyReady(item, 1)
	for deadline := time.Now().Add(apitest.AgentWait); ; time.Sleep(50 * time.Millisecond) {
		agent, err := f.clients.Agents.GetAgent(t.Context(), connect.NewRequest(&v1.GetAgentRequest{ItemId: item}))
		if err == nil && agent.Msg.Agent.GetStatus() == v1.AgentStatus_AGENT_STATUS_BUSY {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent is not seen at work")
		}
	}
	if out := string(f.run("send", item, "--follow-up", "--client-message-id", "later", "take this back")); !strings.Contains(out, "wi send "+item+" --withdraw later") {
		t.Fatalf("send --follow-up printed %q", out)
	}
	var kept v1.SendMessageResponse
	f.json(&kept, "send", item, "--follow-up", "--client-message-id", "kept", "keep this")
	if !kept.Queued {
		t.Fatalf("follow-up not held: %v", kept.String())
	}
	if out := string(f.run("send", item, "--withdraw", "later")); !strings.Contains(out, "withdrew later") {
		t.Fatalf("withdraw printed %q", out)
	}
	if out, err := f.command("send", item, "--withdraw", "later"); err == nil {
		t.Fatalf("a second withdrawal succeeded: %s", out)
	}
	f.run("agent", "control", "abort", "--item", item)
	f.historyReady(item, 3)
	f.idle(item)
	if out, err := f.command("send", item, "--withdraw", "kept"); err == nil || !strings.Contains(string(out), "already took") {
		t.Fatalf("withdrawing a delivered follow-up: %v %s", err, out)
	}
	history, err := f.clients.Agents.GetHistory(t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: item}))
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range history.Msg.Messages {
		for _, part := range message.Parts {
			if strings.Contains(part.GetText(), "take this back") {
				t.Fatalf("the withdrawn follow-up reached the agent: %v", history.Msg.Messages)
			}
		}
	}
}
