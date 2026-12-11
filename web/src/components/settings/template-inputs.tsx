import type { PromptTemplate } from '@/gen/wi/core/v1/prompt_templates_pb'

// TemplateInputs says what a template needs: its inputs, each required or
// with its default, where an included template declares it, and what it
// includes. The daemon reports them; nothing here is inferred.
export function TemplateInputs({ template }: { template: PromptTemplate }) {
  const inputs = template.inputs ?? []
  const includes = template.includes ?? []
  if (!inputs.length && !includes.length) return null
  return (
    <div className="flex flex-col gap-1 text-xs text-muted-foreground" aria-label={`Inputs of ${template.name}`}>
      {inputs.length > 0 && (
        <ul className="flex flex-col gap-0.5">
          {inputs.map(input => (
            <li key={input.name}>
              <span className="font-mono text-foreground/80">{input.name}</span>{' '}
              {input.required ? <span className="text-amber-300">required</span> : <span>default “{input.default ?? ''}”</span>}
              {input.description && <> · {input.description}</>}
              {input.declaredIn && input.declaredIn !== template.name && <> · from {input.declaredIn}</>}
            </li>
          ))}
        </ul>
      )}
      {includes.length > 0 && <p>Includes {includes.join(', ')}</p>}
    </div>
  )
}
