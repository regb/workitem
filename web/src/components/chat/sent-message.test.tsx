import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'

vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  items: { getItem: async ({ itemId }: { itemId: string }) => ({ item: { id: itemId, title: 'Route slot agent launch' } }) },
}))

const { SentMessage } = await import('./chat-message')

// A message another item's agent sent names that item, and every message
// tells its time on hover.
it("names the item whose agent sent a message, and its time", async () => {
  const time = '2026-11-28T22:14:37Z'
  render(
    <QueryClientProvider client={new QueryClient()}>
      <SentMessage text="Need coordination" sender="item:01M8J09F7S9G2KVVMJH940JSZN" time={time} />
    </QueryClientProvider>,
  )
  const link = await screen.findByRole('link', { name: /Route slot agent launch/ })
  expect(link.getAttribute('href')).toBe('/items/01M8J09F7S9G2KVVMJH940JSZN')
  expect(screen.getByText(/^From/)).toBeTruthy()
  expect(document.querySelector('[data-role="user"]')?.getAttribute('title')).toContain('2026')
  expect(document.querySelector('time')?.getAttribute('datetime')).toBe(time)
})
