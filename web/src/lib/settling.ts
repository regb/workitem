import type { HistoryMessage, Live, MessagePart } from './views'
import { partsText } from './parts'
import { createStore } from './store'

// A saved message the live content moved on from (the next message started)
// before history showed it. The conversation keeps showing it until history
// has one of its entries, so a finished message never blinks out while
// history catches up.
export type Settling = { ids: string[]; parts: MessagePart[]; at: number }

// Held messages are dropped after this long even if history never shows them.
const settlingLimit = 60_000

export const settling = createStore<Record<string, Settling[]>>({})

const none: Settling[] = []
export const useSettling = (item: string) => settling.use(state => state[item] ?? none)

// noteLiveChange holds the previous live message when it was saved but is no
// longer the live message.
export function noteLiveChange(item: string, previous: Live | null | undefined, next: Live | null | undefined) {
  const ids = previous?.saved_as
  if (!previous?.parts?.length || !ids?.length) return
  if (next?.message_id === previous.message_id && partsText(next?.parts) === partsText(previous.parts)) return
  const held: Settling = { ids, parts: previous.parts, at: Date.now() }
  settling.set(state => ({ ...state, [item]: [...(state[item] ?? []).filter(entry => entry.ids[0] !== ids[0]), held] }))
}

// Fading is what a held message showed that history will never show: the
// agent discarded it (Codex drops the reply it is writing when a message
// steers it). It is shown greyed out where it was, and fades away: it is
// gone from the conversation, and the agent does not remember it either.
// before names the history entry it goes before, after the one it goes
// after.
export type Fading = { key: string; parts: MessagePart[]; before?: string; after?: string }

// fadeFor is how long a discarded part stays, fading, before it goes.
export const fadeFor = 4_000

export const fading = createStore<Record<string, Fading[]>>({})
const noFading: Fading[] = []
export const useFading = (item: string) => fading.use(state => state[item] ?? noFading)

// HistoryView is what pruning needs to know of the history shown: the
// message holding one of a held message's entries, and whether history moved
// past a held message without it: the first entry recorded after it.
export type HistoryView = {
  find: (ids: string[]) => HistoryMessage | undefined
  movedPast: (at: number) => string | undefined
}

// pruneSettling forgets held messages history now shows, or that are too
// old. What history shows of them without some of their text, or moved past
// without showing at all, was discarded: it fades out.
export function pruneSettling(item: string, history: HistoryView) {
  const discarded: Fading[] = []
  settling.set(state => {
    const current = state[item]
    if (!current?.length) return state
    const kept = current.filter(entry => {
      const shown = history.find(entry.ids)
      if (shown) {
        const lost = lostParts(entry.parts, shown.parts)
        if (lost.length) discarded.push({ key: `${entry.ids[0]}-${entry.at}`, parts: lost, after: shown.id })
        return false
      }
      const next = history.movedPast(entry.at)
      if (next) {
        const lost = entry.parts.filter(part => 'text' in part || 'thought' in part)
        if (lost.length) discarded.push({ key: `${entry.ids[0]}-${entry.at}`, parts: lost, before: next })
        return false
      }
      return Date.now() - entry.at < settlingLimit
    })
    return kept.length === current.length ? state : { ...state, [item]: kept }
  })
  if (discarded.length) fade(item, discarded)
}

// lostParts are a held message's text and thoughts that the message history
// shows under its entry lacks.
// Whitespace is not compared: live text and history may lay it out apart.
export function lostParts(held: MessagePart[], shown: MessagePart[] | undefined): MessagePart[] {
  const flat = (text: string) => text.replace(/\s+/g, ' ').trim()
  const text = flat(partsText(shown))
  const thoughts = flat((shown ?? []).flatMap(part => ('thought' in part ? [part.thought.text ?? ''] : [])).join(' '))
  const lost = (held: string, shown: string) => !!flat(held) && !shown.includes(flat(held))
  return held.filter(part => ('text' in part ? lost(part.text, text) : 'thought' in part ? lost(part.thought.text ?? '', thoughts) : false))
}

function fade(item: string, entries: Fading[]) {
  fading.set(state => ({ ...state, [item]: [...(state[item] ?? []), ...entries] }))
  const keys = new Set(entries.map(entry => entry.key))
  setTimeout(() => {
    fading.set(state => {
      const current = state[item]
      if (!current) return state
      const kept = current.filter(entry => !keys.has(entry.key))
      if (kept.length) return { ...state, [item]: kept }
      const { [item]: _, ...rest } = state
      return rest
    })
  }, fadeFor)
}

// forgetSettling drops what was held for a conversation no longer open.
export function forgetSettling(item: string) {
  settling.set(state => {
    if (!(item in state)) return state
    const { [item]: _, ...rest } = state
    return rest
  })
  fading.set(state => {
    if (!(item in state)) return state
    const { [item]: _, ...rest } = state
    return rest
  })
}

// movedPast is the history entry a held message recorded at `at` goes
// before, once history has moved past it: the reply written after it, or
// the message that steered the agent before that reply.
export function movedPast(messages: HistoryMessage[], at: number): string | undefined {
  const later = messages.findIndex(message => message.role === 'assistant' && !!message.time && Date.parse(message.time) > at)
  if (later < 0) return undefined
  for (let i = later - 1; i >= 0; i--) {
    if (messages[i].role === 'assistant') break
    if (messages[i].role === 'user') return messages[i].id
  }
  return messages[later].id
}
