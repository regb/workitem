import { UsageCoverageLevel, UsageDimension, type TokenUsage, type UsageCoverage, type UsageRow } from '@/gen/wi/core/v1/token_usage_pb'

// Token usage, as wi usage shows it: tokens are counted, cost is computed
// from them; for a subscription the cost is an estimate (≈) of what the
// tokens would have cost at API prices.

const n = (v: bigint | number | undefined) => Number(v ?? 0)

// tokenCount is a count of tokens, short: 950, 12.3k, 4.1M, 3.45G.
export function tokenCount(value: bigint | number | undefined) {
  const v = n(value)
  if (v < 1000) return String(v)
  for (const [size, unit] of [
    [1e9, 'G'],
    [1e6, 'M'],
    [1e3, 'k'],
  ] as const) {
    if (v >= size) {
      const scaled = v / size
      return `${scaled >= 100 ? scaled.toFixed(0) : scaled >= 10 ? scaled.toFixed(1).replace(/\.0$/, '') : scaled.toFixed(2).replace(/\.?0+$/, '')}${unit}`
    }
  }
  return String(v)
}

// dollars is an amount in millionths of a dollar.
export function dollars(microUSD: bigint | number | undefined) {
  const v = n(microUSD)
  if (v > 0 && v < 10_000) return '<$0.01'
  return `$${(v / 1e6).toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`
}

// usageAmount is usage's cost, with ≈ when it is partly or all an estimate,
// '' when nothing of it has a price.
export function usageAmount(u?: TokenUsage) {
  if (!u) return ''
  const amount = n(u.amountMicroUsd)
  const estimated = n(u.estimatedMicroUsd)
  if (amount === 0 && n(u.unpricedTokens) > 0) return ''
  if (estimated === 0) return dollars(amount)
  if (estimated >= amount) return `≈ ${dollars(amount)}`
  return `≈ ${dollars(amount)} (of which cost ${dollars(amount - estimated)})`
}

// sentIn is what a model read fresh: input, and what was written to a
// cache, which was sent in too.
export const sentIn = (u?: TokenUsage) => n(u?.inputTokens) + n(u?.cacheWriteTokens)

// usageSummary is usage in one line: tokens in, cached, out, and its cost.
export function usageSummary(u?: TokenUsage) {
  if (!u || n(u.requests) === 0) return ''
  const parts = [`${tokenCount(sentIn(u))} in`, `${tokenCount(u.cacheReadTokens)} cached`, `${tokenCount(u.outputTokens)} out`]
  const amount = usageAmount(u)
  if (amount) parts.push(amount)
  if (n(u.unpricedTokens) > 0) parts.push(`${tokenCount(u.unpricedTokens)} without a price`)
  return parts.join(', ')
}

// coverageNotes are what usage leaves out, per harness, for a footnote.
export function coverageNotes(coverage: UsageCoverage[] = []) {
  return coverage.filter(c => c.level !== UsageCoverageLevel.COMPLETE).map(c => `${c.harness} is ${c.level === UsageCoverageLevel.NONE ? 'not counted' : 'partly counted'}${c.notes.length ? `: ${c.notes.join('; ')}` : ''}`)
}

export const dimensions = [
  { dimension: UsageDimension.HARNESS, name: 'Harness' },
  { dimension: UsageDimension.ACCOUNT, name: 'Account' },
  { dimension: UsageDimension.MODEL, name: 'Model' },
  { dimension: UsageDimension.REPOSITORY, name: 'Repository' },
  { dimension: UsageDimension.AGENT_PROFILE, name: 'Agent profile' },
  { dimension: UsageDimension.PLACEMENT_PROFILE, name: 'Placement' },
] as const

export type Metric = 'cost' | 'tokens'

// metricValue is what a chart plots of usage: its cost, or the tokens a
// model read fresh and wrote.
export const metricValue = (u: TokenUsage | undefined, metric: Metric) => (metric === 'cost' ? n(u?.amountMicroUsd) : sentIn(u) + n(u?.outputTokens))
export const metricText = (value: number, metric: Metric) => (metric === 'cost' ? dollars(value) : tokenCount(value))

const keyOf = (row: UsageRow, dimension: UsageDimension) => row.keys.find(k => k.dimension === dimension)

// Series are a chart's stacked series: the largest few by their total,
// the rest folded into Other, in a fixed order so that a series keeps its
// color when the range changes as long as it stays among the largest.
export type Series = { key: string; label: string; total: number; other?: boolean }
export type Day = { day: string; values: Map<string, number>; usage: Map<string, TokenUsage | undefined> }

export const otherKey = '\u0000other'

// dailySeries folds rows grouped by day and one dimension into the days of
// a range, oldest first, and the series to stack, at most `most` of them
// plus Other.
export function dailySeries(rows: UsageRow[], dimension: UsageDimension, metric: Metric, days: string[], most = 7): { series: Series[]; days: Day[] } {
  const totals = new Map<string, Series>()
  for (const row of rows) {
    const key = keyOf(row, dimension)
    const value = key?.value || '(none)'
    const series = totals.get(value) ?? { key: value, label: key?.label || key?.value || '(none)', total: 0 }
    series.total += metricValue(row.usage, metric)
    totals.set(value, series)
  }
  const ranked = [...totals.values()].filter(s => s.total > 0).sort((a, b) => b.total - a.total || a.key.localeCompare(b.key))
  const kept = ranked.length > most ? ranked.slice(0, most - 1) : ranked
  const keptKeys = new Set(kept.map(s => s.key))
  const folded = ranked.filter(s => !keptKeys.has(s.key))
  // Stable colors: kept series in name order, Other last.
  const series: Series[] = [...kept].sort((a, b) => a.label.localeCompare(b.label))
  if (folded.length) series.push({ key: otherKey, label: `Other (${folded.length})`, total: folded.reduce((sum, s) => sum + s.total, 0), other: true })
  const byDay = new Map(days.map(day => [day, { day, values: new Map<string, number>(), usage: new Map<string, TokenUsage | undefined>() } as Day]))
  for (const row of rows) {
    const day = byDay.get(keyOf(row, UsageDimension.DAY)?.value ?? '')
    if (!day) continue
    const value = keyOf(row, dimension)?.value || '(none)'
    const key = keptKeys.has(value) ? value : otherKey
    day.values.set(key, (day.values.get(key) ?? 0) + metricValue(row.usage, metric))
    if (key !== otherKey) day.usage.set(key, row.usage)
  }
  return { series, days: [...byDay.values()] }
}

// rangeDays are the dates of the last `count` days in a time zone, oldest
// first, as the daemon names days (YYYY-MM-DD).
export function rangeDays(count: number, now = new Date(), timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone) {
  const format = new Intl.DateTimeFormat('en-CA', { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' })
  const out: string[] = []
  for (let i = count - 1; i >= 0; i--) out.push(format.format(new Date(now.getTime() - i * 86_400_000)))
  return [...new Set(out)]
}
