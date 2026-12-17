import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { PlusIcon, Trash2Icon } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useConfirm } from '@/components/confirm'
import { deleteEnvironment, putEnvironment } from '@/lib/repositories'
import { queryClient } from '@/lib/queries'
import { rpcMessage } from '@/lib/rpc'
import { EnvironmentEditor, StaleAgents } from './environment-settings'
import { Markdown } from '@/components/chat/markdown'
import type { Environment } from '@/gen/wi/core/v1/repositories_pb'
import { useItemTitle } from '@/lib/queries'
import { repositories } from '@/lib/rpc'

// NamedEnvironments lists a repository's named environments: what each is
// for, its variables by name (secrets marked, values never shown) and the
// open items that hold it, and creates, edits and deletes them.
export function NamedEnvironments({ project }: { project: string }) {
  const { data, error, isPending } = useQuery({
    queryKey: ['environments', project],
    queryFn: ({ signal }) => repositories.listEnvironments({ repositoryId: project }, { signal }),
    staleTime: 0,
  })
  const [creating, setCreating] = useState(false)
  const named = (data?.environments ?? []).filter(environment => environment.name !== 'default')
  return (
    <section className="flex flex-col gap-2" aria-label="Named environments">
      <div className="flex items-center gap-2">
        <h2 className="min-w-0 flex-1 text-sm font-medium">Named environments</h2>
        {!creating && (
          <Button variant="outline" size="sm" onClick={() => setCreating(true)}>
            <PlusIcon /> New environment
          </Button>
        )}
      </div>
      <p className="text-sm text-muted-foreground">
        An item given one of these gets its variables on top of the default ones, which every item gets: where both set a variable, the named one wins. Give one to an item when you create it, or later
        from its details (<code className="font-mono text-xs">wi new --env NAME</code>, <code className="font-mono text-xs">wi edit --env NAME</code>).
      </p>
      {creating && <EnvironmentDetails project={project} onDone={() => setCreating(false)} />}
      {error ? (
        <p className="text-sm text-destructive">{(error as Error).message}</p>
      ) : isPending ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : named.length === 0 ? (
        !creating && <p className="text-sm text-muted-foreground">None yet.</p>
      ) : (
        <ul className="flex flex-col gap-2">
          {named.map(environment => (
            <NamedEnvironment key={environment.name} project={project} environment={environment} />
          ))}
        </ul>
      )}
    </section>
  )
}

// EnvironmentDetails creates a named environment, or with environment edits
// what it is for.
function EnvironmentDetails({ project, environment, onDone }: { project: string; environment?: Environment; onDone: () => void }) {
  const [name, setName] = useState(environment?.name ?? '')
  const [description, setDescription] = useState(environment?.description ?? '')
  const [saving, setSaving] = useState(false)
  const [failure, setFailure] = useState('')
  const valid = /^[a-z][a-z0-9-]{0,62}$/.test(name) && name !== 'default'
  const save = async () => {
    setSaving(true)
    setFailure('')
    try {
      await putEnvironment(project, { name, create: !environment, revision: environment?.revision, description: description.trim() })
      await queryClient.invalidateQueries({ queryKey: ['environments', project] })
      onDone()
    } catch (error) {
      setFailure(rpcMessage(error))
    } finally {
      setSaving(false)
    }
  }
  return (
    <form
      className="flex flex-col gap-2 rounded-md border border-dashed p-3 text-sm"
      aria-label={environment ? `Details of ${environment.name}` : 'New environment'}
      onSubmit={event => {
        event.preventDefault()
        if (valid && !saving) void save()
      }}
    >
      {!environment && (
        <label className="flex flex-col gap-1">
          <span className="text-muted-foreground">Name</span>
          <Input aria-label="Environment name" placeholder="staging" value={name} onChange={event => setName(event.target.value.trim())} className="font-mono" autoFocus autoComplete="off" spellCheck={false} />
          {name && !valid && <span className="text-xs text-destructive">A lowercase letter, then lowercase letters, digits and -; not default.</span>}
        </label>
      )}
      <label className="flex flex-col gap-1">
        <span className="text-muted-foreground">What it is for</span>
        <Input aria-label="Environment description" placeholder="Staging database and API keys" value={description} maxLength={500} onChange={event => setDescription(event.target.value)} />
      </label>
      {failure && (
        <p role="alert" className="text-destructive">
          {failure}
        </p>
      )}
      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" size="sm" onClick={onDone} disabled={saving}>
          Cancel
        </Button>
        <Button type="submit" size="sm" disabled={!valid || saving}>
          {saving ? 'Saving…' : environment ? 'Save' : 'Create'}
        </Button>
      </div>
    </form>
  )
}

function NamedEnvironment({ project, environment }: { project: string; environment: Environment }) {
  const [editing, setEditing] = useState(false)
  const [details, setDetails] = useState(false)
  const [failure, setFailure] = useState('')
  const confirm = useConfirm()
  const remove = async () => {
    const ok = await confirm({ title: `Delete ${environment.name}?`, description: 'Its variables and the access granted on it are deleted.', action: 'Delete', destructive: true })
    if (!ok) return
    setFailure('')
    try {
      await deleteEnvironment(project, environment.name)
      await queryClient.invalidateQueries({ queryKey: ['environments', project] })
    } catch (error) {
      setFailure(rpcMessage(error))
    }
  }
  const variables = [...environment.variables.map(key => ({ key, secret: false })), ...environment.secretVariables.map(key => ({ key, secret: true }))]
  return (
    <li className="flex flex-col gap-1.5 rounded-md border px-3 py-2 text-sm" data-environment-name={environment.name}>
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-mono font-medium">{environment.name}</span>
        {environment.description && <span className="text-muted-foreground">{environment.description}</span>}
        <span className="ms-auto flex gap-1">
          <Button variant="ghost" size="xs" aria-expanded={editing} onClick={() => setEditing(!editing)}>
            {editing ? 'Done' : 'Edit'}
          </Button>
          <Button variant="ghost" size="icon-xs" aria-label={`Delete ${environment.name}`} disabled={environment.itemIds.length > 0} title={environment.itemIds.length ? 'Open items hold it' : undefined} onClick={() => void remove()}>
            <Trash2Icon />
          </Button>
        </span>
      </div>
      {failure && (
        <p role="alert" className="text-destructive">
          {failure}
        </p>
      )}
      {editing ? (
        <div className="flex flex-col gap-3 pt-1">
          {details ? (
            <EnvironmentDetails project={project} environment={environment} onDone={() => setDetails(false)} />
          ) : (
            <Button variant="link" size="xs" className="self-start px-0" onClick={() => setDetails(true)}>
              Change what it is for
            </Button>
          )}
          <EnvironmentEditor key={environment.name} project={project} name={environment.name} />
          <StaleAgents project={project} name={environment.name} />
        </div>
      ) : variables.length > 0 ? (
        <div className="flex flex-wrap gap-1.5">
          {variables.map(variable => (
            <code key={variable.key} className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">
              {variable.key}
              {variable.secret && <span className="text-muted-foreground"> (secret)</span>}
            </code>
          ))}
        </div>
      ) : (
        <span className="text-muted-foreground">No variables yet.</span>
      )}
      {environment.itemIds.length > 0 && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
          <span className="text-muted-foreground">Held by</span>
          {environment.itemIds.map(id => (
            <HeldBy key={id} id={id} />
          ))}
        </div>
      )}
    </li>
  )
}

function HeldBy({ id }: { id: string }) {
  const { data: title } = useItemTitle(id)
  return <Markdown text={`[${(title || id).replace(/[[\]\\]/g, c => `\\${c}`)}](wi:${id})`} />
}
