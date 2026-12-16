// Package review contains item-scoped review content and pure mutation rules.
package review

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

type Exclusion struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}
type Revision struct {
	ID        string      `json:"id"`
	CaptureID string      `json:"capture_id"`
	Ref       string      `json:"ref"`
	Commit    string      `json:"commit"`
	Tree      string      `json:"tree"`
	Head      string      `json:"head"`
	Branch    string      `json:"branch"`
	Detached  bool        `json:"detached,omitempty"`
	Base      string      `json:"base"`
	CreatedAt time.Time   `json:"created_at"`
	Trigger   string      `json:"trigger"`
	Excluded  []Exclusion `json:"excluded,omitempty"`
}
type Anchor struct {
	Revision     string `json:"revision"`
	FromRevision string `json:"from_revision,omitempty"`
	Path         string `json:"path,omitempty"`
	Side         string `json:"side,omitempty"`
	StartLine    uint32 `json:"start_line,omitempty"`
	EndLine      uint32 `json:"end_line,omitempty"`
	BlobSHA256   string `json:"blob_sha256,omitempty"`
}
type Message struct {
	ID         string    `json:"id"`
	Role       string    `json:"role"`
	Body       string    `json:"body"`
	Revision   string    `json:"revision"`
	Round      string    `json:"round,omitempty"`
	Addressed  bool      `json:"addressed,omitempty"`
	Resolution string    `json:"resolution,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}
type Thread struct {
	ID       string    `json:"id"`
	Anchor   Anchor    `json:"anchor"`
	Messages []Message `json:"messages"`
}

func (t Thread) Status() string {
	status := "open"
	for _, m := range t.Messages {
		if m.Role == "reviewer" && m.Resolution != "" {
			status = m.Resolution
		}
		if m.Role == "agent" && m.Addressed && status != "resolved" && status != "withdrawn" {
			status = "addressed"
		}
	}
	return status
}

type Draft struct {
	ID         string `json:"id"`
	Thread     string `json:"thread,omitempty"`
	Anchor     Anchor `json:"anchor"`
	Body       string `json:"body"`
	Resolution string `json:"resolution,omitempty"`
}
type Round struct {
	ID           string     `json:"id"`
	Revision     string     `json:"revision"`
	FromRevision string     `json:"from_revision,omitempty"`
	Messages     []string   `json:"messages"`
	CreatedAt    time.Time  `json:"created_at"`
	NotifiedAt   *time.Time `json:"notified_at,omitempty"`
	CommandID    string     `json:"command_id,omitempty"`
}

// Target is resolved once when a merge is requested.
type Target struct {
	Branch       string `json:"branch"`
	ItemID       string `json:"item_id,omitempty"`
	RepositoryID string `json:"repository_id"`
}

type Approval struct {
	Actor       string `json:"actor,omitempty"`
	Target      Target `json:"target,omitempty"`
	Rebase      bool   `json:"rebase,omitempty"`
	Conflicting bool   `json:"conflicting,omitempty"`
	// CarriedFrom names the revision a verdict was given on, when it was
	// carried onto this one because this one rebases the same change.
	CarriedFrom string    `json:"carried_from,omitempty"`
	ID          string    `json:"id"`
	Revision    string    `json:"revision"`
	Kind        string    `json:"kind"`
	Message     string    `json:"message,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}
type Merge struct {
	Actor              string    `json:"actor,omitempty"`
	NotWhatWasReviewed bool      `json:"not_what_was_reviewed,omitempty"`
	RequestID          string    `json:"request_id,omitempty"`
	Revision           string    `json:"revision"`
	Commit             string    `json:"commit"`
	Tree               string    `json:"tree"`
	Target             string    `json:"target"`
	Before             string    `json:"before"`
	After              string    `json:"after"`
	CreatedAt          time.Time `json:"created_at"`
}
type CaptureGap struct {
	ID        string    `json:"id"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}
type Receipt struct {
	Digest   string   `json:"digest"`
	Kind     string   `json:"kind"`
	Revision string   `json:"revision,omitempty"`
	Round    string   `json:"round,omitempty"`
	Draft    string   `json:"draft,omitempty"`
	Approval string   `json:"approval,omitempty"`
	Threads  []string `json:"threads,omitempty"`
}

// Version is an optimistic record revision, not a storage schema or Git tip.
type State struct {
	ItemID         string             `json:"item_id"`
	RepositoryID   string             `json:"repository_id"`
	Version        uint64             `json:"version"`
	Base           string             `json:"base,omitempty"`
	NextDraft      uint64             `json:"next_draft"`
	NextMessage    uint64             `json:"next_message"`
	Revisions      []Revision         `json:"revisions"`
	Threads        []Thread           `json:"threads"`
	Drafts         []Draft            `json:"drafts"`
	Rounds         []Round            `json:"rounds"`
	Approvals      []Approval         `json:"approvals"`
	Merges         []Merge            `json:"merges"`
	Gaps           []CaptureGap       `json:"gaps"`
	Operations     map[string]Receipt `json:"operations"`
	OperationOrder []string           `json:"operation_order"`
}

func New(item, repository string) State {
	return State{ItemID: item, RepositoryID: repository, Operations: map[string]Receipt{}}
}

const MaxReceipts = 200

func (s *State) RememberOperation(id string, r Receipt) {
	if s.Operations == nil {
		s.Operations = map[string]Receipt{}
	}
	if _, exists := s.Operations[id]; !exists {
		s.OperationOrder = append(s.OperationOrder, id)
	}
	s.Operations[id] = r
	for len(s.OperationOrder) > MaxReceipts {
		delete(s.Operations, s.OperationOrder[0])
		s.OperationOrder = s.OperationOrder[1:]
	}
}
func ValidBody(s string) bool {
	return utf8.ValidString(s) && len(s) <= 32<<10 && !strings.ContainsRune(s, 0)
}
func ValidRecordID(id, prefix string) bool {
	if !strings.HasPrefix(id, prefix) || len(id) <= len(prefix) || len(id) > 24 || id[len(prefix)] == '0' {
		return false
	}
	for _, r := range id[len(prefix):] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
func (s State) Find(id string) (Revision, error) {
	for _, r := range s.Revisions {
		if r.ID == id {
			return r, nil
		}
	}
	return Revision{}, errors.New("review revision not found")
}
func (s *State) Thread(id string) (*Thread, error) {
	for i := range s.Threads {
		if s.Threads[i].ID == id {
			return &s.Threads[i], nil
		}
	}
	return nil, errors.New("review thread not found")
}
func (s *State) Round(id string) (*Round, error) {
	for i := range s.Rounds {
		if s.Rounds[i].ID == id {
			return &s.Rounds[i], nil
		}
	}
	return nil, errors.New("review round not found")
}
func (s *State) AddRevision(r Revision) Revision {
	if r.Base != "" {
		s.Base = r.Base
	} else if s.Base == "" {
		s.Base = r.Head
	}
	r.ID = fmt.Sprintf("r%d", len(s.Revisions)+1)
	r.Base = s.Base
	s.Revisions = append(s.Revisions, r)
	return r
}

// Unchanged finds the revision a new snapshot repeats, so that no revision is
// recorded twice: the latest one, when the snapshot has its files and its
// exclusions, whatever HEAD it was taken on. Among identical copies just
// before it, recorded before captures were reused, it is the latest one a
// reviewer gave a verdict on, so that the verdict still applies.
func (s State) Unchanged(snapshot Revision) (Revision, bool) {
	n := len(s.Revisions)
	if n == 0 || !sameContent(s.Revisions[n-1], snapshot) {
		return Revision{}, false
	}
	for i := n - 1; i >= 0 && sameContent(s.Revisions[i], snapshot); i-- {
		if s.hasVerdict(s.Revisions[i].ID) {
			return s.Revisions[i], true
		}
	}
	return s.Revisions[n-1], true
}

// sameContent tells whether two snapshots hold the same files and leave
// the same ones out.
func sameContent(a, b Revision) bool {
	return a.Tree != "" && a.Tree == b.Tree && sameExclusions(a, b)
}

// sameExclusions tells whether two snapshots leave the same files out.
func sameExclusions(a, b Revision) bool {
	if len(a.Excluded) != len(b.Excluded) {
		return false
	}
	excluded := map[Exclusion]bool{}
	for _, e := range a.Excluded {
		excluded[e] = true
	}
	for _, e := range b.Excluded {
		if !excluded[e] {
			return false
		}
	}
	return true
}

func (s State) hasVerdict(revision string) bool {
	for _, a := range s.Approvals {
		if a.Revision == revision && ValidVerdict(a.Kind) {
			return true
		}
	}
	return false
}

func (s State) Approved(revision string) bool {
	return len(s.Unmet(revision, []Requirement{{}})) == 0
}

// Verdicts lists each reviewer's standing verdict on revision, in the
// order reviewers first gave one: their latest approve or request for
// changes. A withdrawn approval leaves none.
func (s State) Verdicts(revision string) []Approval {
	latest := map[string]Approval{}
	var order []string
	for _, a := range s.Approvals {
		if a.Revision != revision || !ValidVerdict(a.Kind) {
			continue
		}
		if _, seen := latest[a.Actor]; !seen {
			order = append(order, a.Actor)
		}
		latest[a.Actor] = a
	}
	var out []Approval
	for _, actor := range order {
		if a := latest[actor]; a.Kind != "withdraw_approval" {
			out = append(out, a)
		}
	}
	return out
}

// RebaseCandidate is the latest revision, when a new snapshot could hold
// its change rebased onto another base: their bases differ and they leave
// out the same files. Whether it does is Git's to tell.
func (s State) RebaseCandidate(snapshot Revision) (Revision, bool) {
	n := len(s.Revisions)
	if n == 0 {
		return Revision{}, false
	}
	last := s.Revisions[n-1]
	if last.Base == "" || snapshot.Base == "" || last.Base == snapshot.Base || last.Commit == "" || !sameExclusions(last, snapshot) {
		return Revision{}, false
	}
	return last, true
}

// CarryVerdicts gives revision to the standing verdicts of revision from,
// which holds the same change on an older base, as Gerrit copies votes
// across a trivial rebase. Each keeps its reviewer, message and time, and
// names the revision it was first given on. It returns how many it carried.
func (s *State) CarryVerdicts(from, to string) int {
	verdicts := s.Verdicts(from)
	for _, v := range verdicts {
		origin := v.CarriedFrom
		if origin == "" {
			origin = from
		}
		s.Approvals = append(s.Approvals, Approval{ID: fmt.Sprintf("a%d", len(s.Approvals)+1), Revision: to, Kind: v.Kind, Message: v.Message, Actor: v.Actor, CreatedAt: v.CreatedAt, CarriedFrom: origin})
	}
	return len(verdicts)
}

// Standing is where review of the item stands: the verdicts on the latest
// revision that has any, and whether that is the latest revision.
type Standing struct {
	Revision string
	Current  bool
	Verdicts []Approval
}

// Standing reports the latest reviewed revision, and false when no
// revision has a standing verdict.
func (s State) Standing() (Standing, bool) {
	for i := len(s.Revisions) - 1; i >= 0; i-- {
		if verdicts := s.Verdicts(s.Revisions[i].ID); len(verdicts) > 0 {
			return Standing{Revision: s.Revisions[i].ID, Current: i == len(s.Revisions)-1, Verdicts: verdicts}, true
		}
	}
	return Standing{}, false
}

// Requirement is a merge's need for reviewers' approval of its revision:
// an approve from each of Reviewers, or from any reviewer when it is empty.
// --approved supplies one; rules on a target would supply others.
type Requirement struct {
	Reviewers []string
	// ExcludedReviewers cannot satisfy this requirement or block its merge.
	ExcludedReviewers []string
}

// Unmet says what revision lacks to be merged under requirements, nothing
// when they are met: each reviewer's latest verdict on the revision counts,
// and one asking changes blocks it, whoever gave it.
func (s State) Unmet(revision string, requirements []Requirement) []string {
	latest := map[string]string{}
	var order []string
	for _, a := range s.Approvals {
		if a.Revision != revision || !ValidVerdict(a.Kind) {
			continue
		}
		if _, seen := latest[a.Actor]; !seen {
			order = append(order, a.Actor)
		}
		latest[a.Actor] = a.Kind
	}
	var unmet []string
	blocked := map[string]bool{}
	if len(requirements) == 0 {
		for _, actor := range order {
			if latest[actor] == "request_changes" {
				unmet = append(unmet, "changes requested by "+actor)
			}
		}
	}
	for _, requirement := range requirements {
		excluded := map[string]bool{}
		for _, actor := range requirement.ExcludedReviewers {
			excluded[actor] = true
		}
		for _, actor := range order {
			if !excluded[actor] && latest[actor] == "request_changes" && !blocked[actor] {
				unmet = append(unmet, "changes requested by "+actor)
				blocked[actor] = true
			}
		}
		if len(requirement.Reviewers) == 0 {
			approved := false
			for actor, kind := range latest {
				approved = approved || !excluded[actor] && kind == "approve"
			}
			if !approved {
				unmet = append(unmet, "an approval")
			}
			continue
		}
		for _, reviewer := range requirement.Reviewers {
			if excluded[reviewer] || latest[reviewer] != "approve" {
				unmet = append(unmet, "an approval by "+reviewer)
			}
		}
	}
	return unmet
}

func ValidRequest(actor string, target Target, repository string) bool {
	return strings.TrimSpace(actor) != "" && ValidBody(actor) && strings.TrimSpace(target.Branch) != "" && ValidBody(target.Branch) && target.RepositoryID == repository
}

func ValidVerdict(kind string) bool {
	return kind == "approve" || kind == "withdraw_approval" || kind == "request_changes"
}

func ValidDecision(kind string) bool {
	return kind == "approve" || kind == "withdraw_approval" || kind == "request_review" || kind == "request_changes" || kind == "withdraw_request"
}

// OutstandingRequest returns the latest unwithdrawn, unmerged request.
// The pointer refers to canonical state, allowing fenced conflict updates.
func (s State) OutstandingRequest() *Approval {
	var request *Approval
	for i := range s.Approvals {
		a := &s.Approvals[i]
		switch a.Kind {
		case "request_review":
			// Older informational intents did not capture a merge target.
			request = nil
			if a.Target.Branch != "" && a.Target.RepositoryID == s.RepositoryID && strings.TrimSpace(a.Actor) != "" {
				request = a
			}
		case "withdraw_request":
			if request != nil && a.Revision == request.Revision {
				request = nil
			}
		}
	}
	if request != nil {
		for _, m := range s.Merges {
			if m.RequestID == request.ID {
				return nil
			}
		}
	}
	return request
}

// RecordMerge consumes only the exact request merged. It records no verdict.
func (s *State) RecordMerge(m Merge) bool {
	request := s.OutstandingRequest()
	consumed := request != nil && request.Revision == m.Revision && strings.TrimPrefix(request.Target.Branch, "refs/heads/") == strings.TrimPrefix(m.Target, "refs/heads/")
	if consumed {
		m.RequestID = request.ID
	}
	s.Merges = append(s.Merges, m)
	return consumed
}

func (s State) Validate(item, repository string) error {
	if s.ItemID != item || s.RepositoryID != repository || len(s.Revisions) > 100000 || len(s.Threads) > 100000 || len(s.Drafts) > 512 || len(s.Operations) > MaxReceipts || len(s.OperationOrder) > MaxReceipts {
		return errors.New("invalid review record ownership or size")
	}
	for i, r := range s.Revisions {
		if r.ID != fmt.Sprintf("r%d", i+1) || r.Commit == "" || r.Tree == "" || r.Head == "" || r.Base == "" || r.Ref == "" || r.Detached != (r.Branch == "") {
			return errors.New("invalid review revision")
		}
	}
	for _, t := range s.Threads {
		if !ValidRecordID(t.ID, "t") {
			return errors.New("invalid thread identity")
		}
		if _, err := s.Find(t.Anchor.Revision); err != nil {
			return err
		}
		for _, m := range t.Messages {
			if !ValidBody(m.Body) || m.Role != "agent" && m.Role != "reviewer" {
				return errors.New("invalid review message")
			}
		}
	}
	for _, d := range s.Drafts {
		if !ValidBody(d.Body) {
			return errors.New("invalid draft")
		}
	}
	for _, a := range s.Approvals {
		if a.Kind == "request_review" && (a.Actor != "" || a.Target != (Target{}) || a.Rebase || a.Conflicting) {
			if !ValidRequest(a.Actor, a.Target, s.RepositoryID) {
				return errors.New("invalid merge request")
			}
		}
		if !ValidDecision(a.Kind) || !ValidBody(a.Message) || !ValidBody(a.Actor) {
			return errors.New("invalid approval record")
		}
		if _, err := s.Find(a.Revision); err != nil {
			return err
		}
	}
	return nil
}
