import { useRef, useState, type ClipboardEvent } from 'react'
import { FileIcon, PaperclipIcon, XIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import type { HistoryImage } from '@/lib/views'
import { fileName } from '@/lib/attached-files'
import { reportError } from '@/lib/ui-state'

// An attachment of a message being written. An image the agent reads goes
// with the message itself; any other file is attached to the item, and the
// message names it.
type Attachment = { kind: 'image'; mime_type: string; data: string; name: string; bytes: number } | { kind: 'file'; file: File; name: string; bytes: number }

const imageTypes = new Set(['image/jpeg', 'image/png', 'image/gif', 'image/webp'])
const maxImages = 4
const maxImageBytes = 8 << 20
const maxFiles = 10
// The daemon's limit on one attachment.
const maxFileBytes = 16 << 20

function readImage(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result).split(',')[1] ?? '')
    reader.onerror = () => reject(new Error(`Could not read ${file.name}`))
    reader.readAsDataURL(file)
  })
}

// useAttachments holds the attachments of a message being written. Images go
// with the message when the agent reads them (imageInput): at most four,
// 8 MiB in all, of the types agents read. Anything else, including images
// the agent would not read, is attached to the item: at most ten files of
// 16 MiB each.
export function useAttachments(imageInput: boolean) {
  const [attached, setAttached] = useState<Attachment[]>([])
  const add = async (files: File[]) => {
    try {
      const next = [...attached]
      for (const file of files) {
        if (imageInput && imageTypes.has(file.type)) {
          const images = next.filter(entry => entry.kind === 'image')
          if (images.length >= maxImages) throw new Error('Attach at most four images.')
          if (images.reduce((sum, image) => sum + image.bytes, 0) + file.size > maxImageBytes) throw new Error('Images exceed 8 MiB total.')
          next.push({ kind: 'image', mime_type: file.type, data: await readImage(file), name: file.name, bytes: file.size })
          continue
        }
        if (next.filter(entry => entry.kind === 'file').length >= maxFiles) throw new Error('Attach at most ten files.')
        if (file.size > maxFileBytes) throw new Error(`${file.name} exceeds 16 MiB.`)
        const name = fileName(file.name)
        next.splice(0, next.length, ...next.filter(entry => entry.kind !== 'file' || entry.name !== name))
        next.push({ kind: 'file', file, name, bytes: file.size })
      }
      setAttached(next)
    } catch (error) {
      reportError((error as Error).message)
    }
  }
  return {
    attached,
    add,
    // paste attaches pasted files instead of pasting them as text.
    paste: (event: ClipboardEvent<HTMLTextAreaElement>) => {
      const pasted = [...event.clipboardData.items]
        .filter(entry => entry.kind === 'file')
        .map(entry => entry.getAsFile())
        .filter((file): file is File => !!file)
      if (!pasted.length) return
      event.preventDefault()
      void add(pasted)
    },
    remove: (index: number) => setAttached(attached.filter((_, other) => other !== index)),
    clear: () => setAttached([]),
    // restore attaches again the images of a message being edited to retry.
    // Its files are already attached to the item, and its text names them.
    restore: (restored: HistoryImage[]) =>
      setAttached(restored.filter(image => image.data).map(image => ({ kind: 'image', mime_type: image.mime_type, data: image.data, name: image.alt || 'Image', bytes: Math.floor(image.data.length * 0.75) }))),
    // images are the images as a message carries them.
    images: () => attached.flatMap(entry => (entry.kind === 'image' ? [{ mime_type: entry.mime_type, data: entry.data, alt: entry.name }] : [])),
    // files are the files to attach to the item.
    files: () => attached.flatMap(entry => (entry.kind === 'file' ? [{ file: entry.file, name: entry.name }] : [])),
  }
}

const size = (bytes: number) => (bytes < 1024 ? `${bytes} B` : bytes < 1 << 20 ? `${Math.round(bytes / 1024)} KB` : `${(bytes / (1 << 20)).toFixed(1)} MB`)

// Attached shows the attachments, each with a way to remove it: images as
// thumbnails, other files by name and size.
export function Attached({ attached, onRemove }: { attached: Attachment[]; onRemove: (index: number) => void }) {
  if (!attached.length) return null
  return (
    <div className="flex flex-wrap gap-2 p-2 pb-0" aria-label="Attachments">
      {attached.map((entry, index) => (
        <div key={index} className="relative">
          {entry.kind === 'image' ? (
            <img src={`data:${entry.mime_type};base64,${entry.data}`} alt={entry.name} className="size-16 rounded-md border object-cover" />
          ) : (
            <div className="flex h-16 max-w-48 items-center gap-2 rounded-md border px-2.5 text-xs">
              <FileIcon className="size-4 shrink-0 text-muted-foreground" />
              <span className="min-w-0">
                <span className="block truncate font-medium" title={entry.name}>
                  {entry.name}
                </span>
                <span className="text-muted-foreground">{size(entry.bytes)}</span>
              </span>
            </div>
          )}
          <Button type="button" variant="secondary" size="icon-xs" className="absolute -end-1.5 -top-1.5 rounded-full" aria-label={`Remove ${entry.name}`} onClick={() => onRemove(index)}>
            <XIcon />
          </Button>
        </div>
      ))}
    </div>
  )
}

// AttachButton opens the file chooser.
export function AttachButton({ onFiles, disabled }: { onFiles: (files: File[]) => void; disabled?: boolean }) {
  const files = useRef<HTMLInputElement>(null)
  return (
    <>
      <input
        ref={files}
        type="file"
        multiple
        className="sr-only"
        onChange={event => {
          onFiles([...(event.target.files ?? [])])
          event.target.value = ''
        }}
      />
      <Button type="button" variant="ghost" size="icon-sm" aria-label="Attach files" disabled={disabled} onClick={() => files.current?.click()}>
        <PaperclipIcon />
      </Button>
    </>
  )
}
