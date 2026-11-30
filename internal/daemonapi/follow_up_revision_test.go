package daemonapi_test

import (
	"errors"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/model"
)

// A follow-up's delivery can itself advance the revision before its outcome
// is recorded. Force that interleaving without relying on scheduler timing.
func TestFollowUpOutcomeSurvivesARevisionChange(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	item := newItem(t, f, f.Repository(t, "follow-up"), "before")
	call(t, f.Clients.Items.AddBlocker, &v1.AddBlockerRequest{ItemId: item.Id, Kind: v1.BlockerKind_BLOCKER_KIND_EXTERNAL, Event: "test", FollowUp: "continue"})
	call(t, f.Clients.Items.ClearBlocker, &v1.ClearBlockerRequest{ItemId: item.Id, ClearAll: true})
	before, err := f.Core().LocalClient().CanonicalManifest(t.Context(), item.Id)
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Manifest.FollowUps) != 1 {
		t.Fatalf("follow-ups: %v", before.Manifest.FollowUps)
	}
	command := coordinator.ManifestCommand{ID: "record-follow-up", ProtocolVersion: coordinator.ProtocolVersion, Type: coordinator.CommandFollowUpDone, ItemID: item.Id, ExpectedRevision: &before.Revision, Actor: model.SystemActor, FollowUpID: before.Manifest.FollowUps[0].ID, FollowUpOutcome: coordinator.FollowUpSent, CreatedAt: time.Now().UTC()}
	title := "after"
	call(t, f.Clients.Items.UpdateItem, &v1.UpdateItemRequest{ItemId: item.Id, Title: &title})
	if _, err := f.Core().LocalClient().ExecuteManifestCommand(t.Context(), command); !errors.Is(err, apperr.Stale) {
		t.Fatalf("wanted stale revision: %v", err)
	}
	result, err := f.API().ExecuteCurrentCommand(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Manifest.FollowUps) != 0 || result.Manifest.Title != "after" {
		t.Fatalf("outcome lost or concurrent edit overwritten: %v", result.Manifest)
	}
}
