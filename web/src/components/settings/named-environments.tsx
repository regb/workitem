import { useQuery } from '@tanstack/react-query'
import { Badge } from '@/components/ui/badge'
import { Markdown } from '@/components/chat/markdown'
import type { Environment } from '@/gen/wi/core/v1/repositories_pb'
import { useItemTitle } from '@/lib/queries'
import { repositories } from '@/lib/rpc'

// NamedEnvironments lists a repository's named environments: what each is
// for, its variables by name (secrets marked, values never shown), the
// isolation an item's placement needs for it, and the open items that hold
// it. Changing them is the installation admin's, with wi env.
export function NamedEnvironments({ project }: { project: string }) {
  const { data, error, isPending } = useQuery({
    queryKey: ['environments', project],
    queryFn: ({ signal }) => repositories.listEnvironments({ repositoryId: project }, { signal }),
    staleTime: 0,
  })
  const named = (data?.environments ?? []).filter(environment => environment.name !== 'default')
  return (
    <section className="flex flex-col gap-2" aria-label="Named environments">
      <h2 className="text-sm font-medium">Named environments</h2>
      <p className="text-sm text-muted-foreground">
        An item given one of these gets its variables over the default ones, when it is created (<code className="font-mono text-xs">wi new --env NAME</code>, or a template&apos;s{' '}
        <code className="font-mono text-xs">environment:</code>) or with <code className="font-mono text-xs">wi edit --env NAME</code>. Change them with{' '}
        <code className="font-mono text-xs">wi env</code>.
      </p>
      {error ? (
        <p className="text-sm text-destructive">{(error as Error).message}</p>
      ) : isPending ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : named.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          None. Create one with <code className="font-mono text-xs">wi env create NAME</code>.
        </p>
      ) : (
        <ul className="flex flex-col gap-2">
          {named.map(environment => (
            <NamedEnvironment key={environment.name} environment={environment} />
          ))}
        </ul>
      )}
    </section>
  )
}

function NamedEnvironment({ environment }: { environment: Environment }) {
  const variables = [...environment.variables.map(key => ({ key, secret: false })), ...environment.secretVariables.map(key => ({ key, secret: true }))]
  return (
    <li className="flex flex-col gap-1.5 rounded-md border px-3 py-2 text-sm" data-environment-name={environment.name}>
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-mono font-medium">{environment.name}</span>
        {environment.minIsolation && environment.minIsolation !== 'none' && (
          <Badge className="bg-emerald-500/15 text-emerald-300">{environment.minIsolation} isolation at least</Badge>
        )}
        {environment.description && <span className="text-muted-foreground">{environment.description}</span>}
      </div>
      {variables.length > 0 ? (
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
