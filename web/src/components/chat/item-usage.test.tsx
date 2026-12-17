import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { UsageDimension } from '@/gen/wi/core/v1/token_usage_pb'

const usage = (amount: bigint) => ({ inputTokens: 1000n, cacheReadTokens: 48_000_000n, cacheWriteTokens: 1000n, outputTokens: 310_000n, requests: 3n, amountMicroUsd: amount, estimatedMicroUsd: amount, unpricedTokens: 0n })

vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  tokenUsage: {
    getItemTokenUsage: async ({ groupBy }: { groupBy: UsageDimension[] }) => ({
      usage: { own: usage(41_200_000n), delegated: usage(12_750_000n), delegationCount: 3, coverage: [] },
      rows: groupBy.length ? [{ keys: [{ dimension: UsageDimension.MODEL, value: 'claude-opus-5-5' }], usage: usage(41_200_000n) }] : [],
      delegations: groupBy.length ? [{ itemId: '01DELEG', title: 'Design X', own: usage(12_750_000n) }] : [],
      hiddenDelegations: 0,
    }),
  },
}))
vi.mock('./markdown', () => ({ Markdown: ({ text }: { text: string }) => <span>{text}</span> }))

afterEach(cleanup)

describe('ItemUsage', () => {
  it('says what the item and its delegations used, and opens to models and delegations', async () => {
    const { ItemUsage } = await import('./item-usage')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ItemUsage itemId="01ITEM" />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('2k in, 48M cached, 310k out, ≈ $41.20')).toBeTruthy()
    expect(screen.getByText('3 delegations: 2k in, 48M cached, 310k out, ≈ $12.75')).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: 'Details' }))
    expect(await screen.findByText('claude-opus-5-5')).toBeTruthy()
    expect(screen.getByText('[Design X](wi:01DELEG)')).toBeTruthy()
  })
})
