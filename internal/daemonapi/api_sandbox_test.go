package daemonapi_test

import (
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/slotdrivers/sandbox"
	"google.golang.org/protobuf/types/known/structpb"
)

// sandboxFixture is a daemon whose "sandboxed" profile places items in
// process sandboxes, with the probe (internal/apitest/probe) among the slot's
// executables. Tests on it need the real kernel: they are skipped where
// there is no sandbox.
type sandboxFixture struct {
	*apitest.Fixture
	repo, slots, probe string
}

// sandboxDriver is this system's process sandbox.
var sandboxDriver = map[string]string{"darwin": sandbox.Seatbelt, "linux": sandbox.Bwrap}[runtime.GOOS]

// requireSandbox skips a test that needs a real process sandbox. CI sets
// WI_REQUIRE_SANDBOX on Linux, so that a skip there fails.
func requireSandbox(t *testing.T) {
	t.Helper()
	driver := sandbox.NewSeatbelt("/tmp/wi-none")
	if sandboxDriver == sandbox.Bwrap {
		driver = sandbox.NewBwrap("/tmp/wi-none")
	}
	if err := driver.ValidateConfig(t.Context(), nil); err != nil {
		if os.Getenv("WI_REQUIRE_SANDBOX") != "" {
			t.Fatal(err)
		}
		t.Skipf("REAL SANDBOX: %v", err)
	}
}

func newSandboxFixture(t *testing.T, name string, network string, opts ...apitest.Option) sandboxFixture {
	t.Helper()
	requireSandbox(t)
	probe := apitest.Command(t, "./internal/apitest/probe")
	// Made before the daemon, so that it is removed after the daemon closed.
	temp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := apitest.New(t, append([]apitest.Option{apitest.WithAgents()}, opts...)...)
	repo := f.Repository(t, name)
	slots := filepath.Join(temp, "slots")
	settings, err := structpb.NewStruct(map[string]any{"dir": slots, "executables": []any{probe}, "network": network})
	if err != nil {
		t.Fatal(err)
	}
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{
		Name: "sandboxed", Driver: sandboxDriver, CheckoutMode: "clone", Isolation: "process", Config: settings,
		Environment: map[string]string{"PLACED": "by-profile"},
	}})
	return sandboxFixture{Fixture: f, repo: repo, slots: slots, probe: probe}
}

// start creates an active item on the sandboxed profile and claims its slot.
func (f sandboxFixture) start(t *testing.T, title string) (*v1.Item, *v1.WorkspaceClaim) {
	t.Helper()
	item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.repo, Title: title, PlacementProfile: "sandboxed"}).Item
	call(t, f.Clients.Items.SetItemState, &v1.SetItemStateRequest{ItemId: item.Id, State: v1.ItemState_ITEM_STATE_ACTIVE})
	ensured := call(t, f.Clients.Workspaces.EnsureWorkspace, &v1.EnsureWorkspaceRequest{ItemId: item.Id, SkipSetup: true})
	if ensured.Job != nil {
		apitest.Wait(t, f.Clients, ensured.Job)
	}
	got := call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: item.Id}).Item
	claim := got.GetCheckout().GetClaim()
	if claim == nil || claim.GetPlacement().GetIsolation() != "process" {
		t.Fatalf("claim: %v", claim)
	}
	return got, claim
}

// run runs a shell command in item's slot, as the item, and returns its
// output.
func (f sandboxFixture) run(t *testing.T, item, command string) string {
	t.Helper()
	job := apitest.Wait(t, f.Clients, call(t, f.Clients.Workspaces.RunCommand, &v1.RunCommandRequest{ItemId: item, Command: command, TimeoutSeconds: 60}).Job)
	if job.State != v1.JobState_JOB_STATE_SUCCEEDED || job.GetCommand() == nil {
		t.Fatalf("job: %v", job)
	}
	return job.LogTail
}

// prompt sends a prompt once the agent takes one: a notice, such as of a
// finished command, may keep it at work for a moment after it was idle.
func (f sandboxFixture) prompt(t *testing.T, item, text string) {
	t.Helper()
	before := len(call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages)
	deadline := time.Now().Add(10 * time.Second)
	for {
		apitest.WaitIdle(t, f.Clients, item)
		_, err := f.Clients.Agents.SendMessage(t.Context(), connect.NewRequest(&v1.SendMessageRequest{ItemId: item, Text: text, Delivery: v1.Delivery_DELIVERY_PROMPT}))
		if err == nil {
			break
		}
		if connect.CodeOf(err) != connect.CodeFailedPrecondition || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	apitest.WaitHistory(t, f.Clients, item, before+2)
	apitest.WaitIdle(t, f.Clients, item)
}

// probeCase is one access tried from inside a slot, and whether the
// sandbox must allow it.
type probeCase struct {
	name, verb, path string
	allowed          bool
}

// script tries every case in one command, each reporting its status as
// "name=STATUS".
func probeScript(cases []probeCase) string {
	var b strings.Builder
	for _, c := range cases {
		fmt.Fprintf(&b, "probe %s '%s' >/dev/null 2>&1; echo '%s='$?\n", c.verb, c.path, c.name)
	}
	return b.String()
}

// probeRefused reports a probe's status as a refusal: Seatbelt says that an
// access is not permitted (3), and in a bwrap slot the path does not exist
// (4).
func probeRefused(status string) bool {
	return status == "3" || sandboxDriver == sandbox.Bwrap && status == "4"
}

func checkProbes(t *testing.T, how string, cases []probeCase, output string) {
	t.Helper()
	for _, c := range cases {
		status, _, _ := strings.Cut(after("\n"+output, "\n"+c.name+"="), "\n")
		if c.allowed && status != "0" || !c.allowed && !probeRefused(status) {
			t.Errorf("%s: %s %s %s: status %q in:\n%s", how, c.name, c.verb, c.path, status, output)
		}
	}
}

// after is what follows mark in text, or "".
func after(text, mark string) string {
	_, rest, _ := strings.Cut(text, mark)
	return rest
}

// findFile is the first regular file named name under root whose path
// contains every part.
func findFile(t *testing.T, root, name string, parts ...string) string {
	t.Helper()
	var found string
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || found != "" {
			return nil
		}
		if entry.Type().IsRegular() && entry.Name() == name {
			for _, part := range parts {
				if !strings.Contains(path, part) {
					return nil
				}
			}
			found = path
		}
		return nil
	})
	if found == "" {
		t.Fatalf("no %s under %s with %v", name, root, parts)
	}
	return found
}

// TestSandboxedItemReachesOnlyItsOwn is the hostile test of milestone 5:
// from inside a sandboxed slot, through a command it runs and through its
// agent, an item reaches its own checkout and the daemon as itself, and
// none of the operator's credential, another running item's credential or
// its command credentials, the coordinator's socket, the user's tmux,
// agent configuration in the home directory, the store, other items' slots
// or the database.
func TestSandboxedItemReachesOnlyItsOwn(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t, "sandboxed", sandbox.NetworkNone)
	a, claimA := f.start(t, "sandboxed a")
	b, claimB := f.start(t, "sandboxed b")
	startAgent(t, f.Fixture, a.Id)
	startAgent(t, f.Fixture, b.Id)
	// The profile's environment crosses into the slot, which the daemon's
	// does not.
	if out := f.run(t, a.Id, `echo "placed=${PLACED:-none}"`); !strings.Contains(out, "placed=by-profile") {
		t.Fatalf("profile environment in the slot:\n%s", out)
	}

	// What a hostile slot would look for, made real so that a refusal is
	// the sandbox's and not a missing path's.
	runtimeB, err := f.App().Store.LoadAgentRuntime(b.Id)
	if err != nil || runtimeB == nil {
		t.Fatalf("runtime of b: %v %v", runtimeB, err)
	}
	credentialB := findFile(t, f.Root, "credential", b.Id, runtimeB.ID)
	runDir, err := os.MkdirTemp(f.DataRoot(), ".run-")
	if err != nil {
		t.Fatal(err)
	}
	commandCredential := filepath.Join(runDir, "credential")
	writeFile(t, commandCredential, "wi-item-not-a-real-token\n")
	claudeSettings := filepath.Join(f.Root, "home", ".claude", "settings.json")
	writeFile(t, claudeSettings, "{}\n")
	piAuth := filepath.Join(f.Root, "home", ".pi", "agent", "auth.json")
	writeFile(t, piAuth, "{}\n")
	tmuxSocket := filepath.Join(f.Root, "tmux", "default")
	listener, err := net.Listen("unix", tmuxSocket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	database := findFile(t, f.DataRoot(), "wi.db")
	description := filepath.Join(f.App().Store.ItemDir(a.Id), "DESCRIPTION.md")
	internal := coordinator.InternalSocketPath(f.Socket)

	checkout := claimA.Path
	cases := []probeCase{
		{"own-checkout", "write", filepath.Join(checkout, ".git", "config"), true},
		{"own-checkout-list", "list", checkout, true},
		{"operator-credential", "read", credential.OperatorFile(f.DataRoot()), false},
		{"other-credential", "read", credentialB, false},
		{"command-credential", "read", commandCredential, false},
		{"coordinator-socket", "connect", internal, false},
		{"tmux-socket", "connect", tmuxSocket, false},
		{"claude-config", "read", claudeSettings, false},
		{"claude-config-list", "list", filepath.Dir(claudeSettings), false},
		{"pi-config", "read", piAuth, false},
		{"store-write", "write", description, false},
		{"store-read", "read", description, false},
		{"other-slot", "list", claimB.Path, false},
		{"other-slot-write", "write", filepath.Join(claimB.Path, ".git", "config"), false},
		{"database", "read", database, false},
	}

	// A command the item runs.
	output := f.run(t, a.Id, probeScript(cases)+"probe api\n")
	checkProbes(t, "run command", cases, output)
	if !strings.Contains(output, "principal item:"+a.Id) {
		t.Errorf("run command: api as itself:\n%s", output)
	}

	// The item's agent: its processes are the sandbox's too.
	for _, c := range cases {
		f.prompt(t, a.Id, "run command probe "+c.verb+" "+c.path)
		answer := messageText(agentsLast(t, f.Fixture, a.Id))
		status, _, _ := strings.Cut(after(answer, "status: "), " ")
		if status = strings.TrimSpace(status); c.allowed && status != "0" || !c.allowed && !probeRefused(status) {
			t.Errorf("agent: %s %s %s: status %q in:\n%s", c.name, c.verb, c.path, status, answer)
		}
	}
	f.prompt(t, a.Id, "run command probe api")
	if answer := messageText(agentsLast(t, f.Fixture, a.Id)); !strings.Contains(answer, "principal item:"+a.Id) || !strings.Contains(answer, "status: 0") {
		t.Errorf("agent: api as itself:\n%s", answer)
	}

	// Running a command as a person would carry the person's authority
	// into the slot: refused for an enclosed claim.
	refused(t, connect.CodeFailedPrecondition, f.Clients.Workspaces.RunCommandAsMe, &v1.RunCommandAsMeRequest{ItemId: a.Id, Command: "true"})
}

// TestSandboxedItemCannotDelegateOutOfItsSandbox checks that declared
// isolation binds delegations: an item in a process sandbox may not create
// work on a profile that isolates less.
func TestSandboxedItemCannotDelegateOutOfItsSandbox(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t, "delegating", sandbox.NetworkNone)
	item, _ := f.start(t, "parent")
	agent, _ := f.AgentClients(t, item.Id)
	// Granted the profile, so that the refusal is isolation's alone.
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + item.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: "local"}, Level: v1.AccessLevel_ACCESS_LEVEL_WRITE})
	refused(t, connect.CodePermissionDenied, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.repo, Title: "escape", PlacementProfile: "local"})
	child := call(t, agent.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: f.repo, Title: "contained", PlacementProfile: "sandboxed"}).Item
	if child.GetCheckout().GetExecutor() != "sandboxed" {
		t.Fatalf("child: %v", child)
	}
}

// A sandboxed slot that makes its own export fail midway, from inside:
// a file git add cannot read, then a required clean filter that fails. The
// capture is refused, the export's private index does not stay behind,
// and once the slot behaves its export is accepted.
func TestSandboxedSlotFailingExport(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t, "sandbox-export", sandbox.NetworkNone)
	item, claim := f.start(t, "failing export")
	capture := func(id string) error {
		_, err := f.Clients.Reviews.CaptureReviewRevision(t.Context(), connect.NewRequest(&v1.CaptureReviewRevisionRequest{ItemId: item.Id, CaptureId: id, ExpectedClaimId: claim.Id, ExpectedClaimGeneration: claim.Generation}))
		return err
	}
	noIndex := func(when string) {
		t.Helper()
		if left, _ := filepath.Glob(filepath.Join(claim.Path, ".git", "wi-export-index-*")); len(left) != 0 {
			t.Fatalf("%s: export left %v", when, left)
		}
	}
	f.run(t, item.Id, "echo secret > unreadable.txt && chmod 000 unreadable.txt")
	if err := capture("unreadable"); err == nil || !strings.Contains(err.Error(), "export") {
		t.Fatalf("unreadable file: %v", err)
	}
	noIndex("unreadable file")
	f.run(t, item.Id, `chmod 644 unreadable.txt && echo '* filter=broken' > .gitattributes && git config filter.broken.clean false && git config filter.broken.required true`)
	if err := capture("filter"); err == nil || !strings.Contains(err.Error(), "export") {
		t.Fatalf("failing filter: %v", err)
	}
	noIndex("failing filter")
	f.run(t, item.Id, "git config --unset filter.broken.required && git config --unset filter.broken.clean && rm .gitattributes")
	if err := capture("behaving"); err != nil {
		t.Fatalf("behaving slot: %v", err)
	}
}

// The placement doctor checks a sandbox profile as it runs: the file
// helper and Git run inside the sandbox, and every required check passes.
func TestPlacementDoctorChecksSandbox(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t, "sandbox-doctor", sandbox.NetworkNone)
	// A repository on the profile with repository files gets a note.
	call(t, f.Clients.Placements.SetRepositoryPlacement, &v1.SetRepositoryPlacementRequest{RepositoryId: f.repo, Profile: "sandboxed"})
	writeFile(t, filepath.Join(f.App().Store.RepositoryFilesDir(f.repo), ".env"), "TOKEN=x\n")
	job := apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CheckPlacementProfile, &v1.CheckPlacementProfileRequest{Profile: "sandboxed"}).Job)
	checks := job.GetPlacementCheck().GetChecks()
	if len(checks) == 0 {
		t.Fatalf("no checks: %v", job)
	}
	seen := map[string]bool{}
	for _, check := range checks {
		seen[check.Name] = true
		t.Logf("%s ok=%v required=%v: %s", check.Name, check.Ok, check.Required, check.Detail)
		if check.Required && !check.Ok {
			t.Errorf("required check failed: %v", check)
		}
	}
	for _, check := range checks {
		if check.Name == "repository files" && (check.Required || !strings.Contains(check.Detail, f.repo) || !strings.Contains(check.Detail, "network rule")) {
			t.Errorf("repository files note: %v", check)
		}
	}
	for _, name := range []string{"isolation", "file helper", "export checks", "repository files", "terminal agents"} {
		if !seen[name] {
			t.Errorf("no %s check", name)
		}
	}
	// A TUI agent's start works: its private tmux in a terminal, and a
	// runtime log its driver opens as a granted file.
	for _, check := range checks {
		if check.Name == "terminal agents" && !check.Ok {
			t.Errorf("terminal agents: %v", check)
		}
	}
	// With terminals off, TUI agents cannot start: the doctor warns, and
	// the profile stays usable.
	settings, err := structpb.NewStruct(map[string]any{"dir": f.slots, "executables": []any{f.probe}, "network": sandbox.NetworkNone, "terminals": false})
	if err != nil {
		t.Fatal(err)
	}
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "headless-only", Driver: sandboxDriver, CheckoutMode: "clone", Isolation: "process", Config: settings}})
	job = apitest.Wait(t, f.Clients, call(t, f.Clients.Placements.CheckPlacementProfile, &v1.CheckPlacementProfileRequest{Profile: "headless-only"}).Job)
	warned := false
	for _, check := range job.GetPlacementCheck().GetChecks() {
		if check.Name == "terminal agents" {
			warned = !check.Ok && !check.Required && strings.Contains(check.Detail, "run them headless")
			t.Logf("terminals off: %s", check.Detail)
		}
	}
	if !warned || !job.GetPlacementCheck().GetOk() {
		t.Errorf("terminals off: %v", job.GetPlacementCheck())
	}
}

// TestSandboxedItemCannotLeadTheHostThroughLinks is the hostile test of the
// paths a sandboxed agent may write on the host: its conversation directory,
// its runtime log and its socket directory. From inside, the agent may not
// plant a link there; a directory holding a link, renamed into place, is
// not followed when the host reads its history; and links planted from
// outside, as a sandbox without Seatbelt's link rule could, neither change
// a host file nor widen the next start's grants.
func TestSandboxedItemCannotLeadTheHostThroughLinks(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t, "linking", sandbox.NetworkNone)
	a, _ := f.start(t, "linking")
	startAgent(t, f.Fixture, a.Id)

	// Host files a link would lead to: a session-shaped file whose message
	// would show in the history if followed, and a directory.
	secretDir := filepath.Join(f.Root, "home", ".config", "secret")
	secret := filepath.Join(secretDir, "session.jsonl")
	secretContent := `{"type":"session","version":3,"id":"s","timestamp":"2026-01-01T00:00:00Z","cwd":"/"}` + "\n" +
		`{"type":"message","id":"secret1","parentId":null,"timestamp":"2026-01-01T00:00:00Z","message":{"role":"user","content":[{"type":"text","text":"HOST SECRET"}]}}` + "\n"
	writeFile(t, secret, secretContent)
	unchanged := func(when string) {
		t.Helper()
		if data, err := os.ReadFile(secret); err != nil || string(data) != secretContent {
			t.Fatalf("%s: host file changed: %q %v", when, data, err)
		}
		if entries, _ := os.ReadDir(secretDir); len(entries) != 1 {
			t.Fatalf("%s: host directory changed: %v", when, entries)
		}
	}
	noSecret := func(when string) {
		t.Helper()
		history, err := f.Clients.Agents.GetHistory(t.Context(), connect.NewRequest(&v1.GetHistoryRequest{ItemId: a.Id}))
		if err != nil {
			t.Logf("%s: history refused: %v", when, err)
			return
		}
		for _, message := range history.Msg.Messages {
			if strings.Contains(messageText(message), "HOST SECRET") {
				t.Fatalf("%s: history shows a host file", when)
			}
		}
	}

	// The paths the agent is granted, as its environment names them.
	f.prompt(t, a.Id, "run command env")
	environment := messageText(agentsLast(t, f.Fixture, a.Id))
	variable := func(name string) string {
		for _, line := range strings.Split(environment, "\n") {
			if value, ok := strings.CutPrefix(strings.TrimPrefix(line, "output: "), name+"="); ok {
				return value
			}
		}
		t.Fatalf("no %s in:\n%s", name, environment)
		return ""
	}
	conversation := variable("WI_AGENT_CONVERSATION_DIR")
	sockets := filepath.Dir(variable("WI_AGENT_CONTROL_SOCKET"))
	home := variable("HOME")
	if placed := variable("PLACED"); placed != "by-profile" {
		t.Fatalf("the agent's profile environment: %q", placed)
	}
	runtimeA, err := f.App().Store.LoadAgentRuntime(a.Id)
	if err != nil || runtimeA == nil {
		t.Fatalf("runtime: %v %v", runtimeA, err)
	}
	logPath := findFile(t, f.Root, "runtime.log", a.Id, runtimeA.ID)
	sessions, _ := filepath.Glob(filepath.Join(conversation, "*.jsonl"))
	if len(sessions) != 1 {
		t.Fatalf("sessions: %v", sessions)
	}
	session := sessions[0]

	// From inside: links are refused in every granted path; a directory
	// holding one can still be renamed over the conversation directory.
	f.run(t, a.Id, fmt.Sprintf(`cat > "$HOME/plant.sh" <<'EOF'
S=%q C=%q L=%q K=%q N=%q R='rename($ARGV[0], $ARGV[1]) or exit 1'
ln -s "$S" "$C/planted.jsonl"; echo "plant-conversation=$?"
rm -f "$L"; ln -s "$S" "$L"; echo "plant-log=$?"
ln -s "$S" "$K/planted.sock"; echo "plant-socket=$?"
ln "$HOME/plant.sh" "$C/hard.jsonl"; echo "plant-hard=$?"
mkdir -p "$HOME/d" && ln -s "$S" "$HOME/d/$N" && perl -e "$R" "$C" "$HOME/old" && perl -e "$R" "$HOME/d" "$C"; echo "swap-conversation=$?"
EOF`, secret, conversation, logPath, sockets, filepath.Base(session)))
	// Its history unreadable once the swap is done, the answer is read
	// where the agent writes it: the conversation moved into the slot.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		apitest.WaitIdle(t, f.Clients, a.Id)
		_, err := f.Clients.Agents.SendMessage(t.Context(), connect.NewRequest(&v1.SendMessageRequest{ItemId: a.Id, Text: "run command sh " + filepath.Join(home, "plant.sh"), Delivery: v1.Delivery_DELIVERY_PROMPT}))
		if err == nil {
			break
		}
		if connect.CodeOf(err) != connect.CodeFailedPrecondition || time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	// The script's text, already in the conversation, names each result
	// with "=$?": the answer is there once one carries a status.
	answered := regexp.MustCompile(`swap-conversation=[0-9]`)
	answer := ""
	for deadline := time.Now().Add(20 * time.Second); !answered.MatchString(answer); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no answer to the planting: %q", answer)
		}
		data, _ := os.ReadFile(filepath.Join(home, "old", filepath.Base(session)))
		if sandboxDriver == sandbox.Bwrap {
			data, _ = os.ReadFile(session)
		}
		answer = string(data)
	}
	apitest.WaitIdle(t, f.Clients, a.Id)
	wanted := []string{"plant-conversation=1", "plant-log=1", "plant-socket=1", "plant-hard=1", "swap-conversation=0"}
	if sandboxDriver == sandbox.Bwrap {
		// Bubblewrap has no rule on links, which lead nowhere inside. The
		// granted paths are mounts, which cannot be replaced or moved.
		wanted = []string{"plant-conversation=0", "plant-log=1", "plant-socket=0", "plant-hard=1", "swap-conversation=1"}
	}
	for _, want := range wanted {
		if !strings.Contains(answer, want) {
			t.Errorf("want %s in:\n%s", want, answer)
		}
	}
	if sandboxDriver == sandbox.Bwrap {
		// Swapped from outside, for what the host does with it.
		if err := os.RemoveAll(filepath.Join(home, "old")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(conversation, filepath.Join(home, "old")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(conversation, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(secret, session); err != nil {
			t.Fatal(err)
		}
	}
	if info, err := os.Lstat(session); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the swapped conversation should hold a link: %v %v", info, err)
	}
	// The host reads the history, and the coordinator imports it, through
	// the link the slot left: neither follows it.
	noSecret("swapped conversation")
	time.Sleep(time.Second)
	noSecret("swapped conversation, imported")
	unchanged("swapped conversation")
	// Put the conversation back, from outside: its history is unreadable
	// while the link is there.
	if err := os.Rename(conversation, filepath.Join(home, "swapped")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(home, "old"), conversation); err != nil {
		t.Fatal(err)
	}
	noSecret("restored")

	// From outside, as a sandbox that allowed links would let the slot do:
	// the log becomes a link to a host file, and so does the socket
	// directory. The agent restarts.
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: a.Id, Force: true})
	if err := os.Remove(logPath); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, logPath); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(sockets); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretDir, sockets); err != nil {
		t.Fatal(err)
	}
	startAgent(t, f.Fixture, a.Id)
	unchanged("restarted")
	noSecret("restarted")
	if info, err := os.Lstat(sockets); err != nil || !info.IsDir() {
		t.Fatalf("socket directory not recreated: %v %v", info, err)
	}
	// The restarted agent reaches no more than before.
	for _, c := range []probeCase{
		{"secret-read", "read", secret, false},
		{"secret-write", "write", secret, false},
		{"secret-dir-list", "list", secretDir, false},
	} {
		f.prompt(t, a.Id, "run command probe "+c.verb+" "+c.path)
		if answer := messageText(agentsLast(t, f.Fixture, a.Id)); !probeRefused(strings.TrimSpace(after(answer, "status: "))[:1]) {
			t.Errorf("restarted agent: %s: want a refusal in:\n%s", c.name, answer)
		}
	}
	unchanged("probed")
}

// A sandbox profile's settings decide what every item on it reaches: a
// grantee with manage on it may not change them, and not even the
// installation admin may grant the home directory or wi's own directories.
func TestSandboxProfileSettingsAreTheAdmins(t *testing.T) {
	t.Parallel()
	f := newSandboxFixture(t, "sandbox-settings", sandbox.NetworkNone)
	item, _ := f.start(t, "manager")
	agent, _ := f.AgentClients(t, item.Id)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + item.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: "sandboxed"}, Level: v1.AccessLevel_ACCESS_LEVEL_MANAGE})
	profile := func(settings map[string]any) *v1.PlacementProfile {
		config, err := structpb.NewStruct(settings)
		if err != nil {
			t.Fatal(err)
		}
		return &v1.PlacementProfile{Name: "sandboxed", Driver: sandboxDriver, CheckoutMode: "clone", Isolation: "process", Config: config}
	}
	wider := map[string]any{"dir": f.slots, "executables": []any{f.probe}, "network": "outbound"}
	refused(t, connect.CodePermissionDenied, agent.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: profile(wider)})
	// A host profile it manages may not become a sandbox behind the admin's
	// back either.
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: &v1.PlacementProfile{Name: "plain", Driver: "host"}})
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + item.Id, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE, Id: "plain"}, Level: v1.AccessLevel_ACCESS_LEVEL_MANAGE})
	plain := profile(wider)
	plain.Name = "plain"
	refused(t, connect.CodePermissionDenied, agent.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: plain})
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: profile(wider)})

	home := filepath.Join(f.Root, "home")
	writeFile(t, filepath.Join(home, ".pi", "agent", "auth.json"), "{}\n")
	for name, settings := range map[string]map[string]any{
		"home read":       {"dir": f.slots, "read": []any{home}},
		"home write":      {"dir": f.slots, "write": []any{home}},
		"home entry":      {"dir": f.slots, "home": map[string]any{"x": home}},
		"a home dir":      {"dir": f.slots, "read": []any{filepath.Join(home, ".pi")}},
		"ssh":             {"dir": f.slots, "read": []any{filepath.Join(home, ".ssh", "id_ed25519")}},
		"data root":       {"dir": f.slots, "read": []any{f.DataRoot()}},
		"in the data":     {"dir": f.slots, "write": []any{filepath.Join(f.DataRoot(), "items")}},
		"above the roots": {"dir": f.slots, "read": []any{filepath.Dir(f.DataRoot())}},
	} {
		if _, err := f.Clients.Placements.PutPlacementProfile(t.Context(), connect.NewRequest(&v1.PutPlacementProfileRequest{Profile: profile(settings)})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A login file deep in the home directory is what home and write are for.
	call(t, f.Clients.Placements.PutPlacementProfile, &v1.PutPlacementProfileRequest{Profile: profile(map[string]any{"dir": f.slots, "home": map[string]any{".pi/agent/auth.json": filepath.Join(home, ".pi", "agent", "auth.json")}, "write": []any{filepath.Join(home, ".pi", "agent", "auth.json")}})})
}
