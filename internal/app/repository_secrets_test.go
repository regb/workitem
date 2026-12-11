package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/regb/workitem/internal/agent"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/secrets"
)

// A repository variable that refers to a stored secret holds only the
// secret's name. Its value is read for the agent's driver and setup and run
// commands as they start, never put in the item's runtime (and terminal)
// environment; a missing secret fails the start with its name.
func TestRepositorySecretsReachOnlyStartingProcesses(t *testing.T) {
	const value = "ghp-test-repository-secret-value"
	repository := "01KZYHGDCECSFS4BJ2SNTQP49V"
	path := t.TempDir()
	d := &runtimeDirenv{}
	a := &App{Preparation: runtimeHooks(t, d), Secrets: secrets.New(t.TempDir()), RepositoryEnvironment: func(_ context.Context, id string) ([]model.EnvVar, error) {
		if id != repository {
			t.Fatalf("repository %q", id)
		}
		return []model.EnvVar{{Key: "PLAIN", Value: "visible"}, {Key: "GH_TOKEN", Secret: "github"}}, nil
	}}
	m := withRepository(claimedManifest(path), repository)
	m.Repository.Name = "demo"
	ctx := context.Background()

	err := a.checkAgentLogins(ctx, m)
	if !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "GH_TOKEN") || !strings.Contains(err.Error(), `"github"`) || !strings.Contains(err.Error(), "demo") {
		t.Fatalf("check without the secret: %v", err)
	}
	if _, err := a.resolveAgentEnvironment(ctx, m); !errors.Is(err, apperr.Precondition) || !strings.Contains(err.Error(), "GH_TOKEN") {
		t.Fatalf("resolve without the secret: %v", err)
	}
	env := map[string]string{}
	if err := a.applyRepositorySecrets(ctx, m, env); !errors.Is(err, apperr.Precondition) {
		t.Fatalf("setup without the secret: %v", err)
	}

	if _, err := a.Secrets.Set("github", []byte(value)); err != nil {
		t.Fatal(err)
	}
	if err := a.checkAgentLogins(ctx, m); err != nil {
		t.Fatal(err)
	}
	runtimeEnv, _, _, err := a.agentRuntimeEnvironment(ctx, m, agent.ModeHeadless)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := runtimeEnv["GH_TOKEN"]; ok || runtimeEnv["PLAIN"] != "visible" || strings.Contains(fmt.Sprint(runtimeEnv), value) {
		t.Fatalf("runtime environment: %v", runtimeEnv)
	}
	resolved, err := a.resolveAgentEnvironment(ctx, m)
	secretEnv := resolved.Secrets
	if err != nil || secretEnv["GH_TOKEN"] != value || len(secretEnv) != 1 {
		t.Fatalf("driver secrets: %v %v", secretEnv, err)
	}
	if err := a.applyRepositorySecrets(ctx, m, env); err != nil || env["GH_TOKEN"] != value {
		t.Fatalf("setup environment: %v %v", env, err)
	}
	names, err := a.explicitVariableNames(ctx, m)
	if err != nil || !strings.Contains(strings.Join(names, ","), "GH_TOKEN") {
		t.Fatalf("explicit: %v %v", names, err)
	}

	// The placement's secrets apply over the repository's.
	if _, err := a.Secrets.Set("bot", []byte("placement-value")); err != nil {
		t.Fatal(err)
	}
	m.Checkout.Claim.Placement = &model.Placement{Profile: "reviewer", Driver: "host", EnvironmentSecrets: map[string]string{"GH_TOKEN": "bot"}}
	if resolved, err = a.resolveAgentEnvironment(ctx, m); err != nil || resolved.Secrets["GH_TOKEN"] != "placement-value" {
		t.Fatalf("placement over repository: %v %v", resolved.Secrets, err)
	}
}
