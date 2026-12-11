import type { PlacementProfile, SlotDriver } from '@/gen/wi/core/v1/placements_pb'
import { placements, repositories } from './rpc'

// Placements is what the placements settings show: the profiles the caller
// may view, the slot drivers this daemon knows, and which repositories each
// profile is the default of.
export type Placements = {
  profiles: PlacementProfile[]
  drivers: SlotDriver[]
  // defaults maps a profile's name to the repositories that use it by
  // default; local holds the repositories that name none.
  defaults: Record<string, string[]>
}

export async function readPlacements(signal?: AbortSignal): Promise<Placements> {
  const [listed, drivers, repos] = await Promise.all([
    placements.listPlacementProfiles({}, { signal }),
    placements.listSlotDrivers({}, { signal }),
    repositories.listRepositories({}, { signal }),
  ])
  const defaults: Record<string, string[]> = {}
  await Promise.all(
    repos.repositories.map(async repo => {
      // A repository whose default the caller may not read is left out.
      const placement = await placements.getRepositoryPlacement({ repositoryId: repo.id }, { signal }).catch(() => undefined)
      if (!placement) return
      const name = placement.profile || 'local'
      ;(defaults[name] ??= []).push(repo.name)
    }),
  )
  for (const names of Object.values(defaults)) names.sort()
  return { profiles: listed.profiles, drivers: drivers.drivers, defaults }
}

// settingText shows a driver setting's value on one line.
export function settingText(value: unknown): string {
  if (Array.isArray(value)) return value.map(settingText).join(', ')
  if (value !== null && typeof value === 'object') {
    return Object.entries(value as Record<string, unknown>)
      .map(([key, entry]) => `${key} → ${settingText(entry)}`)
      .join(', ')
  }
  return String(value)
}
