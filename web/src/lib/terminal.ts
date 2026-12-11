import { workspaces, rpcMessage } from './rpc'

// A shell in an item's slot, through the API: OpenTerminal streams its
// output and exit; WriteTerminal sends what is typed, and size changes, in
// order. The daemon opens terminals only in slots that enclose their
// processes (a sandbox, a container or a VM).

export type TerminalHandlers = {
  output: (data: Uint8Array) => void
  exit: (code: number, error: string) => void
  error: (message: string) => void
}

export type TerminalSession = {
  send: (data: string | Uint8Array) => void
  resize: (rows: number, columns: number) => void
  close: () => void
}

// maxInput is the most a WriteTerminal call carries.
const maxInput = 64 << 10

type Placement = { driver?: string; kind?: string; isolation?: string }

// enclosed tells whether an item's slot encloses its processes, so that the
// daemon opens a terminal in it.
export function enclosed(placement?: Placement | null) {
  if (!placement || !placement.driver || placement.driver === 'host') return false
  return placement.kind !== 'host' || (!!placement.isolation && placement.isolation !== 'none')
}

const encoder = new TextEncoder()

export function openTerminal(itemId: string, size: { rows: number; columns: number }, handlers: TerminalHandlers): TerminalSession {
  const controller = new AbortController()
  const signal = controller.signal
  let terminalId = ''
  let failed = false
  // Input waits for the terminal's ID, then goes out one call at a time,
  // what was typed meanwhile together.
  let input: Uint8Array[] = []
  let resize: { rows: number; columns: number } | undefined
  let sending = false
  const fail = (error: unknown) => {
    if (signal.aborted || failed) return
    failed = true
    handlers.error(rpcMessage(error))
  }
  const flush = async () => {
    if (sending || !terminalId || failed) return
    sending = true
    try {
      while ((input.length || resize) && !signal.aborted) {
        const chunk = take(input, maxInput)
        input = chunk.rest
        const size = resize
        resize = undefined
        await workspaces.writeTerminal({ itemId, terminalId, input: chunk.data, rows: size?.rows ?? 0, columns: size?.columns ?? 0 }, { signal })
      }
    } catch (error) {
      fail(error)
    } finally {
      sending = false
    }
  }
  void (async () => {
    try {
      for await (const response of workspaces.openTerminal({ itemId, rows: size.rows, columns: size.columns }, { signal })) {
        const event = response.event
        if (event.case === 'terminalId') {
          terminalId = event.value
          void flush()
        } else if (event.case === 'output') {
          handlers.output(event.value)
        } else if (event.case === 'exit') {
          handlers.exit(event.value.exitCode, event.value.error)
          return
        }
      }
      if (!signal.aborted) handlers.error('The terminal ended without an exit status.')
    } catch (error) {
      fail(error)
    }
  })()
  return {
    send: data => {
      input.push(typeof data === 'string' ? encoder.encode(data) : data)
      void flush()
    },
    resize: (rows, columns) => {
      if (rows < 1 || columns < 1) return
      resize = { rows, columns }
      void flush()
    },
    close: () => controller.abort(),
  }
}

// take joins the first chunks, up to limit bytes, and returns the rest.
export function take(chunks: Uint8Array[], limit: number) {
  const parts: Uint8Array[] = []
  let size = 0
  let index = 0
  for (; index < chunks.length; index++) {
    const chunk = chunks[index]
    if (size + chunk.length > limit) {
      if (size === 0) {
        parts.push(chunk.subarray(0, limit))
        size = limit
        return { data: join(parts, size), rest: [chunk.subarray(limit), ...chunks.slice(index + 1)] }
      }
      break
    }
    parts.push(chunk)
    size += chunk.length
  }
  return { data: join(parts, size), rest: chunks.slice(index) }
}

function join(parts: Uint8Array[], size: number) {
  const data = new Uint8Array(size)
  let offset = 0
  for (const part of parts) {
    data.set(part, offset)
    offset += part.length
  }
  return data
}

// binaryInput is xterm's binary input (one byte per character) as bytes.
export function binaryInput(data: string) {
  const bytes = new Uint8Array(data.length)
  for (let i = 0; i < data.length; i++) bytes[i] = data.charCodeAt(i) & 0xff
  return bytes
}
