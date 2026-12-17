import { beforeEach, describe, expect, it } from 'vitest'
import { afterEach, vi } from 'vitest'
import { fading, forgetSettling, lostParts, movedPast, noteLiveChange, pruneSettling, settling } from './settling'
import type { HistoryMessage } from './views'

// history is a HistoryView over messages, by id.
const history = (messages: HistoryMessage[]) => ({
  find: (ids: string[]) => messages.find(message => ids.includes(message.id)),
  movedPast: (at: number) => movedPast(messages, at),
})

describe('settling messages', () => {
  beforeEach(() => settling.set({}))

  it('holds saved text that left the live view until history shows it', () => {
    noteLiveChange('item', { message_id: 'm1', parts: [{ text: 'Answer' }], saved_as: ['entry'] }, { message_id: 'm2' })
    expect(settling.get().item).toEqual([expect.objectContaining({ ids: ['entry'], parts: [{ text: 'Answer' }] })])
    pruneSettling('item', history([{ id: 'other', role: 'user', parts: [] }]))
    expect(settling.get().item).toHaveLength(1)
    pruneSettling('item', history([{ id: 'entry', role: 'assistant', parts: [{ text: 'Answer' }] }]))
    expect(settling.get().item).toEqual([])
    expect(fading.get().item).toBeUndefined()
  })

  it('forgets a conversation once it is closed', () => {
    noteLiveChange('item', { message_id: 'm1', parts: [{ text: 'Answer' }], saved_as: ['entry'] }, { message_id: 'm2' })
    forgetSettling('item')
    expect('item' in settling.get()).toBe(false)
  })

  it('ignores an unsaved message and one still live', () => {
    noteLiveChange('item', { message_id: 'm1', parts: [{ text: 'Draft' }] }, { message_id: 'm2' })
    const saved = { message_id: 'm1', parts: [{ text: 'Answer' }], saved_as: ['entry'] }
    noteLiveChange('item', saved, { ...saved, parts: [...saved.parts, { tool: { id: 't', name: 'bash', status: 'running' } }] })
    expect(settling.get().item).toBeUndefined()
  })
})

describe('discarded replies', () => {
  beforeEach(() => {
    settling.set({})
    fading.set({})
  })
  afterEach(() => vi.useRealTimers())

  it('fade the text history shows a held message without, then go', () => {
    vi.useFakeTimers()
    noteLiveChange('item', { message_id: 'm1', parts: [{ tool: { id: 't', name: 'exec_command', status: 'completed' } }, { text: 'Half an essay' }], saved_as: ['a-t-0'] }, { message_id: 'm2' })
    pruneSettling('item', history([{ id: 'a-t-0', role: 'assistant', parts: [{ tool: { id: 't', name: 'exec_command', status: 'completed' } }] }]))
    expect(settling.get().item).toEqual([])
    expect(fading.get().item).toEqual([expect.objectContaining({ parts: [{ text: 'Half an essay' }], after: 'a-t-0' })])
    vi.advanceTimersByTime(4_000)
    expect(fading.get().item).toBeUndefined()
  })

  it('fade a held message history moved past without showing, before the message that steered it', () => {
    noteLiveChange('item', { message_id: 'm1', parts: [{ text: 'Half an essay' }], saved_as: ['a-t-0'] }, { message_id: 'm2' })
    const at = settling.get().item[0].at
    const later = new Date(at + 1_000).toISOString()
    const messages = [
      { id: 'u1', role: 'user', parts: [{ text: 'Write an essay' }], time: new Date(at - 10_000).toISOString() },
      { id: 'u2', role: 'user', parts: [{ text: 'Stop there' }], time: new Date(at - 5).toISOString() },
      { id: 'a-t-1', role: 'assistant', parts: [{ text: 'Short answer' }], time: later },
    ]
    pruneSettling('item', history(messages))
    expect(fading.get().item).toEqual([expect.objectContaining({ parts: [{ text: 'Half an essay' }], before: 'u2' })])
  })

  it('keep holding a message history has not reached yet', () => {
    noteLiveChange('item', { message_id: 'm1', parts: [{ text: 'Answer' }], saved_as: ['a-t-0'] }, { message_id: 'm2' })
    pruneSettling('item', history([{ id: 'u1', role: 'user', parts: [], time: new Date(0).toISOString() }]))
    expect(settling.get().item).toHaveLength(1)
    expect(fading.get().item).toBeUndefined()
  })

  it('count only text and thoughts history lacks, whatever its whitespace', () => {
    expect(lostParts([{ text: 'Done:\n\n- a  b' }, { thought: { text: 'think' } }], [{ text: 'Done: - a b' }, { thought: { text: 'think' } }])).toEqual([])
    expect(lostParts([{ text: 'gone' }, { tool: { id: 't', name: 'x', status: 'completed' } }], [])).toEqual([{ text: 'gone' }])
  })
})

describe('content events', () => {
  beforeEach(() => settling.set({}))

  it('hold a message saved and replaced in quick succession', async () => {
    const { create } = await import('@bufbuild/protobuf')
    const { WatchLiveContentResponseSchema } = await import('@/gen/wi/core/v1/agents_pb')
    const { applyContentEvent } = await import('./watch')
    const { keys, queryClient } = await import('./queries')
    queryClient.setQueryData(keys.live('frame-item'), { sequence: 1, message_id: 'live-2', parts: [{ text: 'Answer' }] })
    applyContentEvent(create(WatchLiveContentResponseSchema, { event: { case: 'messageSaved', value: { nativeIds: ['entry'] } } }), 'frame-item')
    applyContentEvent(create(WatchLiveContentResponseSchema, { event: { case: 'messageStarted', value: { messageId: 'live-3' } } }), 'frame-item')
    expect(settling.get()['frame-item']).toEqual([expect.objectContaining({ ids: ['entry'], parts: [{ text: 'Answer' }] })])
  })
})
