package wimux

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	"github.com/regb/workitem/internal/apitransport"
)

// fakeDaemon answers the calls wimux makes and records what it was asked.
type fakeDaemon struct {
	corev1connect.ItemServiceClient
	corev1connect.AgentServiceClient
	corev1connect.ControlServiceClient
	corev1connect.LifecycleServiceClient
	corev1connect.SystemServiceClient
	corev1connect.WorkspaceServiceClient

	queue      []string // items needing attention, in order
	online     map[string]bool
	confirm    bool // taking control needs confirmation
	config     string
	rules      []*v1.LabelRule
	read       []string
	deferred   []string
	started    []string
	closed     []string
	acquired   []*v1.AcquireControlRequest
	kinds      []string
	unreadLeft bool
}

func (d *fakeDaemon) ResolveItem(_ context.Context, r *connect.Request[v1.ResolveItemRequest]) (*connect.Response[v1.ResolveItemResponse], error) {
	if r.Msg.Selector == "" {
		return nil, connect.NewError(connect.CodeNotFound, nil)
	}
	return connect.NewResponse(&v1.ResolveItemResponse{ItemId: r.Msg.Selector}), nil
}
func (d *fakeDaemon) ListItems(_ context.Context, r *connect.Request[v1.ListItemsRequest]) (*connect.Response[v1.ListItemsResponse], error) {
	d.rules = r.Msg.LabelRules
	out := &v1.ListItemsResponse{}
	for _, id := range d.queue {
		out.Items = append(out.Items, &v1.ItemSummary{Id: id, Observation: &v1.ItemObservation{NeedsAttention: true}})
	}
	out.Items = append(out.Items, &v1.ItemSummary{Id: "quiet", Observation: &v1.ItemObservation{}})
	return connect.NewResponse(out), nil
}
func (d *fakeDaemon) GetItem(_ context.Context, r *connect.Request[v1.GetItemRequest]) (*connect.Response[v1.GetItemResponse], error) {
	activity := &v1.AttentionActivity{}
	if d.unreadLeft {
		activity.LastUnreadAt = timestamppb.Now()
	}
	return connect.NewResponse(&v1.GetItemResponse{Item: &v1.Item{Id: r.Msg.ItemId}, Observation: &v1.ItemObservation{Activity: activity}}), nil
}
func (d *fakeDaemon) MarkRead(_ context.Context, r *connect.Request[v1.MarkReadRequest]) (*connect.Response[v1.MarkReadResponse], error) {
	d.read = append(d.read, r.Msg.ItemId)
	return connect.NewResponse(&v1.MarkReadResponse{}), nil
}
func (d *fakeDaemon) DeferItem(_ context.Context, r *connect.Request[v1.DeferItemRequest]) (*connect.Response[v1.DeferItemResponse], error) {
	d.deferred = append(d.deferred, r.Msg.ItemId)
	return connect.NewResponse(&v1.DeferItemResponse{}), nil
}
func (d *fakeDaemon) GetAgent(_ context.Context, r *connect.Request[v1.GetAgentRequest]) (*connect.Response[v1.GetAgentResponse], error) {
	agent := &v1.Agent{Online: d.online[r.Msg.ItemId], Status: v1.AgentStatus_AGENT_STATUS_IDLE}
	if agent.Online {
		agent.Mode = v1.AgentMode_AGENT_MODE_TUI
		agent.Terminal = &v1.Terminal{TmuxSocket: "/tmp/owned.sock", Session: "wi-" + r.Msg.ItemId, Window: "agent"}
	}
	return connect.NewResponse(&v1.GetAgentResponse{Agent: agent}), nil
}
func (d *fakeDaemon) GetControl(_ context.Context, r *connect.Request[v1.GetControlRequest]) (*connect.Response[v1.GetControlResponse], error) {
	d.kinds = append(d.kinds, r.Header().Get("Wi-Client-Kind"))
	return connect.NewResponse(&v1.GetControlResponse{Control: &v1.ControlStatus{Plan: &v1.ControlPlan{NeedsConfirmation: d.confirm, Reasons: []string{"a browser controls this agent"}, PlanToken: "plan"}}}), nil
}
func (d *fakeDaemon) AcquireControl(_ context.Context, r *connect.Request[v1.AcquireControlRequest]) (*connect.Response[v1.AcquireControlResponse], error) {
	d.acquired = append(d.acquired, r.Msg)
	return connect.NewResponse(&v1.AcquireControlResponse{}), nil
}
func (d *fakeDaemon) StartItem(_ context.Context, r *connect.Request[v1.StartItemRequest]) (*connect.Response[v1.StartItemResponse], error) {
	if r.Msg.Start.Mode != v1.AgentMode_AGENT_MODE_TUI || !r.Msg.Start.SendNothing {
		return nil, connect.NewError(connect.CodeInvalidArgument, nil)
	}
	d.started = append(d.started, r.Msg.ItemId)
	d.online[r.Msg.ItemId] = true
	return connect.NewResponse(&v1.StartItemResponse{}), nil
}
func (d *fakeDaemon) CloseItem(_ context.Context, r *connect.Request[v1.CloseItemRequest]) (*connect.Response[v1.CloseItemResponse], error) {
	d.closed = append(d.closed, r.Msg.ItemId+":"+r.Msg.Resolution.String())
	return connect.NewResponse(&v1.CloseItemResponse{}), nil
}
func (d *fakeDaemon) GetConfig(context.Context, *connect.Request[v1.GetConfigRequest]) (*connect.Response[v1.GetConfigResponse], error) {
	return connect.NewResponse(&v1.GetConfigResponse{ConfigJson: d.config}), nil
}
func (d *fakeDaemon) GetUncommittedChanges(context.Context, *connect.Request[v1.GetUncommittedChangesRequest]) (*connect.Response[v1.GetUncommittedChangesResponse], error) {
	return connect.NewResponse(&v1.GetUncommittedChangesResponse{}), nil
}

type fixture struct {
	daemon   *fakeDaemon
	cfg      Config
	out, err bytes.Buffer
	tmux     [][]string
	picked   [][]string
}

func newFixture(queue ...string) *fixture {
	f := &fixture{daemon: &fakeDaemon{queue: queue, online: map[string]bool{}, config: "{}"}}
	for _, id := range queue {
		f.daemon.online[id] = true
	}
	d := f.daemon
	f.cfg = Config{Stdout: &f.out, Stderr: &f.err, Env: map[string]string{}, API: &apitransport.Clients{Items: d, Agents: d, Control: d, Lifecycle: d, System: d, Workspaces: d}}
	f.cfg.Interactive = func() bool { return true }
	f.cfg.RunTmux = func(_ context.Context, argv []string) error { f.tmux = append(f.tmux, argv); return nil }
	return f
}

func (f *fixture) run(t *testing.T, want int, args ...string) {
	t.Helper()
	f.out.Reset()
	f.err.Reset()
	if code := Run(context.Background(), args, f.cfg); code != want {
		t.Fatalf("wimux %v = %d, want %d\n%s%s", args, code, want, f.out.String(), f.err.String())
	}
}

func TestNextInRing(t *testing.T) {
	for _, test := range []struct {
		ring             []string
		current, want    string
		wrapped, inQueue bool
	}{
		{nil, "a", "", false, false},
		{[]string{"a"}, "a", "", false, true},
		{[]string{"a", "b"}, "a", "b", false, true},
		{[]string{"a", "b"}, "b", "a", true, true},
		{[]string{"a", "b"}, "x", "a", false, false},
		{[]string{"a"}, "", "a", false, false},
	} {
		got, wrapped, inQueue := nextInRing(test.ring, test.current)
		if got != test.want || wrapped != test.wrapped || inQueue != test.inQueue {
			t.Errorf("nextInRing(%v, %q) = %q, %v, %v", test.ring, test.current, got, wrapped, inQueue)
		}
	}
}

func TestSwitchMovesTheNamedClientOrAttaches(t *testing.T) {
	f := newFixture("a")
	f.run(t, exitOK, "switch", "a")
	if got := strings.Join(f.tmux[0], " "); got != "-S /tmp/owned.sock attach-session -t wi-a:agent" {
		t.Fatal(got)
	}
	f.cfg.Env["WI_TMUX_CLIENT"] = "client-7"
	f.run(t, exitOK, "switch", "--item", "a")
	if got := strings.Join(f.tmux[1], " "); got != "-S /tmp/owned.sock switch-client -c client-7 -t wi-a:agent" {
		t.Fatal(got)
	}
	// Control is taken as a terminal client, with the plan it was shown.
	if len(f.daemon.acquired) != 2 || !f.daemon.acquired[0].StartAgent || f.daemon.acquired[0].PlanToken != "plan" || f.daemon.kinds[0] != "terminal" {
		t.Fatalf("control: %v %v", f.daemon.acquired, f.daemon.kinds)
	}
	f.cfg.Env["WI_TMUX_CLIENT"] = "#{client_name}"
	f.run(t, exitUsage, "switch", "a")
}

func TestSwitchStartsAnOfflineItemAsTUI(t *testing.T) {
	f := newFixture()
	f.run(t, exitOK, "switch", "backlog-item")
	if len(f.daemon.started) != 1 || len(f.tmux) != 1 {
		t.Fatalf("started %v, tmux %v", f.daemon.started, f.tmux)
	}
}

func TestSwitchIsReadOnlyUnlessTaken(t *testing.T) {
	f := newFixture("a")
	f.daemon.confirm = true
	f.run(t, exitOK, "switch", "a")
	if len(f.daemon.acquired) != 0 || !strings.Contains(f.err.String(), "read-only: a browser controls this agent; use wimux switch --take") || len(f.tmux) != 1 {
		t.Fatalf("%v %q %v", f.daemon.acquired, f.err.String(), f.tmux)
	}
	f.run(t, exitOK, "switch", "--take", "a")
	if len(f.daemon.acquired) != 1 || !f.daemon.acquired[0].Confirm {
		t.Fatalf("take: %v", f.daemon.acquired)
	}
}

func TestSwitchPicksWithWiAndCancelsQuietly(t *testing.T) {
	f := newFixture("a")
	choice, ok := "a", true
	f.cfg.Pick = func(_ context.Context, args []string) (string, bool, error) {
		f.picked = append(f.picked, args)
		return choice, ok, nil
	}
	f.run(t, exitOK, "switch", "--no-preview", "--label", "+team")
	if got := strings.Join(f.picked[0], " "); got != "--no-preview --label +team" || len(f.tmux) != 1 {
		t.Fatalf("%q %v", got, f.tmux)
	}
	ok = false
	f.run(t, exitOK, "switch")
	if len(f.tmux) != 1 || f.err.Len() != 0 {
		t.Fatalf("a cancelled picker entered or complained: %v %q", f.tmux, f.err.String())
	}
	f.run(t, exitUsage, "switch", "--json")
}

func TestJSONNeverAttaches(t *testing.T) {
	f := newFixture("a", "b")
	f.cfg.Env["WI_ID"] = "a"
	f.run(t, exitOK, "--json", "switch", "b")
	f.run(t, exitOK, "next", "--json")
	if len(f.tmux) != 0 || !strings.Contains(f.out.String(), `"wi-b"`) {
		t.Fatalf("%v %s", f.tmux, f.out.String())
	}
}

func TestNextUsesLabelDefaultsAndMarksTheItemLeftRead(t *testing.T) {
	f := newFixture("a", "b")
	f.cfg.Env["WI_ID"] = "a"
	f.daemon.config = `{"list":{"labels":["+team"]},"origins":{}}`
	f.cfg.Env["WI_LIST_LABELS"] = "-blocked"
	f.run(t, exitOK, "next", "--label", "backend")
	rules := map[string]bool{}
	for _, rule := range f.daemon.rules {
		rules[rule.GetRequire()+"|"+rule.GetExclude()] = true
	}
	if len(rules) != 3 || !rules["team|"] || !rules["|blocked"] || !rules["backend|"] {
		t.Fatalf("label rules: %v", f.daemon.rules)
	}
	if got := strings.Join(f.daemon.read, ","); got != "b,a" {
		t.Fatalf("read %q", got)
	}
	if got := strings.Join(f.tmux[0], " "); !strings.HasSuffix(got, "-t wi-b:agent") {
		t.Fatal(got)
	}
	// An item explicitly marked unread stays unread when left.
	f.daemon.read, f.daemon.unreadLeft = nil, true
	f.run(t, exitOK, "next")
	if got := strings.Join(f.daemon.read, ","); got != "b" {
		t.Fatalf("read %q", got)
	}
}

func TestNextDefersOrClosesTheItemLeft(t *testing.T) {
	f := newFixture("a", "b")
	f.cfg.Env["WI_ID"] = "a"
	f.run(t, exitOK, "next", "--defer")
	if len(f.daemon.deferred) != 1 || f.daemon.deferred[0] != "a" {
		t.Fatalf("deferred %v", f.daemon.deferred)
	}
	f.run(t, exitOK, "next", "--close", "--resolution", "abandoned")
	if len(f.daemon.closed) != 1 || f.daemon.closed[0] != "a:RESOLUTION_ABANDONED" || len(f.tmux) != 2 {
		t.Fatalf("closed %v, tmux %v", f.daemon.closed, f.tmux)
	}
	for _, args := range [][]string{{"next", "--defer", "--close"}, {"next", "--resolution", "completed"}, {"next", "--close", "--resolution", "done"}, {"next", "a"}, {"bogus"}} {
		f.run(t, exitUsage, args...)
	}
	// Nothing else needs attention: a close is refused before anything moves.
	alone := newFixture("a")
	alone.cfg.Env["WI_ID"] = "a"
	alone.run(t, exitError, "next", "--close")
	if len(alone.daemon.closed) != 0 || len(alone.tmux) != 0 {
		t.Fatalf("closed %v, tmux %v", alone.daemon.closed, alone.tmux)
	}
	alone.run(t, exitOK, "next")
	if !strings.Contains(alone.out.String(), "no other item needs attention") {
		t.Fatal(alone.out.String())
	}
}

func TestHelp(t *testing.T) {
	f := newFixture()
	f.cfg.API = nil
	for _, args := range [][]string{{}, {"help"}, {"help", "switch"}, {"next", "--help"}} {
		f.run(t, exitOK, args...)
		if !strings.Contains(f.out.String(), "Usage:") {
			t.Fatalf("%v: %s", args, f.out.String())
		}
	}
	f.run(t, exitUsage, "help", "bogus")
}
