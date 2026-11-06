import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { expect, it, vi } from 'vitest'
import type { SideExchange } from '@/lib/history'

const titles: Record<string, string> = { '01M8J09F7S9G2KVVMJH940JSZN': 'Route slot agent launch', '01M8J09NVAGDMFW4XHWN9A8VMC': 'Route slot observations' }
vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  items: { getItem: async ({ itemId }: { itemId: string }) => ({ item: { id: itemId, title: titles[itemId] ?? itemId } }) },
}))

const { SideRun } = await import('./side-exchange')

const exchange = (n: number, from: string, answer: string): SideExchange => ({
  message: { id: `n${n}`, role: 'user', sender: `item:${from}`, time: '2026-11-30T10:00:00Z', parts: [{ text: `wi notice: your delegation "x" (${from}) finished its turn. Its last reply:\n\nReport ${n}.` }] },
  segments: [{ kind: 'message', message: { id: `a${n}`, role: 'assistant', parts: [{ text: answer }] } }],
})
const shown = (ui: React.ReactNode) => render(<QueryClientProvider client={new QueryClient()}>{ui}</QueryClientProvider>)

// A notice is one line naming the item and its news, opening on its text;
// the agent's answer stays readable on the rail.
it('shows each notice as a line and its answer in place', async () => {
  shown(<SideRun fold="side-n1" exchanges={[exchange(1, '01M8J09F7S9G2KVVMJH940JSZN', 'Merged the first part.')]} open={false} />)
  expect(await screen.findByText('Route slot agent launch')).toBeTruthy()
  expect(screen.getByText('finished its turn')).toBeTruthy()
  expect(screen.getByText('Merged the first part.')).toBeTruthy()
  expect(screen.queryByText('Report 1.')).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: /Route slot agent launch/ }))
  expect(await screen.findByText('Report 1.')).toBeTruthy()
  expect(screen.getByRole('region', { name: 'Messages from other items' })).toBeTruthy()
})

// A long run shows its latest exchange, the earlier ones behind one line.
it('folds a long run behind its latest exchange', async () => {
  const run = [1, 2, 3, 4, 5].map(n => exchange(n, n % 2 ? '01M8J09F7S9G2KVVMJH940JSZN' : '01M8J09NVAGDMFW4XHWN9A8VMC', `Answer ${n}.`))
  shown(<SideRun fold="side-run" exchanges={run} open={false} />)
  expect(screen.getByText('Answer 5.')).toBeTruthy()
  expect(screen.queryByText('Answer 2.')).toBeNull()
  const more = await screen.findByRole('button', { name: /4 earlier from Route slot agent launch, Route slot observations/ })
  fireEvent.click(more)
  expect(screen.getByText('Answer 2.')).toBeTruthy()
})

// A direct message, a request that starts work, shows in full.
it('shows a direct message in full', async () => {
  const request: SideExchange = { message: { id: 'm1', role: 'user', sender: 'item:01M8J09F7S9G2KVVMJH940JSZN', parts: [{ text: 'Please review DESIGN.md.' }] }, segments: [] }
  shown(<SideRun fold="side-m1" exchanges={[request]} open={false} />)
  expect(await screen.findByText('Please review DESIGN.md.')).toBeTruthy()
  expect(screen.getByText('message')).toBeTruthy()
})

// What someone did for the item (a grant, a Run, a merge) is wi's notice to
// it, sent as the item itself: it names wi, not the item.
it('names wi for a notice the item sent itself', async () => {
  cleanup()
  const { ItemContext } = await import('./item-context')
  const self = '01M8J09F7S9G2KVVMJH940JSZN'
  const notice: SideExchange = { message: { id: 'g1', role: 'user', sender: `item:${self}`, parts: [{ text: 'wi notice: Your user granted you view on item "Other" (01M8J09NVAGDMFW4XHWN9A8VMC).' }] }, segments: [] }
  shown(
    <ItemContext.Provider value={self}>
      <SideRun fold="side-g1" exchanges={[notice]} open={false} />
    </ItemContext.Provider>,
  )
  expect(screen.getByText('wi')).toBeTruthy()
  expect(screen.getByText(/Your user granted you view/)).toBeTruthy()
  expect(screen.queryByText('Route slot agent launch')).toBeNull()
})
