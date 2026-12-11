package daemonapi_test

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/model"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// A grant can end: until then it is in force and listed with its expiry;
// from then on the agent is refused again, the entry is gone, and revoking it
// finds nothing. Refusals suggest a short grant.
func TestAccessGrantsExpire(t *testing.T) {
	t.Parallel()
	f := apitest.New(t)
	repo := f.Repository(t, "test")
	a := newItem(t, f, repo, "Asker").Id
	b := newItem(t, f, repo, "Other").Id
	asA, _ := f.AgentClients(t, a)
	onB := &v1.AccessTarget{Kind: v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM, Id: b}
	level := func() v1.AccessLevel {
		t.Helper()
		return call(t, f.Clients.Items.CheckAccess, &v1.CheckAccessRequest{Subject: model.ItemPrincipal(a), Targets: []*v1.AccessTarget{onB}}).TargetAccess[0].Level
	}
	note := &v1.AddNoteRequest{ItemId: b, Text: "from a"}

	err := refused(t, connect.CodePermissionDenied, asA.Items.AddNote, note)
	if hint := "wi access grant --item " + a + " --on " + b + " --level message --for 1h"; !strings.Contains(err.Error(), hint) {
		t.Fatalf("the refusal does not suggest %q: %v", hint, err)
	}

	// An expiry must be in the future.
	refused(t, connect.CodeInvalidArgument, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(a), Target: onB, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE, ExpiresAt: timestamppb.New(time.Now().Add(-time.Second))})

	ends := time.Now().Add(2 * time.Second)
	entry := call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(a), Target: onB, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE, ExpiresAt: timestamppb.New(ends)}).Entry
	if entry.ExpiresAt == nil || !entry.ExpiresAt.AsTime().Equal(ends.UTC().Truncate(time.Nanosecond)) {
		t.Fatalf("granted: %v", entry)
	}
	listed := func() *v1.AccessEntry {
		for _, e := range call(t, f.Clients.Items.ListAccess, &v1.ListAccessRequest{}).Entries {
			if e.Id == entry.Id {
				return e
			}
		}
		return nil
	}
	if got := listed(); got == nil || got.ExpiresAt == nil {
		t.Fatalf("listed: %v", got)
	}
	if level() != v1.AccessLevel_ACCESS_LEVEL_MESSAGE {
		t.Fatalf("in force: %v", level())
	}
	call(t, asA.Items.AddNote, note)

	time.Sleep(time.Until(ends))
	if level() != v1.AccessLevel_ACCESS_LEVEL_UNSPECIFIED {
		t.Fatalf("expired: %v", level())
	}
	refused(t, connect.CodePermissionDenied, asA.Items.AddNote, note)
	if got := listed(); got != nil {
		t.Fatalf("an expired entry is listed: %v", got)
	}
	refused(t, connect.CodeNotFound, f.Clients.Items.RevokeAccess, &v1.RevokeAccessRequest{EntryId: entry.Id})

	// Without an expiry a grant lasts until revoked.
	forever := call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: model.ItemPrincipal(a), Target: onB, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE}).Entry
	if forever.ExpiresAt != nil {
		t.Fatalf("a grant without expiry: %v", forever)
	}
	call(t, asA.Items.AddNote, note)
}
