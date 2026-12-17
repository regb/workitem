import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { Chat } from '@/lib/views'
import type { Commit } from '@/lib/review'
import { reviewUI } from '@/lib/review'
import { UncommittedRow, commitBlocker } from './uncommitted-row'

const rpc = vi.hoisted(() => ({ commitWorkspace: vi.fn() }))
vi.mock('@/lib/review-rpc', () => rpc)

const chat = { item: { id: 'item', title: 'Task', state: 'active', checkout: { claim: { id: 'claim', generation: 1 } } }, runtime: { online: true }, status: 'idle' } as Chat
const last = { sha: 'abcdef0123456789', subject: 'Add the parser', author: 'Agent', authored_at: '', parent_shas: [] } as unknown as Commit
let client: QueryClient
let viewed = 0
let committed = 0
beforeEach(() => {
  viewed = 0
  committed = 0
  rpc.commitWorkspace.mockReset()
  rpc.commitWorkspace.mockResolvedValue({ commit: '0123456789abcdef' })
  reviewUI.set(state => ({ ...state, drafts: new Map() }))
})
afterEach(() => {
  cleanup()
  client?.clear()
})
function mount(props: { last?: Commit; chat?: Chat } = {}) {
  client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <UncommittedRow chat={props.chat ?? chat} files={['a.go', 'b.go']} last={props.last} onView={() => viewed++} onCommitted={() => committed++} />
    </QueryClientProvider>,
  )
}

it('shows the uncommitted files and opens them', () => {
  mount()
  fireEvent.click(screen.getByRole('button', { name: 'View uncommitted changes: 2 files' }))
  expect(viewed).toBe(1)
  // Without a last commit of the item's own there is nothing to amend.
  expect(screen.queryByRole('button', { name: /Amend/ })).toBeNull()
})

it('commits the changes with the message given', async () => {
  mount({ last })
  fireEvent.click(screen.getByRole('button', { name: /Commit…/ }))
  const message = screen.getByRole('textbox', { name: 'Commit message' }) as HTMLTextAreaElement
  expect(message.value).toBe('')
  expect((screen.getByRole('button', { name: 'Commit' }) as HTMLButtonElement).disabled).toBe(true)
  fireEvent.change(message, { target: { value: '  Handle empty input  ' } })
  fireEvent.click(screen.getByRole('button', { name: 'Commit' }))
  await waitFor(() => expect(committed).toBe(1))
  expect(rpc.commitWorkspace.mock.calls).toEqual([['item', 'Handle empty input', false]])
})

it("amends the last commit, keeping its own message unless it is changed", async () => {
  mount({ last })
  fireEvent.click(screen.getByRole('button', { name: /Amend…/ }))
  const message = screen.getByRole('textbox', { name: 'Commit message' }) as HTMLTextAreaElement
  expect(message.value).toBe('Add the parser')
  fireEvent.click(screen.getByRole('button', { name: 'Amend' }))
  await waitFor(() => expect(committed).toBe(1))
  fireEvent.click(screen.getByRole('button', { name: /Amend…/ }))
  fireEvent.change(screen.getByRole('textbox', { name: 'Commit message' }), { target: { value: 'Add the parser and its tests' } })
  fireEvent.click(screen.getByRole('button', { name: 'Amend' }))
  await waitFor(() => expect(committed).toBe(2))
  expect(rpc.commitWorkspace.mock.calls).toEqual([
    ['item', '', true],
    ['item', 'Add the parser and its tests', true],
  ])
})

it('shows why a commit is refused and keeps the dialog open', async () => {
  rpc.commitWorkspace.mockRejectedValue(new Error('lost'))
  mount()
  fireEvent.click(screen.getByRole('button', { name: /Commit…/ }))
  fireEvent.change(screen.getByRole('textbox', { name: 'Commit message' }), { target: { value: 'Work' } })
  fireEvent.click(screen.getByRole('button', { name: 'Commit' }))
  await screen.findByRole('alert')
  expect(screen.getByRole('dialog')).toBeTruthy()
  expect(committed).toBe(0)
})

it('lets an idle agent keep running and refuses while it works', () => {
  expect(commitBlocker(chat, false)).toBe('')
  expect(commitBlocker({ ...chat, status: 'busy' } as Chat, false)).toBe('The agent is running a turn.')
  expect(commitBlocker(chat, true)).toBe('Save or discard the files you are editing first.')
  expect(commitBlocker({ ...chat, item: { ...chat.item, state: 'backlog' } } as Chat, false)).toBe('Only an active item can commit.')
})
