import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'

const putEnvironment = vi.fn(async (_: unknown) => ({}))
const getEnvironment = vi.fn(async (_: unknown) => ({ variables: [{ key: 'DEMO_USER', value: 'demo' }], revision: 3, staleAgents: [] }))
vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  repositories: {
    putEnvironment: (request: unknown) => putEnvironment(request),
    getEnvironment: (request: unknown) => getEnvironment(request),
    getRepository: async () => ({ repository: { name: 'repo' } }),
    listEnvironments: async () => ({
      environments: [
        { name: 'default', description: '', variables: ['PORT'], secretVariables: [], itemIds: [] },
        { name: 'qa', description: 'QA demo account', variables: ['DEMO_USER', 'DEMO_PASSWORD'], secretVariables: [], itemIds: [] },
        { name: 'review', description: 'PR review bot', variables: [], secretVariables: ['GH_TOKEN'], itemIds: ['01REVIEW'] },
      ],
    }),
  },
}))
vi.mock('@/lib/queries', async original => ({
  ...(await original<object>()),
  useItemTitle: (id: string) => ({ data: id === '01REVIEW' ? 'Review: PR #4002' : undefined }),
}))
vi.mock('@/components/chat/markdown', () => ({ Markdown: ({ text }: { text: string }) => <span>{text}</span> }))

afterEach(cleanup)

describe('NamedEnvironments', () => {
  it('lists the named environments, with variable names, secrets marked and holders, never the default', async () => {
    const { NamedEnvironments } = await import('./named-environments')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <NamedEnvironments project="repo" />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('review')).toBeTruthy()
    expect(screen.getByText('qa')).toBeTruthy()
    expect(screen.queryByText('default')).toBeNull()
    expect(screen.getByText('PR review bot')).toBeTruthy()
    expect(screen.getByText('(secret)')).toBeTruthy()
    expect(screen.getByText('DEMO_PASSWORD')).toBeTruthy()
    expect(screen.getByText('[Review: PR #4002](wi:01REVIEW)')).toBeTruthy()
  })

  it('creates a named environment', async () => {
    const { NamedEnvironments } = await import('./named-environments')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <NamedEnvironments project="repo" />
      </QueryClientProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: /New environment/ }))
    fireEvent.change(screen.getByLabelText('Environment name'), { target: { value: 'staging' } })
    fireEvent.change(screen.getByLabelText('Environment description'), { target: { value: 'Staging database' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create' }))
    await waitFor(() =>
      expect(putEnvironment).toHaveBeenCalledWith({ repositoryId: 'repo', name: 'staging', create: true, expectedRevision: 0, description: 'Staging database' }),
    )
  })

  it('edits a named environment\'s variables', async () => {
    const { NamedEnvironments } = await import('./named-environments')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <NamedEnvironments project="repo" />
      </QueryClientProvider>,
    )
    await screen.findByText('qa')
    fireEvent.click(screen.getAllByRole('button', { name: 'Edit' })[0])
    expect(await screen.findByDisplayValue('DEMO_USER')).toBeTruthy()
    expect(getEnvironment).toHaveBeenCalledWith({ repositoryId: 'repo', environment: 'qa' })
  })
})
