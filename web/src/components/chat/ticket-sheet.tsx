import type { ReactNode } from 'react'
import { ClockIcon } from 'lucide-react'
import { blockerText } from '@/components/blockers'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { useWaitMenu } from '@/components/wait-menu'
import { useWait } from '@/hooks/use-move-on'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { AgentAccess } from './mention-access'
import { clearBlocker, moveItem, setItemEnvironment, setItemProfile, takeOwnership } from '@/lib/actions'
import { useConfirm } from '@/components/confirm'
import { EnvironmentPicker, MachinePicker, ProfilePicker } from '@/components/create/pickers'
import { loginMachines, machineName } from '@/lib/placements'
import { items } from '@/lib/rpc'
import { Markdown } from './markdown'
import { useAccounts, useAgentProfiles, useAgents, useDefaultMachine, useItemTitle, useMachines, useNamedEnvironments } from '@/lib/queries'
import { placementText } from '@/lib/chat-view'
import { delegationState } from './open-delegations'
import { ItemState } from '@/gen/wi/core/v1/common_pb'
import type { Chat } from '@/lib/views'
import { useWorkList } from '@/lib/queries'
import { ItemDescription } from './item-description'
import { ItemNotesSection } from './item-notes'
import { ItemUsage } from './item-usage'
import { LabelEditor } from './label-editor'
import { TitleEditor } from './title-editor'

// TicketSheet shows the item's metadata and what it waits for.
export function TicketSheet({ open, onOpenChange, chat }: { open: boolean; onOpenChange: (open: boolean) => void; chat: Chat }) {
  const { data: list } = useWorkList()
  const m = chat.item
  const live = chat.runtime.runtime
  const project = list?.projects.find(p => p.id === chat.project.id)?.name || chat.project.name
  const fields: [string, ReactNode, boolean?][] = [
    ['Project', project],
    ['Origin', m.repository.remote_url, true],
    ['Item', m.id, true],
    ['Slug', m.slug, true],
    ['Branch', m.checkout.specification.branch, true],
    ['Upstream (merges into)', m.upstream ? 'item' in m.upstream ? <UpstreamItem id={m.upstream.item} /> : `${m.upstream.branch} (branch)` : 'The integration branch'],
    ['Placement', <ItemPlacement chat={chat} />],
    ['Environment', <ItemEnvironment chat={chat} />],
    ['Checkout', m.checkout.specification.kind],
    ['Workspace', m.checkout.claim?.path || 'Not materialized', true],
    ['Resolution', m.resolution],
    ['Agent', <ItemProfile chat={chat} />],
    ['Runtime', live ? `${live.mode} · ${live.id}` : 'No runtime', true],
    ['Conversation', m.primary_conversation?.id, true],
    ['Created', new Date(m.created_at).toLocaleString()],
    ['Updated', new Date(m.updated_at).toLocaleString()],
    ['Created from', m.repository.created_from_commit, true],
  ]
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      {/* The whole screen on phones, and room to read on wider ones. Focus
          the sheet, not its first field, so a phone keeps its keyboard down. */}
      <SheetContent
        className="overflow-y-auto data-[side=right]:w-full data-[side=right]:sm:max-w-xl data-[side=right]:lg:max-w-2xl"
        onOpenAutoFocus={event => {
          event.preventDefault()
          ;(event.currentTarget as HTMLElement).focus()
        }}
      >
        <SheetHeader>
          <SheetTitle>
            <TitleEditor itemId={m.id} title={m.title} revision={m.revision} />
          </SheetTitle>
          <SheetDescription className="flex gap-1.5">
            <Badge variant="outline">{m.state}</Badge>
            <Badge variant="outline">{chat.status}</Badge>
          </SheetDescription>
        </SheetHeader>
        <div className="flex flex-col gap-6 px-4 pb-6">
          <section className="flex flex-col gap-1.5">
            <h3 className="text-sm font-medium">Description</h3>
            <ItemDescription title={m.title} text={chat.description} />
          </section>
          <section className="flex flex-col gap-1.5">
            <h3 className="text-sm font-medium">Labels</h3>
            <LabelEditor itemId={m.id} labels={m.labels ?? []} />
          </section>
          <Ownership chat={chat} />
          {chat.item.state !== 'closed' && <AgentAccess itemId={chat.item.id} />}
          <ItemNotesSection id={m.id} />
          <ItemUsage itemId={m.id} />
          <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2 text-sm">
            {fields
              .filter(([, value]) => value)
              .map(([name, value, code]) => (
                <div key={name} className="contents">
                  <dt className="text-muted-foreground">{name}</dt>
                  <dd className={code ? 'font-mono text-xs break-all' : undefined}>{value}</dd>
                </div>
              ))}
          </dl>
          <Waiting chat={chat} onWait={() => onOpenChange(false)} />
        </div>
      </SheetContent>
    </Sheet>
  )
}

// Waiting lists what the item waits for. Adding a wait is the same menu and
// action as the header's Wait: the item waits and the page moves on.
// FollowUpNote shows the message a blocker sends the agent when it clears.
function FollowUpNote({ label, message }: { label: string; message: string }) {
  return (
    <p className="line-clamp-2 border-l-2 pl-2 text-xs text-muted-foreground" title={message}>
      {label}: {message}
    </p>
  )
}

function Waiting({ chat, onWait }: { chat: Chat; onWait: () => void }) {
  const { data: list } = useWorkList()
  const m = chat.item
  const wait = useWait(m.id, m.title)
  const menu = useWaitMenu(m.id, request => {
    onWait()
    wait(request)
  })
  return (
    <section className="flex flex-col gap-2">
      <h3 className="text-sm font-medium">Waiting</h3>
      <ul className="flex flex-col gap-1">
        {(m.blockers ?? []).map(blocker => (
          <li key={blocker.id} className="flex flex-col gap-1 text-sm">
            <div className="flex items-center justify-between gap-2">
              <span>{blocker.label ? `${blocker.label} · ${blockerText(blocker, list)}` : blockerText(blocker, list)}</span>
              <span className="flex shrink-0 gap-1">
                {blocker.follow_up && (
                  <Button
                    variant="ghost"
                    size="xs"
                    title="Stop waiting without sending its message"
                    aria-label={`Clear blocker ${blockerText(blocker, list)} without its message`}
                    onClick={() => clearBlocker(m.id, blocker.id, true)}
                  >
                    Drop
                  </Button>
                )}
                <Button variant="outline" size="xs" aria-label={`Clear blocker ${blockerText(blocker, list)}`} onClick={() => clearBlocker(m.id, blocker.id)}>
                  Clear
                </Button>
              </span>
            </div>
            {blocker.follow_up && <FollowUpNote label="Then sends" message={blocker.follow_up} />}
          </li>
        ))}
        {(m.follow_ups ?? []).map(followUp => (
          <li key={followUp.id} className="text-sm">
            <FollowUpNote label="Sending" message={followUp.message} />
          </li>
        ))}
        {!m.blockers?.length && !m.follow_ups?.length && <li className="text-sm text-muted-foreground">Not waiting</li>}
      </ul>
      {m.state !== 'closed' && (
        <>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="secondary" size="sm" className="self-start">
                <ClockIcon /> Wait
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">{menu.items}</DropdownMenuContent>
          </DropdownMenu>
          {menu.dialogs}
        </>
      )}
    </section>
  )
}

// Ownership says whose the item is. An item another item's agent created is
// delegated: that agent follows it up, and it is out of your list until you
// take it. An item's own delegations are listed under it, each one yours
// to take.
function Ownership({ chat }: { chat: Chat }) {
  const m = chat.item
  const client = useQueryClient()
  const owner = m.owner?.startsWith('item:') ? m.owner.slice(5) : ''
  const { data } = useQuery({ queryKey: ['delegations', m.id], queryFn: ({ signal }) => items.listItems({ owner: `item:${m.id}`, states: [1, 2, 3] }, { signal }), staleTime: 5_000 })
  const delegated = data?.items ?? []
  if (!owner && !delegated.length) return null
  return (
    <section className="flex flex-col gap-2 text-sm">
      <h3 className="font-medium">Delegation</h3>
      {owner && (
        <div className="flex items-center justify-between gap-2">
          <Markdown text={`Delegated by [its item](wi:${owner}): that item's agent follows it up.`} />
          {m.state !== 'closed' && (
            <Button size="xs" variant="outline" onClick={() => takeOwnership(m.id)}>
              Take it
            </Button>
          )}
        </div>
      )}
      {!!delegated.length && (
        <ul className="flex flex-col gap-1">
          {delegated.map(row => (
            <li key={row.id} className="flex items-center justify-between gap-2">
              <Markdown text={`[${row.title.replace(/[[\]\\]/g, c => `\\${c}`)}](wi:${row.id})`} />
              <span className="flex shrink-0 items-center gap-2 text-xs text-muted-foreground">
                {row.state === ItemState.CLOSED ? 'closed' : delegationState(row).label}
                {row.state !== ItemState.CLOSED && (
                  <Button size="xs" variant="outline" aria-label={`Take ${row.title}`} onClick={() => void takeOwnership(row.id).then(() => client.invalidateQueries({ queryKey: ['delegations', m.id] }))}>
                    Take it
                  </Button>
                )}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

// UpstreamItem names the item an item merges into, linked to it.
function UpstreamItem({ id }: { id: string }) {
  const { data: title } = useItemTitle(id)
  return <Markdown text={`[${(title || id).replace(/[[\]\\]/g, c => `\\${c}`)}](wi:${id})`} />
}

// ItemProfile shows the item's agent profile and, on an open item, lets it
// move to another while its agent is stopped. Once the item has a
// conversation, only profiles of its driver can take it over.
function ItemProfile({ chat }: { chat: Chat }) {
  const m = chat.item
  const { data: profiles = [] } = useAgents()
  const driver = m.primary_conversation?.driver
  const choices = profiles.filter(p => !driver || p.driver === driver)
  if (m.state === 'closed' || !choices.some(p => p.name !== m.agent)) return <>{m.agent}</>
  const blocked = chat.runtime.online ? 'Stop the agent to change it.' : ''
  return (
    <span className="flex flex-col items-start gap-1">
      <ProfilePicker profiles={choices} value={m.agent ?? ''} onChange={name => void setItemProfile(m.id, name)} disabled={!!blocked} />
      {blocked && <span className="text-xs text-muted-foreground">{blocked}</span>}
    </span>
  )
}

// ItemPlacement shows where the item runs and, on an open item when there
// are other machines, lets it move to one while its agent is idle.
function ItemPlacement({ chat }: { chat: Chat }) {
  const m = chat.item
  const confirm = useConfirm()
  const { data: machines = [] } = useMachines()
  const { data: fallback = '' } = useDefaultMachine(chat.project.id)
  const { data: profiles } = useAgentProfiles()
  const { data: accounts } = useAccounts()
  const current = m.checkout.specification.executor || 'local'
  if (m.state === 'closed' || !machines.some(machine => machine.name !== current)) return <>{placementText(m)}</>
  const choose = (name: string) => {
    const machine = machines.find(machine => machine.name === name)
    if (machine && name !== current) void moveItem(confirm, m.id, m.title, { name, label: machineName(machine) })
  }
  const agent = profiles?.profiles.find(p => p.name === m.agent)
  return (
    <span className="flex flex-col items-start gap-1">
      <MachinePicker machines={machines} value={current} fallback={fallback} logins={loginMachines(agent, accounts?.accounts)} onChange={choose} disabled={chat.status === 'busy'} />
      <span className="text-xs text-muted-foreground">{chat.status === 'busy' ? 'Moves once the agent is idle.' : placementText(m)}</span>
    </span>
  )
}

// ItemEnvironment shows the item's named environment and, on an open item
// of a repository that has some, lets it be changed. The daemon allows it
// only while the agent is stopped, and not while the item holds a container
// or VM slot, which may keep what the agent was given: the hint says which.
function ItemEnvironment({ chat }: { chat: Chat }) {
  const m = chat.item
  const { data: environments = [] } = useNamedEnvironments(chat.project.id)
  const chosen = m.environment ? `chosen by ${m.environment_chosen_by || 'unknown'}` : ''
  if (m.state === 'closed' || (!environments.length && !m.environment)) return <>{m.environment ? `${m.environment}, over the repository default (${chosen})` : 'The repository default only'}</>
  const enclosed = ['container', 'vm'].includes(m.checkout.claim?.placement?.isolation ?? '')
  const blocked = chat.runtime.online ? 'Stop the agent to change it.' : enclosed ? 'Shelve the item to change it: its slot may keep the current environment.' : ''
  return (
    <span className="flex flex-col items-start gap-1">
      <EnvironmentPicker compact={false} environments={environments} value={m.environment ?? ''} onChange={name => void setItemEnvironment(m.id, name)} disabled={!!blocked} />
      {(chosen || blocked) && <span className="text-xs text-muted-foreground">{[chosen && `Chosen by ${m.environment_chosen_by || 'unknown'}.`, blocked].filter(Boolean).join(' ')}</span>}
    </span>
  )
}
