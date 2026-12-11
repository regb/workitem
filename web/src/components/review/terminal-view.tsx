import { useEffect, useRef, useState } from 'react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { RotateCcwIcon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { binaryInput, openTerminal } from '@/lib/terminal'

type Status = { state: 'connecting' | 'open' } | { state: 'ended'; message: string }

// TerminalView is a login shell in the item's slot. It stays mounted while
// the code panel is open, so that switching tabs keeps the shell; closing
// the panel or leaving the item ends it.
export function TerminalView({ id, active }: { id: string; active: boolean }) {
  const host = useRef<HTMLDivElement>(null)
  const view = useRef<{ terminal: Terminal; fit: FitAddon }>(null)
  const [status, setStatus] = useState<Status>({ state: 'connecting' })
  const [run, setRun] = useState(0)

  useEffect(() => {
    const element = host.current
    if (!element) return
    const terminal = new Terminal({
      cursorBlink: true,
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
      fontSize: 13,
      scrollback: 5000,
      theme: { background: '#0a0a0a', foreground: '#fafafa', cursor: '#fafafa', selectionBackground: '#3f3f46' },
    })
    const fit = new FitAddon()
    terminal.loadAddon(fit)
    terminal.open(element)
    view.current = { terminal, fit }
    fitVisible(element, fit)
    setStatus({ state: 'connecting' })
    const session = openTerminal(id, { rows: terminal.rows, columns: terminal.cols }, {
      output: data => {
        setStatus(current => (current.state === 'connecting' ? { state: 'open' } : current))
        terminal.write(data)
      },
      exit: (code, error) => {
        const message = error ? `The shell failed: ${error}` : `The shell exited with status ${code}.`
        terminal.write(`\r\n\x1b[2m[${message}]\x1b[0m\r\n`)
        setStatus({ state: 'ended', message })
      },
      error: message => setStatus({ state: 'ended', message }),
    })
    const subscriptions = [
      terminal.onData(data => session.send(data)),
      terminal.onBinary(data => session.send(binaryInput(data))),
      terminal.onResize(({ rows, cols }) => session.resize(rows, cols)),
    ]
    const observer = new ResizeObserver(() => fitVisible(element, fit))
    observer.observe(element)
    return () => {
      observer.disconnect()
      for (const subscription of subscriptions) subscription.dispose()
      session.close()
      terminal.dispose()
      view.current = null
    }
  }, [id, run])

  useEffect(() => {
    if (!active || !view.current || !host.current) return
    fitVisible(host.current, view.current.fit)
    view.current.terminal.focus()
  }, [active, run])

  return (
    <div className={active ? 'flex min-h-0 flex-1 flex-col' : 'hidden'}>
      {status.state !== 'open' && (
        <div role="status" className="flex shrink-0 items-center gap-2 border-b px-3 py-1.5 text-xs text-muted-foreground">
          <span className="min-w-0 flex-1 truncate">{status.state === 'ended' ? status.message : 'Opening a shell in the slot…'}</span>
          {status.state === 'ended' && (
            <Button size="sm" variant="ghost" onClick={() => setRun(value => value + 1)}>
              <RotateCcwIcon /> New shell
            </Button>
          )}
        </div>
      )}
      <div ref={host} aria-label="Slot terminal" className="min-h-0 flex-1 bg-[#0a0a0a] p-2" />
    </div>
  )
}

// fitVisible sizes the terminal to its element, once it is shown.
function fitVisible(element: HTMLElement, fit: FitAddon) {
  if (element.clientWidth > 0 && element.clientHeight > 0) fit.fit()
}
