import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'

const merged: unknown[] = []
vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  items: { getItem: async ({ itemId }: { itemId: string }) => ({ item: { id: itemId, title: 'Orchestrator' } }) },
  repositories: {
    integrateItem: async (request: unknown) => {
      merged.push(request)
      return {}
    },
  },
}))

const { MergeRequestBar } = await import('./merge-request')
afterEach(cleanup)
const shown = (ui: React.ReactNode) => render(<QueryClientProvider client={new QueryClient()}>{ui}</QueryClientProvider>)

// A ready request names its revision and target, and Merge merges exactly
// that revision.
it('merges the requested revision', async () => {
  shown(<MergeRequestBar id="01M8Q6XYX1FC8YJYQH8GM6PWEF" request={{ revision: 'r3', target: { item: '01M4XFD36PDV1WPW7J72N9EWWM' }, message: 'Add merge requests', rebase: false, outdated: false, conflicting: false }} />)
  expect(await screen.findByText('Orchestrator')).toBeTruthy()
  expect(screen.getByText(/Ready to merge/)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: 'Merge' }))
  await waitFor(() => expect(merged).toEqual([{ itemId: '01M8Q6XYX1FC8YJYQH8GM6PWEF', revisionId: 'r3' }]))
})

// A request that conflicts, or whose checkout changed, cannot be merged.
it('offers no merge for a stale request', () => {
  shown(<MergeRequestBar id="x" request={{ revision: 'r2', target: { branch: 'main' }, rebase: true, outdated: false, conflicting: true }} />)
  expect(screen.getByText(/Merge request out of date/)).toBeTruthy()
  expect(screen.getByText(/no longer merges cleanly/)).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Merge' })).toBeNull()
})
