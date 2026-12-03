package daemonapi

import (
	"connectrpc.com/connect"
	"context"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apiview"
	"github.com/regb/workitem/internal/app"
	reviewcore "github.com/regb/workitem/internal/app/core/review"
	"github.com/regb/workitem/internal/model"
)

func (s *Server) GetReviewIntent(ctx context.Context, req *connect.Request[v1.GetReviewIntentRequest]) (*connect.Response[v1.GetReviewIntentResponse], error) {
	r := req.Msg
	state, err := s.App.ReviewRecordsFor(ctx, resolve(r.ItemId))
	if err != nil {
		return nil, checkpointError(err)
	}
	if _, err := state.Find(r.RevisionId); err != nil {
		return nil, checkpointError(err)
	}
	out := &v1.GetReviewIntentResponse{Version: uint32(state.Version), Approved: state.Approved(r.RevisionId)}
	for _, a := range state.Approvals {
		if a.Revision == r.RevisionId {
			out.Approvals = append(out.Approvals, apiview.ReviewApproval(a))
		}
	}
	return response(out, nil)
}
func (s *Server) SetReviewIntent(ctx context.Context, req *connect.Request[v1.SetReviewIntentRequest]) (*connect.Response[v1.SetReviewIntentResponse], error) {
	r := req.Msg
	manageRequest := false
	if r.Kind == v1.ApprovalKind_APPROVAL_KIND_WITHDRAW_REQUEST {
		level, err := s.itemAccess(ctx, caller(ctx).principal.String(), r.ItemId)
		if err != nil {
			return nil, err
		}
		manageRequest = level >= model.AccessManage
	}
	out, err := s.App.MutateReview(ctx, app.ReviewMutationOptions{ResolveOptions: resolve(r.ItemId), ExpectedVersion: uint64(r.ExpectedVersion), ClaimID: r.ExpectedClaimId, ClaimGeneration: uint64(r.ExpectedClaimGeneration), Mutation: reviewcore.Mutation{ManageRequest: manageRequest, OperationID: r.OperationId, Kind: "intent", Revision: r.RevisionId, Intent: coreApprovalKind(r.Kind), Message: r.Message, Actor: caller(ctx).principal.String(), Target: reviewcore.Target{Branch: r.TargetBranch}, Rebase: r.Rebase}})
	if err != nil {
		return nil, checkpointError(err)
	}
	if !out.Reused {
		s.noticeReviewVerdict(ctx, r.ItemId, r.RevisionId, coreApprovalKind(r.Kind), r.Message)
	}
	if r.Kind == v1.ApprovalKind_APPROVAL_KIND_REQUEST_REVIEW && !out.Reused {
		if err := s.noticeMergeRequest(ctx, r.ItemId); err != nil {
			return nil, partial(err, r.ItemId, "recorded merge request")
		}
	}
	return response(&v1.SetReviewIntentResponse{Result: reviewMutation(out)}, nil)
}
