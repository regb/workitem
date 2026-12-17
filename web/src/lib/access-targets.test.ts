import { create } from '@bufbuild/protobuf'
import { expect, it } from 'vitest'
import { AccessEntrySchema, AccessTargetKind } from '@/gen/wi/core/v1/items_pb'
import { entryItem, targetText } from './access-targets'

it('names a repository-scoped every-item entry by its repository', () => {
  const name = (id: string) => (id === 'r1' ? 'biskoui' : id)
  const scoped = create(AccessEntrySchema, { target: { kind: AccessTargetKind.EVERY_ITEM, repositoryId: 'r1' } })
  const everywhere = create(AccessEntrySchema, { target: { kind: AccessTargetKind.EVERY_ITEM } })
  expect(targetText(scoped, name)).toBe('every item in biskoui')
  expect(targetText(everywhere, name)).toBe('')
  expect(entryItem(everywhere)).toBe('*')
  expect(targetText(create(AccessEntrySchema, { target: { kind: AccessTargetKind.REPOSITORY, id: 'r1' } }), name)).toBe('repository biskoui')
  expect(targetText(create(AccessEntrySchema, { target: { kind: AccessTargetKind.PLACEMENT_PROFILE, id: 'sandbox' } }), name)).toBe('placement profile sandbox')
})
