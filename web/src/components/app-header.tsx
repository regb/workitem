import { useMemo, useState } from 'react'
import { Link, useNavigate } from '@tanstack/react-router'
import { ArrowLeftIcon, BellIcon, ChevronRightIcon, CircleCheckIcon, ClockIcon, CloudOffIcon, InfoIcon, MenuIcon, RotateCcwIcon, SettingsIcon } from 'lucide-react'
import { useConfirm } from '@/components/confirm'
import { TicketSheet } from '@/components/chat/ticket-sheet'
import { tone } from '@/components/tones'
import { StartOnMenu } from '@/components/start-menu'
import { useWaitMenu } from '@/components/wait-menu'
import { useMoveOn, useWait } from '@/hooks/use-move-on'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { closeItem, markUnread, nextItem, reopenItem, restartAgent, shelveItem, startItem, type Resolution } from '@/lib/actions'
import { useChat, useWorkList } from '@/lib/queries'
import { attentionCount, ui } from '@/lib/ui-state'
import { cn } from '@/lib/utils'
import { TitleEditor } from '@/components/chat/title-editor'
import { reviewUI, showRevision, toggleReview } from '@/lib/review'
import { ReviewBadge } from '@/components/review/review-standing'

export function AppHeader({ item, settings }: { item?: string; settings?: boolean }) {
  return (
    <header className="relative z-10 flex min-h-13 shrink-0 items-center gap-1.5 border-b bg-card px-2 shadow-sm sm:gap-2 sm:px-4">
      {item ? (
        <>
          {/* Phones keep only a short title; the arrow returns to the list. */}
          <Button asChild variant="ghost" size="icon-sm" className="sm:hidden">
            <Link to="/" aria-label="Dashboard">
              <ArrowLeftIcon />
            </Link>
          </Button>
          <Link to="/" className="hidden font-semibold text-foreground/90 hover:text-foreground sm:inline">
            Dashboard
          </Link>
          <ChatTitle id={item} />
          <LiveStatus />
          <ChatActions id={item} />
        </>
      ) : (
        <>
          <span className="flex min-w-0 flex-1 items-center gap-2">
            <Link to="/" className="font-semibold text-foreground/90 hover:text-foreground">
              Dashboard
            </Link>
            {settings && (
              <>
                <ChevronRightIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                <span className="text-sm font-medium sm:text-base">Settings</span>
              </>
            )}
          </span>
          <LiveStatus />
          <AttentionButton />
          <Button asChild variant="ghost" size="icon-sm" className={settings ? 'text-foreground' : 'text-muted-foreground'}>
            <Link to="/settings/$section" params={{ section: 'general' }} aria-label="Settings" title="Settings">
              <SettingsIcon />
            </Link>
          </Button>
        </>
      )}
    </header>
  )
}

// LiveStatus is a quiet sign that what the page shows may be stale: the
// watch stream is reconnecting, or the daemon cannot read the list or this
// conversation. Hovering, or a screen reader, gives the reason.
function LiveStatus() {
  const problems = ui.use(state => state.liveProblems)
  const reasons = [problems.stream, problems.list, problems.chat].filter(Boolean)
  if (!reasons.length) return null
  const text = `Live updates paused. ${reasons.join(' ')}`
  return (
    <span role="status" title={text} className="flex shrink-0 items-center gap-1 rounded-md px-1.5 py-1 text-xs text-amber-300">
      <CloudOffIcon className="size-4" aria-hidden />
      <span className="hidden md:inline">Live updates paused</span>
      <span className="sr-only md:hidden">{text}</span>
      <span className="sr-only max-md:hidden">{reasons.join(' ')}</span>
    </span>
  )
}

function ChatTitle({ id }: { id: string }) {
  const { data } = useChat(id)
  return (
    <h1 className="flex min-w-0 flex-1 items-center gap-2 text-sm font-medium sm:text-base">
      <ChevronRightIcon className="hidden size-4 shrink-0 text-muted-foreground sm:block" aria-hidden />
      {data ? <TitleEditor itemId={data.item.id} title={data.item.title} revision={data.item.revision} className="min-w-0" /> : <span className="min-w-0 truncate">Loading conversation</span>}
      {data?.review && <ReviewBadge review={data.review} onClick={() => showRevision(data.item.id, data.review!.revision)} />}
      {/* The project, quieter than the title; on phones it gives way first. */}
      {data?.project.name && (
        <Link
          to="/repositories/$repo/settings/$section"
          params={{ repo: data.project.id, section: 'general' }}
          title={`${data.project.name} settings`}
          className="max-w-[30vw] shrink-0 truncate text-xs font-normal text-muted-foreground/70 hover:text-foreground hover:underline sm:max-w-48"
        >
          <span aria-hidden>· </span>
          <span className="sr-only">in project </span>
          {data.project.name}
        </Link>
      )}
    </h1>
  )
}

// AttentionButton opens the next item needing attention in the selected
// projects; it is a cue, never automatic navigation. The count is always
// shown; wide screens add the label.
function AttentionButton({ current }: { current?: string }) {
  const navigate = useNavigate()
  const { data: list } = useWorkList()
  const selected = ui.use(state => state.selectedProjects)
  const pending = ui.use(state => state.pendingLaunches)
  const closing = ui.use(state => state.closing)
  const waiting = ui.use(state => state.waiting)
  const leaving = useMemo(() => new Set([...closing, ...waiting]), [closing, waiting])
  const count = attentionCount(list, selected, pending, leaving)
  const open = async () => {
    const next = await nextItem(current ?? '', selected)
    if (next) await navigate({ to: '/items/$id', params: { id: next } })
  }
  return (
    <Button
      variant="outline"
      size="sm"
      disabled={count === 0}
      onClick={open}
      aria-label={count ? `Next item needing attention (${count})` : 'Nothing needs attention'}
      className={cn('gap-1.5', count ? 'border-amber-500/50 text-amber-300 hover:bg-amber-500/15 hover:text-amber-200 dark:hover:bg-amber-500/15' : 'text-muted-foreground disabled:opacity-60')}
    >
      <BellIcon className={count ? 'fill-amber-300/20' : undefined} />
      <span className="hidden md:inline">Attention</span>
      <span className="tabular-nums">{count}</span>
    </Button>
  )
}


// ChatActions puts the common actions on the bar and keeps everything in the
// menu. Bar buttons appear as the screen widens; the menu hides the items
// the bar already shows.
function ChatActions({ id }: { id: string }) {
  const confirm = useConfirm()
  const navigate = useNavigate()
  const { data } = useChat(id)
  const [details, setDetails] = useState(false)
  const codeOpen = reviewUI.use(state => state.open.has(id))
  const state = data?.item.state
  const busy = !!data?.runtime.online && data?.status === 'busy'
  const title = data?.item.title ?? ''
  // An item whose start failed before it had a workspace can go anywhere.
  const unplaced = state === 'backlog' || (state === 'active' && !data?.item.checkout.claim && !data?.item.primary_conversation)
  // Closing and waiting run in the background while the page moves on.
  const canMoveOn = !!data && state !== 'closed'
  const leave = (done: boolean) => done && navigate({ to: '/' })
  const { reopen, goNext } = useMoveOn(id)
  const close = async (resolution: Resolution = 'completed') => {
    if (await closeItem(confirm, id, title, resolution, reopen)) await goNext()
  }
  const waiting = useWaitMenu(id, useWait(id, title))
  return (
    <>
      <Button variant={codeOpen ? 'secondary' : 'ghost'} size="sm" aria-pressed={codeOpen} onClick={() => toggleReview(id)}>Code</Button>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="sm" className={cn('hidden lg:inline-flex', tone.wait)} disabled={!canMoveOn}>
            <ClockIcon /> Wait
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {waiting.items}
        </DropdownMenuContent>
      </DropdownMenu>
      <Button variant="ghost" size="sm" className={cn('hidden xl:inline-flex', tone.neutral)} onClick={() => setDetails(true)} disabled={!data}>
        <InfoIcon /> Details
      </Button>
      <Button
        variant="ghost"
        size="sm"
        // Icon only on phones, the size of the other icon buttons.
        className={cn(tone.done, 'max-md:size-7 max-md:px-0')}
        onClick={() => close()}
        disabled={!canMoveOn}
        aria-label="Done"
        title={busy ? 'Done: stop the agent and close as completed' : 'Done: close as completed'}
      >
        <CircleCheckIcon /> <span className="hidden md:inline">Done</span>
      </Button>
      <AttentionButton current={id} />
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon-sm" className={tone.neutral} aria-label="Conversation actions">
            <MenuIcon />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="min-w-48">
          <DropdownMenuItem className="xl:hidden" onSelect={() => setDetails(true)}>
            <InfoIcon /> Details
          </DropdownMenuItem>
          <DropdownMenuItem disabled={state !== 'active'} onSelect={() => markUnread(id, data?.history.leaf_id ?? '')}>
            Mark unread
          </DropdownMenuItem>
          <DropdownMenuSub>
            <DropdownMenuSubTrigger className="lg:hidden" disabled={!canMoveOn}>
              <ClockIcon /> Wait
            </DropdownMenuSubTrigger>
            <DropdownMenuSubContent>
              {waiting.items}
            </DropdownMenuSubContent>
          </DropdownMenuSub>
          <DropdownMenuSeparator />
          {state === 'backlog' && <DropdownMenuItem onSelect={() => startItem(id)}>Start</DropdownMenuItem>}
          {state === 'backlog' && (
            <DropdownMenuItem onSelect={() => startItem(id, true)} title="Start from the upstream's latest commit instead of the one it was filed at">
              Rebase &amp; start
            </DropdownMenuItem>
          )}
          {unplaced && <StartOnMenu id={id} />}
          {state === 'closed' && (
            <DropdownMenuItem onSelect={() => reopenItem(id)}>
              <RotateCcwIcon /> Reopen
            </DropdownMenuItem>
          )}
          <DropdownMenuItem disabled={state !== 'active' || busy || !data?.runtime.online} onSelect={() => void restartAgent(confirm, title, id)}>
            Restart agent
          </DropdownMenuItem>
          <DropdownMenuItem disabled={state !== 'active' || busy} onSelect={async () => leave(await shelveItem(confirm, id, title))}>
            Shelve
          </DropdownMenuItem>
          <DropdownMenuItem disabled={!canMoveOn} onSelect={() => close()}>
            <CircleCheckIcon /> Close as completed
          </DropdownMenuItem>
          <DropdownMenuItem variant="destructive" disabled={!canMoveOn} onSelect={() => close('abandoned')}>
            Close as abandoned
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      {data && <TicketSheet open={details} onOpenChange={setDetails} chat={data} />}
      {waiting.dialogs}
    </>
  )
}

