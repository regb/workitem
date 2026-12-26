import { timestampDate, type Timestamp } from '@bufbuild/protobuf/wkt'
import { ControlChannel, type Agent, type ControlStatus } from '@/gen/wi/core/v1/agents_pb'
import { AgentConnection, AgentMode, AgentStatus, ItemState, Resolution } from '@/gen/wi/core/v1/common_pb'
import type { Item } from '@/gen/wi/core/v1/items_pb'
import type { GetItemViewResponse } from '@/gen/wi/core/v1/views_pb'
import { SetupState } from '@/gen/wi/core/v1/workspaces_pb'
import type { Chat, ControlView, Manifest } from './views'
import { historyView } from './history-view'
import { blockerView, reviewStandingView } from './items'
import { views } from './rpc'

// The conversation page's view of an item, built from the API's item view.

const lower = (names: Record<number, string>, value: number) => (names[value] ?? '').toLowerCase()
const iso = (at?: Timestamp) => (at ? timestampDate(at).toISOString() : '')
const mode = (value: AgentMode) => (value === AgentMode.TUI ? 'tui' : value === AgentMode.HEADLESS ? 'headless' : '')

function manifestView(item: Item | undefined): Manifest {
  if (!item) return { id: '', slug: '', title: '', state: 'backlog', labels: [], created_at: '', updated_at: '', repository: {}, checkout: { specification: {} } }
  const claim = item.checkout?.claim
  return {
    id: item.id,
    slug: item.slug,
    title: item.title,
    revision: item.revision,
    state: lower(ItemState, item.state) as Manifest['state'],
    labels: item.labels,
    resolution: item.resolution ? lower(Resolution, item.resolution) : undefined,
    agent: item.agentProfile || undefined,
    blockers: item.blockers.map(blockerView),
    follow_ups: item.followUps.length ? item.followUps.map(followUp => ({ id: followUp.id, message: followUp.message })) : undefined,
    created_at: iso(item.createdAt),
    updated_at: iso(item.updatedAt),
    repository: { created_from_commit: item.createdFromCommit || undefined },
    checkout: {
      specification: { kind: item.checkout?.kind || undefined, branch: item.checkout?.branch || undefined, executor: item.checkout?.executor || undefined },
      claim: claim
        ? {
            id: claim.id,
            generation: claim.generation,
            path: claim.path,
            placement: claim.placement ? { profile: claim.placement.profile || undefined, driver: claim.placement.driver || undefined, address: claim.placement.address || undefined, isolation: claim.placement.isolation || undefined } : undefined,
          }
        : null,
    },
    primary_conversation: item.conversation ? { id: item.conversation.id, driver: item.conversation.driver } : undefined,
    owner: item.owner || undefined,
    environment: item.environment || undefined,
    environment_chosen_by: item.environmentChosenBy || undefined,
    merge_request: item.mergeRequest
      ? {
          revision: item.mergeRequest.revisionId,
          target: { item: item.mergeRequest.target?.itemId || undefined, branch: item.mergeRequest.target?.branch || undefined },
          message: item.mergeRequest.message || undefined,
          rebase: item.mergeRequest.rebase,
          requested_at: item.mergeRequest.requestedAt ? iso(item.mergeRequest.requestedAt) : undefined,
          outdated: item.mergeRequest.outdated,
          conflicting: item.mergeRequest.conflicting,
        }
      : undefined,
    upstream: item.upstream?.target.case === 'itemId' ? { item: item.upstream.target.value } : item.upstream?.target.case === 'branch' ? { branch: item.upstream.target.value } : undefined,
  }
}

// controlChannel is how the agent takes input: what its driver reports, or
// for a driver that reports none, what its capabilities imply.
function controlChannel(agent: Agent) {
  const c = agent.capabilities
  if (!c) return ''
  if (c.control === ControlChannel.STRUCTURED) return 'structured'
  if (c.control === ControlChannel.EMULATED) return 'emulated'
  if (!c.prompt) return ''
  return agent.mode === AgentMode.TUI && !c.atomicIdle ? 'emulated' : 'structured'
}

function controlView(control: ControlStatus, agent: Agent | undefined): ControlView {
  const lease = control.lease
  const plan = control.plan
  return {
    you: control.yours,
    status: {
      // An attached terminal controls the agent without holding a lease.
      holder: lease ? lease.holder : control.implicit ? 'terminal' : undefined,
      lease: lease ? { id: lease.id, label: lease.label || undefined } : undefined,
      channels: { control: (agent && controlChannel(agent)) || undefined },
      busy: agent?.status === AgentStatus.BUSY,
    },
    plan: {
      plan_token: plan?.planToken || undefined,
      needs_confirmation: !!plan?.needsConfirmation,
      reasons: plan?.reasons ?? [],
      replace: (plan && mode(plan.restartsIn)) || undefined,
      start: (plan && mode(plan.startsIn)) || undefined,
      abort: plan?.abortsTurn || undefined,
      unavailable: plan?.unavailable || undefined,
    },
  }
}

function runtimeView(agent: Agent | undefined): Chat['runtime'] {
  if (!agent) return { online: false, capabilities: {} }
  const c = agent.capabilities
  return {
    online: agent.online,
    runtime: agent.generation ? { id: String(agent.generation), mode: mode(agent.mode), settings: agent.runningSettings } : undefined,
    capabilities: c ? { prompt: c.prompt, steering: c.steering, follow_up: c.followUp, image_input: c.imageInput } : {},
    ...(agent.connection === AgentConnection.RECONNECTING ? { connection: 'reconnecting' as const } : agent.connection === AgentConnection.UNREACHABLE ? { connection: 'unreachable' as const } : {}),
    ...(agent.connectionLostAt ? { connection_lost_at: iso(agent.connectionLostAt) } : {}),
  }
}

export function chatView(view: GetItemViewResponse): Chat {
  const item = manifestView(view.item)
  const agent = view.agent
  const chat: Chat = {
    description: view.description,
    project: { id: view.item?.repository?.id ?? '', name: view.item?.repository?.name ?? '' },
    item,
    runtime: runtimeView(agent),
    status: agent ? (agent.status ? lower(AgentStatus, agent.status) : 'unknown') : '',
    status_reason: agent?.reason || undefined,
    asking: agent?.asking || undefined,
    history: historyView(view.history ?? { messages: [], nextBefore: '', truncated: false }),
    unread: !!view.observation?.unread,
    capturing: view.observation?.capturing || undefined,
    review: reviewStandingView(view.observation?.review),
    background: view.observation?.background.length
      ? view.observation.background.map(work => ({ id: work.id, label: work.label, started_at: work.startedAt ? timestampDate(work.startedAt).toISOString() : undefined }))
      : undefined,
    warnings: view.warnings,
  }
  if (agent?.queued.length) chat.queued = agent.queued.map(q => ({ client_id: q.clientMessageId, text: q.text, images: q.images, ...(q.sender ? { sender: q.sender } : {}) }))
  // The daemon leaves history out when it could not read the conversation,
  // with the reason among the warnings; an item with no conversation has an
  // empty history instead.
  if (!view.history && view.item?.conversation) chat.history_error = view.warnings.at(-1) || 'the conversation could not be read'
  if (view.control) chat.control = controlView(view.control, agent)
  // A setup that succeeded no longer explains anything.
  const setup = view.setup
  if (setup && setup.state !== SetupState.SUCCEEDED) {
    chat.setup = { current: true, run: { status: setup.state === SetupState.RUNNING ? 'running' : 'failed', error: setup.error || undefined, warnings: setup.warnings }, log_tail: setup.logTail || undefined }
  }
  return chat
}

// readChat reads what the conversation page shows for an item.
export const readChat = async (id: string, signal?: AbortSignal) => chatView(await views.getItemView({ itemId: id }, { signal }))

// placementText names where the item runs: its slot's placement, with
// driver, address and isolation, or the profile it will be placed with.
export function placementText(m: Manifest): string {
  const placed = m.checkout.claim?.placement
  if (placed?.profile) {
    const isolation = placed.isolation && placed.isolation !== 'none' ? `${placed.isolation} isolation` : 'no isolation'
    return [placed.profile, placed.driver, placed.address, isolation].filter(Boolean).join(' · ')
  }
  const profile = m.checkout.specification.executor || 'local'
  return `${profile} (no slot yet)`
}
