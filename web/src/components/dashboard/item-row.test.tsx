import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import type { ListItem, WorkList } from '@/lib/views'

// Radix's menu and jsdom.
Element.prototype.scrollIntoView ??= () => {}
Element.prototype.hasPointerCapture ??= () => false
Element.prototype.releasePointerCapture ??= () => {}

const started = vi.hoisted(() => [] as Array<[string, boolean | undefined]>)
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children }: { children: React.ReactNode }) => <a>{children}</a>,
  useNavigate: () => () => {},
}))
vi.mock('@/lib/actions', () => ({
  startItem: async (id: string, rebase?: boolean) => {
    started.push([id, rebase])
    return true
  },
  closeItem: async () => true,
  reopenItem: async () => true,
  waitItem: async () => true,
}))
vi.mock('@/components/wait-menu', () => ({ useWaitMenu: () => null }))
vi.mock('@/components/confirm', () => ({ useConfirm: () => async () => true }))

afterEach(() => {
  cleanup()
  started.length = 0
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
