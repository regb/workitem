package daemonapi_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// What someone else does for an item's agent reaches it as a wi notice, not
// as its user's words: a grant, a command run from its reply, a merge of its
// work. A stopped agent is not started for them.
func TestFactNoticesTellTheAgentWhatWasDoneForIt(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	item, checkout := activeItem(t, f, repo, "Worker")
	startAgent(t, f, item.Id)
	other := newItem(t, f, repo, "Other")
	notices := func() []string {
		var out []string
		for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item.Id}).Messages {
			if text := messageText(m); m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.HasPrefix(text, "wi notice") {
				out = append(out, text)
			}
		}
		return out
	}
	noticed := func(parts ...string) {
		t.Helper()
		eventually(t, strings.Join(parts, ", "), func() bool {
			for _, text := range notices() {
				all := true
				for _, part := range parts {
					all = all && strings.Contains(text, part)
				}
				if all {
					return true
				}
			}
			return false
		})
		apitest.WaitIdle(t, f.Clients, item.Id)
	}

	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(item.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: other.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_VIEW})
	noticed("Your user granted you view on item \"Other\"", ", until revoked.")
	// A grant with an expiry says when it ends.
	ends := time.Now().Add(time.Hour)
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(item.Id), Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: other.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE, ExpiresAt: timestamppb.New(ends)})
	noticed("Your user granted you message on item \"Other\"", ", until "+ends.Local().Format("2006-01-02 15:04:05 MST")+".")

	ran := call(t, f.Clients.Workspaces.RunCommandAsMe, &v1.RunCommandAsMeRequest{ItemId: item.Id, Command: "echo from-the-run; exit 3"})
	apitest.Wait(t, f.Clients, ran.Job)
	noticed("Your user ran a command from your reply", "with their own access", "status 3", "from-the-run")

	if err := os.WriteFile(filepath.Join(checkout.Claim.Path, "work.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The agent's turns end with a capture of its work, which a merge waits
	// for.
	eventually(t, "a merge", func() bool {
		merged := call(t, f.Clients.Repositories.IntegrateItem, &v1.IntegrateItemRequest{ItemId: item.Id, Local: true})
		for {
			got := call(t, f.Clients.Jobs.GetJob, &v1.GetJobRequest{JobId: merged.Job.Id}).Job
			switch got.State {
			case v1.JobState_JOB_STATE_SUCCEEDED:
				return true
			case v1.JobState_JOB_STATE_FAILED:
				if !strings.Contains(got.Error, "capture is in progress") {
					t.Fatalf("merge: %v", got)
				}
				return false
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	noticed("Your user merged your work", "into main")

	// A stopped agent hears nothing and is not started.
	call(t, f.Clients.Agents.StopAgent, &v1.StopAgentRequest{ItemId: item.Id, Force: true, ConfirmAttachedTerminal: true})
	before := len(notices())
	ran = call(t, f.Clients.Workspaces.RunCommandAsMe, &v1.RunCommandAsMeRequest{ItemId: item.Id, Command: "true"})
	apitest.Wait(t, f.Clients, ran.Job)
	if status := call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: item.Id}); status.GetAgent().GetOnline() {
		t.Fatalf("a notice started the agent: %v", status)
	}
	if after := len(notices()); after != before {
		t.Fatalf("a stopped agent was told: %d notices, then %d", before, after)
	}
}

// A notice its agent refuses, being at work before wi sees it, or reports as
// not sent, reaches it later, once. The refusal of one delivery is not the
// answer to the next.
func TestRefusedNoticesArriveLater(t *testing.T) {
	t.Parallel()
	for _, model := range []string{"test/busy-notice", "test/unsent-notice"} {
		t.Run(model, func(t *testing.T) {
			t.Parallel()
			f := apitest.New(t, apitest.WithClaudeDriver())
			repo := f.Repository(t, "test")
			profiles := call(t, f.Clients.Profiles.ListAgentProfiles, &v1.ListAgentProfilesRequest{})
			call(t, f.Clients.Profiles.PutAgentProfile, &v1.PutAgentProfileRequest{ExpectedRevision: profiles.Revision, Profile: &v1.AgentProfile{Name: "claude-test", Driver: "claude"}})
			item := call(t, f.Clients.Items.CreateItem, &v1.CreateItemRequest{RepositoryId: repo, Title: "Worker", AgentProfile: "claude-test"}).Item.Id
			setModel(t, f, item, model)
			apitest.Wait(t, f.Clients, call(t, f.Clients.Lifecycle.StartItem, &v1.StartItemRequest{ItemId: item, Start: &v1.StartOptions{Prompt: "first", Mode: headless}}).Job)
			apitest.WaitIdle(t, f.Clients, item)
			other := newItem(t, f, repo, "Other")
			call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + item, Target: &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: other.Id}, Level: v1.AccessLevel_ACCESS_LEVEL_VIEW})
			noticed := func() int {
				count := 0
				for _, text := range userPrompts(t, f, item) {
					if strings.HasPrefix(text, "wi notice") {
						count++
					}
				}
				return count
			}
			if model == "test/busy-notice" {
				// Refused twice, it waits for the end of a turn.
				time.Sleep(3 * time.Second)
				if n := noticed(); n != 0 {
					t.Fatalf("%d notices arrived early", n)
				}
				call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: item, Text: "second"})
			}
			eventually(t, "the notice", func() bool { return noticed() > 0 })
			apitest.WaitIdle(t, f.Clients, item)
			time.Sleep(3 * time.Second)
			if n := noticed(); n != 1 {
				t.Fatalf("the notice arrived %d times", n)
			}
		})
	}
}
