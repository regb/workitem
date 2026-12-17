import { useMemo, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { Link } from '@tanstack/react-router'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { UsageDimension, UsageOrder, type TokenUsage, type UsageRow } from '@/gen/wi/core/v1/token_usage_pb'
import { rpcMessage, tokenUsage } from '@/lib/rpc'
import { coverageNotes, dailySeries, dimensions, metricText, rangeDays, sentIn, tokenCount, usageAmount, type Day, type Metric, type Series } from '@/lib/token-usage'

const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone
const ranges = [7, 30, 90] as const

// seriesColor is a series' color by its place among the stacked series:
// a fixed order, Other neutral.
const seriesColor = (series: Series, index: number) => (series.other ? 'var(--series-other)' : `var(--series-${(index % 7) + 1})`)

// TokenUsageSettings shows what models used over time, split by harness,
// account, model or another dimension, with the totals and the most
// expensive items: the same numbers as wi usage stats.
export function TokenUsageSettings() {
  const [days, setDays] = useState<(typeof ranges)[number]>(30)
  const [split, setSplit] = useState<UsageDimension>(UsageDimension.HARNESS)
  const [metric, setMetric] = useState<Metric>('cost')
  const dayList = useMemo(() => rangeDays(days), [days])
  const since = useMemo(() => {
    const start = new Date()
    start.setHours(0, 0, 0, 0)
    start.setDate(start.getDate() - (days - 1))
    return timestampFromDate(start)
  }, [days])
  const query = (groupBy: UsageDimension[], order = UsageOrder.KEYS, limit = 0) => ({
    queryKey: ['token-usage', days, groupBy.join(','), order, limit],
    queryFn: ({ signal }: { signal: AbortSignal }) => tokenUsage.queryTokenUsage({ filter: { since }, groupBy, order, limit, timeZone }, { signal }),
    staleTime: 60_000,
  })
  const daily = useQuery(query([UsageDimension.DAY, split]))
  const totals = useQuery(query([split], UsageOrder.AMOUNT))
  const items = useQuery(query([UsageDimension.ITEM], UsageOrder.AMOUNT, 10))
  const error = daily.error || totals.error || items.error
  const splitName = dimensions.find(d => d.dimension === split)?.name ?? ''
  return (
    <div className="viz-root flex flex-col gap-5">
      <p className="text-sm text-muted-foreground">
        What models used for your items, as <code className="font-mono text-xs">wi usage stats</code> shows it. Tokens are counted; their cost is computed from a price table. For a subscription it is an
        estimate (≈) of what the tokens would have cost at API prices: a subscription does not bill them.
      </p>
      <div className="flex flex-wrap items-center gap-2 text-sm" role="group" aria-label="Filters">
        <Select value={String(days)} onValueChange={value => setDays(Number(value) as (typeof ranges)[number])}>
          <SelectTrigger className="w-36" aria-label="Range">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {ranges.map(r => (
              <SelectItem key={r} value={String(r)}>
                Last {r} days
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <span className="text-muted-foreground">by</span>
        <Select value={String(split)} onValueChange={value => setSplit(Number(value) as UsageDimension)}>
          <SelectTrigger className="w-40" aria-label="Split by">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {dimensions.map(d => (
              <SelectItem key={d.dimension} value={String(d.dimension)}>
                {d.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Select value={metric} onValueChange={value => setMetric(value as Metric)}>
          <SelectTrigger className="w-36" aria-label="Measure">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="cost">Cost</SelectItem>
            <SelectItem value="tokens">Tokens</SelectItem>
          </SelectContent>
        </Select>
      </div>
      {error ? (
        <p className="text-sm text-destructive">{rpcMessage(error)}</p>
      ) : !daily.data || !totals.data ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : (
        <>
          <Tiles total={daily.data.total} />
          <DailyChart rows={daily.data.rows} split={split} metric={metric} days={dayList} />
          <TotalsTable rows={totals.data.rows} split={split} splitName={splitName} />
          {items.data && <TopItems rows={items.data.rows} />}
          <Notes notes={coverageNotes(daily.data.coverage)} />
        </>
      )}
    </div>
  )
}

function Tiles({ total }: { total?: TokenUsage }) {
  const tiles = [
    { name: 'Cost', value: usageAmount(total) || '$0.00' },
    { name: 'Requests', value: Number(total?.requests ?? 0).toLocaleString('en-US') },
    { name: 'Tokens in', value: tokenCount(sentIn(total)) },
    { name: 'Cached', value: tokenCount(total?.cacheReadTokens) },
    { name: 'Tokens out', value: tokenCount(total?.outputTokens) },
  ]
  return (
    <dl className="grid grid-cols-2 gap-2 sm:grid-cols-5">
      {tiles.map(tile => (
        <div key={tile.name} className="rounded-lg border px-3 py-2">
          <dt className="text-xs text-muted-foreground">{tile.name}</dt>
          <dd className="text-lg font-semibold tabular-nums">{tile.value}</dd>
        </div>
      ))}
    </dl>
  )
}

// niceMax rounds a chart's top up to 1, 2 or 5 times a power of ten.
function niceMax(value: number) {
  if (value <= 0) return 1
  const power = 10 ** Math.floor(Math.log10(value))
  return ([1, 2, 5, 10].find(step => step * power >= value) ?? 10) * power
}

const shortDay = (day: string) => new Date(`${day}T12:00:00`).toLocaleDateString(undefined, { month: 'short', day: 'numeric' })

// DailyChart stacks each day's usage by series: thin bars, 2px gaps
// between segments, the top end rounded, a recessive grid, a legend, and
// a tooltip per day.
function DailyChart({ rows, split, metric, days }: { rows: UsageRow[]; split: UsageDimension; metric: Metric; days: string[] }) {
  const { series, days: data } = useMemo(() => dailySeries(rows, split, metric, days), [rows, split, metric, days])
  const [hover, setHover] = useState<Day | null>(null)
  const top = niceMax(Math.max(0, ...data.map(d => [...d.values.values()].reduce((a, b) => a + b, 0))))
  const height = 180
  if (series.length === 0) return <p className="text-sm text-muted-foreground">Nothing counted in this range.</p>
  return (
    <figure className="flex flex-col gap-2" aria-label="Usage by day">
      <ul className="flex flex-wrap gap-x-4 gap-y-1 text-xs" aria-label="Legend">
        {series.map((s, i) => (
          <li key={s.key} className="flex items-center gap-1.5">
            <span className="inline-block size-2.5 rounded-sm" style={{ background: seriesColor(s, i) }} aria-hidden />
            <span>{s.label}</span>
            <span className="text-muted-foreground tabular-nums">{metricText(s.total, metric)}</span>
          </li>
        ))}
      </ul>
      <div className="relative flex gap-2">
        <div className="relative w-14 shrink-0 text-right text-[10px] text-muted-foreground tabular-nums" style={{ height }} aria-hidden>
          {[1, 0.5, 0].map(f => (
            <span key={f} className="absolute right-0 -translate-y-1/2" style={{ top: (1 - f) * height }}>
              {metricText(top * f, metric)}
            </span>
          ))}
        </div>
        <div className="relative min-w-0 flex-1" style={{ height }} onMouseLeave={() => setHover(null)}>
          {[1, 0.5, 0].map(f => (
            <div key={f} className="absolute inset-x-0 border-t border-border/40" style={{ top: (1 - f) * height }} aria-hidden />
          ))}
          <div className="absolute inset-0 flex items-end gap-[2px]">
            {data.map(day => {
              const stack = series.map((s, i) => ({ s, i, value: day.values.get(s.key) ?? 0 })).filter(x => x.value > 0)
              return (
                <div key={day.day} className="flex h-full min-w-0 flex-1 flex-col justify-end gap-[2px]" onMouseEnter={() => setHover(day)} data-day={day.day}>
                  {[...stack].reverse().map(({ s, i, value }, at) => (
                    <div key={s.key} className={at === 0 ? 'rounded-t-[4px]' : ''} style={{ height: Math.max(1, (value / top) * height - 2), background: seriesColor(s, i), opacity: hover && hover !== day ? 0.55 : 1 }} />
                  ))}
                </div>
              )
            })}
          </div>
          {hover && <DayTooltip day={hover} series={series} metric={metric} left={(data.indexOf(hover) + 0.5) / data.length} />}
        </div>
      </div>
      <div className="flex justify-between pl-16 text-[10px] text-muted-foreground" aria-hidden>
        <span>{shortDay(days[0])}</span>
        <span>{shortDay(days[Math.floor(days.length / 2)])}</span>
        <span>{shortDay(days[days.length - 1])}</span>
      </div>
    </figure>
  )
}

function DayTooltip({ day, series, metric, left }: { day: Day; series: Series[]; metric: Metric; left: number }) {
  const total = [...day.values.values()].reduce((a, b) => a + b, 0)
  const rows = series.map((s, i) => ({ s, i, value: day.values.get(s.key) ?? 0 })).filter(x => x.value > 0)
  return (
    <div
      role="tooltip"
      className="pointer-events-none absolute top-0 z-10 min-w-40 rounded-md border bg-popover px-2.5 py-1.5 text-xs shadow-md"
      style={{ left: `${left * 100}%`, transform: left > 0.6 ? 'translateX(calc(-100% - 8px))' : 'translateX(8px)' }}
    >
      <p className="mb-1 font-medium">
        {shortDay(day.day)} · {metricText(total, metric)}
      </p>
      {rows.length === 0 ? (
        <p className="text-muted-foreground">Nothing</p>
      ) : (
        rows.map(({ s, i, value }) => (
          <p key={s.key} className="flex items-center gap-1.5">
            <span className="inline-block size-2 rounded-sm" style={{ background: seriesColor(s, i) }} aria-hidden />
            <span className="flex-1">{s.label}</span>
            <span className="tabular-nums">{metricText(value, metric)}</span>
          </p>
        ))
      )}
    </div>
  )
}

function UsageCells({ usage }: { usage?: TokenUsage }) {
  return (
    <>
      <td className="py-1 pr-3 text-right">{Number(usage?.requests ?? 0).toLocaleString('en-US')}</td>
      <td className="py-1 pr-3 text-right">{tokenCount(sentIn(usage))}</td>
      <td className="py-1 pr-3 text-right">{tokenCount(usage?.cacheReadTokens)}</td>
      <td className="py-1 pr-3 text-right">{tokenCount(usage?.outputTokens)}</td>
      <td className="py-1 text-right">{usageAmount(usage) || (usage?.unpricedTokens ? 'no price' : '$0.00')}</td>
    </>
  )
}

function Head({ first }: { first: string }) {
  return (
    <thead className="text-muted-foreground">
      <tr className="text-left">
        <th className="py-1 pr-3 font-normal">{first}</th>
        <th className="py-1 pr-3 text-right font-normal">Requests</th>
        <th className="py-1 pr-3 text-right font-normal">In</th>
        <th className="py-1 pr-3 text-right font-normal">Cached</th>
        <th className="py-1 pr-3 text-right font-normal">Out</th>
        <th className="py-1 text-right font-normal">Cost</th>
      </tr>
    </thead>
  )
}

// TotalsTable is the chart's table view: each value of the split, with
// every count.
function TotalsTable({ rows, split, splitName }: { rows: UsageRow[]; split: UsageDimension; splitName: string }) {
  return (
    <section className="flex flex-col gap-1.5" aria-label={`By ${splitName.toLowerCase()}`}>
      <h2 className="text-sm font-medium">By {splitName.toLowerCase()}</h2>
      <div className="overflow-x-auto">
        <table className="w-full text-xs">
          <Head first={splitName} />
          <tbody className="tabular-nums">
            {rows.map(row => {
              const key = row.keys.find(k => k.dimension === split)
              return (
                <tr key={key?.value ?? ''} className="border-t border-border/50">
                  <td className="py-1 pr-3 font-mono">{key?.label || key?.value || '(none)'}</td>
                  <UsageCells usage={row.usage} />
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </section>
  )
}

function TopItems({ rows }: { rows: UsageRow[] }) {
  if (rows.length === 0) return null
  return (
    <section className="flex flex-col gap-1.5" aria-label="Most expensive items">
      <h2 className="text-sm font-medium">Most expensive items</h2>
      <div className="overflow-x-auto">
        <table className="w-full text-xs">
          <Head first="Item" />
          <tbody className="tabular-nums">
            {rows.map(row => {
              const key = row.keys.find(k => k.dimension === UsageDimension.ITEM)
              const id = key?.value ?? ''
              return (
                <tr key={id} className="border-t border-border/50" data-item={id}>
                  <td className="py-1 pr-3">
                    <Link to="/items/$id" params={{ id }} className="text-sky-300 hover:underline">
                      {key?.label || id}
                    </Link>
                  </td>
                  <UsageCells usage={row.usage} />
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </section>
  )
}

function Notes({ notes }: { notes: string[] }) {
  if (notes.length === 0) return null
  return (
    <ul className="flex flex-col gap-0.5 text-xs text-muted-foreground">
      {notes.map(note => (
        <li key={note}>{note}</li>
      ))}
    </ul>
  )
}

