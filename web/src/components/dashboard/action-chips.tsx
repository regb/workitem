import { useNavigate } from '@tanstack/react-router'
import { GitMergeIcon, KeyRoundIcon, MessageCircleQuestionIcon } from 'lucide-react'
import { useState } from 'react'
import { useConfirm } from '@/components/confirm'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { dismissRequested, grantRequested, mergeRequested } from '@/lib/actions'
import type { ListItem, PendingAction } from '@/lib/views'

const chip = 'h-6 gap-1 rounded-full border-amber-500/40 px-2 text-xs text-amber-200 hover:bg-amber-500/15 hover:text-amber-100'

// ActionChips are what an item asks of you, one chip each, acting in place:
// Merge (after confirming), Allow (for an hour, always, or dismiss), Answer
// (opens the conversation, at its question). A reply shows as the row's
// unread dot, and an idle agent as nothing.
export function ActionChips({ row }: { row: ListItem }) {
  const actions = (row.actions ?? []).filter(action => action.kind !== 'reply')
  if (!actions.length) return null
  return (
    <span className="flex shrink-0 flex-wrap items-center gap-1" aria-label="Actions">
      {actions.map((action, at) => (
        <ActionChip key={`${action.kind}:${action.ref ?? at}`} row={row} action={action} />
      ))}
    </span>
  )
}

function ActionChip({ row, action }: { row: ListItem; action: PendingAction }) {
  const confirm = useConfirm()
  const navigate = useNavigate()
  const [busy, setBusy] = useState(false)
  const act = async (go: () => Promise<unknown>) => {
    setBusy(true)
    try {
      await go()
    } finally {
      setBusy(false)
    }
  }
  switch (action.kind) {
    case 'merge':
      return (
        <Button
          variant="outline"
          size="xs"
          className={chip}
          disabled={busy || !action.ref}
          title={action.summary}
          aria-label={`Merge ${row.title}`}
          onClick={() =>
            void act(async () => {
              if (await confirm({ title: `Merge ${row.title}?`, description: `Its agent asks to ${action.summary}.`, action: 'Merge' })) await mergeRequested(row.id, action.ref!)
            })
          }
        >
          <GitMergeIcon className="size-3" /> {busy ? 'Merging…' : 'Merge'}
        </Button>
      )
    case 'question':
      return (
        <Button variant="outline" size="xs" className={chip} title={action.summary} aria-label={`Answer ${row.title}`} onClick={() => void navigate({ to: '/items/$id', params: { id: row.id } })}>
          <MessageCircleQuestionIcon className="size-3" /> Answer
        </Button>
      )
    case 'access':
      return (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="outline" size="xs" className={chip} disabled={busy || !action.ref || !action.level} title={action.summary} aria-label={`Allow ${row.title}: ${action.summary}`}>
              <KeyRoundIcon className="size-3" /> Allow
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem onSelect={() => void act(() => grantRequested(row.id, action.ref!, action.level!, true))} title="Grant it for one hour">
              Allow for an hour
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => void act(() => grantRequested(row.id, action.ref!, action.level!, false))} title="Grant it until revoked">
              Always
            </DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={() => void act(() => dismissRequested(row.id, action.ref!))}>Dismiss</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      )
  }
  return null
}
