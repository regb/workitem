import { Code, ConnectError } from '@connectrpc/connect'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { AgentMode } from '@/gen/wi/core/v1/common_pb'
import { calls, resetRPC, rpcReplies } from '@/lib/rpc-mock'

// account is the provider account of the one agent profile.
const account = vi.hoisted(() => ({ name: '' }))
vi.mock('@/lib/rpc', async original => (await import('@/lib/rpc-mock')).mockRPC(await original()))
vi.mock('@/lib/queries', async original => ({
  ...(await original<object>()),
  useProjects: () => ({ data: [{ id: 'repo', name: 'repo' }], isPending: false }),
  useAgents: () => ({ data: [{ name: 'claude', label: 'Claude', driver: 'claude', account: account.name }], isPending: false }),
  useProfileModels: () => ({
    data: {
      agent: 'claude',
      driver: 'claude',
      values: { model: 'opus' },
      overrides: {},
      live: [],
      runtime_online: false,
      catalog: {
        models: [
          { value: 'opus', label: 'Opus', reasoning: true },
          { value: 'sonnet', label: 'Sonnet', reasoning: true },
        ],
        reasoning_levels: ['low', 'high'],
        default_reasoning: 'low',
      },
    },
  }),
  useWorkList: () => ({ data: undefined }),
}))
vi.mock('@tanstack/react-router', () => ({ useNavigate: () => () => {}, Link: () => null }))

beforeEach(() => {
  resetRPC()
  rpcReplies.set('lifecycle.createAndStartItem', () => ({ item: { id: 'new-item', title: '' } }))
  rpcReplies.set('items.createItem', () => ({ item: { id: 'new-item' }, warnings: [] }))
})
afterEach(cleanup)

// started is the request starting new work from a task: the task is the
// description and the first prompt, and the item's settings override the
// profile only where chosen.
const started = (prompt: string, agentSettings: Record<string, string>) => ({
  item: { repositoryId: 'repo', description: prompt, generateTitle: true, agentProfile: 'claude', agentSettings, requestId: expect.stringMatching(/^web-/) },
  start: { prompt, mode: AgentMode.HEADLESS, clientMessageId: expect.stringMatching(/^web-.*-prompt$/) },
})

describe('BacklogAdd', () => {
  it('saves a title, and a description only when added', async () => {
    const { BacklogAdd } = await import('./backlog-add')
    render(<BacklogAdd />)
    expect(screen.queryByLabelText('Backlog description')).toBeNull()
    fireEvent.change(screen.getByLabelText('Backlog title'), { target: { value: '  Fix the flaky test ' } })
    fireEvent.click(screen.getByRole('button', { name: /Description/ }))
    fireEvent.change(screen.getByLabelText('Backlog description'), { target: { value: ' Seen in CI. ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    await waitFor(() => expect(calls('items.createItem')).toEqual([{ repositoryId: 'repo', title: 'Fix the flaky test', description: 'Seen in CI.', requestId: expect.stringMatching(/^web-/) }]))
    await waitFor(() => expect((screen.getByLabelText('Backlog title') as HTMLInputElement).value).toBe(''))
  })
})

describe('QuickCreate', () => {
  it('starts the task on Enter and clears for the next one', async () => {
    const { QuickCreate } = await import('./quick-create')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <QuickCreate />
      </QueryClientProvider>,
    )
    const box = screen.getByLabelText('New task') as HTMLTextAreaElement
    fireEvent.change(box, { target: { value: 'Upgrade the linter' } })
    fireEvent.keyDown(box, { key: 'Enter' })
    await waitFor(() => expect(calls('lifecycle.createAndStartItem')).toEqual([started('Upgrade the linter', {})]))
    await waitFor(() => expect(box.value).toBe(''))
  })

  it('frees the box at once, and gives a task that fails back to it', async () => {
    let fail: (error: Error) => void = () => {}
    rpcReplies.set('lifecycle.createAndStartItem', () => new Promise((_, reject) => (fail = reject)))
    const { QuickCreate } = await import('./quick-create')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <QuickCreate />
      </QueryClientProvider>,
    )
    const box = screen.getByLabelText('New task') as HTMLTextAreaElement
    fireEvent.change(box, { target: { value: 'Slow to create' } })
    fireEvent.keyDown(box, { key: 'Enter' })
    expect(box.value).toBe('')
    expect(box.disabled).toBe(false)
    await waitFor(() => expect(calls('lifecycle.createAndStartItem')).toHaveLength(1))
    fail(new ConnectError('refused', Code.PermissionDenied))
    await waitFor(() => expect(box.value).toBe('Slow to create'))
  })

  it('offers the repository\'s named environments and gives the chosen one to the item', async () => {
    rpcReplies.set('repositories.listEnvironments', () => ({ environments: [{ name: 'default' }, { name: 'staging', description: 'Staging database' }] }))
    const { QuickCreate } = await import('./quick-create')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <QuickCreate />
      </QueryClientProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Environment: none' }))
    expect(screen.queryByRole('radio', { name: /^default/ })).toBeNull()
    fireEvent.click(await screen.findByRole('radio', { name: /staging/ }))
    expect(screen.getByRole('button', { name: 'Environment: staging' })).toBeTruthy()
    const box = screen.getByLabelText('New task') as HTMLTextAreaElement
    fireEvent.change(box, { target: { value: 'Check the migration' } })
    fireEvent.keyDown(box, { key: 'Enter' })
    const request = started('Check the migration', {})
    await waitFor(() => expect(calls('lifecycle.createAndStartItem')).toEqual([{ ...request, item: { ...request.item, environment: 'staging' } }]))
  })
})

describe('QuickCreate machine', () => {
  const mount = async () => {
    const { QuickCreate } = await import('./quick-create')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <QuickCreate />
      </QueryClientProvider>,
    )
  }
  const start = (task: string) => {
    const box = screen.getByLabelText('New task') as HTMLTextAreaElement
    fireEvent.change(box, { target: { value: task } })
    fireEvent.keyDown(box, { key: 'Enter' })
  }
  beforeEach(() => {
    rpcReplies.set('placements.listPlacementProfiles', () => ({ profiles: [{ name: 'local', label: '', driver: 'host' }, { name: 'macbook', label: 'MacBook', driver: 'ssh' }] }))
    rpcReplies.set('placements.getRepositoryPlacement', () => ({ profile: '', effectiveProfile: 'local' }))
    rpcReplies.set('accounts.listAccounts', () => ({ accounts: [{ name: 'claude/mac', credentials: [{ placement: 'macbook', driver: '' }] }] }))
  })

  it('runs the item on the chosen machine', async () => {
    await mount()
    fireEvent.click(await screen.findByRole('button', { name: 'Machine: local' }))
    fireEvent.click(await screen.findByRole('radio', { name: /MacBook/ }))
    expect(screen.getByRole('button', { name: 'Machine: MacBook' })).toBeTruthy()
    start('Build the app')
    const request = started('Build the app', {})
    await waitFor(() => expect(calls('lifecycle.createAndStartItem')).toEqual([{ ...request, item: { ...request.item, placementProfile: 'macbook' } }]))
  })

  it('says when the agent has no login there, and offers the machine that has it', async () => {
    account.name = 'claude/mac'
    await mount()
    fireEvent.click(await screen.findByRole('button', { name: 'Run on MacBook' }))
    expect(screen.queryByText(/has no login/)).toBeNull()
    expect(screen.getByRole('button', { name: 'Machine: MacBook' })).toBeTruthy()
    account.name = ''
  })

  it('shows no picker when there is one machine', async () => {
    rpcReplies.set('placements.listPlacementProfiles', () => ({ profiles: [{ name: 'local', label: '', driver: 'host' }] }))
    await mount()
    await waitFor(() => expect(calls('placements.listPlacementProfiles')).toHaveLength(1))
    expect(screen.queryByRole('button', { name: /^Machine/ })).toBeNull()
  })
})

describe('QuickCreate attachments', () => {
  it('attaches files to the new item before starting it with a prompt that names them', async () => {
    rpcReplies.set('lifecycle.startItem', () => ({ item: { id: 'new-item', title: '' } }))
    const { QuickCreate } = await import('./quick-create')
    const { container } = render(
      <QueryClientProvider client={new QueryClient()}>
        <QuickCreate />
      </QueryClientProvider>,
    )
    const input = container.querySelector('input[type=file]') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File(['a,b\n1,2\n'], 'data.csv', { type: 'text/csv' })] } })
    await screen.findByText('data.csv')
    const box = screen.getByLabelText('New task') as HTMLTextAreaElement
    fireEvent.change(box, { target: { value: 'Plot this' } })
    fireEvent.keyDown(box, { key: 'Enter' })
    await waitFor(() => expect(calls('lifecycle.startItem')).toHaveLength(1))
    expect(calls('lifecycle.createAndStartItem')).toEqual([])
    const attached = calls('items.attach') as { itemId: string; name: string; content: Uint8Array }[]
    expect(attached.map(({ itemId, name, content }) => ({ itemId, name, text: new TextDecoder().decode(content) }))).toEqual([{ itemId: 'new-item', name: 'data.csv', text: 'a,b\n1,2\n' }])
    expect(calls('lifecycle.startItem')[0]).toMatchObject({ itemId: 'new-item', start: { prompt: 'Plot this\n\nAttached to this item: `data.csv`. Read it with `wi attachment cat NAME`.' } })
    await waitFor(() => expect(screen.queryByText('data.csv')).toBeNull())
  })
})

describe('AgentPicker', () => {
  it('shows the profile, model and thinking level, and sends only what differs from the profile', async () => {
    const { drafts } = await import('@/lib/drafts')
    drafts.choices.clear()
    const { QuickCreate } = await import('./quick-create')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <QuickCreate />
      </QueryClientProvider>,
    )
    const chip = screen.getByRole('button', { name: 'Agent: Claude · Opus · low' })
    expect(chip.querySelector('[data-driver="claude"]')).toBeTruthy()
    fireEvent.click(chip)
    fireEvent.click(screen.getByRole('option', { name: 'Sonnet' }))
    fireEvent.click(screen.getByRole('radio', { name: 'high' }))
    expect(screen.getByRole('button', { name: 'Agent: Claude · Sonnet · high' })).toBeTruthy()
    const box = screen.getByLabelText('New task') as HTMLTextAreaElement
    fireEvent.change(box, { target: { value: 'Review the parser' } })
    fireEvent.keyDown(box, { key: 'Enter' })
    await waitFor(() => expect(calls('lifecycle.createAndStartItem')).toEqual([started('Review the parser', { model: 'sonnet', reasoning: 'high' })]))
    drafts.choices.clear()
  })
})
