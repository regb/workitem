import { ClockIcon } from 'lucide-react'
import { blockerText } from '@/components/blockers'
import { Button } from '@/components/ui/button'
import { clearBlocker } from '@/lib/actions'
import type { Blocker } from '@/lib/views'

// scheduledMessages are the item's waits that carry a message for its agent:
// a message scheduled from the composer, or a follow-up set with wi wait
// --then. Prompting the item would drop them.
export const scheduledMessages = (blockers: Blocker[] | undefined) => (blockers ?? []).filter(blocker => !!blocker.follow_up)

// when says when a scheduled message goes out.
function when(blocker: Blocker) {
  if (blocker.kind === 'time' && blocker.until) {
    const until = new Date(blocker.until)
    const sameDay = until.toDateString() === new Date().toDateString()
    return `Scheduled for ${until.toLocaleString([], sameDay ? { hour: '2-digit', minute: '2-digit' } : { weekday: 'short', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}`
  }
  return `Sent when it stops waiting ${blockerText(blocker)}`
}

// ScheduledMessage shows a scheduled message above the composer, with what
// can be done to it: send it now, take it back to edit, or cancel it.
export function ScheduledMessage({ id, blocker, onEdit }: { id: string; blocker: Blocker; onEdit: (text: string) => void }) {
  return (
    <div className="mx-1.5 mt-1.5 rounded-lg border border-dashed bg-muted/40 px-3 py-2 text-sm" role="status" aria-label="Scheduled message">
      <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
        <ClockIcon className="size-3.5 shrink-0" />
        <span className="min-w-0 flex-1 truncate">{when(blocker)}</span>
      </div>
      <p className="mt-1 line-clamp-3 whitespace-pre-wrap break-words">{blocker.follow_up}</p>
      <div className="mt-1.5 flex flex-wrap justify-end gap-1">
        <Button type="button" variant="ghost" size="xs" onClick={() => void clearBlocker(id, blocker.id, true, 'Scheduled message cancelled.')}>
          Cancel
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="xs"
          onClick={() => void clearBlocker(id, blocker.id, true, 'Scheduled message back in the box.').then(done => done && onEdit(blocker.follow_up ?? ''))}
        >
          Edit
        </Button>
        <Button type="button" variant="outline" size="xs" onClick={() => void clearBlocker(id, blocker.id, false, 'Sending the scheduled message now.')}>
          Send now
        </Button>
      </div>
    </div>
  )
}
