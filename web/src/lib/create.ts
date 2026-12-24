import { onItem } from './access-targets'
import { useEffect, useState } from 'react'
import { toast } from 'sonner'
import { AgentMode } from '@/gen/wi/core/v1/common_pb'
import type { AccessLevel } from '@/gen/wi/core/v1/items_pb'
import { drafts } from './drafts'
import { refreshList, useAgents, useProjects } from './queries'
import { uploadFiles, withFiles } from './attached-files'
import { awaitJob, items, lifecycle, partialItem, refused, rpcMessage } from './rpc'
import type { HistoryImage } from './views'
import { newClientID } from './session'
import { clearError, reportError, setLastProject, ui } from './ui-state'

// useCreatePicks chooses the repository and agent profile for new work. The
// project is always set: the last one chosen in this browser (by a picker, a
// dashboard filter or creating work), else the first. Every create box shows
// the same one.
export function useCreatePicks() {
  const { data: projects = [], isPending: loadingProjects } = useProjects()
  const { data: agents = [], isPending: loadingAgents } = useAgents()
  const last = ui.use(state => state.lastProject)
  const project = projects.some(p => p.id === last) ? last : (projects[0]?.id ?? '')
  const setProject = setLastProject
  const [agent, setAgent] = useState(drafts.agent)
  useEffect(() => {
    drafts.agent = agent
  }, [agent])
  useEffect(() => {
    if (!agent || !agents.some(a => a.name === agent)) setAgent(agents[0]?.name ?? '')
  }, [agents, agent])
  return { projects, agents, project, setProject, agent, setAgent, loading: loadingProjects || loadingAgents }
}

// requestKeys are idempotency keys by request: a retry of the same request
// reuses its key, so the daemon answers with the item it already created
// instead of creating another. A key is dropped once its item is created.
const requestKeys = new Map<string, string>()
const requestKey = (body: object) => {
  const id = JSON.stringify(body)
  let key = requestKeys.get(id)
  if (!key) requestKeys.set(id, (key = newClientID()))
  return { id, key }
}

// startWork creates an item from a task and starts its agent in the
// background: the daemon runs the start as a job, and the item shows it
// starting meanwhile. A failed start is told once, here, and the item shows
// it as a problem. A lost response locks further creation until the
// operator checks the list.
// grants are levels the writer chose for items the prompt mentions, beyond
// the read access the prompt gives: they are granted once the item exists.
// images go with the prompt. files are attached to the item before it
// starts, and the prompt names them: the item is created first, then
// started, so a failed upload leaves it saved and not started.
export async function startWork(
  request: { project_id: string; agent: string; prompt: string; model?: string; reasoning?: string; environment?: string; machine?: string },
  open: (id: string) => void,
  grants: Record<string, AccessLevel> = {},
  attached: { images?: HistoryImage[]; files?: { file: File; name: string }[] } = {},
): Promise<{ ok: boolean; retained?: string }> {
  clearError()
  const { id, key } = requestKey({ kind: 'start', ...request })
  // The page does not wait: the composer is free for the next task while
  // this one is created, which may take a while (the repository is
  // synchronized from its remote first).
  const notice = `start-${key}`
  toast.loading('Starting work item…', { id: notice, description: request.prompt.length > 80 ? `${request.prompt.slice(0, 79)}…` : request.prompt })
  const agentSettings: Record<string, string> = {}
  if (request.model) agentSettings.model = request.model
  if (request.reasoning) agentSettings.reasoning = request.reasoning
  try {
    const fields = { repositoryId: request.project_id, description: request.prompt, generateTitle: true, agentProfile: request.agent, agentSettings, ...(request.environment ? { environment: request.environment } : {}), ...(request.machine ? { placementProfile: request.machine } : {}), requestId: `web-${key}` }
    const images = (attached.images ?? []).map(image => ({ mimeType: image.mime_type, data: Uint8Array.from(atob(image.data), c => c.charCodeAt(0)), alt: image.alt ?? '' }))
    const start = { prompt: request.prompt, mode: AgentMode.HEADLESS, clientMessageId: `web-${key}-prompt`, ...(images.length ? { images } : {}) }
    const files = attached.files ?? []
    const out = files.length ? await createAttachStart(fields, files, start) : await lifecycle.createAndStartItem({ item: fields, start })
    requestKeys.delete(id)
    setLastProject(request.project_id)
    const item = out.item!
    for (const [onItemId, level] of Object.entries(grants)) {
      await items.grantAccess({ subject: `item:${item.id}`, target: onItem(onItemId), level }).catch(error => reportError(rpcMessage(error)))
    }
    toast.success('Work item started', { id: notice, description: 'The agent works in the background.', duration: 6000, action: { label: 'Open', onClick: () => open(item.id) } })
    void refreshList()
    awaitJob(out.job)
      .then(job => warnCreation(job?.warnings))
      .catch(error => toast.error(item.title || 'The agent did not start', { description: rpcMessage(error), duration: 15_000, action: { label: 'View', onClick: () => open(item.id) } }))
      .finally(() => void refreshList())
    return { ok: true }
  } catch (error) {
    // An item created before a failed upload or start is known: no doubt
    // about creation, and it shows as saved.
    const saved = (error as { retainedItem?: string }).retainedItem
    toast.dismiss(notice)
    if (!refused(error) && !saved) ui.set(state => ({ ...state, creationUnknown: true }))
    reportError(rpcMessage(error))
    if (saved) void refreshList()
    return { ok: false, retained: partialItem(error) ?? saved }
  }
}

// createAttachStart creates the item, attaches the files, then starts it
// with a prompt naming them. A failure after creation reports the saved item.
async function createAttachStart(item: Parameters<typeof items.createItem>[0], files: { file: File; name: string }[], start: { prompt: string; mode: AgentMode; clientMessageId: string; images?: { mimeType: string; data: Uint8Array; alt: string }[] }) {
  const created = (await items.createItem(item)).item!
  try {
    const names = await uploadFiles(created.id, files)
    const out = await lifecycle.startItem({ itemId: created.id, start: { ...start, prompt: withFiles(start.prompt, names) } })
    return { ...out, item: out.item ?? created }
  } catch (error) {
    throw Object.assign(error as Error, { retainedItem: created.id })
  }
}

// addToBacklog saves a titled item without starting anything.
export async function addToBacklog(request: { project_id: string; title: string; description?: string }): Promise<boolean> {
  clearError()
  const { id, key } = requestKey({ kind: 'backlog', ...request })
  try {
    const out = await items.createItem({ repositoryId: request.project_id, title: request.title, description: request.description ?? '', requestId: `web-${key}` })
    requestKeys.delete(id)
    setLastProject(request.project_id)
    toast.success('Added to the backlog')
    warnCreation(out.warnings)
    void refreshList()
    return true
  } catch (error) {
    if (!refused(error)) ui.set(state => ({ ...state, creationUnknown: true }))
    reportError(rpcMessage(error))
    return false
  }
}

// warnCreation shows what creation reported without failing, such as the
// project's main branch not following its upstream: the item starts from
// the local branch.
function warnCreation(warnings: string[] | undefined) {
  if (warnings?.length) toast.warning('Created with warnings', { description: warnings.join('\n'), duration: 15_000 })
}
