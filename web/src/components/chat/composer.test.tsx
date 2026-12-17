import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { TooltipProvider } from '@/components/ui/tooltip'
import type { AgentSettings, Chat } from '@/lib/views'
import { Composer, startsWithImages } from './composer'

const navigate = vi.fn()
vi.mock('@tanstack/react-router', () => ({ useNavigate: () => navigate }))
const sendMessage = vi.fn()
vi.mock('@/lib/actions', async original => ({ ...(await original<object>()), sendMessage: (...args: unknown[]) => sendMessage(...args), nextItem: async () => 'other' }))
vi.mock('@/lib/queries', async original => ({ ...(await original<object>()), refreshChat: async () => {}, useAgentSettings: () => ({ data: undefined }) }))

afterEach(() => {
  cleanup()
  localStorage.clear()
  navigate.mockReset()
  sendMessage.mockReset()
})

const chat = (status: string): Chat => ({
  description: '',
  project: { id: 'p', name: 'p' },
  item: { id: 'item', slug: 'item', title: 'Item', state: 'active', labels: [], created_at: '', updated_at: '', repository: {}, checkout: { specification: {} } },
  runtime: { online: true, runtime: { id: 'r', mode: 'headless' }, capabilities: { prompt: true, steering: true, follow_up: true } },
  status,
  history: { leaf_id: '', messages: [] },
  control: { you: true, status: { holder: 'web', channels: { control: 'structured' }, busy: status === 'busy' }, plan: { needs_confirmation: false, reasons: [] } },
  unread: false,
  warnings: [],
})

const open = (status: string) => {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TooltipProvider>
        <Composer chat={chat(status)} />
      </TooltipProvider>
    </QueryClientProvider>,
  )
  const box = screen.getByRole('textbox', { name: 'Message' })
  fireEvent.change(box, { target: { value: 'hello' } })
  return box
}

const sent = () => sendMessage.mock.calls.map(call => (call[2] as { delivery: string }).delivery)

describe('Composer', () => {
  it('sends to an idle agent, and sends and moves on with ⌥Enter', async () => {
    sendMessage.mockResolvedValue({})
    const box = open('idle')
    expect(screen.getByRole('button', { name: 'Send' })).toBeTruthy()
    fireEvent.keyDown(box, { key: 'Enter', altKey: true })
    await waitFor(() => expect(navigate).toHaveBeenCalledWith({ to: '/items/$id', params: { id: 'other' } }))
    expect(sent()).toEqual(['prompt'])
  })

  it('holds messages while the agent cannot be reached, and says so', () => {
    sendMessage.mockClear()
    const lost: Chat = { ...chat('busy'), runtime: { ...chat('busy').runtime, connection: 'unreachable', connection_lost_at: '2026-12-22T10:00:00Z' } }
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <Composer chat={lost} />
        </TooltipProvider>
      </QueryClientProvider>,
    )
    expect(screen.getByRole('status').textContent).toMatch(/unreachable since .*keeps working/)
    const box = screen.getByRole('textbox', { name: 'Message' })
    fireEvent.change(box, { target: { value: 'hello' } })
    fireEvent.keyDown(box, { key: 'Enter' })
    expect(sendMessage).not.toHaveBeenCalled()
  })

  it('steers a working agent, and queues with ⌘Enter', async () => {
    sendMessage.mockResolvedValue({})
    const box = open('busy')
    expect(screen.getByRole('button', { name: 'Steer now' })).toBeTruthy()
    fireEvent.keyDown(box, { key: 'Enter', ctrlKey: true })
    await waitFor(() => expect(sent()).toEqual(['follow_up']))
    fireEvent.change(box, { target: { value: 'again' } })
    fireEvent.keyDown(box, { key: 'Enter' })
    await waitFor(() => expect(sent()).toEqual(['follow_up', 'steer']))
    expect(navigate).not.toHaveBeenCalled()
  })

  it('stays on the item when sending before moving on fails', async () => {
    sendMessage.mockRejectedValue(new Error('refused'))
    const box = open('idle')
    fireEvent.keyDown(box, { key: 'Enter', altKey: true })
    await waitFor(() => expect(sendMessage).toHaveBeenCalled())
    await new Promise(resolve => setTimeout(resolve, 300))
    expect(navigate).not.toHaveBeenCalled()
  })

  it('shows the action a click would take while modifiers are held', () => {
    open('busy')
    fireEvent.keyDown(window, { key: 'Meta', metaKey: true })
    expect(screen.getByRole('button', { name: 'Queue next' })).toBeTruthy()
    fireEvent.keyDown(window, { key: 'Alt', metaKey: true, altKey: true })
    expect(screen.getByRole('button', { name: 'Send and go to next' })).toBeTruthy()
    fireEvent.keyUp(window, { key: 'Meta' })
    expect(screen.getByRole('button', { name: 'Steer now' })).toBeTruthy()
  })

  it('clicks in the mode chosen from the caret, which Enter ignores and the browser keeps', async () => {
    sendMessage.mockResolvedValue({})
    const box = open('busy')
    fireEvent.pointerDown(screen.getByRole('button', { name: 'Choose what the send button does' }), { button: 0, pointerType: 'mouse' })
    fireEvent.click(await screen.findByRole('menuitemradio', { name: /Queue next/ }))
    expect(localStorage.getItem('wi.send-mode')).toBe('queue')
    fireEvent.click(screen.getByRole('button', { name: 'Queue next' }))
    await waitFor(() => expect(sent()).toEqual(['follow_up']))
    fireEvent.change(box, { target: { value: 'again' } })
    fireEvent.keyDown(box, { key: 'Enter' })
    await waitFor(() => expect(sent()).toEqual(['follow_up', 'steer']))
  })

  it('sends instead of queueing to an idle agent', () => {
    localStorage.setItem('wi.send-mode', 'queue')
    open('idle')
    expect(screen.getByRole('button', { name: 'Send' })).toBeTruthy()
  })

  it('moves on after a click in send-and-go-to-next mode', async () => {
    localStorage.setItem('wi.send-mode', 'next')
    sendMessage.mockResolvedValue({})
    open('idle')
    fireEvent.click(screen.getByRole('button', { name: 'Send and go to next' }))
    await waitFor(() => expect(navigate).toHaveBeenCalledWith({ to: '/items/$id', params: { id: 'other' } }))
  })
})

describe('files', () => {
  it('attaches a file to the item, then sends a message naming it', async () => {
    sendMessage.mockResolvedValue({})
    const { items } = await import('@/lib/rpc')
    const attach = vi.spyOn(items, 'attach').mockResolvedValue({} as never)
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <Composer chat={chat('idle')} />
        </TooltipProvider>
      </QueryClientProvider>,
    )
    fireEvent.change(container.querySelector('input[type=file]')!, { target: { files: [new File(['log'], 'run.log', { type: 'text/plain' })] } })
    await screen.findByText('run.log')
    fireEvent.change(screen.getByRole('textbox', { name: 'Message' }), { target: { value: 'why does it fail?' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(sendMessage).toHaveBeenCalledTimes(1))
    const request = attach.mock.calls[0][0] as { itemId: string; name: string; content: Uint8Array }
    expect({ itemId: request.itemId, name: request.name, text: new TextDecoder().decode(request.content) }).toEqual({ itemId: 'item', name: 'run.log', text: 'log' })
    expect((sendMessage.mock.calls[0][2] as { text: string }).text).toBe('why does it fail?\n\nAttached to this item: `run.log`. Read it with `wi attachment cat NAME`.')
    attach.mockRestore()
  })

  it('keeps the message when the upload fails', async () => {
    const { items } = await import('@/lib/rpc')
    const attach = vi.spyOn(items, 'attach').mockRejectedValue(new Error('too big'))
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <Composer chat={chat('idle')} />
        </TooltipProvider>
      </QueryClientProvider>,
    )
    fireEvent.change(container.querySelector('input[type=file]')!, { target: { files: [new File(['x'], 'a.bin')] } })
    await screen.findByText('a.bin')
    const box = screen.getByRole('textbox', { name: 'Message' }) as HTMLTextAreaElement
    fireEvent.change(box, { target: { value: 'look' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(attach).toHaveBeenCalled())
    await waitFor(() => expect(screen.getByRole('button', { name: 'Send' })).toBeTruthy())
    expect(sendMessage).not.toHaveBeenCalled()
    expect(box.value).toBe('look')
    expect(screen.getByText('a.bin')).toBeTruthy()
    attach.mockRestore()
  })
})

describe('images without a running agent', () => {
  it('offers attachments on a backlog item, as on an active one', () => {
    const backlog: Chat = { ...chat('idle'), item: { ...chat('idle').item, state: 'backlog' }, runtime: { online: false, capabilities: {} } }
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <Composer chat={backlog} />
        </TooltipProvider>
      </QueryClientProvider>,
    )
    expect(screen.getByRole('button', { name: 'Attach files' })).toBeTruthy()
  })
  const settings = (model: string): AgentSettings => ({
    agent: 'pi',
    values: { model },
    overrides: {},
    runtime_online: false,
    live: [],
    catalog: { models: [{ value: 'seeing', reasoning: false, image_input: true }, { value: 'blind', reasoning: false }] },
  })
  it('follows the model the agent will start with', () => {
    expect(startsWithImages(settings('seeing'))).toBe(true)
    expect(startsWithImages(settings('blind'))).toBe(false)
    expect(startsWithImages(settings('unknown'))).toBe(true)
    expect(startsWithImages(undefined)).toBe(true)
  })
})

describe('scheduled send', () => {
  it('schedules the message as the follow-up of a wait', async () => {
    const { items } = await import('@/lib/rpc')
    const add = vi.spyOn(items, 'addBlocker').mockResolvedValue({} as never)
    const box = open('idle') as HTMLTextAreaElement
    fireEvent.pointerDown(screen.getByRole('button', { name: 'Choose what the send button does' }), { button: 0, pointerType: 'mouse' })
    fireEvent.click(await screen.findByRole('menuitem', { name: /In 1 hour/ }))
    await waitFor(() => expect(add).toHaveBeenCalledTimes(1))
    const request = add.mock.calls[0][0] as { itemId: string; followUp: string; until: { seconds: bigint } }
    expect({ itemId: request.itemId, followUp: request.followUp }).toEqual({ itemId: 'item', followUp: 'hello' })
    expect(Number(request.until.seconds) * 1000).toBeGreaterThan(Date.now() + 3500_000)
    await waitFor(() => expect(box.value).toBe(''))
    expect(sendMessage).not.toHaveBeenCalled()
    add.mockRestore()
  })

  it('holds the composer while a message is scheduled, until cancelled', async () => {
    const { items } = await import('@/lib/rpc')
    const clear = vi.spyOn(items, 'clearBlocker').mockResolvedValue({} as never)
    const waiting: Chat = { ...chat('idle'), item: { ...chat('idle').item, blockers: [{ id: 'b1', kind: 'time', until: new Date(Date.now() + 3600_000).toISOString(), follow_up: 'run the checks' }] } }
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TooltipProvider>
          <Composer chat={waiting} />
        </TooltipProvider>
      </QueryClientProvider>,
    )
    expect(screen.getByRole('status', { name: 'Scheduled message' }).textContent).toContain('run the checks')
    fireEvent.change(screen.getByRole('textbox', { name: 'Message' }), { target: { value: 'something else' } })
    expect((screen.getByRole('button', { name: 'Send' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(clear).toHaveBeenCalledTimes(1))
    expect(clear.mock.calls[0][0]).toMatchObject({ itemId: 'item', blockerId: 'b1', dropFollowUp: true })
    clear.mockRestore()
  })
})
