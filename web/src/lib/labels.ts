import type { WorkList } from './views'

// normalizeLabel is a label as the daemon stores it (model.NormalizeLabel):
// lower case, spaces as single dashes, only a-z, 0-9 and _ - . /. It is
// empty when the text holds no label or a character a label cannot have.
export function normalizeLabel(text: string): string {
  const lowered = text.trim().toLowerCase().replace(/\s+/g, '-')
  if (!/^[a-z0-9_\-./]*$/.test(lowered)) return ''
  return lowered.replace(/^-+|-+$/g, '')
}

// knownLabels are the labels on the listed items, most used first, then by
// name.
export function knownLabels(list: WorkList | undefined): string[] {
  const counts = new Map<string, number>()
  for (const section of list?.display_sections ?? []) {
    for (const row of section.items) {
      for (const label of row.labels ?? []) counts.set(label, (counts.get(label) ?? 0) + 1)
    }
  }
  return [...counts].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).map(([label]) => label)
}

// LabelOption is a choice offered while adding a label: one in use, or a
// new one made from what was typed.
export type LabelOption = { label: string; created?: boolean }

// labelOptions are the choices for what was typed: the known labels the
// item lacks, those starting with it first, then those containing it, and a
// new label when none is exactly it.
export function labelOptions(typed: string, known: string[], current: string[]): LabelOption[] {
  const have = new Set(current)
  const query = normalizeLabel(typed)
  const free = known.filter(label => !have.has(label))
  if (!typed.trim()) return free.map(label => ({ label }))
  const starts = free.filter(label => label.startsWith(query))
  const contains = free.filter(label => !label.startsWith(query) && label.includes(query))
  const options: LabelOption[] = [...starts, ...contains].map(label => ({ label }))
  if (query && !have.has(query) && !free.includes(query)) options.push({ label: query, created: true })
  return options
}
