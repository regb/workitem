import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Button } from '@/components/ui/button'
import { UsageDimension, type TokenUsage } from '@/gen/wi/core/v1/token_usage_pb'
import { rpcMessage, tokenUsage } from '@/lib/rpc'
import { coverageNotes, sentIn, tokenCount, usageAmount, usageSummary } from '@/lib/token-usage'
import { Markdown } from './markdown'

const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone

// ItemUsage is what models used for the item, and for what it delegated:
// one line, opening to a table by model and the delegations' own lines.
export function ItemUsage({ itemId }: { itemId: string }) {
  const [open, setOpen] = useState(false)
  const { data, error } = useQuery({
    queryKey: ['item-token-usage', itemId, open],
    queryFn: ({ signal }) => tokenUsage.getItemTokenUsage({ itemId, groupBy: open ? [UsageDimension.MODEL] : [], includeDelegations: open, timeZone }, { signal }),
    staleTime: 30_000,
  })
  if (error) return null
  const usage = data?.usage
  const own = usageSummary(usage?.own)
  const delegated = usageSummary(usage?.delegated)
  const notes = coverageNotes(usage?.coverage)
  if (!data) return null
  return (
    <section className="flex flex-col gap-1.5 text-sm" aria-label="Usage">
      <div className="flex items-center gap-2">
        <h3 className="text-sm font-medium">Usage</h3>
        {(own || delegated) && (
          <Button size="xs" variant="ghost" className="ml-auto" onClick={() => setOpen(!open)}>
            {open ? 'Less' : 'Details'}
          </Button>
        )}
      </div>
      <p>{own || (delegated ? 'Nothing of its own' : 'Nothing counted yet')}</p>
      {delegated && (
        <p className="text-muted-foreground">
          {usage?.delegationCount ?? 0} delegation{usage?.delegationCount === 1 ? '' : 's'}: {delegated}
        </p>
      )}
      {open && data.rows.length > 0 && <ModelTable rows={data.rows.map(row => ({ model: row.keys[0]?.label || row.keys[0]?.value || '(unknown)', usage: row.usage }))} />}
      {open && data.delegations.length > 0 && (
        <ul className="flex flex-col gap-1">
          {[...data.delegations]
            .sort((a, b) => Number((b.own?.amountMicroUsd ?? 0n) + (b.delegated?.amountMicroUsd ?? 0n) - (a.own?.amountMicroUsd ?? 0n) - (a.delegated?.amountMicroUsd ?? 0n)))
            .map(d => (
              <li key={d.itemId} className="flex flex-wrap items-baseline gap-x-2" data-delegation={d.itemId}>
                <Markdown text={`[${(d.title || d.itemId).replace(/[[\]\\]/g, c => `\\${c}`)}](wi:${d.itemId})`} />
                <span className="text-xs text-muted-foreground">{usageSummary(d.own) || 'nothing of its own'}</span>
              </li>
            ))}
        </ul>
      )}
      {open && (data.hiddenDelegations ?? 0) > 0 && <p className="text-xs text-muted-foreground">{data.hiddenDelegations} more you may not view are in the total.</p>}
      {notes.length > 0 && (
        <ul className="flex flex-col gap-0.5 text-xs text-muted-foreground">
          {notes.map(note => (
            <li key={note}>{note}</li>
          ))}
        </ul>
      )}
      {usage && (usage.own?.estimatedMicroUsd ?? 0n) + (usage.delegated?.estimatedMicroUsd ?? 0n) > 0n && (
        <p className="text-xs text-muted-foreground">≈ estimates what the tokens would have cost at API prices; a subscription does not bill them.</p>
      )}
      {error && <p className="text-destructive">{rpcMessage(error)}</p>}
    </section>
  )
}

function ModelTable({ rows }: { rows: { model: string; usage?: TokenUsage }[] }) {
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-xs">
        <thead className="text-muted-foreground">
          <tr className="text-left">
            <th className="py-1 pr-3 font-normal">Model</th>
            <th className="py-1 pr-3 text-right font-normal">Requests</th>
            <th className="py-1 pr-3 text-right font-normal">In</th>
            <th className="py-1 pr-3 text-right font-normal">Cached</th>
            <th className="py-1 pr-3 text-right font-normal">Out</th>
            <th className="py-1 text-right font-normal">Cost</th>
          </tr>
        </thead>
        <tbody className="tabular-nums">
          {rows.map(({ model, usage }) => (
            <tr key={model} className="border-t border-border/50">
              <td className="py-1 pr-3 font-mono">{model}</td>
              <td className="py-1 pr-3 text-right">{Number(usage?.requests ?? 0)}</td>
              <td className="py-1 pr-3 text-right">{tokenCount(sentIn(usage))}</td>
              <td className="py-1 pr-3 text-right">{tokenCount(usage?.cacheReadTokens)}</td>
              <td className="py-1 pr-3 text-right">{tokenCount(usage?.outputTokens)}</td>
              <td className="py-1 text-right">{usageAmount(usage) || 'no price'}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
