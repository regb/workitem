package daemonapi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/gen/wi/core/v1/corev1connect"
	reviewcore "github.com/regb/workitem/internal/app/core/review"
	"github.com/regb/workitem/internal/credential"
	"github.com/regb/workitem/internal/model"
)

// Every procedure has an item level, an administration requirement, or a
// handler-level rule. People pass item checks through ownership, not exemption.

// itemLevels are the calls on one item (their item_id) and the level an
// item's agent needs on that item.
var itemLevels = map[string]model.AccessLevel{
	corev1connect.AgentServiceGetAgentProcedure:                  model.AccessView,
	corev1connect.AgentServiceGetAgentSettingsProcedure:          model.AccessView,
	corev1connect.AgentServiceGetHistoryProcedure:                model.AccessView,
	corev1connect.AgentServiceGetSubagentHistoryProcedure:        model.AccessView,
	corev1connect.AgentServiceWatchLiveContentProcedure:          model.AccessView,
	corev1connect.ControlServiceGetControlProcedure:              model.AccessView,
	corev1connect.EventServiceWatchProcedure:                     model.AccessView,
	corev1connect.ItemServiceGetItemProcedure:                    model.AccessView,
	corev1connect.ItemServiceListItemEventsProcedure:             model.AccessView,
	corev1connect.ItemServiceListNotesProcedure:                  model.AccessView,
	corev1connect.ItemServiceReadAttachmentProcedure:             model.AccessView,
	corev1connect.JobServiceListJobsProcedure:                    model.AccessView,
	corev1connect.LifecycleServicePlanCloseProcedure:             model.AccessView,
	corev1connect.ReviewServiceGetReviewProcedure:                model.AccessView,
	corev1connect.ReviewServiceGetReviewDraftsProcedure:          model.AccessView,
	corev1connect.ReviewServiceGetReviewFileProcedure:            model.AccessView,
	corev1connect.ReviewServiceGetReviewIntentProcedure:          model.AccessView,
	corev1connect.ReviewServiceGetReviewThreadsProcedure:         model.AccessView,
	corev1connect.ReviewServiceGetRevisionReviewProcedure:        model.AccessView,
	corev1connect.ReviewServiceGetRevisionPatchProcedure:         model.AccessView,
	corev1connect.ReviewServiceGetRevisionReviewFileProcedure:    model.AccessView,
	corev1connect.ReviewServiceListReviewCommitsProcedure:        model.AccessView,
	corev1connect.ReviewServiceListReviewRevisionsProcedure:      model.AccessView,
	corev1connect.TokenUsageServiceGetItemTokenUsageProcedure:    model.AccessView,
	corev1connect.ViewServiceGetItemViewProcedure:                model.AccessView,
	corev1connect.WorkspaceServiceGetUncommittedChangesProcedure: model.AccessView,
	corev1connect.WorkspaceServiceGetWorkspaceProcedure:          model.AccessView,
	corev1connect.WorkspaceServiceGetWorkspaceDocumentProcedure:  model.AccessView,
	corev1connect.WorkspaceServiceGetWorkspaceFileProcedure:      model.AccessView,
	corev1connect.WorkspaceServiceListWorkspaceFilesProcedure:    model.AccessView,
	corev1connect.WorkspaceServiceSearchWorkspaceFilesProcedure:  model.AccessView,

	corev1connect.AgentServiceSendMessageProcedure:         model.AccessMessage,
	corev1connect.AgentServiceWithdrawMessageProcedure:     model.AccessMessage,
	corev1connect.ItemServiceAddBlockerProcedure:           model.AccessMessage,
	corev1connect.ItemServiceAddNoteProcedure:              model.AccessMessage,
	corev1connect.ItemServiceAttachProcedure:               model.AccessMessage,
	corev1connect.ItemServiceClearBlockerProcedure:         model.AccessMessage,
	corev1connect.ItemServiceDeferItemProcedure:            model.AccessMessage,
	corev1connect.ItemServiceMarkReadProcedure:             model.AccessMessage,
	corev1connect.ReviewServiceDeleteReviewDraftsProcedure: model.AccessMessage,
	corev1connect.ReviewServiceNotifyReviewRoundProcedure:  model.AccessMessage,
	corev1connect.ReviewServiceReplyReviewThreadsProcedure: model.AccessMessage,
	corev1connect.ReviewServiceSaveReviewDraftProcedure:    model.AccessMessage,

	corev1connect.AgentServiceAbortTurnProcedure: model.AccessControl,
	// A question from an agent is meant for its owner: control does not
	// answer it.
	corev1connect.AgentServiceAnswerQuestionProcedure:        model.AccessManage,
	corev1connect.AgentServiceRestartAgentProcedure:          model.AccessControl,
	corev1connect.AgentServiceStartAgentProcedure:            model.AccessControl,
	corev1connect.AgentServiceStopAgentProcedure:             model.AccessControl,
	corev1connect.AgentServiceSuggestTitleProcedure:          model.AccessControl,
	corev1connect.AgentServiceUpdateAgentSettingsProcedure:   model.AccessControl,
	corev1connect.AgentServiceSetAgentProfileProcedure:       model.AccessControl,
	corev1connect.ControlServiceAcquireControlProcedure:      model.AccessControl,
	corev1connect.ControlServiceReleaseControlProcedure:      model.AccessControl,
	corev1connect.ItemServiceSetItemStateProcedure:           model.AccessControl,
	corev1connect.ItemServiceUpdateItemProcedure:             model.AccessControl,
	corev1connect.LifecycleServiceMoveItemProcedure:          model.AccessControl,
	corev1connect.LifecycleServiceShelveItemProcedure:        model.AccessControl,
	corev1connect.LifecycleServiceStartItemProcedure:         model.AccessControl,
	corev1connect.WorkspaceServiceEnsureWorkspaceProcedure:   model.AccessControl,
	corev1connect.WorkspaceServiceReleaseWorkspaceProcedure:  model.AccessControl,
	corev1connect.WorkspaceServiceSaveWorkspaceFileProcedure: model.AccessWrite,
	corev1connect.WorkspaceServiceSetupWorkspaceProcedure:    model.AccessWrite,
	corev1connect.WorkspaceServiceRunCommandProcedure:        model.AccessWrite,
	corev1connect.WorkspaceServiceOpenTerminalProcedure:      model.AccessWrite,
	corev1connect.WorkspaceServiceWriteTerminalProcedure:     model.AccessWrite,

	corev1connect.ReviewServiceCaptureReviewRevisionProcedure: model.AccessMessage,
	corev1connect.ReviewServicePublishReviewRoundProcedure:    model.AccessMessage,
	corev1connect.ReviewServiceSetReviewIntentProcedure:       model.AccessMessage,
	corev1connect.WorkspaceServiceCommitWorkspaceProcedure:    model.AccessWrite,

	corev1connect.LifecycleServiceCloseItemProcedure:  model.AccessManage,
	corev1connect.LifecycleServiceReopenItemProcedure: model.AccessManage,
}

// usersOnly are decisions a person makes: what agents may do, whose items
// are whose, what is filed or deleted, and the installation itself.
var usersOnly = map[string]string{
	corev1connect.PlacementProfileServiceSetDefaultPlacementProcedure: "changing the default placement",
	corev1connect.PlacementProfileServiceCollectSlotsProcedure:        "collecting slots",
	corev1connect.ItemServiceDeleteItemProcedure:                      "deleting an item",
	corev1connect.ItemServiceCheckAccessProcedure:                     "reading access",
	corev1connect.WorkspaceServiceRunCommandAsMeProcedure:             "running a command as a person",
	corev1connect.ItemServiceListAccessRequestsProcedure:              "reading access",
	corev1connect.ItemServiceDismissAccessRequestProcedure:            "changing access",
	corev1connect.SystemServiceShutdownProcedure:                      "stopping the daemon",
	corev1connect.RepositoryServiceReadRepositoryFileProcedure:        "reading stored repository files, which may hold secrets",
	corev1connect.SystemServiceRotateCredentialsProcedure:             "rotating credentials",
	corev1connect.RepositoryServiceAddRepositoryProcedure:             "registering a repository",
	corev1connect.RepositoryServiceArchiveRepositoryProcedure:         "archiving a repository",
	corev1connect.RepositoryServiceRestoreRepositoryProcedure:         "restoring a repository",
	corev1connect.RepositoryServiceRenameRepositoryProcedure:          "renaming a repository",
	corev1connect.RepositoryServiceSetUpstreamProcedure:               "changing a repository's upstream",
	corev1connect.RepositoryServiceSetRepositorySettingProcedure:      "changing repository settings",
	corev1connect.RepositoryServiceUnsetRepositorySettingProcedure:    "changing repository settings",
	corev1connect.RepositoryServiceUpdateCheckoutSetupProcedure:       "changing checkout setup",
	corev1connect.RepositoryServiceUpdateEnvironmentProcedure:         "changing repository environment",
	corev1connect.RepositoryServicePutEnvironmentProcedure:            "changing repository environments",
	corev1connect.RepositoryServiceDeleteEnvironmentProcedure:         "changing repository environments",
	corev1connect.RepositoryServicePutRepositoryFileProcedure:         "changing repository files",
	corev1connect.RepositoryServiceDeleteRepositoryFileProcedure:      "changing repository files",
	corev1connect.AgentProfileServiceDeleteAgentProfileProcedure:      "changing agent profiles",
	corev1connect.AgentProfileServicePutAgentProfileProcedure:         "changing agent profiles",
	corev1connect.AgentProfileServiceSetDefaultAgentProfileProcedure:  "changing agent profiles",
	corev1connect.AgentProfileServiceSetTitleModelProcedure:           "changing agent profiles",
	corev1connect.ScheduleServicePutScheduleProcedure:                 "changing schedules",
	corev1connect.PromptTemplateServicePutPromptTemplateProcedure:     "changing prompt templates",
	corev1connect.PromptTemplateServiceDeletePromptTemplateProcedure:  "changing prompt templates",
	corev1connect.ScheduleServiceDeleteScheduleProcedure:              "changing schedules",
	corev1connect.ScheduleServiceRunScheduleProcedure:                 "running a schedule",
	corev1connect.SecretServiceSetSecretProcedure:                     "changing secrets",
	corev1connect.SecretServiceListSecretsProcedure:                   "reading secrets",
	corev1connect.SecretServiceDeleteSecretProcedure:                  "changing secrets",
	corev1connect.AccountServiceListAccountsProcedure:                 "reading accounts",
	corev1connect.AccountServicePutAccountProcedure:                   "changing accounts",
	corev1connect.AccountServiceDeleteAccountProcedure:                "changing accounts",
	corev1connect.AccountServiceSetAccountCredentialProcedure:         "changing accounts",
	corev1connect.AccountServiceDeleteAccountCredentialProcedure:      "changing accounts",
	corev1connect.AccountServiceStartAccountSignInProcedure:           "changing accounts",
	corev1connect.AccountServiceGetAccountSignInProcedure:             "changing accounts",
	corev1connect.AccountServiceAnswerAccountSignInProcedure:          "changing accounts",
	corev1connect.AccountServiceCancelAccountSignInProcedure:          "changing accounts",
	corev1connect.TokenUsageServiceRebuildTokenUsageProcedure:         "counting token usage again",
}

// anyItem calls have no fixed item level. Handlers enforce their resource
// checks. Creating items delegates them; lists show only viewable items.
var anyItem = map[string]bool{
	corev1connect.JobServiceCancelJobProcedure:                           true,
	corev1connect.PlacementProfileServiceCheckPlacementProfileProcedure:  true,
	corev1connect.PlacementProfileServiceListPlacementProfilesProcedure:  true,
	corev1connect.PlacementProfileServicePutPlacementProfileProcedure:    true,
	corev1connect.PlacementProfileServiceDeletePlacementProfileProcedure: true,
	corev1connect.PlacementProfileServiceListSlotDriversProcedure:        true,
	corev1connect.PlacementProfileServiceGetRepositoryPlacementProcedure: true,
	corev1connect.PlacementProfileServiceSetRepositoryPlacementProcedure: true,
	corev1connect.PromptTemplateServiceListPromptTemplatesProcedure:      true,
	corev1connect.PromptTemplateServiceGetPromptTemplateProcedure:        true,
	corev1connect.PromptTemplateServiceRenderPromptTemplateProcedure:     true,
	// A usage query covers the agent's item and its delegations.
	corev1connect.TokenUsageServiceQueryTokenUsageProcedure: true,
	corev1connect.TokenUsageServiceListModelPricesProcedure: true,
	// Integration checks target write plus source consent or source write.
	corev1connect.RepositoryServiceIntegrateItemProcedure: true,
	// Access handlers apply the target-dependent grant rule.
	corev1connect.ItemServiceListAccessProcedure:                  true,
	corev1connect.ItemServiceGrantAccessProcedure:                 true,
	corev1connect.ItemServiceRevokeAccessProcedure:                true,
	corev1connect.ItemServiceCreateItemProcedure:                  true,
	corev1connect.LifecycleServiceCreateAndStartItemProcedure:     true,
	corev1connect.ItemServiceListItemsProcedure:                   true,
	corev1connect.ItemServiceSearchItemsProcedure:                 true,
	corev1connect.ItemServiceResolveItemProcedure:                 true,
	corev1connect.EventServiceWatchChangesProcedure:               true,
	corev1connect.ControlServiceRenewControlProcedure:             true,
	corev1connect.JobServiceGetJobProcedure:                       true,
	corev1connect.JobServiceWatchJobProcedure:                     true,
	corev1connect.RepositoryServiceGetCheckoutSetupProcedure:      true,
	corev1connect.RepositoryServiceGetEnvironmentProcedure:        true,
	corev1connect.RepositoryServiceListEnvironmentsProcedure:      true,
	corev1connect.RepositoryServiceGetRepositoryProcedure:         true,
	corev1connect.RepositoryServiceGetRepositorySettingsProcedure: true,
	corev1connect.RepositoryServiceGetRepositoryStatusProcedure:   true,
	corev1connect.RepositoryServiceListRepositoriesProcedure:      true,
	corev1connect.RepositoryServiceListRepositoryFilesProcedure:   true,
	corev1connect.RepositoryServiceSearchRepositoryFilesProcedure: true,
	corev1connect.RepositoryServiceSyncRepositoryProcedure:        true,
	corev1connect.AgentProfileServiceGetProfileModelsProcedure:    true,
	corev1connect.AgentProfileServiceListAgentProfilesProcedure:   true,
	corev1connect.AgentProfileServiceListDriversProcedure:         true,
	corev1connect.ScheduleServiceListSchedulesProcedure:           true,
	corev1connect.SystemServiceGetConfigProcedure:                 true,
	corev1connect.SystemServiceGetHealthProcedure:                 true,
	corev1connect.SystemServiceGetInfoProcedure:                   true,
	corev1connect.SystemServiceGetUsageProcedure:                  true,
	corev1connect.SystemServiceListPluginsProcedure:               true,
	corev1connect.SystemServiceRunDiagnosticsProcedure:            true,
}

// refineForItems refuses what an item's agent may call but not ask for:
// secrets, and a repository reset to its upstream.
func refineForItems(who principal, message any) error {
	if !who.item() {
		return nil
	}
	refuse := func(what string) error {
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%s is for a person, not an item's agent", what))
	}
	switch r := message.(type) {
	case *v1.GetConfigRequest:
		if r.ShowSensitive {
			return refuse("reading secret configuration")
		}
	case *v1.GetRepositorySettingsRequest:
		if r.ShowSensitive {
			return refuse("reading secret repository settings")
		}
	case *v1.SyncRepositoryRequest:
		if r.Mode == v1.SyncMode_SYNC_MODE_RESET_TO_UPSTREAM {
			return refuse("resetting a repository to its upstream")
		}
	}
	return nil
}

// authorize checks ownership, administration, or the required item level.
func (s *Server) authorize(ctx context.Context, procedure, itemID string) error {
	who := caller(ctx).principal
	if what, ok := usersOnly[procedure]; ok {
		admin := s.installationAdmin(who)
		if procedures[procedure].repository != nil {
			admin = s.repositoryAdmin(who, "")
		}
		if admin {
			return nil
		}
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%s requires the operator as administrator, not an item's agent", what))
	}
	needed, onItem := itemLevels[procedure]
	if !onItem {
		if anyItem[procedure] {
			return nil
		}
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("an item's agent may not call %s", procedure))
	}
	if itemID == "" {
		// Only a call whose item is optional may name none: it then acts
		// on no item, or on one its other fields name and check.
		if procedures[procedure].optionalItem {
			return nil
		}
		return invalid("valid item_id is required")
	}
	return s.requireLevel(ctx, procedure, itemID, needed)
}

// suggestedGrantFor is the expiry refusals suggest with the grant command
// they name: an agent copies that command into its reply, and a person who
// runs it to let one action through should not leave it in force for good.
const suggestedGrantFor = "1h"

// requireLevel checks every principal and records agent refusals for the owner.
func (s *Server) requireLevel(ctx context.Context, procedure, itemID string, needed model.AccessLevel) error {
	who := caller(ctx).principal
	has, err := s.itemAccess(ctx, who.String(), itemID)
	if err != nil {
		return err
	}
	if has >= needed {
		// The isolation rule bounds write and above: reading and messaging
		// cross isolation boundaries.
		if needed >= model.AccessWrite {
			if err := s.requireItemIsolation(ctx, who.String(), itemID, needed); err != nil {
				return err
			}
			return s.requireItemEnvironment(ctx, procedure, itemID)
		}
		return nil
	}
	if !who.item() {
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%s has %s access to item %s and needs %s", who, has, itemID, needed))
	}
	// A person may grant what was refused: it waits for them as a request.
	// A delegation's owner, its user, hears of it as well, and grants it
	// when it is among the items it delegated.
	grantedBy := "a user can grant it with"
	raised, err := s.accessRequests.record(s.Core.Database(), who.String(), itemID, procedure, needed, has)
	if err != nil {
		fmt.Fprintf(os.Stderr, "wi: record access request of %s on %s: %v\n", who, itemID, err)
	}
	if raised && s.startCallback() {
		go func() {
			defer s.callbacks.Done()
			ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
			defer cancel()
			s.noticeRefusal(ctx, who.String(), itemID, needed)
		}()
	}
	if m, err := s.Local.CanonicalManifest(ctx, who.itemID); err == nil && m.Manifest.Delegated() {
		grantedBy = fmt.Sprintf("your owner, item %s, was told and decides, as your user would; or a user can grant it with", model.PrincipalItem(m.Manifest.Owner))
	}
	refusal := connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%s has %s access to item %s and needs %s; %s: wi access grant --item %s --on %s --level %s --for %s", who, has, itemID, needed, grantedBy, who.itemID, itemID, needed, suggestedGrantFor))
	if detail, detailErr := connect.NewErrorDetail(&v1.AccessDenied{Subject: who.String(), ItemId: itemID, Needed: v1.AccessLevel(needed), Has: v1.AccessLevel(has)}); detailErr == nil {
		refusal.AddDetail(detail)
	}
	return refusal
}

// itemAccess is the level subject has on an item.
func (s *Server) itemAccess(ctx context.Context, subject, itemID string) (model.AccessLevel, error) {
	target, err := s.Local.CanonicalManifest(ctx, itemID)
	if err != nil {
		return model.AccessNone, rpcError(err)
	}
	entries, err := s.Core.Database().AccessEntries()
	if err != nil {
		return model.AccessNone, rpcError(err)
	}
	return model.ItemAccess(subject, target.Manifest, entries, s.manifestLookup(ctx)), nil
}

// visibleTo filters items to those the caller may view: all of them for a
// user, those an item's agent has view access to.
func (s *Server) visibleTo(ctx context.Context) (func(model.Manifest) bool, error) {
	who := caller(ctx).principal
	entries, err := s.Core.Database().AccessEntries()
	if err != nil {
		return nil, rpcError(err)
	}
	subject := who.String()
	lookup := s.manifestLookup(ctx)
	return func(m model.Manifest) bool { return model.ItemAccess(subject, m, entries, lookup) >= model.AccessView }, nil
}

// delegatedBy reports whether agent's item delegated itemID, directly or
// through items it delegated.
func (s *Server) delegatedBy(ctx context.Context, agent, itemID string) bool {
	m, err := s.Local.CanonicalManifest(ctx, itemID)
	if err != nil {
		return false
	}
	for _, owner := range model.OwnerChain(m.Manifest, s.manifestLookup(ctx)) {
		if owner.ID == agent {
			return true
		}
	}
	return false
}

// installationAdmin and repositoryAdmin are the operator for now. Keeping
// them separate lets repository ownership be introduced without item exemptions.
func (s *Server) installationAdmin(who principal) bool {
	return !who.item() && who.String() == model.OperatorUser
}

func (s *Server) repositoryAdmin(who principal, repositoryID string) bool {
	return s.installationAdmin(who)
}

// ownsItem checks the owner chain, never grants. Manage access does not let
// a stranger answer an agent's questions.
func (s *Server) ownsItem(ctx context.Context, subject, itemID string) bool {
	target, err := s.Local.CanonicalManifest(ctx, itemID)
	if err != nil {
		return false
	}
	return model.OwnsItem(subject, target.Manifest, s.manifestLookup(ctx))
}

// requireItemEnvironment keeps an environment to the agents granted it:
// another item's agent working in an item that holds one, or driving it,
// needs write on the environment as if it gave it the item. An agent's own
// item is exempt.
func (s *Server) requireItemEnvironment(ctx context.Context, procedure, itemID string) error {
	who := caller(ctx).principal
	if !who.item() || who.itemID == itemID {
		return nil
	}
	item, err := s.canonical(ctx, itemID, 0)
	if err != nil {
		return err
	}
	if item.Manifest.Environment == "" {
		return nil
	}
	return s.requireTargetLevel(ctx, procedure, environmentTarget(item.Manifest.Repository.ID, item.Manifest.Environment), model.AccessWrite)
}

func environmentTarget(repositoryID, name string) model.AccessTarget {
	return model.AccessTarget{Kind: model.AccessTargetEnvironment, ID: name, RepositoryID: repositoryID}
}

// requireItemIsolation prevents writes into a less isolated item.
func (s *Server) requireItemIsolation(ctx context.Context, subject, itemID string, level model.AccessLevel) error {
	if level < model.AccessWrite || model.PrincipalItem(subject) == "" {
		return nil
	}
	isolation, err := s.itemIsolation(ctx, itemID)
	if err != nil {
		return err
	}
	return s.requirePlacementIsolation(ctx, subject, isolation)
}

func (s *Server) targetAccess(ctx context.Context, subject string, target model.AccessTarget) (model.AccessLevel, error) {
	if target.Kind == model.AccessTargetItem {
		return s.itemAccess(ctx, subject, target.ID)
	}
	if subject == model.OperatorUser {
		return model.AccessManage, nil
	}
	entries, err := s.Core.Database().AccessEntries()
	if err != nil {
		return model.AccessNone, rpcError(err)
	}
	level := model.TargetAccess(subject, target, entries)
	if target.Kind == model.AccessTargetPlacementProfile && level < model.AccessWrite {
		if own := model.PrincipalItem(subject); own != "" {
			item, err := s.canonical(ctx, own, 0)
			if err != nil {
				return model.AccessNone, err
			}
			if item.Manifest.PlacementProfileName() == target.ID {
				level = model.AccessWrite
			}
		}
	}
	// An item's agent sees the environment its own item holds.
	if target.Kind == model.AccessTargetEnvironment && level < model.AccessView {
		if own := model.PrincipalItem(subject); own != "" {
			item, err := s.canonical(ctx, own, 0)
			if err != nil {
				return model.AccessNone, err
			}
			if item.Manifest.Repository.ID == target.RepositoryID && item.Manifest.Environment == target.ID {
				level = model.AccessView
			}
		}
	}
	// An item's agent works in its own repository, and files work there.
	if target.Kind == model.AccessTargetRepository && level < model.AccessWrite && s.ownRepository(ctx, subject) == target.ID {
		level = model.AccessWrite
	}
	return level, nil
}

// ownRepository is the repository of the item whose agent subject is, or "".
func (s *Server) ownRepository(ctx context.Context, subject string) string {
	itemID := model.PrincipalItem(subject)
	if itemID == "" {
		return ""
	}
	item, err := s.canonical(ctx, itemID, 0)
	if err != nil {
		return ""
	}
	return item.Manifest.Repository.ID
}

// repositoryLevels are the levels an item's agent needs on the repository a
// call names. People pass through the repository administrator.
var repositoryLevels = map[string]model.AccessLevel{
	corev1connect.RepositoryServiceGetRepositoryProcedure:         model.AccessView,
	corev1connect.RepositoryServiceGetRepositoryStatusProcedure:   model.AccessView,
	corev1connect.RepositoryServiceGetRepositorySettingsProcedure: model.AccessView,
	corev1connect.RepositoryServiceGetCheckoutSetupProcedure:      model.AccessView,
	corev1connect.RepositoryServiceGetEnvironmentProcedure:        model.AccessView,
	corev1connect.RepositoryServiceListEnvironmentsProcedure:      model.AccessView,
	corev1connect.RepositoryServiceListRepositoryFilesProcedure:   model.AccessView,
	corev1connect.RepositoryServiceSearchRepositoryFilesProcedure: model.AccessView,
	corev1connect.RepositoryServiceSyncRepositoryProcedure:        model.AccessWrite,
	corev1connect.ItemServiceCreateItemProcedure:                  model.AccessWrite,
	corev1connect.LifecycleServiceCreateAndStartItemProcedure:     model.AccessWrite,
}

// requireRepositoryLevel checks an item's agent's access to the repository
// a call names: filing work in another repository, or reading it, takes a
// person's grant.
func (s *Server) requireRepositoryLevel(ctx context.Context, procedure string, message any) error {
	needed, ok := repositoryLevels[procedure]
	if !ok || !caller(ctx).principal.item() {
		return nil
	}
	read := procedures[procedure].repository
	if read == nil {
		return nil
	}
	repository := read(message)
	if repository == "" {
		return nil
	}
	return s.requireTargetLevel(ctx, procedure, model.AccessTarget{Kind: model.AccessTargetRepository, ID: repository}, needed)
}

// mayViewRepository says whether the caller may see a repository.
func (s *Server) mayViewRepository(ctx context.Context, repositoryID string) bool {
	who := caller(ctx).principal
	if !who.item() {
		return true
	}
	level, err := s.targetAccess(ctx, who.String(), model.AccessTarget{Kind: model.AccessTargetRepository, ID: repositoryID})
	return err == nil && level >= model.AccessView
}

// requireTargetLevel checks a resolved resource, including bare branches.
func (s *Server) requireTargetLevel(ctx context.Context, procedure string, target model.AccessTarget, needed model.AccessLevel) error {
	if target.Kind == model.AccessTargetItem {
		return s.requireLevel(ctx, procedure, target.ID, needed)
	}
	who := caller(ctx).principal
	has, err := s.targetAccess(ctx, who.String(), target)
	if err != nil {
		return err
	}
	if has < needed {
		hint := ""
		if who.item() {
			switch target.Kind {
			case model.AccessTargetBranch:
				hint = fmt.Sprintf("; ask your user: wi access grant --item %s --on-branch %q --repo %s --level %s --for %s", who.itemID, target.ID, target.RepositoryID, needed, suggestedGrantFor)
			case model.AccessTargetPlacementProfile:
				hint = fmt.Sprintf("; ask your user: wi access grant --item %s --on-placement-profile %q --level %s --for %s", who.itemID, target.ID, needed, suggestedGrantFor)
			case model.AccessTargetProfile:
				hint = fmt.Sprintf("; ask your user: wi access grant --item %s --on-profile %q --level %s --for %s", who.itemID, target.ID, needed, suggestedGrantFor)
			case model.AccessTargetEnvironment:
				hint = fmt.Sprintf("; ask your user: wi access grant --item %s --on-env %s --repo %s --level %s --for %s", who.itemID, target.ID, target.RepositoryID, needed, suggestedGrantFor)
			case model.AccessTargetRepository:
				hint = fmt.Sprintf("; ask your user: wi access grant --item %s --on-repo %s --level %s --for %s", who.itemID, target.ID, needed, suggestedGrantFor)
			}
			if s.accessRequests.recordTargetNotice(who.String(), target, needed) && s.startCallback() {
				go func() {
					defer s.callbacks.Done()
					ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
					defer cancel()
					s.noticeTargetRefusal(ctx, who.String(), target, needed, hint)
				}()
			}
		}
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%s has %s access to %s %s in repository %s and needs %s%s", who, has, target.Kind, target.ID, target.RepositoryID, needed, hint))
	}
	s.accessRequests.forgetTargetNotice(who.String(), target)
	return nil
}

// authorizeRequest refines calls whose required level depends on the body.
func (s *Server) authorizeRequest(ctx context.Context, procedure string, message any) error {
	who := caller(ctx).principal
	item := requestItem(procedure, message)
	own := who.item() && who.itemID == item
	switch r := message.(type) {
	case *v1.SetReviewIntentRequest:
		if own && reviewcore.ValidVerdict(coreApprovalKind(r.Kind)) {
			return connect.NewError(connect.CodePermissionDenied, errors.New("an item's own agent cannot give a verdict on its work"))
		}
	case *v1.PublishReviewRoundRequest:
		// A round is a review: comments with a verdict. An agent does not
		// review its own work; it replies to the threads of a review.
		if own {
			return connect.NewError(connect.CodePermissionDenied, errors.New("an item's own agent does not publish review rounds on its work; reply to the review's threads instead"))
		}
		if r.Verdict == nil {
			return invalid("a verdict is required when publishing a review round")
		}
	}

	if err := s.requireRepositoryLevel(ctx, procedure, message); err != nil {
		return err
	}
	if rule := procedures[procedure]; rule.levelFor != nil {
		return s.requireLevel(ctx, procedure, requestItem(procedure, message), rule.levelFor(message))
	}
	return nil
}

// mayGrant implements the grant rule. Manage grants anything; view and
// message pass only to delegations. Workspace write and control never pass.
func (s *Server) mayGrant(ctx context.Context, who principal, subject string, target model.AccessTarget, level model.AccessLevel) bool {
	if target.Kind == model.AccessTargetBranch || target.Kind == model.AccessTargetEveryItem || subject == model.EveryItemPrincipal {
		return s.repositoryAdmin(who, target.RepositoryID)
	}
	has, err := s.targetAccess(ctx, who.String(), target)
	if err != nil {
		return false
	}
	to := model.PrincipalItem(subject)
	delegated := who.item() && to != "" && s.delegatedBy(ctx, who.itemID, to)
	return model.MayGrantAccess(has, level, delegated)
}

// agentMayGrantLevel is used by refusal notices as the delegation's owner.
func (s *Server) agentMayGrantLevel(ctx context.Context, agent, subject, itemID string, level model.AccessLevel) bool {
	return s.mayGrant(ctx, principal{kind: credential.Item, itemID: agent}, subject, model.AccessTarget{Kind: model.AccessTargetItem, ID: itemID}, level)
}

func targetFromAPI(target *v1.AccessTarget) (model.AccessTarget, error) {
	if target == nil {
		return model.AccessTarget{}, invalid("target is required")
	}
	kinds := map[v1.AccessTargetKind]model.AccessTargetKind{
		v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM:              model.AccessTargetItem,
		v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH:            model.AccessTargetBranch,
		v1.AccessTargetKind_ACCESS_TARGET_KIND_PROFILE:           model.AccessTargetProfile,
		v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE: model.AccessTargetPlacementProfile,
		v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM:        model.AccessTargetEveryItem,
		v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY:        model.AccessTargetRepository,
		v1.AccessTargetKind_ACCESS_TARGET_KIND_ENVIRONMENT:       model.AccessTargetEnvironment,
	}
	kind, ok := kinds[target.Kind]
	if !ok {
		return model.AccessTarget{}, invalid("valid target kind is required")
	}
	out := model.AccessTarget{Kind: kind, ID: strings.TrimSpace(target.Id), RepositoryID: strings.TrimSpace(target.RepositoryId)}
	if err := out.Validate(); err != nil {
		return model.AccessTarget{}, invalid(err.Error())
	}
	return out, nil
}

func targetToAPI(target model.AccessTarget) *v1.AccessTarget {
	kinds := map[model.AccessTargetKind]v1.AccessTargetKind{
		model.AccessTargetItem:             v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM,
		model.AccessTargetBranch:           v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH,
		model.AccessTargetProfile:          v1.AccessTargetKind_ACCESS_TARGET_KIND_PROFILE,
		model.AccessTargetPlacementProfile: v1.AccessTargetKind_ACCESS_TARGET_KIND_PLACEMENT_PROFILE,
		model.AccessTargetRepository:       v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY,
		model.AccessTargetEveryItem:        v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM,
		model.AccessTargetEnvironment:      v1.AccessTargetKind_ACCESS_TARGET_KIND_ENVIRONMENT,
	}
	return &v1.AccessTarget{Kind: kinds[target.Kind], Id: target.ID, RepositoryId: target.RepositoryID}
}

func (s *Server) ListAccess(ctx context.Context, req *connect.Request[v1.ListAccessRequest]) (*connect.Response[v1.ListAccessResponse], error) {
	entries, err := s.Core.Database().AccessEntries()
	if err != nil {
		return nil, rpcError(err)
	}
	who := caller(ctx).principal
	out := &v1.ListAccessResponse{Entries: []*v1.AccessEntry{}}
	for _, entry := range entries {
		if entry.Subject != who.String() && !(who.item() && entry.Subject == model.EveryItemPrincipal) && !s.mayGrant(ctx, who, entry.Subject, entry.Target, entry.Level) {
			continue
		}
		out.Entries = append(out.Entries, accessEntry(entry))
	}
	return response(out, nil)
}

func (s *Server) GrantAccess(ctx context.Context, req *connect.Request[v1.GrantAccessRequest]) (*connect.Response[v1.GrantAccessResponse], error) {
	r := req.Msg
	target, err := targetFromAPI(r.Target)
	if err != nil {
		return nil, err
	}
	if target.Kind == model.AccessTargetItem {
		if _, err := s.canonical(ctx, target.ID, 0); err != nil {
			return nil, rpcError(err)
		}
	}
	if id := model.PrincipalItem(r.Subject); id != "" {
		if _, err := s.canonical(ctx, id, 0); err != nil {
			return nil, rpcError(err)
		}
	}
	subject := strings.TrimSpace(r.Subject)
	level := model.AccessLevel(r.Level)
	if target.Kind == model.AccessTargetEveryItem && target.RepositoryID != "" {
		if _, err := s.repo(ctx, target.RepositoryID); err != nil {
			return nil, err
		}
	}
	var expiresAt *time.Time
	if r.ExpiresAt != nil {
		if err := r.ExpiresAt.CheckValid(); err != nil {
			return nil, invalid("expires_at: " + err.Error())
		}
		at := r.ExpiresAt.AsTime().UTC()
		if !at.After(time.Now()) {
			return nil, invalid("expires_at must be in the future")
		}
		expiresAt = &at
	}
	if target.Kind == model.AccessTargetRepository && level == model.AccessMessage {
		return nil, invalid("a repository takes view, write or manage: there is nothing to message")
	}
	if !s.mayGrant(ctx, caller(ctx).principal, subject, target, level) {
		return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("granting %s requires manage on the target; only view or message may pass to your delegations, and branch or every-item grants require the repository administrator; ask your user", level))
	}
	if target.Kind == model.AccessTargetItem && level >= model.AccessWrite {
		if err := s.requireItemIsolation(ctx, subject, target.ID, level); err != nil {
			return nil, err
		}
	}
	entry, err := s.Core.Database().GrantAccess(model.AccessEntry{Subject: subject, Target: target, Level: level, GrantedBy: model.ActorFrom(ctx), GrantedAt: time.Now().UTC(), ExpiresAt: expiresAt})
	if err != nil {
		return nil, rpcError(err)
	}
	if grantee := model.PrincipalItem(subject); grantee != "" {
		origin := model.ActingOrigin(ctx)
		s.noticeFact(origin, grantee, noticeGranted, fmt.Sprintf("wi notice: %s granted you %s on %s, %s.", s.someone(ctx, grantee, origin.Actor), level, s.targetText(ctx, target), grantEnds(entry.ExpiresAt)))
	}
	return response(&v1.GrantAccessResponse{Entry: accessEntry(entry)}, nil)
}

func (s *Server) RevokeAccess(ctx context.Context, req *connect.Request[v1.RevokeAccessRequest]) (*connect.Response[v1.RevokeAccessResponse], error) {
	if strings.TrimSpace(req.Msg.EntryId) == "" {
		return nil, invalid("entry_id is required")
	}
	entries, err := s.Core.Database().AccessEntries()
	if err != nil {
		return nil, rpcError(err)
	}
	who := caller(ctx).principal
	for _, entry := range entries {
		if entry.ID != req.Msg.EntryId {
			continue
		}
		if !s.mayGrant(ctx, who, entry.Subject, entry.Target, entry.Level) {
			return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("revoking access requires permission to grant that entry"))
		}
		// A person's grant is theirs to revoke: an agent revokes only what
		// agents granted.
		if who.item() && model.PrincipalItem(entry.GrantedBy) == "" {
			return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("that entry was granted by %s: only a person revokes a person's grant", entry.GrantedBy))
		}
	}
	if err := s.Core.Database().RevokeAccess(req.Msg.EntryId); err != nil {
		return nil, rpcError(err)
	}
	return response(&v1.RevokeAccessResponse{}, nil)
}

func accessEntry(entry model.AccessEntry) *v1.AccessEntry {
	out := &v1.AccessEntry{Id: entry.ID, Subject: entry.Subject, Target: targetToAPI(entry.Target), Level: v1.AccessLevel(entry.Level), GrantedBy: entry.GrantedBy, GrantedAt: stamp(entry.GrantedAt)}
	if entry.ExpiresAt != nil {
		out.ExpiresAt = stamp(*entry.ExpiresAt)
	}
	return out
}

// grantEnds says, for a grantee's notice, when a grant ends.
func grantEnds(expiresAt *time.Time) string {
	if expiresAt == nil {
		return "until revoked"
	}
	return "until " + expiresAt.Local().Format("2006-01-02 15:04:05 MST")
}

// viewable keeps the items the caller may view, in order.
func (s *Server) viewable(ctx context.Context, itemIDs []string) []string {
	who := caller(ctx).principal
	if len(itemIDs) == 0 {
		return itemIDs
	}
	out := []string{}
	for _, id := range itemIDs {
		if level, err := s.itemAccess(ctx, who.String(), id); err == nil && level >= model.AccessView {
			out = append(out, id)
		}
	}
	return out
}

// viewableJobs keeps the jobs the caller may see: those of items it may
// view, and for an item's agent no job that names no item.
func (s *Server) viewableJobs(ctx context.Context, jobs []*v1.Job) []*v1.Job {
	if s.installationAdmin(caller(ctx).principal) {
		return jobs
	}
	ids := map[string]bool{}
	for _, id := range s.viewable(ctx, jobItems(jobs)) {
		ids[id] = true
	}
	out := []*v1.Job{}
	for _, job := range jobs {
		if ids[job.ItemId] || job.PlacementProfile != "" && s.jobVisible(ctx, job) {
			out = append(out, job)
		}
	}
	return out
}

func jobItems(jobs []*v1.Job) []string {
	out := []string{}
	for _, job := range jobs {
		if job.ItemId != "" {
			out = append(out, job.ItemId)
		}
	}
	return out
}

// CheckAccess says what an item's agent may do to each of the items asked
// about.
func (s *Server) CheckAccess(ctx context.Context, req *connect.Request[v1.CheckAccessRequest]) (*connect.Response[v1.CheckAccessResponse], error) {
	subject := strings.TrimSpace(req.Msg.Subject)
	if model.PrincipalItem(subject) == "" {
		return nil, invalid("subject must be an item's agent, item:<id>")
	}
	if len(req.Msg.Targets) > 200 {
		return nil, invalid("at most 200 targets at a time")
	}
	out := &v1.CheckAccessResponse{TargetAccess: []*v1.TargetAccess{}}
	for _, raw := range req.Msg.Targets {
		target, err := targetFromAPI(raw)
		if err != nil {
			return nil, err
		}
		level, err := s.targetAccess(ctx, subject, target)
		if err != nil {
			return nil, err
		}
		out.TargetAccess = append(out.TargetAccess, &v1.TargetAccess{Target: targetToAPI(target), Level: v1.AccessLevel(level)})
	}
	return response(out, nil)
}

// mentionPattern finds the items a message mentions, as the web writes them:
// [title](wi:<id>) or [title](wi:<id> "slug").
var mentionPattern = regexp.MustCompile(`\]\(wi:([0-9A-HJKMNP-TV-Z]{26})(?: "[^"]*")?\)`)

// grantMentioned lets an item's agent read the items a person's message to
// it mentions: its item gains view access to each it could not view. A
// level it has is never lowered, and an agent's message grants nothing.
func (s *Server) grantMentioned(ctx context.Context, itemID, text string) {
	actor := model.ActorFrom(ctx)
	if actor == "" || model.PrincipalItem(actor) != "" {
		return
	}
	subject := model.ItemPrincipal(itemID)
	seen := map[string]bool{itemID: true}
	for _, match := range mentionPattern.FindAllStringSubmatch(text, 64) {
		mentioned := match[1]
		if seen[mentioned] {
			continue
		}
		seen[mentioned] = true
		level, err := s.itemAccess(ctx, subject, mentioned)
		if err != nil || level >= model.AccessView {
			continue
		}
		_, _ = s.Core.Database().GrantAccess(model.AccessEntry{Subject: subject, Target: model.AccessTarget{Kind: model.AccessTargetItem, ID: mentioned}, Level: model.AccessView, GrantedBy: actor, GrantedAt: time.Now().UTC()})
	}
}
