import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { UsageCoverageLevel, UsageDimension } from '@/gen/wi/core/v1/token_usage_pb'
import { rangeDays } from '@/lib/token-usage'

const usage = (amount: bigint, output = 1000n) => ({ inputTokens: 10n, cacheReadTokens: 5000n, cacheWriteTokens: 0n, outputTokens: output, requests: 3n, amountMicroUsd: amount, estimatedMicroUsd: amount, unpricedTokens: 0n })
const today = rangeDays(1)[0]

vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  tokenUsage: {
    queryTokenUsage: async ({ groupBy }: { groupBy: UsageDimension[] }) => {
      const coverage = [{ harness: 'claude', level: UsageCoverageLevel.PARTIAL, notes: ['compaction is not counted'] }]
      if (groupBy[0] === UsageDimension.DAY)
        return {
          rows: [
            { keys: [{ dimension: UsageDimension.DAY, value: today }, { dimension: UsageDimension.HARNESS, value: 'claude' }], usage: usage(12_000_000n) },
            { keys: [{ dimension: UsageDimension.DAY, value: today }, { dimension: UsageDimension.HARNESS, value: 'pi' }], usage: usage(3_000_000n) },
          ],
          total: usage(15_000_000n, 2000n),
          coverage,
        }
      if (groupBy[0] === UsageDimension.ITEM) return { rows: [{ keys: [{ dimension: UsageDimension.ITEM, value: '01ITEM', label: 'Wi Web' }], usage: usage(12_000_000n) }], coverage }
      return { rows: [{ keys: [{ dimension: groupBy[0], value: 'claude' }], usage: usage(12_000_000n) }], coverage }
    },
  },
}))
vi.mock('@tanstack/react-router', () => ({ Link: ({ children }: { children: unknown }) => <a>{children as string}</a> }))

afterEach(cleanup)

describe('TokenUsageSettings', () => {
  it('charts usage by day and harness, with totals, the costliest items and what is not counted', async () => {
    const { TokenUsageSettings } = await import('./token-usage-settings')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TokenUsageSettings />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('≈ $15.00')).toBeTruthy()
    expect(screen.getByLabelText('Legend').textContent).toContain('claude')
    expect(screen.getByLabelText('Legend').textContent).toContain('pi')
    expect(screen.getByText('Wi Web')).toBeTruthy()
    expect(screen.getByText('claude is partly counted: compaction is not counted')).toBeTruthy()
    const day = document.querySelector(`[data-day="${today}"]`)!
    fireEvent.mouseEnter(day)
    expect(screen.getByRole('tooltip').textContent).toContain('$12.00')
  })
})
