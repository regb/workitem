import { useState, type FormEvent } from 'react'
import { Link } from '@tanstack/react-router'
import { PencilIcon, PlayIcon, PlusIcon, Trash2Icon } from 'lucide-react'
import { useConfirm } from '@/components/confirm'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { timestampDate, timestampFromDate, type Timestamp } from '@bufbuild/protobuf/wkt'
import type { Schedule } from '@/gen/wi/core/v1/schedules_pb'
import { rpcMessage, schedules } from '@/lib/rpc'
import { TemplateInputs } from './template-inputs'
import { TemplateVariables, validVariables, variableMap, variableRows } from './template-variables'
import { keys, queryClient, usePromptTemplates, useRepositories, useSchedules } from '@/lib/queries'

// when shows a schedule time in the browser's locale.
export const when = (at?: string | Timestamp) => (at ? (typeof at === 'string' ? new Date(at) : timestampDate(at)).toLocaleString(undefined, { weekday: 'short', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '')

// ScheduleEdit is a schedule as the form saves it, with the revision the
// change is fenced on; the daemon sets the rest.
export type ScheduleEdit = { id: string; revision?: number; repositoryId: string; cron: string; runAt?: Timestamp; timeZone: string; template: { name: string; inline: string; variables: Record<string, string> }; maxOpen: number; enabled: boolean }

// editOf is what of a saved schedule an edit sends back.
const editOf = (schedule: Schedule): ScheduleEdit => ({
  id: schedule.id,
  revision: schedule.revision,
  repositoryId: schedule.repositoryId,
  cron: schedule.cron,
  runAt: schedule.runAt,
  timeZone: schedule.timeZone,
  template: { name: schedule.template?.name ?? '', inline: schedule.template?.inline ?? '', variables: schedule.template?.variables ?? {} },
  maxOpen: schedule.maxOpen,
  enabled: schedule.enabled,
})

// localInput writes a time as a datetime-local field shows it: the
// browser's own time zone, to the minute.
export const localInput = (at: Date) => {
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${at.getFullYear()}-${pad(at.getMonth() + 1)}-${pad(at.getDate())}T${pad(at.getHours())}:${pad(at.getMinutes())}`
}

// presets are quick one-off times, as for a reminder.
const presets = (now = new Date()) => {
  const hour = new Date(now.getTime() + 60 * 60 * 1000)
  const tomorrow = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 9, 0)
  return [
    { label: 'In 1 hour', at: hour },
    { label: 'Tomorrow 09:00', at: tomorrow },
  ]
}

// ScheduleSettings lists the schedules the daemon keeps, the same list as
// wi schedule, and adds, edits, toggles, runs and removes them.
export function ScheduleSettings() {
  const { data, error } = useSchedules()
  const repositories = useRepositories().data ?? []
  const confirm = useConfirm()
  const [editing, setEditing] = useState<string | null>(null)
  const [failure, setFailure] = useState('')
  const [notice, setNotice] = useState<{ item: string } | null>(null)
  if (error) return <p className="text-sm text-destructive">{(error as Error).message}</p>
  if (!data) return <p className="text-sm text-muted-foreground">Loading…</p>
  const repositoryName = (id: string) => repositories.find(repository => repository.id === id)?.name ?? id
  const attempt = async (act: () => Promise<unknown>) => {
    setFailure('')
    setNotice(null)
    try {
      await act()
      await queryClient.invalidateQueries({ queryKey: keys.schedules })
      return true
    } catch (problem) {
      setFailure(rpcMessage(problem))
      return false
    }
  }
  const save = async (schedule: ScheduleEdit) => {
    const { revision, ...value } = schedule
    const ok = await attempt(() => schedules.putSchedule({ schedule: value, expectedRevision: revision ?? 0 }))
    if (ok) setEditing(null)
    return ok
  }
  const run = (schedule: Schedule) =>
    attempt(async () => {
      const out = await schedules.runSchedule({ id: schedule.id })
      void queryClient.invalidateQueries({ queryKey: keys.list })
      setNotice({ item: out.itemId })
    })
  const remove = async (schedule: Schedule) => {
    const ok = await confirm({ title: 'Remove this schedule?', description: 'It stops firing. Items it already started are unaffected.', action: 'Remove' })
    if (ok) await attempt(() => schedules.deleteSchedule({ id: schedule.id }))
  }
  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm text-muted-foreground">
        A schedule starts a new item in a repository on a cron schedule, or once at a time you choose, such as a reminder, as if you had sent its prompt from the dashboard. Each run is an ordinary item with its own agent. A one-off turns itself off once it ran.
      </p>
      {failure && (
        <p role="alert" className="text-sm whitespace-pre-wrap text-destructive">
          {failure}
        </p>
      )}
      {notice && (
        <p role="status" className="text-sm text-muted-foreground">
          Started{' '}
          <Link to="/items/$id" params={{ id: notice.item }} className="text-sky-300 hover:underline">
            a new item
          </Link>
          .
        </p>
      )}
      {data.length ? (
        <ul className="divide-y rounded-lg border">
          {data.map(schedule => (
            <li key={schedule.id} className="flex flex-col gap-3 px-4 py-3" data-schedule={schedule.id}>
              {editing === schedule.id ? (
                <ScheduleForm schedule={schedule} onCancel={() => setEditing(null)} onSave={save} />
              ) : (
                <div className="flex items-start gap-3">
                  <Switch
                    checked={schedule.enabled}
                    onCheckedChange={enabled => void save({ ...editOf(schedule), enabled })}
                    aria-label={schedule.enabled ? 'Disable schedule' : 'Enable schedule'}
                    className="mt-0.5"
                  />
                  <div className="flex min-w-0 flex-1 flex-col gap-1">
                    <span className="flex flex-wrap items-center gap-2">
                      <span className="font-medium">{schedule.template?.name || 'Inline template'}</span>
                      <Badge variant="outline" className={schedule.runAt ? undefined : 'font-mono'}>
                        {schedule.runAt ? `Once · ${when(schedule.runAt)}` : schedule.cron}
                        {schedule.timeZone && ` (${schedule.timeZone})`}
                      </Badge>
                      <span className="text-xs text-muted-foreground">
                        {repositoryName(schedule.repositoryId)}
                      </span>
                    </span>
                    <p className="line-clamp-2 text-sm whitespace-pre-wrap text-muted-foreground">{schedule.template?.inline}</p>
                    <span className="flex flex-wrap gap-x-4 gap-y-0.5 text-xs text-muted-foreground">
                      <span>{schedule.enabled ? `Next: ${when(schedule.nextRunAt) || 'never'}` : schedule.runAt && schedule.lastRunAt ? 'Done' : 'Disabled'}</span>
                      {schedule.lastRunAt && (
                        <span>
                          Last: {when(schedule.lastRunAt)}
                          {schedule.lastItemId && (
                            <>
                              {' · '}
                              <Link to="/items/$id" params={{ id: schedule.lastItemId }} className="text-sky-300 hover:underline">
                                item
                              </Link>
                            </>
                          )}
                        </span>
                      )}
                    </span>
                    {schedule.lastError && <span className="text-xs text-destructive">Last run failed: {schedule.lastError}</span>}
                    {schedule.lastSkip && <span className="text-xs text-muted-foreground">Last run {schedule.lastSkip}</span>}
                  </div>
                  <div className="flex shrink-0 items-center gap-1">
                    <Button variant="ghost" size="icon-sm" aria-label="Run now" title="Run now" onClick={() => void run(schedule)}>
                      <PlayIcon />
                    </Button>
                    <Button variant="ghost" size="icon-sm" aria-label="Edit schedule" title="Edit" onClick={() => setEditing(schedule.id ?? null)}>
                      <PencilIcon />
                    </Button>
                    <Button variant="ghost" size="icon-sm" aria-label="Remove schedule" title="Remove" onClick={() => void remove(schedule)}>
                      <Trash2Icon />
                    </Button>
                  </div>
                </div>
              )}
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-sm text-muted-foreground">No schedules.</p>
      )}
      {editing === '' ? (
        <div className="rounded-lg border px-4 py-3">
          <ScheduleForm onCancel={() => setEditing(null)} onSave={save} />
        </div>
      ) : (
        <Button variant="outline" size="sm" className="w-fit" onClick={() => setEditing('')}>
          <PlusIcon /> Add schedule
        </Button>
      )}
    </div>
  )
}

// ScheduleForm adds a schedule, or edits one.
export function ScheduleForm({ schedule, onSave, onCancel }: { schedule?: Schedule; onSave: (schedule: ScheduleEdit) => Promise<boolean>; onCancel: () => void }) {
  const repositories = useRepositories().data ?? []
  const [repository, setRepository] = useState(schedule?.repositoryId ?? (repositories.length === 1 ? repositories[0].id : ''))
  const [cron, setCron] = useState(schedule?.cron ?? '')
  // A schedule repeats on its cron expression, or runs once at a time,
  // picked in the browser's time zone.
  const [once, setOnce] = useState(!!schedule?.runAt)
  const [runAt, setRunAt] = useState(schedule?.runAt ? localInput(timestampDate(schedule.runAt)) : '')
  const [timeZone, setTimeZone] = useState(schedule?.timeZone ?? '')
  const [named, setNamed] = useState(!!schedule?.template?.name)
  const [name, setName] = useState(schedule?.template?.name ?? '')
  const [inline, setInline] = useState(schedule?.template?.inline ?? '')
  const [variables, setVariables] = useState(() => variableRows(schedule?.template?.variables))
  const templates = usePromptTemplates(repository)
  const [enabled, setEnabled] = useState(schedule?.enabled ?? true)
  const [maxOpen, setMaxOpen] = useState(schedule?.maxOpen ? String(schedule.maxOpen) : '')
  const [saving, setSaving] = useState(false)
  const initialRunAt = schedule?.runAt ? localInput(timestampDate(schedule.runAt)) : ''
  const ready = !!repository && (once ? !!runAt : !!cron.trim()) && (named ? !!name : !!inline.trim()) && validVariables(variables)
  const submit = async (event: FormEvent) => {
    event.preventDefault()
    setSaving(true)
    const timing = once ? { cron: '', runAt: timestampFromDate(new Date(runAt)) } : { cron: cron.trim(), runAt: undefined }
    // A one-off given a time runs at it, even one that already ran.
    await onSave({ id: schedule?.id ?? '', revision: schedule?.revision, repositoryId: repository, ...timing, timeZone: timeZone.trim(), template: { name: named ? name : '', inline: named ? '' : inline, variables: variableMap(variables) }, maxOpen: Math.max(0, Math.floor(Number(maxOpen) || 0)), enabled: once && !schedule?.enabled && runAt !== initialRunAt ? true : enabled })
    setSaving(false)
  }
  return (
    <form onSubmit={submit} className="flex flex-col gap-3" aria-label={schedule ? 'Edit schedule' : 'Add schedule'}>
      <div className="grid gap-3 sm:grid-cols-3">
        <label className="flex flex-col gap-1 text-sm">
          Repository
          <Select value={repository} onValueChange={setRepository} disabled={saving}>
            <SelectTrigger aria-label="Repository">
              <SelectValue placeholder="Choose a repository" />
            </SelectTrigger>
            <SelectContent>
              {repositories.map(entry => (
                <SelectItem key={entry.id} value={entry.id}>
                  {entry.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </label>
        <div className="flex flex-col gap-1 text-sm">
          <span className="flex items-center justify-between gap-2">
            Runs
            <Select value={once ? 'once' : 'repeat'} onValueChange={value => setOnce(value === 'once')} disabled={saving}>
              <SelectTrigger size="sm" className="h-6 text-xs" aria-label="Runs">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="repeat">Repeatedly</SelectItem>
                <SelectItem value="once">Once</SelectItem>
              </SelectContent>
            </Select>
          </span>
          {once ? (
            <Input type="datetime-local" value={runAt} onChange={event => setRunAt(event.target.value)} aria-label="Run at" disabled={saving} />
          ) : (
            <Input value={cron} onChange={event => setCron(event.target.value)} placeholder="0 9 * * 1-5" aria-label="Cron expression" className="font-mono" disabled={saving} />
          )}
          {once && (
            <span className="flex gap-1">
              {presets().map(preset => (
                <Button key={preset.label} type="button" variant="outline" size="xs" onClick={() => setRunAt(localInput(preset.at))} disabled={saving}>
                  {preset.label}
                </Button>
              ))}
            </span>
          )}
        </div>
      </div>
      <label className="flex flex-col gap-1 text-sm sm:w-1/3">
        Time zone
        <Input value={timeZone} onChange={event => setTimeZone(event.target.value)} placeholder={`The daemon's, or e.g. ${Intl.DateTimeFormat().resolvedOptions().timeZone}`} aria-label="Time zone" disabled={saving} />
      </label>
      <p className="-mt-1 text-xs text-muted-foreground">
        {once ? (
          <>Once: at the time above, in this browser&apos;s time zone. It runs late if the daemon was down then, and turns itself off once it ran. The time zone above is what {'{{date}}'} and {'{{time}}'} are written in.</>
        ) : (
          <>
            Cron: minute hour day-of-month month day-of-week, in the time zone above (an IANA name; empty is the daemon&apos;s), or @daily, @hourly. <span className="font-mono">0 9 * * 1-5</span> is 09:00 on weekdays.
          </>
        )}
      </p>
      <label className="flex flex-col gap-1 text-sm">
        Template source
        <Select value={named ? 'named' : 'inline'} onValueChange={value => setNamed(value === 'named')} disabled={saving}>
          <SelectTrigger aria-label="Template source"><SelectValue /></SelectTrigger>
          <SelectContent><SelectItem value="inline">Inline Markdown</SelectItem><SelectItem value="named">Named template</SelectItem></SelectContent>
        </Select>
      </label>
      {named ? <label className="flex flex-col gap-1 text-sm">
        Named template
        <Select value={name} onValueChange={setName} disabled={saving}>
          <SelectTrigger aria-label="Named template"><SelectValue placeholder="Choose a template" /></SelectTrigger>
          <SelectContent>
            {name && !templates.data?.some(template => template.name === name) && <SelectItem value={name}>{name} (unavailable)</SelectItem>}
            {templates.data?.map(template => <SelectItem key={template.name} value={template.name}>{template.name}{template.repositoryId ? ' · Repository' : ' · Global'}</SelectItem>)}
          </SelectContent>
        </Select>
      </label> : <label className="flex flex-col gap-1 text-sm">
        Template Markdown
        <Textarea value={inline} onChange={event => setInline(event.target.value)} rows={8} aria-label="Template Markdown" placeholder="Markdown with optional YAML frontmatter" disabled={saving} className="font-mono" />
      </label>}
      {named && templates.error && <p role="alert" className="text-sm text-destructive">{rpcMessage(templates.error)}</p>}
      {named && (() => {
        const chosen = templates.data?.find(template => template.name === name)
        return chosen ? <TemplateInputs template={chosen} /> : null
      })()}
      <p className="-mt-1 text-xs text-muted-foreground">Set title, agent, model, reasoning and labels in YAML frontmatter. Templates may use {'{{repo}}'}, {'{{date}}'}, {'{{time}}'}, {'{{datetime}}'}, {'{{weekday}}'} and the custom variables below.</p>
      <TemplateVariables rows={variables} onChange={setVariables} disabled={saving} />
      {!once && (
        <label className="flex flex-col gap-1 text-sm sm:w-1/3">
          At most open runs
          <Input type="number" min={0} max={100} value={maxOpen} onChange={event => setMaxOpen(event.target.value)} placeholder="No limit" aria-label="At most open runs" disabled={saving} />
          <span className="text-xs text-muted-foreground">A firing is skipped while this many of its runs are still open. Run now ignores it.</span>
        </label>
      )}
      <div className="flex items-center justify-between gap-2">
        <label className="flex items-center gap-2 text-sm">
          <Switch checked={enabled} onCheckedChange={setEnabled} aria-label="Enabled" disabled={saving} />
          Enabled
        </label>
        <div className="flex gap-2">
          <Button type="button" variant="ghost" size="sm" onClick={onCancel} disabled={saving}>
            Cancel
          </Button>
          <Button type="submit" size="sm" disabled={saving || !ready}>
            {saving ? 'Saving…' : 'Save'}
          </Button>
        </div>
      </div>
    </form>
  )
}
