import { describe, expect, it } from 'vitest'
import { knownLabels, labelOptions, normalizeLabel } from './labels'
import type { WorkList } from './views'

describe('labels', () => {
  it('normalizes as the daemon does', () => {
    expect(normalizeLabel('  Team Backend ')).toBe('team-backend')
    expect(normalizeLabel('ops/infra_v1.2')).toBe('ops/infra_v1.2')
    expect(normalizeLabel('nope!')).toBe('')
    expect(normalizeLabel('   ')).toBe('')
  })

  it('ranks labels in use by how many items carry them', () => {
    const list = { display_sections: [{ name: 'A', items: [{ labels: ['b', 'a'] }, { labels: ['a'] }, { labels: null }] }], projects: [], warnings: [] } as unknown as WorkList
    expect(knownLabels(list)).toEqual(['a', 'b'])
    expect(knownLabels(undefined)).toEqual([])
  })

  it('offers labels the item lacks, prefix matches first, and a new one', () => {
    const known = ['backend', 'web', 'feedback', 'bug']
    expect(labelOptions('', known, ['web'])).toEqual([{ label: 'backend' }, { label: 'feedback' }, { label: 'bug' }])
    expect(labelOptions('b', known, [])).toEqual([{ label: 'backend' }, { label: 'bug' }, { label: 'web' }, { label: 'feedback' }, { label: 'b', created: true }])
    expect(labelOptions('Bug', known, [])).toEqual([{ label: 'bug' }])
    expect(labelOptions('web', known, ['web'])).toEqual([])
    expect(labelOptions('new label', known, [])).toEqual([{ label: 'new-label', created: true }])
  })
})
