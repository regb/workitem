import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { calls, resetRPC } from '@/lib/rpc-mock'

vi.mock('@/lib/rpc', async original => (await import('@/lib/rpc-mock')).mockRPC(await original()))
vi.mock('@/lib/queries', async original => ({ ...(await original<object>()), refreshChat: async () => {}, refreshList: async () => {} }))

afterEach(() => {
  cleanup()
  resetRPC()
})

describe('QueuedMessages', () => {
  it('withdraws a follow-up the daemon holds, and takes one back to edit', async () => {
    const { QueuedMessages } = await import('./conversation')
    const onEdit = vi.fn()
    render(
      <QueuedMessages
        id="item"
        held={[
          { client_id: 'a', text: 'run the tests', images: 0 },
          { client_id: 'b', text: 'then deploy', images: 0 },
        ]}
        sending={[{ client_id: 'c', text: 'on its way', images: [], status: 'sent', delivery: 'follow_up', known: [] }]}
        onEdit={onEdit}
      />,
    )
    expect(screen.getByText('on its way')).toBeTruthy()
    // Only what the daemon still holds can be withdrawn.
    expect(screen.getAllByRole('button', { name: 'Withdraw queued message' })).toHaveLength(2)
    fireEvent.click(screen.getAllByRole('button', { name: 'Withdraw queued message' })[0])
    await waitFor(() => expect(calls('agents.withdrawMessage')).toEqual([{ itemId: 'item', clientMessageId: 'a' }]))
    expect(onEdit).not.toHaveBeenCalled()
    fireEvent.click(screen.getAllByRole('button', { name: 'Edit' })[1])
    await waitFor(() => expect(onEdit).toHaveBeenCalledWith(expect.objectContaining({ client_id: 'b', text: 'then deploy' })))
  })
})
