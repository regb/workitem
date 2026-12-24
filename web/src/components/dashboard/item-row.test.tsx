import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import type { ListItem, WorkList } from '@/lib/views'

// Radix's menu and jsdom.
Element.prototype.scrollIntoView ??= () => {}
Element.prototype.hasPointerCapture ??= () => false
Element.prototype.releasePointerCapture ??= () => {}

const started = vi.hoisted(() => [] as Array<[string, boolean | undefined, string?]>)
const acted = vi.hoisted(() => [] as unknown[][])
const navigated = vi.hoisted(() => [] as unknown[])
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children }: { children: React.ReactNode }) => <a>{children}</a>,
  useNavigate: () => (to: unknown) => navigated.push(to),
}))
vi.mock('@/lib/actions', () => ({
  startItem: async (id: string, rebase?: boolean, machine?: string) => {
    started.push(machine ? [id, rebase, machine] : [id, rebase])
    return true
  },
  closeItem: async () => true,
  reopenItem: async () => true,
  waitItem: async () => true,
  mergeRequested: async (...args: unknown[]) => acted.push(['merge', ...args]),
  grantRequested: async (...args: unknown[]) => acted.push(['grant', ...args]),
  dismissRequested: async (...args: unknown[]) => acted.push(['dismiss', ...args]),
}))
const machines = vi.hoisted(() => [{ name: 'local', label: '' }, { name: 'macbook', label: 'MacBook' }])
vi.mock('@/lib/queries', () => ({ useMachines: () => ({ data: machines }) }))
vi.mock('@/components/wait-menu', () => ({ useWaitMenu: () => ({ items: null, dialogs: null }) }))
vi.mock('@/components/confirm', () => ({ useConfirm: () => async () => true }))

afterEach(() => {
  cleanup()
  started.length = 0
  acted.length = 0
  navigated.length = 0
})

const row: ListItem = { id: 'b1', slug: 'old-task', title: 'Old task', state: 'backlog', labels: null, project_id: 'repo' }

// A backlog item starts where it was filed, or, for one filed long ago, from
// its upstream's latest commit.
it('starts a backlog item as filed, or rebased onto its upstream', async () => {
  const { ItemRow } = await import('./item-row')
  render(<ItemRow row={row} list={{} as WorkList} project="repo" quiet={false} />)
  fireEvent.click(screen.getByRole('button', { name: 'Start Old task' }))
  await waitFor(() => expect(started).toEqual([['b1', undefined]]))
  fireEvent.pointerDown(screen.getByRole('button', { name: 'More ways to start Old task' }), { button: 0, pointerType: 'mouse' })
  fireEvent.click(await screen.findByRole('menuitem', { name: 'Rebase & start' }))
  await waitFor(() => expect(started).toEqual([['b1', undefined], ['b1', true]]))
})

it('starts a backlog item on a chosen machine', async () => {
  const { ItemRow } = await import('./item-row')
  render(<ItemRow row={row} list={{} as WorkList} project="repo" quiet={false} />)
  fireEvent.pointerDown(screen.getByRole('button', { name: 'More ways to start Old task' }), { button: 0, pointerType: 'mouse' })
  fireEvent.click(await screen.findByRole('menuitem', { name: 'Start on' }))
  fireEvent.click(await screen.findByRole('menuitem', { name: 'MacBook' }))
  await waitFor(() => expect(started).toEqual([['b1', false, 'macbook']]))
})

// Each action an item asks of you is a chip on its row, acting in place; a
// reply is the unread dot, and an idle agent shows nothing.
it('shows a chip per action, each acting in place', async () => {
  const { ItemRow } = await import('./item-row')
  const active: ListItem = {
    id: 'a1',
    slug: 'asker',
    title: 'Asker',
    state: 'active',
    labels: null,
    project_id: 'repo',
    unread: true,
    actions: [
      { kind: 'reply', summary: 'unread reply' },
      { kind: 'merge', summary: 'merge r2 into main', ref: 'r2' },
      { kind: 'question', summary: 'Which color?' },
      { kind: 'access', summary: 'view access to item "Wanted" (w1)', ref: 'w1', level: 1 },
    ],
  }
  render(<ItemRow row={active} list={{} as WorkList} project="repo" quiet={false} />)
  expect(screen.getByText('(unread)')).toBeTruthy()
  expect(screen.queryByRole('button', { name: /reply/i })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Merge Asker' }))
  await waitFor(() => expect(acted).toEqual([['merge', 'a1', 'r2']]))
  fireEvent.click(screen.getByRole('button', { name: 'Answer Asker' }))
  expect(navigated).toEqual([{ to: '/items/$id', params: { id: 'a1' } }])
  const allow = () => fireEvent.pointerDown(screen.getByRole('button', { name: /^Allow Asker/ }), { button: 0, pointerType: 'mouse' })
  allow()
  fireEvent.click(await screen.findByRole('menuitem', { name: 'Allow for an hour' }))
  await waitFor(() => expect(acted).toContainEqual(['grant', 'a1', 'w1', 1, true]))
  allow()
  fireEvent.click(await screen.findByRole('menuitem', { name: 'Always' }))
  await waitFor(() => expect(acted).toContainEqual(['grant', 'a1', 'w1', 1, false]))
  allow()
  fireEvent.click(await screen.findByRole('menuitem', { name: 'Dismiss' }))
  await waitFor(() => expect(acted).toContainEqual(['dismiss', 'a1', 'w1']))
})

it('shows nothing extra for an idle item', async () => {
  const { ItemRow } = await import('./item-row')
  render(<ItemRow row={{ id: 'i1', slug: 'idle', title: 'Idle', state: 'active', labels: null, project_id: 'repo', agent: { status: 'idle' } }} list={{} as WorkList} project="repo" quiet={false} />)
  expect(screen.queryByLabelText('Actions')).toBeNull()
})
