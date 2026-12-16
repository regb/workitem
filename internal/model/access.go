package model

import (
	"fmt"
	"strings"
	"time"
)

// AccessLevel is a ladder: each level includes those below it. Values mirror
// the public API; 3, 4 and 5 are retired and must not be reused.
type AccessLevel int

const (
	AccessNone    AccessLevel = 0
	AccessView    AccessLevel = 1
	AccessMessage AccessLevel = 2
	AccessWrite   AccessLevel = 6
	AccessControl AccessLevel = 7
	AccessManage  AccessLevel = 8
)

var accessNames = map[AccessLevel]string{AccessNone: "none", AccessView: "view", AccessMessage: "message", AccessWrite: "write", AccessControl: "control", AccessManage: "manage"}

func (l AccessLevel) String() string {
	if n, ok := accessNames[l]; ok {
		return n
	}
	return fmt.Sprintf("level(%d)", l)
}
func ParseAccessLevel(name string) (AccessLevel, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "integrate" {
		return AccessNone, fmt.Errorf("integrate access became control or write; choose the level needed")
	}
	for l, n := range accessNames {
		if l != AccessNone && n == name {
			return l, nil
		}
	}
	return AccessNone, fmt.Errorf("unknown access level %q: use view, message, write, control or manage", name)
}

const (
	EveryItemPrincipal = "item:*"
	EveryItem          = "*"
)

type AccessTargetKind string

const (
	AccessTargetItem             AccessTargetKind = "item"
	AccessTargetBranch           AccessTargetKind = "branch"
	AccessTargetProfile          AccessTargetKind = "profile"
	AccessTargetPlacementProfile AccessTargetKind = "placement_profile"
	// AccessTargetRepository is a registered repository: view sees it and
	// its files, write files items in it and syncs it.
	AccessTargetRepository AccessTargetKind = "repository"
	AccessTargetEveryItem  AccessTargetKind = "every_item"
	// AccessTargetEnvironment is a repository's named environment: write
	// gives it to items.
	AccessTargetEnvironment AccessTargetKind = "environment"
)

// AccessTarget names a resource. Branch IDs are branch names within RepositoryID.
// Every-item targets have neither an ID nor a repository.
type AccessTarget struct {
	Kind         AccessTargetKind `json:"kind"`
	ID           string           `json:"id,omitempty"`
	RepositoryID string           `json:"repository_id,omitempty"`
}

func (t AccessTarget) Validate() error {
	switch t.Kind {
	case AccessTargetItem:
		if !ValidID(t.ID) || t.RepositoryID != "" {
			return fmt.Errorf("item target requires a valid item ID and no repository")
		}
	case AccessTargetBranch:
		if !ValidID(t.RepositoryID) {
			return fmt.Errorf("branch target requires a repository ID")
		}
		if err := ValidateRepositoryBranch(t.ID); err != nil {
			return err
		}
	case AccessTargetPlacementProfile:
		if !ValidPlacementProfileName(t.ID) || t.RepositoryID != "" {
			return fmt.Errorf("placement profile target requires a profile name and no repository")
		}
	case AccessTargetEnvironment:
		if !ValidEnvironmentName(t.ID) || !ValidID(t.RepositoryID) {
			return fmt.Errorf("environment target requires an environment name and a repository ID")
		}
	case AccessTargetProfile:
		if t.ID == "" || strings.TrimSpace(t.ID) != t.ID || strings.ContainsAny(t.ID, "/\\\x00\n\r") || t.RepositoryID != "" {
			return fmt.Errorf("profile target requires a profile name and no repository")
		}
	case AccessTargetRepository:
		if !ValidID(t.ID) || t.RepositoryID != "" {
			return fmt.Errorf("repository target requires a valid repository ID and no other repository")
		}
	case AccessTargetEveryItem:
		if t.ID != "" || t.RepositoryID != "" && !ValidID(t.RepositoryID) {
			return fmt.Errorf("every-item target has no ID, and optionally a valid repository ID")
		}
	default:
		return fmt.Errorf("unknown access target kind %q", t.Kind)
	}
	return nil
}
func (t AccessTarget) String() string {
	if t.Kind == AccessTargetEveryItem {
		if t.RepositoryID != "" {
			return "every_item:" + t.RepositoryID
		}
		return "every_item"
	}
	if t.Kind == AccessTargetBranch {
		return "branch:" + t.RepositoryID + ":" + t.ID
	}
	return string(t.Kind) + ":" + t.ID
}

// AccessEntry grants one subject a level on one target.
type AccessEntry struct {
	ID        string       `json:"id"`
	Subject   string       `json:"subject"`
	Target    AccessTarget `json:"target"`
	Level     AccessLevel  `json:"level"`
	GrantedBy string       `json:"granted_by"`
	GrantedAt time.Time    `json:"granted_at"`
	// ExpiresAt, when set, ends the entry: from that instant on it grants
	// nothing. Without it the entry lasts until revoked.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// Expired reports whether the entry has ended at now. An entry ends at the
// instant its expiry names.
func (e AccessEntry) Expired(now time.Time) bool {
	return e.ExpiresAt != nil && !now.Before(*e.ExpiresAt)
}

func (e AccessEntry) Validate() error {
	if e.Subject != EveryItemPrincipal && PrincipalItem(e.Subject) == "" {
		return fmt.Errorf("access is granted to an item's agent (item:<id>) or every item's (item:*), not %q", e.Subject)
	}
	if err := e.Target.Validate(); err != nil {
		return err
	}
	if _, ok := accessNames[e.Level]; !ok || e.Level == AccessNone {
		return fmt.Errorf("invalid access level %d", e.Level)
	}
	if e.ExpiresAt != nil && !e.ExpiresAt.After(e.GrantedAt) {
		return fmt.Errorf("access expiry %s is not after its grant at %s", e.ExpiresAt.Format(time.RFC3339), e.GrantedAt.Format(time.RFC3339))
	}
	return nil
}

// Matches reports whether the entry applies to subject on target. An
// every-item entry scoped to a repository applies only to that repository's
// items: use ItemTargetAccess, which knows an item's repository.
func (e AccessEntry) Matches(subject string, target AccessTarget) bool {
	return e.matchesSubject(subject) && (e.Target == target || e.Target.Kind == AccessTargetEveryItem && e.Target.RepositoryID == "" && target.Kind == AccessTargetItem)
}

func (e AccessEntry) matchesSubject(subject string) bool {
	return e.Subject == subject || e.Subject == EveryItemPrincipal && PrincipalItem(subject) != ""
}

// ItemTargetAccess checks explicit entries on an item in repositoryID: its
// own entries, every-item entries, and every-item entries scoped to its
// repository.
func ItemTargetAccess(subject, itemID, repositoryID string, entries []AccessEntry) AccessLevel {
	level := AccessNone
	for _, e := range entries {
		if e.Level <= level || !e.matchesSubject(subject) {
			continue
		}
		switch {
		case e.Target.Kind == AccessTargetItem && e.Target.ID == itemID,
			e.Target.Kind == AccessTargetEveryItem && (e.Target.RepositoryID == "" || e.Target.RepositoryID == repositoryID):
			level = e.Level
		}
	}
	return level
}

// TargetAccess checks explicit entries on a resource. Item defaults and owner
// inheritance are applied by ItemAccess instead.
func TargetAccess(subject string, target AccessTarget, entries []AccessEntry) AccessLevel {
	level := AccessNone
	for _, e := range entries {
		if e.Matches(subject, target) && e.Level > level {
			level = e.Level
		}
	}
	return level
}

// OwnsItem is true only for an owner or an owner above, never through a grant.
func OwnsItem(subject string, target Manifest, lookup func(string) (Manifest, bool)) bool {
	if target.OwnerPrincipal() == subject {
		return true
	}
	if lookup != nil {
		for _, owner := range OwnerChain(target, lookup) {
			if ItemPrincipal(owner.ID) == subject || owner.OwnerPrincipal() == subject {
				return true
			}
		}
	}
	return false
}

// MayGrantAccess applies the grant ladder after target-specific admin and
// isolation checks. Only manage can pass workspace or record writes onward;
// lower-level reads and messages may be passed to delegations.
func MayGrantAccess(held, requested AccessLevel, recipientDelegated bool) bool {
	if _, ok := accessNames[requested]; !ok || requested == AccessNone {
		return false
	}
	return held == AccessManage || recipientDelegated && requested <= AccessMessage && held >= requested
}

// ItemAccess combines ownership, agent defaults and entries. Reading an owner
// also exposes its delegations, without granting writes to them.
func ItemAccess(subject string, target Manifest, entries []AccessEntry, lookup func(string) (Manifest, bool)) AccessLevel {
	if OwnsItem(subject, target, lookup) {
		return AccessManage
	}
	level := ItemTargetAccess(subject, target.ID, target.Repository.ID, entries)
	// An item's agent works in its item and moves its branch; governing the
	// item (editing it, driving its own agent, answering its questions) is
	// its owner's.
	if subject == ItemPrincipal(target.ID) && level < AccessWrite {
		level = AccessWrite
	}
	if lookup != nil {
		if own, ok := lookup(PrincipalItem(subject)); ok && own.Owner == ItemPrincipal(target.ID) && level < AccessMessage {
			level = AccessMessage
		}
	}
	if level >= AccessView || lookup == nil {
		return level
	}
	for _, owner := range OwnerChain(target, lookup) {
		if ItemTargetAccess(subject, owner.ID, owner.Repository.ID, entries) >= AccessView {
			return AccessView
		}
	}
	return level
}
