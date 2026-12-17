import { useId, useState } from 'react'
import { PlusIcon, XIcon } from 'lucide-react'
import { useCompletionList } from '@/components/completion-list'
import { Badge } from '@/components/ui/badge'
import { editLabels } from '@/lib/actions'
import { knownLabels, labelOptions, normalizeLabel, type LabelOption } from '@/lib/labels'
import { useWorkList } from '@/lib/queries'

// LabelEditor shows an item's labels, each removable, and a field that adds
// one: focusing it lists the labels in use, and typing narrows them, with
// the typed text offered as a new label.
export function LabelEditor({ itemId, labels }: { itemId: string; labels: string[] }) {
  const { data: list } = useWorkList()
  const [typed, setTyped] = useState('')
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)
  const id = `labels-${useId().replace(/[^a-zA-Z0-9_-]/g, '')}`
  const options = open ? labelOptions(typed, knownLabels(list), labels) : []
  const invalid = typed.trim() !== '' && !normalizeLabel(typed)

  const change = async (add: string[], remove: string[]) => {
    setBusy(true)
    try {
      return await editLabels(itemId, { add, remove })
    } finally {
      setBusy(false)
    }
  }
  const add = async (label: string) => {
    if (!label || labels.includes(label)) return
    if (await change([label], [])) setTyped('')
  }
  const completion = useCompletionList<LabelOption>({
    id,
    label: 'Labels',
    open,
    below: true,
    options,
    query: typed,
    notice: invalid ? 'Labels use letters, digits, spaces and _ - . /' : undefined,
    render: option =>
      option.created ? (
        <span className="flex items-center gap-1.5">
          <PlusIcon className="size-3.5 text-muted-foreground" /> Create <span className="text-violet-300">{option.label}</span>
        </span>
      ) : (
        <span className="text-violet-300">{option.label}</span>
      ),
    onPick: option => void add(option.label),
    onDismiss: () => setOpen(false),
  })

  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {labels.map(label => (
        <Badge key={label} variant="outline" className="gap-1 pe-1 text-violet-300">
          {label}
          <button type="button" className="rounded-sm text-muted-foreground hover:text-foreground disabled:opacity-50" disabled={busy} onClick={() => void change([], [label])} aria-label={`Remove label ${label}`} title="Remove">
            <XIcon className="size-3" />
          </button>
        </Badge>
      ))}
      <div className="relative min-w-40 flex-1">
        <input
          {...completion.field}
          role="combobox"
          aria-label="Add a label"
          placeholder={labels.length ? 'Add a label…' : 'No labels · add one…'}
          className="h-6 w-full bg-transparent text-sm outline-none placeholder:text-muted-foreground disabled:opacity-50"
          value={typed}
          disabled={busy}
          onFocus={() => setOpen(true)}
          onBlur={() => setOpen(false)}
          onChange={event => {
            setTyped(event.target.value)
            setOpen(true)
          }}
          onKeyDown={event => {
            if (completion.onKeyDown(event)) {
              event.preventDefault()
              return
            }
            if (event.key === 'Enter') {
              event.preventDefault()
              void add(normalizeLabel(typed))
            } else if (event.key === 'Escape' && typed) {
              event.preventDefault()
              setTyped('')
            }
          }}
        />
        {completion.element}
      </div>
    </div>
  )
}
