import type { Account } from '@/gen/wi/core/v1/accounts_pb'
import type { PlacementProfile, SlotDriver } from '@/gen/wi/core/v1/placements_pb'
import type { AgentProfile } from '@/gen/wi/core/v1/profiles_pb'
import { placements, repositories } from './rpc'

// Placements is what the placements settings show: the profiles the caller
// may view, the slot drivers this daemon knows, and which repositories each
// profile is the default of.
export type Placements = {
  profiles: PlacementProfile[]
  drivers: SlotDriver[]
  // defaults maps a profile's name to the repositories that use it by
  // default: their own, or the installation's.
  defaults: Record<string, string[]>
  // installationDefault is the profile of repositories without their own.
  installationDefault: string
}

export async function readPlacements(signal?: AbortSignal): Promise<Placements> {
  const [listed, drivers, repos] = await Promise.all([
    placements.listPlacementProfiles({}, { signal }),
    placements.listSlotDrivers({}, { signal }),
    repositories.listRepositories({ omitUpstream: true }, { signal }),
  ])
  const defaults: Record<string, string[]> = {}
  await Promise.all(
    repos.repositories.map(async repo => {
      // A repository whose default the caller may not read is left out.
      const placement = await placements.getRepositoryPlacement({ repositoryId: repo.id }, { signal }).catch(() => undefined)
      if (!placement) return
      const name = placement.effectiveProfile || 'local'
      ;(defaults[name] ??= []).push(repo.name)
    }),
  )
  for (const names of Object.values(defaults)) names.sort()
  return { profiles: listed.profiles, drivers: drivers.drivers, defaults, installationDefault: listed.defaultProfile || 'local' }
}

// settingText shows a driver setting's value on one line.
export function settingText(value: unknown): string {
  if (Array.isArray(value)) return value.map(settingText).join(', ')
  if (value !== null && typeof value === 'object') {
    const secret = (value as Record<string, unknown>).$secret
    if (typeof secret === 'string') return `secret ${secret}`
    return Object.entries(value as Record<string, unknown>)
      .map(([key, entry]) => `${key} → ${settingText(entry)}`)
      .join(', ')
  }
  return String(value)
}

export const machineName = (machine: PlacementProfile) => machine.label || machine.name

// loginMachines names the machines an agent profile's account has a login
// on, or undefined when nothing is known: a profile without an account uses
// whatever login it finds where it runs.
export function loginMachines(agent: AgentProfile | undefined, accounts: Account[] | undefined): string[] | undefined {
  const account = agent?.account && accounts?.find(a => a.name === agent.account)
  if (!account) return undefined
  return account.credentials.filter(c => !c.driver || c.driver === agent.driver).map(c => c.placement)
}
