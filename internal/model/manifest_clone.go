package model

import (
	"maps"
	"slices"
)

// Clone copies the manifest and everything it refers to, so that a change to
// either is not seen in the other.
func (m Manifest) Clone() Manifest {
	m.Checkout.Claim = clonePointer(m.Checkout.Claim)
	if claim := m.Checkout.Claim; claim != nil {
		claim.Placement = clonePointer(claim.Placement)
		if p := claim.Placement; p != nil {
			p.DriverCommand = slices.Clone(p.DriverCommand)
			p.Handle = slices.Clone(p.Handle)
			p.Config = slices.Clone(p.Config)
			p.PassEnvironment = slices.Clone(p.PassEnvironment)
			p.Environment = maps.Clone(p.Environment)
			p.EnvironmentSecrets = maps.Clone(p.EnvironmentSecrets)
			p.Labels = maps.Clone(p.Labels)
		}
		claim.Reuse = clonePointer(claim.Reuse)
		if r := claim.Reuse; r != nil {
			r.Removed, r.Kept = slices.Clone(r.Removed), slices.Clone(r.Kept)
		}
	}
	m.PrimaryConversation = clonePointer(m.PrimaryConversation)
	m.AgentSettings = maps.Clone(m.AgentSettings)
	m.Labels = slices.Clone(m.Labels)
	m.SnoozedUntil = clonePointer(m.SnoozedUntil)
	m.Blockers = slices.Clone(m.Blockers)
	for i := range m.Blockers {
		b := &m.Blockers[i]
		b.Until, b.Meta = clonePointer(b.Until), maps.Clone(b.Meta)
	}
	m.FollowUps = slices.Clone(m.FollowUps)
	m.Upstream = clonePointer(m.Upstream)
	m.About = clonePointer(m.About)
	m.RenderRecord = clonePointer(m.RenderRecord)
	if m.RenderRecord != nil {
		m.RenderRecord.Sources = slices.Clone(m.RenderRecord.Sources)
	}
	return m
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	value := *p
	return &value
}
