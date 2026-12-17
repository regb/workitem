import { describe, expect, it } from 'vitest'
import { UsageCoverageLevel, UsageDimension } from '@/gen/wi/core/v1/token_usage_pb'
import { coverageNotes, dailySeries, dollars, otherKey, rangeDays, tokenCount, usageAmount, usageSummary } from './token-usage'

const usage = (o: Partial<Record<string, bigint>>) =>
  ({ inputTokens: 0n, cacheReadTokens: 0n, cacheWriteTokens: 0n, cacheWriteLongTokens: 0n, outputTokens: 0n, reasoningTokens: 0n, requests: 1n, webSearches: 0n, amountMicroUsd: 0n, estimatedMicroUsd: 0n, unpricedTokens: 0n, nativeCostMicroUsd: 0n, ...o }) as never

const row = (day: string, harness: string, amount: bigint) => ({ keys: [{ dimension: UsageDimension.DAY, value: day, label: '' }, { dimension: UsageDimension.HARNESS, value: harness, label: '' }], usage: usage({ amountMicroUsd: amount, estimatedMicroUsd: amount }) }) as never

describe('token usage text', () => {
  it('counts tokens short and dollars with cents', () => {
    expect(tokenCount(950n)).toBe('950')
    expect(tokenCount(12_300n)).toBe('12.3k')
    expect(tokenCount(4_100_000n)).toBe('4.1M')
    expect(tokenCount(3_450_000_000n)).toBe('3.45G')
    expect(dollars(1_240_410_000n)).toBe('$1,240.41')
    expect(dollars(5n)).toBe('<$0.01')
  })
  it('marks estimates, and says what an estimate includes of real cost', () => {
    expect(usageAmount(usage({ amountMicroUsd: 2_000_000n }))).toBe('$2.00')
    expect(usageAmount(usage({ amountMicroUsd: 2_000_000n, estimatedMicroUsd: 2_000_000n }))).toBe('≈ $2.00')
    expect(usageAmount(usage({ amountMicroUsd: 3_000_000n, estimatedMicroUsd: 2_000_000n }))).toBe('≈ $3.00 (of which cost $1.00)')
    expect(usageAmount(usage({ unpricedTokens: 5n }))).toBe('')
    expect(usageSummary(usage({ inputTokens: 1000n, cacheWriteTokens: 1000n, cacheReadTokens: 48_000_000n, outputTokens: 310_000n, amountMicroUsd: 41_200_000n, estimatedMicroUsd: 41_200_000n }))).toBe('2k in, 48M cached, 310k out, ≈ $41.20')
    expect(usageSummary(usage({ requests: 0n }))).toBe('')
  })
  it('notes what is not counted', () => {
    expect(coverageNotes([{ harness: 'pi', level: UsageCoverageLevel.COMPLETE, notes: [] } as never, { harness: 'claude', level: UsageCoverageLevel.PARTIAL, notes: ['no compaction'] } as never])).toEqual(['claude is partly counted: no compaction'])
  })
})

describe('dailySeries', () => {
  it('stacks the largest series by day, folds the rest into Other, and fills empty days', () => {
    const rows = [row('2026-12-01', 'claude', 9n), row('2026-12-01', 'pi', 3n), row('2026-12-03', 'codex', 1n), row('2026-12-03', 'antigravity', 1n), row('2026-12-03', 'claude', 4n)]
    const { series, days } = dailySeries(rows, UsageDimension.HARNESS, 'cost', ['2026-12-01', '2026-12-02', '2026-12-03'], 3)
    expect(series.map(s => s.label)).toEqual(['claude', 'pi', 'Other (2)'])
    expect(days.map(d => d.day)).toEqual(['2026-12-01', '2026-12-02', '2026-12-03'])
    expect(days[1].values.size).toBe(0)
    expect(days[2].values.get('claude')).toBe(4)
    expect(days[2].values.get(otherKey)).toBe(2)
  })
})

describe('rangeDays', () => {
  it('lists the last days, oldest first, in the time zone', () => {
    expect(rangeDays(3, new Date('2026-12-17T12:00:00Z'), 'UTC')).toEqual(['2026-12-15', '2026-12-16', '2026-12-17'])
  })
})
