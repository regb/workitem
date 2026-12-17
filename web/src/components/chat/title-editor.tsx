import { useState } from 'react'
import { CheckIcon, PencilIcon, XIcon } from 'lucide-react'
import { renameItem } from '@/lib/actions'
import { cn } from '@/lib/utils'

// TitleEditor shows an item's title with a pencil that edits it in place:
// Enter or the check saves, Escape or the cross cancels, and leaving the
// field saves a changed title. An empty title is not saved. The save names
// the revision the title was read at, so one replaced meanwhile, as by the
// title job, is refused rather than overwritten.
export function TitleEditor({ itemId, title, revision, className }: { itemId: string; title: string; revision?: number; className?: string }) {
  const [draft, setDraft] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const value = draft?.trim() ?? ''
  const save = async () => {
    if (draft === null || saving) return
    if (!value || value === title) return setDraft(null)
    setSaving(true)
    await renameItem(itemId, value, revision)
    setSaving(false)
    setDraft(null)
  }
  if (draft === null) {
    return (
      <span className={cn('group/title flex min-w-0 items-center gap-1', className)}>
        <span className="min-w-0 truncate" title={title}>
          {title}
        </span>
        <button
          type="button"
          aria-label="Edit title"
          title="Edit title"
          onClick={() => setDraft(title)}
          className="shrink-0 rounded-sm p-0.5 text-muted-foreground opacity-60 hover:text-foreground hover:opacity-100 focus-visible:opacity-100 sm:opacity-0 sm:group-hover/title:opacity-60"
        >
          <PencilIcon className="size-3.5" />
        </button>
      </span>
    )
  }
  return (
    <span className={cn('flex min-w-0 flex-1 items-center gap-1', className)}>
      <input
        aria-label="Title"
        // The field opens on a click, so it takes the focus.
        autoFocus
        value={draft}
        disabled={saving}
        maxLength={300}
        onChange={event => setDraft(event.target.value)}
        onFocus={event => event.currentTarget.select()}
        onKeyDown={event => {
          if (event.key === 'Enter') {
            event.preventDefault()
            void save()
          }
          if (event.key === 'Escape') {
            event.preventDefault()
            setDraft(null)
          }
        }}
        onBlur={event => {
          // Leaving for the check or cross lets their click decide.
          if (event.relatedTarget instanceof HTMLElement && event.relatedTarget.dataset.titleAction) return
          void save()
        }}
        className="min-w-0 flex-1 rounded-sm border bg-background px-1.5 py-0.5 text-inherit font-inherit outline-none focus-visible:ring-1 focus-visible:ring-ring"
      />
      <button type="button" data-title-action="save" aria-label="Save title" title="Save" disabled={!value || saving} onClick={() => void save()} className="shrink-0 rounded-sm p-0.5 text-muted-foreground hover:text-foreground disabled:opacity-40">
        <CheckIcon className="size-3.5" />
      </button>
      <button type="button" data-title-action="cancel" aria-label="Cancel" title="Cancel" disabled={saving} onClick={() => setDraft(null)} className="shrink-0 rounded-sm p-0.5 text-muted-foreground hover:text-foreground">
        <XIcon className="size-3.5" />
      </button>
    </span>
  )
}
