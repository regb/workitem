import { useEffect, useId, useState } from 'react'
import { Button } from '@/components/ui/button'
import { Code } from './code'

// renderMermaid draws a diagram to SVG. Mermaid is large, so it is loaded
// the first time a conversation has a diagram. Agent output is untrusted:
// strict security encodes HTML in labels, disables click handlers and
// sanitizes the SVG it returns.
let ready: Promise<typeof import('mermaid').default> | undefined
async function renderMermaid(id: string, source: string) {
  ready ??= import('mermaid').then(({ default: mermaid }) => {
    mermaid.initialize({ startOnLoad: false, securityLevel: 'strict', theme: 'dark', fontFamily: 'inherit' })
    return mermaid
  })
  const mermaid = await ready
  const { svg } = await mermaid.render(id, source)
  return svg
}

// MermaidDiagram shows a ```mermaid block as its diagram, with its source a
// click away. Until it is drawn, and if it cannot be, it shows the source.
export function MermaidDiagram({ value }: { value: string }) {
  const id = `mermaid-${useId().replace(/[^a-zA-Z0-9_-]/g, '')}`
  const [svg, setSvg] = useState('')
  const [failed, setFailed] = useState(false)
  const [source, setSource] = useState(false)
  useEffect(() => {
    let current = true
    setFailed(false)
    renderMermaid(id, value).then(
      out => current && setSvg(out),
      () => {
        if (!current) return
        setSvg('')
        setFailed(true)
        // Mermaid leaves its error drawing in the page.
        document.getElementById(`d${id}`)?.remove()
      },
    )
    return () => {
      current = false
    }
  }, [id, value])
  if (!svg || source) {
    return (
      <div className="my-2 flex flex-col gap-1">
        <Code language="mermaid" value={value} actions={svg ? <Button variant="ghost" size="xs" onClick={() => setSource(false)}>Diagram</Button> : undefined} />
        {failed && <p className="text-xs text-muted-foreground">This diagram could not be drawn; its source is shown.</p>}
      </div>
    )
  }
  return (
    <figure className="group relative my-2 overflow-x-auto rounded-lg border bg-card p-3" aria-label="Diagram">
      <Button variant="ghost" size="xs" className="absolute top-1.5 right-1.5 opacity-0 group-hover:opacity-100 focus-visible:opacity-100" onClick={() => setSource(true)}>
        Source
      </Button>
      {/* Mermaid's own output, sanitized under strict security. */}
      <div className="flex justify-center [&_svg]:h-auto [&_svg]:max-w-full" dangerouslySetInnerHTML={{ __html: svg }} />
    </figure>
  )
}
