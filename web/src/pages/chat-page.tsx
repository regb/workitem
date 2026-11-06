import { MergeRequestBar } from '@/components/chat/merge-request'
import { BackgroundWork, DelegatedBy, OpenDelegations } from '@/components/chat/open-delegations'
import { AccessRequests } from '@/components/chat/mention-access'
import { lazy, Suspense, useEffect, useRef } from 'react'
import { useParams } from '@tanstack/react-router'
import { LoaderIcon, LockIcon, RotateCcwIcon } from 'lucide-react'
import { useConfirm } from '@/components/confirm'
import { Composer, type ComposerHandle } from '@/components/chat/composer'
import { Conversation } from '@/components/chat/conversation'
import { ItemContext } from '@/components/chat/item-context'
import { Button } from '@/components/ui/button'
import { leaseRenewal, readMarks, releaseControl, releaseOnExit, renewControl, reopenItem, takeControl } from '@/lib/actions'
import type { Chat } from '@/lib/views'
import { useChat } from '@/lib/queries'
import { ui } from '@/lib/ui-state'
import { cn, sentence } from '@/lib/utils'
import { defaultPanel, reviewUI } from '@/lib/review'
import { loadFresh } from '@/lib/stale-build'

const ReviewPanel = lazy(loadFresh(() => import('@/components/review/review-panel').then(module => ({ default: module.ReviewPanel }))))

export function ChatPage() {
  const { id } = useParams({ from: '/items/$id' })
  const { data: chat, error, isPending } = useChat(id)
  const composer = useRef<ComposerHandle>(null)
  const codeOpen = reviewUI.use(state => state.open.has(id))
  const chatWidth = reviewUI.use(state => state.panels.get(id)?.chatWidth ?? defaultPanel.chatWidth)
  const closing = ui.use(state => state.closing.has(id) || state.waiting.has(id))

  // Opening a conversation counts as reading it, even if it was marked
  // unread earlier. Leaving it, or closing the tab, releases this tab's
  // control.
  const controls = useRef(false)
  controls.current = !!chat?.control?.you
  useEffect(() => {
    readMarks.delete(id)
    const exit = () => controls.current && releaseOnExit(id)
    window.addEventListener('pagehide', exit)
    return () => {
      window.removeEventListener('pagehide', exit)
      if (controls.current) void releaseControl(id)
    }
  }, [id])
  // Holding control is renewed while the conversation stays open.
  const leaseId = chat?.control?.you ? chat.control.status.lease?.id : undefined
  // Browsers slow a hidden tab's timers, to once a minute or less, which can
  // let the lease lapse: coming back renews it at once.
  useEffect(() => {
    if (!leaseId) return
    const timer = setInterval(() => void renewControl(id, leaseId), leaseRenewal)
    const visible = () => {
      if (document.visibilityState === 'visible') void renewControl(id, leaseId)
    }
    document.addEventListener('visibilitychange', visible)
    return () => {
      clearInterval(timer)
      document.removeEventListener('visibilitychange', visible)
    }
  }, [id, leaseId])

  if (isPending) {
    return (
      <div role="status" aria-label="Starting conversation" className="flex flex-1 items-center justify-center">
        <LoaderIcon className="size-6 animate-spin text-muted-foreground" />
      </div>
    )
  }
  if (!chat) return <p className="p-6 text-sm text-destructive">{error?.message}</p>
  const warnings = chat.warnings ?? []
  return (
    <div className={cn('relative flex min-h-0 flex-1', closing && 'pointer-events-none animate-out fill-mode-forwards fade-out-0 slide-out-to-left-6 duration-200')}>
      <section aria-label="Agent chat"
        className={cn('flex min-h-0 min-w-0 flex-1 flex-col', codeOpen && 'max-lg:hidden lg:w-[var(--chat-width)] lg:flex-none')}
        style={codeOpen ? { '--chat-width': `${chatWidth}px` } as React.CSSProperties : undefined}
      >
        {!!warnings.length && <p className="border-b px-4 py-2 text-xs whitespace-pre-wrap text-amber-300">{warnings.join('\n')}</p>}
        {/* Keys reset the conversation's pages and the composer per item. */}
        <ItemContext.Provider value={chat.item.id}>
          <Conversation key={`conversation-${id}`} chat={chat} onRetry={message => composer.current?.restore(message)} />
        </ItemContext.Provider>
        {chat.item.state !== 'closed' && chat.item.owner?.startsWith('item:') && <DelegatedBy id={chat.item.id} owner={chat.item.owner.slice(5)} />}
        {chat.item.state !== 'closed' && <AccessRequests itemId={chat.item.id} />}
        {chat.item.state === 'active' && chat.item.merge_request && <MergeRequestBar id={chat.item.id} request={chat.item.merge_request} />}
        {chat.item.state !== 'closed' && <OpenDelegations id={chat.item.id} />}
        {chat.item.state !== 'closed' && chat.background && <BackgroundWork work={chat.background} />}
        {/* The composer, or a panel in its place when this tab cannot send. */}
        {chat.item.state === 'closed' ? <ClosedPanel chat={chat} /> : readOnlyHolder(chat) || controlUnavailable(chat) ? <ReadOnlyBar chat={chat} /> : <Composer key={`composer-${id}`} ref={composer} chat={chat} compact={codeOpen} />}
      </section>
      {codeOpen && <Suspense fallback={<p className="p-4 text-sm">Loading code panel…</p>}><ReviewPanel key={id} chat={chat} /></Suspense>}
    </div>
  )
}

// readOnlyHolder names the other client that controls the agent, if any.
function readOnlyHolder(chat: Chat) {
  const control = chat.control
  if (!control || control.you || chat.item.state !== 'active') return ''
  return control.status.holder ?? ''
}

// controlUnavailable explains why this agent cannot be controlled from the
// browser at all: no runtime mode of its driver accepts structured input.
function controlUnavailable(chat: Chat) {
  return chat.item.state === 'active' ? (chat.control?.plan.unavailable ?? '') : ''
}

function ReadOnlyBar({ chat }: { chat: Chat }) {
  const confirm = useConfirm()
  const holder = readOnlyHolder(chat)
  const unavailable = controlUnavailable(chat)
  const where = holder === 'terminal' ? 'in a terminal' : holder === 'cli' ? 'from the command line' : 'in another browser tab'
  if (unavailable) {
    return (
      <ComposerNotice>
        This view is read-only. <span className="text-muted-foreground">{sentence(unavailable)}.</span>
      </ComposerNotice>
    )
  }
  return (
    <div className="mx-auto mb-3 flex w-full max-w-3xl flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/30 bg-amber-500/5 px-4 py-3" role="status">
      <div className="flex min-w-0 items-center gap-2 text-sm">
        <LockIcon className="size-4 shrink-0 text-amber-300" aria-hidden />
        <span>
          This agent is controlled {where}. <span className="text-muted-foreground">This view is read-only.</span>
        </span>
      </div>
      <Button variant="secondary" size="sm" onClick={() => takeControl(confirm, chat.item.id, chat.control)}>
        Take control
      </Button>
    </div>
  )
}

// ClosedPanel stands in for the composer of a closed item: its
// conversation is read only until it is reopened, which starts it again. A
// backlog item keeps the composer, and sending starts it.
function ClosedPanel({ chat }: { chat: Chat }) {
  const m = chat.item
  return (
    <ComposerNotice
      action={
        <Button variant="secondary" size="sm" onClick={() => reopenItem(m.id)}>
          <RotateCcwIcon /> Reopen
        </Button>
      }
    >
      Closed{m.resolution ? ` as ${m.resolution}` : ''}. <span className="text-muted-foreground">The conversation is read only.</span>
    </ComposerNotice>
  )
}

// ComposerNotice stands in for the composer, saying why there is none.
function ComposerNotice({ children, action }: { children: React.ReactNode; action?: React.ReactNode }) {
  return (
    <div className="mx-auto mb-3 flex w-full max-w-3xl items-center gap-2 rounded-xl border px-4 py-3 text-sm" role="status">
      <LockIcon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
      <span className="flex-1">{children}</span>
      {action}
    </div>
  )
}
