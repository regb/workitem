import { beforeEach, describe, expect, it, vi } from 'vitest'

const writes: Record<string, unknown>[] = []
let events: { case: string; value: unknown }[] = []
let release: () => void = () => {}

vi.mock('@/lib/rpc', async original => ({
  ...(await original<typeof import('@/lib/rpc')>()),
  workspaces: {
    openTerminal: async function* () {
      for (const event of events) {
        if (event.case === 'wait') await new Promise<void>(resolve => (release = resolve))
        else yield { event }
      }
    },
    writeTerminal: async (request: Record<string, unknown>) => {
      writes.push(request)
      return {}
    },
  },
}))

const { binaryInput, enclosed, openTerminal, take } = await import('./terminal')

const text = (data: unknown) => new TextDecoder().decode(data as Uint8Array)
const settle = () => new Promise(resolve => setTimeout(resolve, 0))

beforeEach(() => {
  writes.length = 0
  events = []
})

describe('terminal', () => {
  it('opens only in slots that enclose their processes', () => {
    expect(enclosed(undefined)).toBe(false)
    expect(enclosed({ driver: 'host', kind: 'host', isolation: 'none' })).toBe(false)
    expect(enclosed({ driver: 'directory', kind: 'host', isolation: 'none' })).toBe(false)
    expect(enclosed({ driver: 'seatbelt', kind: 'sandbox', isolation: 'process' })).toBe(true)
    expect(enclosed({ driver: 'docker', kind: 'container', isolation: 'container' })).toBe(true)
    expect(enclosed({ driver: 'apple', kind: 'vm', isolation: 'vm' })).toBe(true)
  })

  it('sends input in order once the terminal is open, and reports output and exit', async () => {
    events = [{ case: 'wait', value: undefined }, { case: 'terminalId', value: 't1' }, { case: 'output', value: new TextEncoder().encode('$ ') }, { case: 'wait', value: undefined }, { case: 'exit', value: { exitCode: 7, error: '' } }]
    const output: string[] = []
    const exits: number[] = []
    const session = openTerminal('item', { rows: 24, columns: 80 }, { output: data => output.push(text(data)), exit: code => exits.push(code), error: message => output.push(`error: ${message}`) })
    session.send('ls')
    session.send('\r')
    session.resize(30, 100)
    await settle()
    expect(writes).toEqual([])
    release()
    await settle()
    await settle()
    expect(writes.map(w => [w.terminalId, text(w.input), w.rows, w.columns])).toEqual([['t1', 'ls\r', 30, 100]])
    expect(output).toEqual(['$ '])
    release()
    await settle()
    expect(exits).toEqual([7])
    session.close()
  })

  it('splits input at the call limit', () => {
    const chunks = [new Uint8Array(3), new Uint8Array(4), new Uint8Array(10)]
    const first = take(chunks, 8)
    expect(first.data.length).toBe(7)
    const second = take(first.rest, 8)
    expect(second.data.length).toBe(8)
    expect(take(second.rest, 8).data.length).toBe(2)
  })

  it('passes binary input byte for byte', () => {
    expect([...binaryInput('\x00\xff')]).toEqual([0, 255])
  })
})
