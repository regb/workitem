import { lazy, Suspense, useEffect, useMemo, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeftIcon, RefreshCwIcon, XIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import type { Chat } from '@/lib/views'
import { refreshChat } from '@/lib/queries'
import { getCommits, getWorkspaceFiles, draftKey, defaultPanel, minChatWidth, maxChatWidth, setPanel, reviewKey, reviewUI, toggleReview } from '@/lib/review'
import { CodeProvider } from './code-view'
import { FileEditor } from './file-editor'
import { CommitHistory } from './commit-history'
import { UncommittedRow } from './uncommitted-row'
import { getUncommittedChanges } from '@/lib/review-rpc'
import { itemRevisions } from '@/lib/review-revisions'
import { BranchKind } from '@/gen/wi/core/v1/reviews_pb'
import { ChangeView } from './change-view'
import { PathTree } from './path-tree'
import { loadFresh } from '@/lib/stale-build'

// xterm.js loads with the first terminal.
const TerminalView = lazy(loadFresh(() => import('./terminal-view').then(module => ({ default: module.TerminalView }))))

const emptyPaths: string[] = []

export function ReviewPanel({ chat }: { chat: Chat }) {
  const id = chat.item.id
  const client = useQueryClient()
  const { tab, path, chatWidth, fileTarget, wrap } = reviewUI.use(state => state.panels.get(id) ?? defaultPanel)
  const panel = useRef<HTMLElement>(null)
  const hasCheckout = !!chat.item.checkout.claim
  // A terminal opens in the item's checkout, wherever its slot is (inside a
  // sandbox, container or VM, or on the host), and stays open across tabs
  // once opened.
  const canTerminal = chat.item.state === 'active' && hasCheckout
  const [terminalOpened, setTerminalOpened] = useState(false)
  if (tab === 'terminal' && canTerminal && !terminalOpened) setTerminalOpened(true)
  const drafts = reviewUI.use(state => state.drafts)
  const draftPaths = useMemo(() => [...drafts.keys()].filter(key => key.startsWith(`${id}:`)).map(key => key.slice(id.length + 1)), [drafts, id])
  const files = useQuery({
    queryKey: [...reviewKey(id), 'files'],
    queryFn: ({ signal }) => getWorkspaceFiles(id, signal),
    enabled: hasCheckout && tab === 'files',
    refetchInterval: 5000,
    retry: false,
  })
  const history = useQuery({
    queryKey: [...reviewKey(id), 'commits'],
    queryFn: ({ signal }) => getCommits(id, signal),
    enabled: tab === 'history',
    refetchInterval: 10000,
    retry: false,
  })
  const uncommitted = useQuery({
    queryKey: [...reviewKey(id), 'uncommitted'],
    queryFn: ({ signal }) => getUncommittedChanges(id, signal),
    enabled: hasCheckout && tab === 'history',
    refetchInterval: 5000,
    retry: false,
  })
  const changed = hasCheckout ? (uncommitted.data?.files ?? emptyPaths) : emptyPaths
  const tip = history.data?.branches?.find(branch => branch.kind === BranchKind.ITEM)?.sha ?? ''
  // Only the item's own last commit is offered to amend: not the one it
  // started from, nor one its integration branch already has.
  const lastOwn = useMemo(() => itemRevisions(history.data, chat.item.repository?.created_from_commit ?? '').find(commit => commit.sha === tip), [history.data, chat.item.repository?.created_from_commit, tip])
  const paths = hasCheckout ? (files.data?.paths ?? emptyPaths) : draftPaths
  const selectedDraft = drafts.get(draftKey(id, path))
  const refresh = () => {
    void client.invalidateQueries({ queryKey: reviewKey(id) })
    void refreshChat(id)
  }
  useEffect(() => {
    void client.invalidateQueries({ queryKey: reviewKey(id) })
  }, [id, chat.status, client])
  return (
    <aside ref={panel} aria-label="Code review" className="relative flex min-h-0 min-w-0 w-full flex-1 flex-col border-l bg-background">
      <div
        role="separator"
        aria-label="Resize chat sidebar"
        aria-orientation="vertical"
        aria-valuemin={minChatWidth}
        aria-valuemax={maxChatWidth}
        aria-valuenow={chatWidth}
        aria-valuetext={`${chatWidth} pixels`}
        tabIndex={0}
        className="absolute inset-y-0 -left-1 z-20 hidden w-2 cursor-col-resize touch-none lg:block"
        onKeyDown={event => {
          if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
            event.preventDefault()
            setPanel(id, current => ({ chatWidth: current.chatWidth + (event.key === 'ArrowLeft' ? -16 : 16) }))
          } else if (event.key === 'Home' || event.key === 'End') {
            event.preventDefault()
            setPanel(id, { chatWidth: event.key === 'Home' ? minChatWidth : maxChatWidth })
          }
        }}
        onPointerDown={event => event.currentTarget.setPointerCapture(event.pointerId)}
        onPointerMove={event => {
          if (!event.currentTarget.hasPointerCapture(event.pointerId)) return
          const rect = panel.current?.parentElement?.getBoundingClientRect()
          if (rect) setPanel(id, { chatWidth: event.clientX - rect.left })
        }}
        onPointerUp={event => {
          if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId)
        }}
      />
      <div className="flex shrink-0 items-center gap-1 border-b px-2 py-1.5">
        {(canTerminal ? (['changes', 'files', 'history', 'terminal'] as const) : (['changes', 'files', 'history'] as const)).map(value => (
          <Button
            key={value}
            size="sm"
            variant={tab === value ? 'secondary' : 'ghost'}
            onClick={() => {
              if (value !== tab) setPanel(id, { tab: value, path: '' })
            }}
          >
            {value === 'changes' ? 'Change' : value === 'files' ? 'Files' : value === 'history' ? 'History' : 'Terminal'}
          </Button>
        ))}
        <span className="flex-1" />
        <Button size="sm" variant={wrap ? 'secondary' : 'ghost'} aria-pressed={wrap} onClick={() => setPanel(id, { wrap: !wrap })}>
          Wrap lines
        </Button>
        <Button size="icon-sm" variant="ghost" aria-label="Refresh code" onClick={refresh}>
          <RefreshCwIcon />
        </Button>
        <Button size="sm" variant="ghost" className="lg:hidden" aria-label="Back to chat" onClick={() => toggleReview(id)}>
          <ArrowLeftIcon /> Chat
        </Button>
        <Button size="icon-sm" variant="ghost" className="hidden lg:inline-flex" aria-label="Close code panel" onClick={() => toggleReview(id)}>
          <XIcon />
        </Button>
      </div>
      {tab !== 'changes' && tab !== 'terminal' && (
        <div className="shrink-0 truncate border-b px-3 py-2 font-mono text-xs text-muted-foreground" title={chat.item.checkout.specification.branch}>
          {chat.item.checkout.specification.branch}
        </div>
      )}
      {!!draftPaths.length && (
        <div className="flex flex-wrap items-center gap-1 border-b px-3 py-1 text-xs text-amber-300">
          Unsaved drafts:{' '}
          {draftPaths.map(path => (
            <button key={path} className="max-w-48 truncate rounded px-1.5 py-1 hover:bg-muted" title={path} onClick={() => setPanel(id, { tab: 'files', path })}>
              {path}
            </button>
          ))}
        </div>
      )}
      <CodeProvider wrap={wrap}>
        <ChangeView chat={chat} active={tab === 'changes'} refresh={refresh} />
        {tab === 'history' && (
          <div className="min-h-0 flex-1 overflow-auto">
            {history.error ? (
              <Problem text={history.error.message} />
            ) : history.isPending ? (
              <Problem text="Loading commits…" />
            ) : (
              <CommitHistory
                history={history.data ?? {}}
                onSelect={commit => setPanel(id, { commit, baseCommit: '', comparison: 'commit', path: '', tab: 'changes', checkpoint: undefined })}
                top={
                  changed.length > 0 && (
                    <UncommittedRow
                      chat={chat}
                      files={changed}
                      last={lastOwn}
                      // The working tree against the branch tip: what is not committed.
                      onView={() => setPanel(id, { checkpoint: undefined, comparison: 'item', commit: '', baseCommit: tip, path: '', tab: 'changes' })}
                      onCommitted={refresh}
                    />
                  )
                }
              />
            )}
          </div>
        )}
        {tab === 'files' &&
          (!hasCheckout && !draftPaths.includes(path) ? (
            <Problem text="This item has no checkout. Committed changes and history remain available." />
          ) : (
            <div className="flex min-h-0 flex-1">
              <div className="w-40 min-w-28 shrink-0 overflow-auto border-r xl:w-52">
                {paths.length > 0 && <PathTree key={id} paths={paths} target={fileTarget} onSelect={path => setPanel(id, { path })} />}
                {files.data?.truncated && <Problem text="File list limited to 10,000 paths." />}
              </div>
              <div className="flex min-h-0 min-w-0 flex-1 flex-col">
                {files.error && !selectedDraft ? (
                  <Problem text={files.error.message} />
                ) : path && (files.data || selectedDraft) ? (
                  <FileEditor
                    key={`${id}:${path}`}
                    id={id}
                    path={path}
                    location={fileTarget?.path === path ? fileTarget : undefined}
                    claim={hasCheckout && files.data ? files.data : { claim_id: '', claim_generation: 0 }}
                    editable={hasCheckout && !!files.data && chat.item.state === 'active'}
                  />
                ) : (
                  <Problem text={files.isPending ? 'Loading files…' : 'Select a file to view or edit.'} />
                )}
              </div>
            </div>
          ))}
      </CodeProvider>
      {tab === 'terminal' && !canTerminal && <Problem text="A terminal opens in the item's checkout: start the item to have one." />}
      {canTerminal && terminalOpened && (
        <Suspense fallback={tab === 'terminal' ? <Problem text="Loading the terminal…" /> : null}>
          <TerminalView id={id} active={tab === 'terminal'} />
        </Suspense>
      )}
    </aside>
  )
}

function Problem({ text }: { text: string }) {
  return (
    <p role="status" className="p-4 text-sm text-muted-foreground">
      {text}
    </p>
  )
}
