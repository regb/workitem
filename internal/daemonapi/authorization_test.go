package daemonapi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	c "github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	"github.com/regb/workitem/internal/coordinator"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/testutil"
)

func authorizationFixture(t *testing.T) (*Server, string, string, string) {
	t.Helper()
	root := testutil.ShortTempDir(t)
	core, err := coordinator.NewServer(filepath.Join(root, "data"), filepath.Join(root, "socket"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { core.Close() })
	owner, _ := model.NewID()
	child, _ := model.NewID()
	stranger, _ := model.NewID()
	values := map[string]coordinator.ImportedManifest{}
	for id, ownerPrincipal := range map[string]string{owner: model.OperatorUser, child: model.ItemPrincipal(owner), stranger: model.OperatorUser} {
		values[id] = coordinator.ImportedManifest{Manifest: model.Manifest{ID: id, Owner: ownerPrincipal, State: model.StateBacklog, Title: id}, Digest: id}
	}
	if _, err := core.Database().SyncImportedManifests(values, true); err != nil {
		t.Fatal(err)
	}
	return &Server{Core: core, Local: core.LocalClient(), callbacksClosed: true}, owner, child, stranger
}

func authorizationContext(t *testing.T, who principal) context.Context {
	return context.WithValue(t.Context(), identityKey{}, identity{principal: who})
}

// This enumerates the same table as the classification test: no procedure
// accidentally loses the operator while people move to ownership checks.
func TestOperatorCanAuthorizeEveryProcedure(t *testing.T) {
	s, _, child, _ := authorizationFixture(t)
	for _, who := range []principal{{kind: credential.Operator}, {kind: credential.Proxy}} {
		ctx := authorizationContext(t, who)
		for procedure := range procedures {
			if err := s.authorize(ctx, procedure, child); err != nil {
				t.Errorf("%s: %v", procedure, err)
			}
		}
	}
}

func TestEveryItemProcedureRequiresItsClassifiedLevel(t *testing.T) {
	s, _, target, stranger := authorizationFixture(t)
	ctx := authorizationContext(t, principal{kind: credential.Item, itemID: stranger})
	for procedure, needed := range itemLevels {
		for _, level := range []model.AccessLevel{model.AccessNone, model.AccessView, model.AccessMessage, model.AccessWrite, model.AccessControl, model.AccessManage} {
			entry := model.AccessEntry{Subject: model.ItemPrincipal(stranger), Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: target}, Level: level}
			if level != model.AccessNone {
				if _, err := s.Core.Database().GrantAccess(entry); err != nil {
					t.Fatal(err)
				}
			}
			err := s.authorize(ctx, procedure, target)
			if (err == nil) != (level >= needed) {
				t.Errorf("%s at %s needs %s: %v", procedure, level, needed, err)
			}
		}
		entries, _ := s.Core.Database().AccessEntries()
		for _, entry := range entries {
			if err := s.Core.Database().RevokeAccess(entry.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Answering an agent's question takes manage on its item: its owner's level,
// which a grant of control does not reach, and a grant of manage does.
func TestAnswerQuestionNeedsManage(t *testing.T) {
	s, owner, child, stranger := authorizationFixture(t)
	target := model.AccessTarget{Kind: model.AccessTargetItem, ID: child}
	check := func(id string, allowed bool) {
		t.Helper()
		ctx := authorizationContext(t, principal{kind: credential.Item, itemID: id})
		if err := s.authorize(ctx, c.AgentServiceAnswerQuestionProcedure, child); (err == nil) != allowed {
			t.Errorf("%s: %v", id, err)
		}
	}
	check(owner, true)
	check(child, false)
	check(stranger, false)
	if _, err := s.Core.Database().GrantAccess(model.AccessEntry{Subject: model.ItemPrincipal(stranger), Target: target, Level: model.AccessControl}); err != nil {
		t.Fatal(err)
	}
	check(stranger, false)
	if _, err := s.Core.Database().GrantAccess(model.AccessEntry{Subject: model.ItemPrincipal(stranger), Target: target, Level: model.AccessManage}); err != nil {
		t.Fatal(err)
	}
	check(stranger, true)
}

func TestReviewIntentLevelDependsOnKind(t *testing.T) {
	s, _, target, stranger := authorizationFixture(t)
	ctx := authorizationContext(t, principal{kind: credential.Item, itemID: stranger})
	if _, err := s.Core.Database().GrantAccess(model.AccessEntry{Subject: model.ItemPrincipal(stranger), Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: target}, Level: model.AccessMessage}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []v1.ApprovalKind{v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW, v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_REQUEST, v1.ApprovalKind_APPROVAL_KIND_APPROVE, v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_APPROVAL, v1.ApprovalKind_APPROVAL_KIND_REQUEST_CHANGES} {
		err := s.authorizeRequest(ctx, c.ReviewServiceSetReviewIntentProcedure, &v1.SetReviewIntentRequest{ItemId: target, Kind: kind})
		if (err == nil) != (kind == v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW || kind == v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_REQUEST) {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestNonitemRefusalsNameLevelAndGrantCommand(t *testing.T) {
	s, _, child, stranger := authorizationFixture(t)
	ctx := authorizationContext(t, principal{kind: credential.Item, itemID: child})
	for _, tt := range []struct {
		target model.AccessTarget
		flag   string
	}{
		{model.AccessTarget{Kind: model.AccessTargetBranch, ID: "main", RepositoryID: stranger}, "--on-branch"},
		{model.AccessTarget{Kind: model.AccessTargetProfile, ID: "pi"}, "--on-profile"},
	} {
		err := s.requireTargetLevel(ctx, "test", tt.target, model.AccessWrite)
		if connect.CodeOf(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "needs write") || !strings.Contains(err.Error(), tt.flag) || !strings.Contains(err.Error(), "--level write") {
			t.Fatalf("target refusal: %v", err)
		}
		if s.accessRequests.recordTargetNotice(model.ItemPrincipal(child), tt.target, model.AccessWrite) {
			t.Fatal("repeated target refusal would notify owner again")
		}
		if !s.accessRequests.recordTargetNotice(model.ItemPrincipal(child), tt.target, model.AccessControl) {
			t.Fatal("higher target refusal did not notify owner")
		}
	}
	if len(s.accessRequests.snapshot("")) != 0 {
		t.Fatal("nonitem refusal leaked into item-only requests")
	}
}

func TestGrantRule(t *testing.T) {
	s, owner, child, stranger := authorizationFixture(t)
	who := principal{kind: credential.Item, itemID: owner}
	own := model.AccessTarget{Kind: model.AccessTargetItem, ID: owner}
	other := model.AccessTarget{Kind: model.AccessTargetItem, ID: stranger}
	for _, level := range []model.AccessLevel{model.AccessView, model.AccessMessage, model.AccessWrite, model.AccessControl, model.AccessManage} {
		if got := s.mayGrant(t.Context(), who, model.ItemPrincipal(child), own, level); got != (level <= model.AccessMessage) {
			t.Errorf("own %s: %v", level, got)
		}
		if !s.mayGrant(t.Context(), who, model.ItemPrincipal(stranger), model.AccessTarget{Kind: model.AccessTargetItem, ID: child}, level) {
			t.Errorf("manage cannot grant %s", level)
		}
	}
	for _, has := range []model.AccessLevel{model.AccessView, model.AccessMessage, model.AccessWrite, model.AccessControl} {
		if _, err := s.Core.Database().GrantAccess(model.AccessEntry{Subject: who.String(), Target: other, Level: has}); err != nil {
			t.Fatal(err)
		}
		for _, grant := range []model.AccessLevel{model.AccessView, model.AccessMessage, model.AccessWrite, model.AccessControl, model.AccessManage} {
			got := s.mayGrant(t.Context(), who, model.ItemPrincipal(child), other, grant)
			if got != (grant <= model.AccessMessage && has >= grant) {
				t.Errorf("has %s grants %s: %v", has, grant, got)
			}
		}
	}
	for _, target := range []model.AccessTarget{{Kind: model.AccessTargetBranch, ID: "main", RepositoryID: stranger}, {Kind: model.AccessTargetEveryItem}} {
		if s.mayGrant(t.Context(), who, model.ItemPrincipal(child), target, model.AccessView) {
			t.Errorf("agent grants on %v", target)
		}
	}
	// Explicit manage does not override the branch administrator rule.
	branch := model.AccessTarget{Kind: model.AccessTargetBranch, ID: "main", RepositoryID: stranger}
	if _, err := s.Core.Database().GrantAccess(model.AccessEntry{Subject: who.String(), Target: branch, Level: model.AccessManage}); err != nil {
		t.Fatal(err)
	}
	if s.mayGrant(t.Context(), who, model.ItemPrincipal(child), branch, model.AccessWrite) {
		t.Fatal("agent grants branch write")
	}
	if err := s.requireItemIsolation(t.Context(), who.String(), child, model.AccessWrite); err != nil {
		t.Fatal(err)
	}
	if err := s.authorize(authorizationContext(t, who), c.WorkspaceServiceRunCommandProcedure, owner); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("RunCommand: %v", err)
	}
}
