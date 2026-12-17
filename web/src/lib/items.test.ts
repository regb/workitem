import { create } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { describe, expect, it } from 'vitest'
import { AgentStatus, ItemState } from '@/gen/wi/core/v1/common_pb'
import { AccessLevel, ItemObservationSchema, ItemSummarySchema, ListSection, PendingActionKind, PendingActionSchema } from '@/gen/wi/core/v1/items_pb'
import { workListView } from './items'

const row = (id: string, section: ListSection, agentStatus = AgentStatus.UNSPECIFIED) =>
  create(ItemSummarySchema, { id, slug: id, title: id, state: ItemState.ACTIVE, section, repositoryId: 'repo', observation: create(ItemObservationSchema, { agentStatus, unread: true }) })

describe('workListView', () => {
  it('groups rows under the daemon’s sections, in their order, keeping the order of rows', () => {
    const list = workListView(
      [row('b', ListSection.IN_PROGRESS, AgentStatus.BUSY), row('a', ListSection.NEEDS_ATTENTION), row('c', ListSection.NEEDS_FIXING, AgentStatus.PROBLEM), row('d', ListSection.IN_PROGRESS), row('e', ListSection.CLOSED)],
      [{ id: 'repo', name: 'Repo' }],
    )
    expect(list.display_sections.map(section => [section.name, section.items.map(item => item.id)])).toEqual([
      ['NEEDS ATTENTION', ['a']],
      ['NEEDS FIXING', ['c']],
      ['IN PROGRESS', ['b', 'd']],
      ['CLOSED', ['e']],
    ])
    expect(list.display_sections[1].items[0]).toMatchObject({ state: 'active', agent: { status: 'problem' }, unread: true, project_id: 'repo' })
    expect(list.projects).toEqual([{ id: 'repo', name: 'Repo' }])
  })

  it('keeps items ready to merge in needs attention, in their rank, marked', () => {
    const ready = create(ItemSummarySchema, { id: 'm', slug: 'm', title: 'm', state: ItemState.ACTIVE, section: ListSection.NEEDS_ATTENTION, repositoryId: 'repo', observation: create(ItemObservationSchema, { agentStatus: AgentStatus.IDLE, readyToMerge: true }) })
    const list = workListView([row('a', ListSection.NEEDS_ATTENTION), ready, row('b', ListSection.IN_PROGRESS), row('z', ListSection.NEEDS_ATTENTION)], [])
    expect(list.display_sections.map(section => [section.name, section.items.map(item => item.id)])).toEqual([
      ['NEEDS ATTENTION', ['a', 'm', 'z']],
      ['IN PROGRESS', ['b']],
    ])
    expect(list.display_sections[0].items[1].ready_to_merge).toBe(true)
    // An older daemon's section joins them too.
    expect(workListView([row('r', ListSection.READY_TO_MERGE), row('a', ListSection.NEEDS_ATTENTION)], []).display_sections.map(section => section.name)).toEqual(['NEEDS ATTENTION'])
  })

  it('carries each pending action, leaving out kinds it does not know', () => {
    const since = new Date('2026-12-12T10:00:00Z')
    const actions = [
      create(PendingActionSchema, { kind: PendingActionKind.REPLY, summary: 'unread reply', since: timestampFromDate(since) }),
      create(PendingActionSchema, { kind: PendingActionKind.MERGE, summary: 'merge r2 into main', ref: 'r2' }),
      create(PendingActionSchema, { kind: PendingActionKind.QUESTION, summary: 'asks' }),
      create(PendingActionSchema, { kind: PendingActionKind.ACCESS, summary: 'view access to item b', ref: 'b', accessLevel: AccessLevel.VIEW }),
      create(PendingActionSchema, { kind: 99 as PendingActionKind, summary: 'from a newer daemon' }),
    ]
    const item = create(ItemSummarySchema, { id: 'a', slug: 'a', title: 'a', state: ItemState.ACTIVE, section: ListSection.NEEDS_ATTENTION, repositoryId: 'repo', observation: create(ItemObservationSchema, { agentStatus: AgentStatus.IDLE, actions }) })
    expect(workListView([item], []).display_sections[0].items[0].actions).toEqual([
      { kind: 'reply', summary: 'unread reply', since: since.toISOString(), ref: undefined, level: undefined },
      { kind: 'merge', summary: 'merge r2 into main', since: undefined, ref: 'r2', level: undefined },
      { kind: 'question', summary: 'asks', since: undefined, ref: undefined, level: undefined },
      { kind: 'access', summary: 'view access to item b', since: undefined, ref: 'b', level: AccessLevel.VIEW },
    ])
    // An idle item without actions has none.
    expect(workListView([row('i', ListSection.NEEDS_ATTENTION, AgentStatus.IDLE)], []).display_sections[0].items[0].actions).toBeUndefined()
  })
})
