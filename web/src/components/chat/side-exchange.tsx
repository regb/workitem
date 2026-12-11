import { useContext, useState } from 'react'
import { ArrowRightLeftIcon, BellIcon, ChevronRightIcon } from 'lucide-react'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Button } from '@/components/ui/button'
import { partsText } from '@/lib/parts'
import { sideSummary, timeLabel, type SideExchange, type Segment } from '@/lib/history'
import { useItemTitle } from '@/lib/queries'
import type { HistoryMessage } from '@/lib/views'
import { ChatMessage } from './chat-message'
import { ItemContext } from './item-context'
import { Markdown } from './markdown'
import { TurnFold } from './turn-fold'
import { useFold } from './use-fold'

// runShown is how many exchanges of a run show before the rest fold away.
const runShown = 3

// SideRun shows messages from other items' agents, such as notices, with
// what this agent did and said about each, on a rail apart from the
// conversation: nothing is hidden, but it reads as a side thread. A long run
// shows its latest exchange and folds the earlier ones behind one line; a
// run still going shows whole.
export function SideRun({ fold, exchanges, open }: { fold: string; exchanges: SideExchange[]; open: boolean }) {
  const [expanded, setExpanded] = useFold(fold)
  const folded = !open && !expanded && exchanges.length > runShown
  const shown = folded ? exchanges.slice(-1) : exchanges
  const senders = [...new Set(exchanges.map(exchange => exchange.message.sender?.slice(5) ?? ''))]
  return (
    <section aria-label="Messages from other items" data-side className="ml-1 flex flex-col gap-4 border-l-2 border-violet-400/50 pl-4">
      {folded && (
        <Button variant="ghost" size="sm" className="-ml-2 w-fit text-xs text-muted-foreground" onClick={() => setExpanded(true)}>
          <ChevronRightIcon aria-hidden /> {exchanges.length - 1} earlier from <Senders ids={senders} />
        </Button>
      )}
      {shown.map(exchange => (
        <Exchange key={exchange.message.id} exchange={exchange} />
      ))}
    </section>
  )
}

// Senders names the items a run came from, up to three.
function Senders({ ids }: { ids: string[] }) {
  return (
    <>
      {ids.slice(0, 3).map((id, index) => (
        <span key={id}>
          {index > 0 && ', '}
          <SenderName id={id} />
        </span>
      ))}
      {ids.length > 3 && ` and ${ids.length - 3} more`}
    </>
  )
}

function SenderName({ id }: { id: string }) {
  const self = useContext(ItemContext) === id
  const { data: title } = useItemTitle(self ? '' : id)
  if (self) return <>wi</>
  return <>{title || id}</>
}

// Exchange is one side message and the turn spent on it.
function Exchange({ exchange }: { exchange: SideExchange }) {
  return (
    <div className="flex flex-col gap-4">
      <SideMessage message={exchange.message} />
      {exchange.segments.map(segment => (
        <TurnSegment key={segment.kind === 'fold' ? segment.key : segment.kind === 'message' ? segment.message.id : segment.key} segment={segment} />
      ))}
    </div>
  )
}

function TurnSegment({ segment }: { segment: Segment }) {
  if (segment.kind === 'fold')
    return (
      <TurnFold fold={segment.key} tools={segment.tools} texts={segment.texts}>
        {segment.messages.map(message => (
          <ChatMessage key={message.id} message={message} />
        ))}
      </TurnFold>
    )
  if (segment.kind === 'message') return <ChatMessage message={segment.message} stamp={segment.message.role === 'assistant'} />
  return null
}

// SideMessage shows what another item's agent sent: a notice as one line
// naming the item and its news, opening on its text; a direct message, a
// request that starts work, in full.
export function SideMessage({ message }: { message: HistoryMessage }) {
  // What someone did for this item (a grant, a Run, a merge) is wi's notice
  // to it, sent as the item itself: it names wi, not the item.
  const sender = message.sender?.slice(5) ?? ''
  const self = useContext(ItemContext) === sender
  const from = self ? '' : sender
  const { data: title } = useItemTitle(from)
  const { notice, summary } = sideSummary(message)
  const [open, setOpen] = useState(!notice)
  const Icon = notice ? BellIcon : ArrowRightLeftIcon
  return (
    <Collapsible open={open} onOpenChange={setOpen} className="flex flex-col gap-1.5">
      <CollapsibleTrigger className="group flex w-full items-center gap-2 text-left text-sm outline-none focus-visible:ring-3 focus-visible:ring-ring/50">
        <Icon className="size-3.5 shrink-0 text-violet-300" aria-hidden />
        <span className="shrink-0 font-medium text-violet-200">{self ? 'wi' : title || from}</span>
        <span className="shrink-0 text-xs text-muted-foreground">{notice ? 'notice' : 'message'}</span>
        <span className="min-w-0 flex-1 truncate text-muted-foreground">{notice || !open ? summary : ''}</span>
        {message.time && (
          <time dateTime={message.time} className="shrink-0 text-[0.7rem] text-muted-foreground/80">
            {timeLabel(new Date(message.time))}
          </time>
        )}
        <ChevronRightIcon className="size-4 shrink-0 text-muted-foreground transition-transform group-aria-expanded:rotate-90" aria-hidden />
      </CollapsibleTrigger>
      <CollapsibleContent className="rounded-md bg-muted/50 px-3 py-2 text-sm">
        <Markdown text={partsText(message.parts)} />
        {!self && <Markdown text={`From [${(title || from).replace(/[[\]\\]/g, c => `\\${c}`)}](wi:${from})`} className="mt-1 text-xs text-muted-foreground" />}
      </CollapsibleContent>
    </Collapsible>
  )
}
