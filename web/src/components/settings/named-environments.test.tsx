import { cleanup, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  repositories: {
    listEnvironments: async () => ({
      environments: [
        { name: 'default', description: '', minIsolation: '', variables: ['PORT'], secretVariables: [], itemIds: [] },
        { name: 'qa', description: 'QA demo account', minIsolation: '', variables: ['DEMO_USER', 'DEMO_PASSWORD'], secretVariables: [], itemIds: [] },
        { name: 'review', description: 'PR review bot', minIsolation: 'container', variables: [], secretVariables: ['GH_TOKEN'], itemIds: ['01REVIEW'] },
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
  it('lists the named environments, with variable names, secrets marked, isolation and holders, never the default', async () => {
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
    expect(screen.getByText('container isolation at least')).toBeTruthy()
    expect(screen.getByText('(secret)')).toBeTruthy()
    expect(screen.getByText('DEMO_PASSWORD')).toBeTruthy()
    expect(screen.getByText('[Review: PR #4002](wi:01REVIEW)')).toBeTruthy()
  })
})
