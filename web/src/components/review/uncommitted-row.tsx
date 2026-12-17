import { useState } from 'react'
import { useIsMutating, useMutation } from '@tanstack/react-query'
import { GitCommitHorizontalIcon, PenLineIcon } from 'lucide-react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Textarea } from '@/components/ui/textarea'
import { ConnectError } from '@connectrpc/connect'
import type { Chat } from '@/lib/views'
import type { Commit } from '@/lib/review'
import { reviewUI } from '@/lib/review'
import { rpcMessage } from '@/lib/rpc'
import { commitWorkspace } from '@/lib/review-rpc'
import { graphRowHeight } from '@/lib/commit-graph'

type Mode = 'commit' | 'amend'

// commitBlocker says why the checkout cannot be committed now, if it cannot.
export function commitBlocker(chat: Chat, unsavedFiles: boolean): string {
  if (chat.item.state !== 'active') return 'Only an active item can commit.'
  if (!chat.item.checkout.claim) return 'The item has no checkout.'
  if (chat.status === 'busy') return 'The agent is running a turn.'
  if (unsavedFiles) return 'Save or discard the files you are editing first.'
  return ''
}

const fileCount = (count: number) => `${count} ${count === 1 ? 'file' : 'files'}`

// UncommittedRow heads the history with the checkout's uncommitted changes:
// clicking it shows them against the branch tip, and its actions commit them
// to the item's branch or fold them into its last commit, when that commit is
// the item's own.
export function UncommittedRow({ chat, files, last, onView, onCommitted }: { chat: Chat; files: string[]; last?: Commit; onView: () => void; onCommitted: () => void }) {
  const id = chat.item.id
  const [mode, setMode] = useState<Mode | null>(null)
  const [message, setMessage] = useState('')
  const [failure, setFailure] = useState('')
  const unsavedFiles = reviewUI.use(state => [...state.drafts.keys()].some(key => key.startsWith(`${id}:`)))
  const mutationKey = ['review', id, 'commit']
  const pending = useIsMutating({ mutationKey }) > 0
  const blocker = commitBlocker(chat, unsavedFiles)
  const commit = useMutation({
    mutationKey,
    // An amend whose message is left as the subject keeps the commit's own
    // message, body included.
    mutationFn: (sent: { mode: Mode; message: string }) => commitWorkspace(id, sent.mode === 'amend' && sent.message.trim() === last?.subject ? '' : sent.message.trim(), sent.mode === 'amend'),
    onSuccess: (result, sent) => {
      setMode(null)
      const sha = result.commit ? ` ${result.commit.slice(0, 8)}` : ''
      toast.success(sent.mode === 'amend' ? `Amended the last commit:${sha}.` : `Committed${sha}.`, result.removed_copies?.length ? { description: result.removed_copies.join('\n') } : undefined)
      onCommitted()
    },
    onError: (error: Error) => setFailure(error instanceof ConnectError ? rpcMessage(error) : 'The commit could not be confirmed. Check the branch before retrying.'),
  })
  const open = (next: Mode) => {
    setFailure('')
    setMessage(next === 'amend' ? (last?.subject ?? '') : '')
    setMode(next)
  }
  return (
    <div className="flex w-full items-stretch border-b" style={{ minHeight: graphRowHeight }}>
      <button type="button" onClick={onView} aria-label={`View uncommitted changes: ${fileCount(files.length)}`} className="flex min-w-0 flex-1 items-center gap-3 px-3 py-1 text-left hover:bg-muted">
        <span className="size-2.5 shrink-0 rounded-full border-2 border-dashed border-amber-300" aria-hidden />
        <span className="flex min-w-0 flex-col gap-0.5">
          <span className="truncate text-sm">Uncommitted changes</span>
          <span className="truncate text-xs text-muted-foreground" title={files.join('\n')}>
            {fileCount(files.length)} · working tree
          </span>
        </span>
      </button>
      <span className="flex shrink-0 items-center gap-1 pe-2">
        <Button size="sm" variant="outline" disabled={!!blocker || pending} title={blocker || "Commit these changes to the item's branch"} onClick={() => open('commit')}>
          <GitCommitHorizontalIcon /> Commit…
        </Button>
        {last && (
          <Button size="sm" variant="ghost" disabled={!!blocker || pending} title={blocker || `Fold these changes into ${last.sha.slice(0, 8)}: ${last.subject}`} onClick={() => open('amend')}>
            <PenLineIcon /> Amend…
          </Button>
        )}
      </span>
      <Dialog open={mode !== null} onOpenChange={next => !next && setMode(null)}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{mode === 'amend' ? 'Amend the last commit' : 'Commit changes'}</DialogTitle>
            <DialogDescription>
              {mode === 'amend' && last
                ? `Folds the ${fileCount(files.length)} changed into ${last.sha.slice(0, 8)}. Leave the message as it is to keep the commit's own.`
                : `Commits the ${fileCount(files.length)} changed to the item's branch.`}{' '}
              An idle agent keeps running.
            </DialogDescription>
          </DialogHeader>
          <Textarea aria-label="Commit message" value={message} rows={4} maxLength={16000} onChange={event => setMessage(event.target.value)} className="font-mono text-sm" placeholder="What the change does" />
          {failure && (
            <p role="alert" className="text-sm whitespace-pre-wrap text-destructive">
              {failure}
            </p>
          )}
          <DialogFooter>
            <Button variant="ghost" onClick={() => setMode(null)}>
              Cancel
            </Button>
            <Button disabled={!!blocker || pending || !message.trim()} title={blocker} onClick={() => mode && commit.mutate({ mode, message })}>
              {pending ? (mode === 'amend' ? 'Amending…' : 'Committing…') : mode === 'amend' ? 'Amend' : 'Commit'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
