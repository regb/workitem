import { useState, type FormEvent } from 'react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { Badge } from '@/components/ui/badge'
import { useConfirm } from '@/components/confirm'
import type { PromptTemplate } from '@/gen/wi/core/v1/prompt_templates_pb'
import { promptTemplates, rpcMessage } from '@/lib/rpc'
import { queryClient, usePromptTemplates } from '@/lib/queries'
import { TemplateInputs } from './template-inputs'

export function PromptTemplateSettings({ repositoryId = '' }: { repositoryId?: string }) {
  const { data, error } = usePromptTemplates(repositoryId)
  const confirm = useConfirm()
  const [editing, setEditing] = useState<Partial<PromptTemplate> | null>(null)
  const [showing, setShowing] = useState<string | null>(null)
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const change = async (call: () => Promise<unknown>) => {
    setFailure('')
    setBusy(true)
    try {
      await call()
      setEditing(null)
      return true
    } catch (problem) {
      setFailure(rpcMessage(problem))
      return false
    } finally {
      setBusy(false)
      void queryClient.invalidateQueries({ queryKey: ['prompt-templates'] })
    }
  }
  const remove = async (template: PromptTemplate) => {
    if (await confirm({ title: `Remove ${template.name}?`, description: 'Schedules using this name will fail unless another template with the same name is available.', action: 'Remove' })) {
      await change(() => promptTemplates.deletePromptTemplate({ name: template.name, repositoryId, expectedRevision: template.revision }))
    }
  }
  if (error) return <p role="alert" className="text-sm text-destructive">{rpcMessage(error)}</p>
  if (!data) return <p className="text-sm text-muted-foreground">Loading…</p>
  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm text-muted-foreground">Templates are Markdown with optional YAML frontmatter for title, agent, model, reasoning, labels, access and upstream. The daemon renders variables such as {'{{repo}}'} once. Repository templates override global templates with the same name.</p>
      {failure && <p role="alert" className="text-sm whitespace-pre-wrap text-destructive">{failure}</p>}
      {data.length ? <ul className="divide-y rounded-lg border">
        {data.map(template => {
          const inherited = template.repositoryId !== repositoryId
          return <li key={template.name} className="flex flex-col gap-3 px-4 py-3">
            <div className="flex flex-wrap items-center gap-2">
              <span className="mr-auto font-mono text-sm">{template.name}</span>
              {inherited && <Badge variant="outline">Global</Badge>}
              <Button variant="ghost" size="sm" onClick={() => setShowing(showing === template.name ? null : template.name)}>{showing === template.name ? 'Hide' : 'Show'} {template.name}</Button>
              <Button variant="ghost" size="sm" disabled={busy} onClick={() => setEditing(inherited ? { name: template.name, content: template.content } : template)}>{inherited ? 'Override' : 'Edit'} {template.name}</Button>
              {!inherited && <Button variant="ghost" size="sm" disabled={busy} onClick={() => void remove(template)}>Remove {template.name}</Button>}
            </div>
            {template.description && <p className="text-sm text-muted-foreground">{template.description}</p>}
            <TemplateInputs template={template} />
            {showing === template.name && <pre className="overflow-auto text-sm whitespace-pre-wrap">{template.content}</pre>}
          </li>
        })}
      </ul> : <p className="text-sm text-muted-foreground">No prompt templates.</p>}
      {editing ? <PromptTemplateForm key={`${editing.name ?? ''}:${editing.revision ?? 0}`} template={editing} disabled={busy} onCancel={() => setEditing(null)} onSave={(name, content) => change(() => promptTemplates.putPromptTemplate({ template: { name, content, repositoryId }, expectedRevision: editing.revision ?? 0 }))} /> : <Button variant="outline" size="sm" className="w-fit" onClick={() => setEditing({})}>Add template</Button>}
    </div>
  )
}

function PromptTemplateForm({ template, disabled, onSave, onCancel }: { template: Partial<PromptTemplate>; disabled: boolean; onSave: (name: string, content: string) => Promise<boolean>; onCancel: () => void }) {
  const [name, setName] = useState(template.name ?? '')
  const [content, setContent] = useState(template.content ?? '')
  const submit = (event: FormEvent) => {
    event.preventDefault()
    void onSave(name.trim(), content)
  }
  return <form aria-label={template.revision ? 'Edit template' : 'Add template'} onSubmit={submit} className="flex flex-col gap-3 rounded-lg border p-4">
    <label className="flex flex-col gap-1 text-sm">Name<Input value={name} onChange={event => setName(event.target.value)} disabled={disabled || !!template.name} required /></label>
    <label className="flex flex-col gap-1 text-sm">Template Markdown<Textarea value={content} onChange={event => setContent(event.target.value)} rows={12} disabled={disabled} placeholder={'---\ntitle: "Review {{repo}}"\nagent: pi\n---\n\nWhat the agent should do'} className="font-mono" /></label>
    <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onCancel} disabled={disabled}>Cancel</Button><Button type="submit" disabled={disabled || !name.trim() || !content.trim()}>{disabled ? 'Saving…' : 'Save template'}</Button></div>
  </form>
}
