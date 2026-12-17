import { useState } from 'react'
import { GitMergeIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { mergeRequested } from '@/lib/actions'
import { useItemTitle } from '@/lib/queries'
import type { MergeRequestView } from '@/lib/views'

// MergeRequestBar shows, above the message box, that the item's agent asked
// to be merged: which revision, into what, and how; its owner merges it here.
// A request out of date, or no longer merging cleanly, says why instead: the
// agent requests again.
export function MergeRequestBar({ id, request }: { id: string; request: MergeRequestView }) {
  const [merging, setMerging] = useState(false)
  const stale = request.outdated || request.conflicting
  const reason = request.conflicting ? 'It no longer merges cleanly into its target: its agent rebases and asks again.' : 'Its checkout changed since: its agent asks again when ready.'
  return (
    <div role="region" aria-label="Merge request" className="mx-auto flex w-full max-w-3xl flex-wrap items-center gap-2 px-4 pb-2">
      <div className={`flex flex-1 flex-wrap items-center gap-2 rounded-lg border px-3 py-2 text-sm ${stale ? 'border-amber-500/40 bg-amber-500/10' : 'border-sky-500/40 bg-sky-500/10'}`}>
        <GitMergeIcon className="size-4 shrink-0 text-sky-300" aria-hidden />
        <span className="min-w-0 flex-1">
          {stale ? 'Merge request out of date. ' : 'Ready to merge: '}
          revision <span className="font-mono">{request.revision}</span> into <Target target={request.target} />, {request.rebase ? 'keeping its commits' : 'as one commit'}
          {request.message && !request.rebase && <span className="text-muted-foreground"> ({request.message})</span>}.{stale && <span className="text-muted-foreground"> {reason}</span>}
        </span>
        {!stale && (
          <Button
            size="xs"
            disabled={merging}
            onClick={async () => {
              setMerging(true)
              await mergeRequested(id, request.revision)
              setMerging(false)
            }}
          >
            {merging ? 'Merging…' : 'Merge'}
          </Button>
        )}
      </div>
    </div>
  )
}

function Target({ target }: { target: MergeRequestView['target'] }) {
  const { data: title } = useItemTitle(target.item ?? '')
  if (target.item) return <span className="font-medium">{title || target.item}</span>
  return <span className="font-mono">{target.branch || 'its upstream'}</span>
}
