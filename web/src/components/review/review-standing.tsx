import { useQueries } from '@tanstack/react-query'
import { CircleCheckIcon, CircleDotIcon, CircleXIcon } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { items } from '@/lib/rpc'
import { cn } from '@/lib/utils'
import type { ReviewStanding } from '@/lib/views'

// useReviewerNames shows principals as people see them: a user by name, an
// item by its title, the principal itself until the title is known.
export function useReviewerNames(principals: string[]): Map<string, string> {
  const ids = principals.filter(p => p.startsWith('item:')).map(p => p.slice(5))
  const titles = useQueries({
    queries: ids.map(id => ({ queryKey: ['item-title', id], queryFn: ({ signal }: { signal: AbortSignal }) => items.getItem({ itemId: id }, { signal }), staleTime: 60_000 })),
  })
  const names = new Map<string, string>()
  for (const principal of principals) names.set(principal, principal.startsWith('user:') ? principal.slice(5) : principal)
  ids.forEach((id, at) => {
    const title = titles[at]?.data?.item?.title
    if (title) names.set(`item:${id}`, title)
  })
  return names
}

// reviewSummary says where review stands in words: who approved, who asks
// for changes, on which revision, and whether the item changed since.
export function reviewSummary(review: ReviewStanding, names: Map<string, string>): string {
  const named = (principals: string[]) => principals.map(p => names.get(p) ?? p).join(', ')
  const parts: string[] = []
  if (review.approved_by.length) parts.push(`Approved by ${named(review.approved_by)}`)
  if (review.changes_requested_by.length) parts.push(`${parts.length ? 'changes' : 'Changes'} requested by ${named(review.changes_requested_by)}`)
  let text = `${parts.join('; ')} on ${review.revision}`
  if (review.carried_from) text += ` (given on ${review.carried_from}, carried across a rebase)`
  if (!review.current) text += '. The item changed since.'
  return text
}

// reviewTone is the badge's state: changes requested outweighs an approval,
// and an outdated review is neither.
export function reviewTone(review: ReviewStanding): { label: string; className: string; Icon: typeof CircleCheckIcon } {
  if (!review.current) return { label: 'Review outdated', className: 'border-muted-foreground/40 text-muted-foreground', Icon: CircleDotIcon }
  if (review.changes_requested_by.length) return { label: 'Changes requested', className: 'border-red-500/40 text-red-300', Icon: CircleXIcon }
  return { label: 'Approved', className: 'border-emerald-500/40 text-emerald-300', Icon: CircleCheckIcon }
}

// ReviewBadge shows where review of an item stands. Compact, on list rows,
// it names the state; otherwise it names the reviewers too. Its tooltip says
// everything, and onClick opens the reviewed revision.
export function ReviewBadge({ review, compact, onClick }: { review: ReviewStanding; compact?: boolean; onClick?: () => void }) {
  const names = useReviewerNames([...review.approved_by, ...review.changes_requested_by])
  const tone = reviewTone(review)
  const summary = reviewSummary(review, names)
  const reviewers = (review.changes_requested_by.length && review.current ? review.changes_requested_by : review.approved_by.length ? review.approved_by : review.changes_requested_by).map(p => names.get(p) ?? p)
  const content = (
    <>
      <tone.Icon className="size-3" aria-hidden />
      <span>{tone.label}</span>
      {!compact && reviewers.length > 0 && <span className="hidden max-w-48 truncate text-foreground/80 sm:inline">· {reviewers.join(', ')}</span>}
    </>
  )
  if (onClick)
    return (
      <button type="button" onClick={onClick} title={summary} aria-label={summary} className={cn('inline-flex h-5 shrink-0 items-center gap-1 rounded-full border px-2 text-xs font-normal hover:bg-muted', tone.className)}>
        {content}
      </button>
    )
  return (
    <Badge variant="outline" title={summary} aria-label={summary} className={cn('gap-1', tone.className)}>
      {content}
    </Badge>
  )
}
