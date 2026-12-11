import { items } from './rpc'

// Files a message carries are attached to its item, and the message names
// them, so the agent reads them with wi attachment cat.

// fileName makes a name the daemon accepts as an attachment's: a plain file
// name, without a leading dot.
export function fileName(name: string) {
  const plain = name.replace(/[/\\\p{Cc}]/gu, '_').trim().replace(/^\.+/, '')
  return plain || 'file'
}

// filesNote is the line a message adds to name the files attached with it.
export function filesNote(names: string[]) {
  if (!names.length) return ''
  return `Attached to this item: ${names.map(name => `\`${name}\``).join(', ')}. Read ${names.length > 1 ? 'them' : 'it'} with \`wi attachment cat NAME\`.`
}

// withFiles adds the line naming attached files to a message's text.
export const withFiles = (text: string, names: string[]) => [text, filesNote(names)].filter(Boolean).join('\n\n')

// uploadFiles attaches files to an item, in order, and returns their names.
export async function uploadFiles(itemId: string, files: { file: File; name: string }[]) {
  const names: string[] = []
  for (const { file, name } of files) {
    await items.attach({ itemId, name, content: new Uint8Array(await file.arrayBuffer()) })
    names.push(name)
  }
  return names
}
