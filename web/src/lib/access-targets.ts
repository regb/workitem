import { create } from '@bufbuild/protobuf'
import { AccessTargetKind, AccessTargetSchema, type AccessEntry, type AccessTarget } from '@/gen/wi/core/v1/items_pb'

// Access entries name a target: an item, a repository, a branch of a
// repository, an agent profile, or every item. The web grants on items and on every item.

// requestGrantMs is how long Allow grants what a refused agent asked for:
// enough for the action it was refused, not a standing permission.
export const requestGrantMs = 60 * 60 * 1000

// onItem is the target for an item ID, or "*" for every item.
export const onItem = (id: string): AccessTarget => (id === '*' ? create(AccessTargetSchema, { kind: AccessTargetKind.EVERY_ITEM }) : create(AccessTargetSchema, { kind: AccessTargetKind.ITEM, id }))

// entryItem is the item an entry grants on, "*" for every item, or "" for a
// repository, branch or profile entry.
export function entryItem(entry: AccessEntry) {
  const target = entry.target
  if (target?.kind === AccessTargetKind.ITEM) return target.id
  if (target?.kind === AccessTargetKind.EVERY_ITEM) return '*'
  return ''
}

// targetText says what an entry is on, for a repository, branch, profile or
// repository-scoped every-item entry, naming a repository by repositoryName.
export function targetText(entry: AccessEntry, repositoryName: (id: string) => string = id => id) {
  const target = entry.target
  if (target?.kind === AccessTargetKind.REPOSITORY) return `repository ${repositoryName(target.id)}`
  if (target?.kind === AccessTargetKind.EVERY_ITEM && target.repositoryId) return `every item in ${repositoryName(target.repositoryId)}`
  if (target?.kind === AccessTargetKind.BRANCH) return `branch ${target.id}`
  if (target?.kind === AccessTargetKind.PROFILE) return `agent profile ${target.id}`
  if (target?.kind === AccessTargetKind.PLACEMENT_PROFILE) return `placement profile ${target.id}`
  return ''
}

// untilText says when an entry ends: "" for one that lasts until revoked.
export function untilText(entry: AccessEntry) {
  if (!entry.expiresAt) return ''
  const at = new Date(Number(entry.expiresAt.seconds) * 1000)
  return `until ${at.toLocaleString(undefined, { dateStyle: 'short', timeStyle: 'short' })}`
}
