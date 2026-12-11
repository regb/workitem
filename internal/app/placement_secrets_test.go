package app_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/app"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/secrets"
	"github.com/regb/workitem/internal/store"
	"github.com/regb/workitem/internal/testutil"
)

// A TUI agent whose placement names a secret starts only once the secret is
// set; its value then reaches the driver's environment, which the agent
// inherits, and never the tmux session, the window's command or the claim.
func TestPlacementSecretsReachOnlyTheTUIAgentsDriver(t *testing.T) {
	const value = "sk-ant-oat-test-tui-value"
	st := store.New(t.TempDir())
	itemID, sessionID := testutil.ID(t, 41), testutil.ID(t, 42)
	application := newTestApp(st, newFakeGit(t))
	tmux := &fakeTmux{}
	application.Tmux = tmux
	application.ConversationBackends["pi"] = &fakePi{}
	application.SelfPath = "/test/wi"
	application.BundledDriverCommands["pi"] = app.BundledDriverCommand{Path: application.SelfPath, Args: []string{"internal-driver", "pi"}}
	application.Secrets = secrets.New(t.TempDir())
	var driverEnv []string
	var launch driverprotocol.LaunchRequest
	application.RunAgentDriver = func(_ context.Context, _ string, _ []string, request driverprotocol.LaunchRequest, environment []string, onReady func(driverprotocol.Ready) error) error {
		driverEnv, launch = append([]string(nil), environment...), request
		return onReady(driverprotocol.Ready{ProtocolVersion: driverprotocol.Version, Capabilities: driverprotocol.Capabilities{NativeTUI: true, Prompt: true}})
	}
	application.AgentRuntimeStateRoot = filepath.Join(t.TempDir(), "state")
	application.AgentRuntimeSocketRoot = filepath.Join(testutil.ShortTempDir(t), "runtime")
	application.Clock = fixedClock{testutil.Time()}
	sequenceIDs(t, application, itemID, sessionID)
	m := createItem(t, application, app.NewWorkItemOptions{Title: "Secretive"})
	activateItem(t, application, m.ID)
	resolve := app.ResolveOptions{Selector: m.ID}
	if _, err := application.EnsureWorkItemWorkspace(context.Background(), resolve); err != nil {
		t.Fatal(err)
	}
	// The claim names the secret, as one pinned from a profile does.
	m, err := st.LoadManifest(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Checkout.Claim.Placement == nil {
		m.Checkout.Claim.Placement = &model.Placement{Profile: "local", Driver: "host", Kind: "host", Isolation: "none", CheckoutMode: "worktree", Reuse: "slot", State: "ready"}
	}
	m.Checkout.Claim.Placement.EnvironmentSecrets = map[string]string{"LOGIN_TOKEN": "login"}
	if err := st.SaveManifest(context.Background(), m); err != nil {
		t.Fatal(err)
	}

	_, err = application.EnsureAgentRuntime(context.Background(), resolve, agent.ModeTUI)
	var missing *secrets.MissingError
	if !errors.Is(err, apperr.Precondition) || !errors.As(err, &missing) || missing.Secret != "login" || !strings.Contains(err.Error(), "LOGIN_TOKEN") {
		t.Fatalf("start without the secret: %v", err)
	}
	if len(tmux.launched) != 0 {
		t.Fatalf("launched without the secret: %+v", tmux.launched)
	}

	if _, err := application.Secrets.Set("login", []byte(value+"\n")); err != nil {
		t.Fatal(err)
	}
	started, err := application.EnsureAgentRuntime(context.Background(), resolve, agent.ModeTUI)
	if err != nil {
		t.Fatal(err)
	}
	if len(tmux.launched) != 1 {
		t.Fatalf("launches: %+v", tmux.launched)
	}
	if text := fmt.Sprint(tmux.launched, tmux.ensured, tmux.sessionEnvs, started); strings.Contains(text, value) {
		t.Fatalf("the secret's value reached tmux or the start's result:\n%s", text)
	}
	if err := application.AgentExec(context.Background(), m.ID, started.Conversation.ID, started.Runtime.ID, agent.ModeTUI); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(driverEnv, "LOGIN_TOKEN="+value) {
		t.Fatalf("the driver's environment lacks the secret: %v", driverEnv)
	}
	if strings.Contains(fmt.Sprint(launch), value) {
		t.Fatalf("the launch request carries the secret's value: %+v", launch)
	}
	saved, err := st.LoadManifest(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := st.LoadAgentRuntime(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprint(saved, runtime); strings.Contains(text, value) {
		t.Fatalf("the manifest or the runtime record holds the value:\n%s", text)
	}

	// Deleted after the start was checked, the runtime fails with the
	// secret's name.
	if err := application.Secrets.Delete("login"); err != nil {
		t.Fatal(err)
	}
	if err := application.AgentExec(context.Background(), m.ID, started.Conversation.ID, started.Runtime.ID, agent.ModeTUI); !errors.As(err, &missing) || strings.Contains(err.Error(), value) {
		t.Fatalf("exec without the secret: %v", err)
	}
}
