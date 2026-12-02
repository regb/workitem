package coordinator

import (
	"bytes"
	"encoding/json"
	"sync"
	"time"
)

// observationClock remembers when reconciliation last confirmed each item's
// agent observation. A pass that finds nothing new but the time leaves the
// stored record alone and confirms it here instead: rewriting every active
// item every two seconds only to advance timestamps kept a write
// transaction, a file sync and page churn going while nothing changed.
//
// The clock is the daemon's memory, not durable state. After a restart the
// stored timestamps are as old as the last real change until the first pass
// confirms them, which is when they are, in fact, unconfirmed.
type observationClock struct {
	mu        sync.Mutex
	confirmed map[string]observationTimes
}

type observationTimes struct {
	observed, worktree time.Time
}

// confirm records that itemID's stored observation was current at observed,
// its worktree part at worktree.
func (c *observationClock) confirm(itemID string, observed, worktree time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.confirmed == nil {
		c.confirmed = map[string]observationTimes{}
	}
	times := c.confirmed[itemID]
	if observed.After(times.observed) {
		times.observed = observed
	}
	if worktree.After(times.worktree) {
		times.worktree = worktree
	}
	c.confirmed[itemID] = times
}

// apply advances an observation's timestamps to when it was last confirmed.
// A later stored write keeps its own, later times.
func (c *observationClock) apply(observation *AgentObservation) {
	c.mu.Lock()
	times, found := c.confirmed[observation.WorkItemID]
	c.mu.Unlock()
	if !found {
		return
	}
	if times.observed.After(observation.ObservedAt) {
		observation.ObservedAt = times.observed
	}
	if times.worktree.After(observation.WorktreeObservedAt) {
		observation.WorktreeObservedAt = times.worktree
	}
}

// retain forgets items a pass no longer observes, such as closed ones.
func (c *observationClock) retain(active map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for itemID := range c.confirmed {
		if !active[itemID] {
			delete(c.confirmed, itemID)
		}
	}
}

// AgentObservation reads an item's stored agent observation as of when
// reconciliation last confirmed it.
func (d *Database) AgentObservation(itemID string, observation *AgentObservation) (bool, error) {
	found, err := d.ReadProjection(AgentObservationProjection, itemID, observation)
	if found && err == nil {
		d.observations.apply(observation)
	}
	return found, err
}

// observationContent is what an observation says, without when it was
// observed: two passes that agree on it need not store it again.
func observationContent(observation AgentObservation) ([]byte, error) {
	observation.ObservedAt, observation.WorktreeObservedAt = time.Time{}, time.Time{}
	return json.Marshal(observation)
}

// sameObservation reports whether two observations differ at most in when
// they were observed.
func sameObservation(left, right AgentObservation) bool {
	a, errA := observationContent(left)
	b, errB := observationContent(right)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}
