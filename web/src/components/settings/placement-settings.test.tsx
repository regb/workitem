import { QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const profiles = [
  { name: 'local', driver: 'host', label: '', checkoutMode: 'worktree', isolation: 'none', reuse: 'slot', config: {}, environment: {}, passEnvironment: [] },
  { name: 'nfcr', driver: 'host', label: 'Code reviewer bot', checkoutMode: 'worktree', isolation: 'none', reuse: 'slot', config: {}, environment: { GH_CONFIG_DIR: '/bot/gh' }, passEnvironment: [] },
  {
    name: 'sandboxed',
    driver: 'seatbelt',
    label: '',
    checkoutMode: 'clone',
    isolation: 'process',
    reuse: 'none',
    config: { executables: ['claude', 'tmux'], home: { '.claude/.credentials.json': '/home/.claude/.credentials.json' }, network: 'https' },
    environment: {},
    passEnvironment: ['LANG'],
  },
]
vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  placements: {
    listPlacementProfiles: async () => ({ profiles, revision: 3 }),
    listSlotDrivers: async () => ({ drivers: [{ name: 'seatbelt', kind: 'sandbox', isolation: 'process', version: '', mount: false, sockets: true, stop: true, persistent: false, tty: true }] }),
    getRepositoryPlacement: async ({ repositoryId }: { repositoryId: string }) => {
      if (repositoryId === 'hidden') throw new Error('permission denied')
      return { profile: repositoryId === 'r2' ? 'sandboxed' : '', revision: 3 }
    },
  },
  repositories: {
    listRepositories: async () => ({ repositories: [{ id: 'r1', name: 'workitem' }, { id: 'r2', name: 'playground' }, { id: 'hidden', name: 'secret' }] }),
  },
}))

afterEach(cleanup)

describe('PlacementSettings', () => {
  it('shows each profile with its settings, environment and the repositories it is the default of', async () => {
    const { queryClient } = await import('@/lib/queries')
    const { PlacementSettings } = await import('./placement-settings')
    const { container } = render(
      <QueryClientProvider client={queryClient}>
        <PlacementSettings />
      </QueryClientProvider>,
    )
    await screen.findByText('Code reviewer bot')
    const row = (name: string) => container.querySelector(`[data-placement="${name}"]`)?.textContent ?? ''
    expect(row('nfcr')).toContain('GH_CONFIG_DIR=/bot/gh')
    expect(row('nfcr')).toContain('Default for no repository')
    expect(row('local')).toContain('Default for workitem')
    expect(row('sandboxed')).toContain('process isolation')
    expect(row('sandboxed')).toContain('claude, tmux')
    expect(row('sandboxed')).toContain('.claude/.credentials.json → /home/.claude/.credentials.json')
    expect(row('sandboxed')).toContain('LANG')
    expect(row('sandboxed')).toContain('Default for playground')
    expect(container.textContent).not.toContain('secret')
    expect(container.querySelector('[data-driver="seatbelt"]')?.textContent).toContain('sockets · terminals · stop')
  })
})
