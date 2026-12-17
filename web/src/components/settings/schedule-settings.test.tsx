import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { create } from '@bufbuild/protobuf'
import { timestampFromDate } from '@bufbuild/protobuf/wkt'
import { ScheduleSchema } from '@/gen/wi/core/v1/schedules_pb'
import { ScheduleSettings } from './schedule-settings'

Element.prototype.scrollIntoView ??= () => {}
Element.prototype.hasPointerCapture ??= () => false
Element.prototype.releasePointerCapture ??= () => {}

const calls: Array<{ method: string; request: unknown }> = []
const schedule = create(ScheduleSchema, {
  id: 'schedule', revision: 3, repositoryId: 'repo', cron: '0 9 * * 1-5',
  template: { inline: '---\nagent: claude\nlabels: [ci]\n---\nTriage CI failures', variables: { team: 'infra' } },
  enabled: true, nextRunAt: timestampFromDate(new Date('2026-11-20T08:00:00Z')),
})
vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  schedules: new Proxy({}, { get: (_, method: string) => async (request: unknown) => {
    calls.push({ method, request })
    return method === 'runSchedule' ? { itemId: 'new-item' } : {}
  } }),
}))
vi.mock('@/lib/queries', async original => ({
  ...(await original<object>()),
  useSchedules: () => ({ data: [schedule] }),
  useRepositories: () => ({ data: [{ id: 'repo', name: 'workitem' }] }),
  usePromptTemplates: () => ({ data: [{ name: 'daily', repositoryId: 'repo' }, { name: 'global', repositoryId: '' }] }),
}))
vi.mock('@tanstack/react-router', () => ({ Link: ({ children }: { children: unknown }) => children }))
vi.mock('@/components/confirm', () => ({ useConfirm: () => async () => true }))

beforeEach(() => { calls.length = 0 })
afterEach(() => { cleanup(); vi.restoreAllMocks() })

const add = () => fireEvent.click(screen.getByRole('button', { name: /Add schedule/ }))
const fill = () => {
  fireEvent.change(screen.getByLabelText('Cron expression'), { target: { value: ' @daily ' } })
  fireEvent.change(screen.getByLabelText('Template Markdown'), { target: { value: 'Summarize yesterday for {{repo}}' } })
}

describe('ScheduleSettings', () => {
  it('toggles a schedule without losing its template or variables', async () => {
    render(<ScheduleSettings />)
    expect(screen.getByText('Inline template')).toBeTruthy()
    expect(screen.getByText('workitem')).toBeTruthy()
    fireEvent.click(screen.getByRole('switch', { name: 'Disable schedule' }))
    await waitFor(() => expect(calls).toEqual([{ method: 'putSchedule', request: {
      schedule: { id: schedule.id, repositoryId: 'repo', cron: schedule.cron, timeZone: '', template: { name: '', inline: schedule.template!.inline, variables: { team: 'infra' } }, maxOpen: 0, enabled: false }, expectedRevision: 3,
    } }]))
  })

  it('runs and removes a schedule', async () => {
    render(<ScheduleSettings />)
    fireEvent.click(screen.getByRole('button', { name: 'Run now' }))
    await waitFor(() => expect(screen.getByRole('status').textContent).toContain('Started a new item'))
    fireEvent.click(screen.getByRole('button', { name: 'Remove schedule' }))
    await waitFor(() => expect(calls).toEqual([{ method: 'runSchedule', request: { id: schedule.id } }, { method: 'deleteSchedule', request: { id: schedule.id } }]))
  })

  it('adds inline Markdown and variables, with no separate agent, title or labels', async () => {
    render(<ScheduleSettings />)
    add()
    const save = screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement
    expect(save.disabled).toBe(true)
    fill()
    for (const field of ['Title', 'Prompt', 'Agent', 'Labels']) expect(screen.queryByLabelText(field)).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Add variable' }))
    expect(save.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('Variable 1 name'), { target: { value: 'team' } })
    fireEvent.change(screen.getByLabelText('Variable 1 value'), { target: { value: '{{literal}}' } })
    fireEvent.click(save)
    await waitFor(() => expect(calls).toEqual([{ method: 'putSchedule', request: {
      schedule: { id: '', repositoryId: 'repo', cron: '@daily', timeZone: '', template: { name: '', inline: 'Summarize yesterday for {{repo}}', variables: { team: '{{literal}}' } }, maxOpen: 0, enabled: true }, expectedRevision: 0,
    } }]))
  })

  it('chooses a repository-scoped named template instead of inline Markdown', async () => {
    render(<ScheduleSettings />)
    add(); fill()
    fireEvent.click(screen.getByRole('combobox', { name: 'Template source' }))
    fireEvent.click(await screen.findByRole('option', { name: 'Named template' }))
    expect(screen.queryByLabelText('Template Markdown')).toBeNull()
    fireEvent.click(screen.getByRole('combobox', { name: 'Named template' }))
    fireEvent.click(await screen.findByRole('option', { name: 'daily · Repository' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls[0]).toEqual({ method: 'putSchedule', request: expect.objectContaining({ schedule: expect.objectContaining({ template: { name: 'daily', inline: '', variables: {} } }) }) }))
  })

  it('preserves template Markdown and existing variables on edit', async () => {
    render(<ScheduleSettings />)
    fireEvent.click(screen.getByRole('button', { name: 'Edit schedule' }))
    expect((screen.getByLabelText('Template Markdown') as HTMLTextAreaElement).value).toBe(schedule.template!.inline)
    expect((screen.getByLabelText('Variable 1 value') as HTMLInputElement).value).toBe('infra')
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls[0]).toEqual({ method: 'putSchedule', request: expect.objectContaining({ expectedRevision: 3, schedule: expect.objectContaining({ template: { name: '', inline: schedule.template!.inline, variables: { team: 'infra' } } }) }) }))
  })

  it('saves at most open runs', async () => {
    render(<ScheduleSettings />)
    add(); fill()
    fireEvent.change(screen.getByLabelText('At most open runs'), { target: { value: '1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls[0]).toEqual({ method: 'putSchedule', request: expect.objectContaining({ schedule: expect.objectContaining({ maxOpen: 1 }) }) }))
  })
})

describe('one-off schedules', () => {
  it('adds a one-off from a preset, saving a time and no cron expression', async () => {
    render(<ScheduleSettings />)
    add()
    fireEvent.click(screen.getByRole('combobox', { name: 'Runs' }))
    fireEvent.click(await screen.findByRole('option', { name: 'Once' }))
    expect(screen.queryByLabelText('Cron expression')).toBeNull()
    const before = Date.now()
    fireEvent.click(screen.getByRole('button', { name: 'In 1 hour' }))
    fireEvent.change(screen.getByLabelText('Template Markdown'), { target: { value: 'Remind me to check the deploy' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls).toHaveLength(1))
    const saved = (calls[0].request as { schedule: { cron: string; runAt: { seconds: bigint } } }).schedule
    expect(saved.cron).toBe('')
    const at = Number(saved.runAt.seconds) * 1000
    expect(at).toBeGreaterThan(before + 58 * 60 * 1000)
    expect(at).toBeLessThan(before + 61 * 60 * 1000)
  })

  it('shows a one-off by its time', async () => {
    const queries = await import('@/lib/queries')
    const once = create(ScheduleSchema, { ...schedule, cron: '', runAt: timestampFromDate(new Date('2026-12-01T08:00:00Z')) })
    vi.spyOn(queries, 'useSchedules').mockReturnValue({ data: [once] } as ReturnType<typeof queries.useSchedules>)
    render(<ScheduleSettings />)
    expect(screen.getByText(/^Once · /)).toBeTruthy()
  })
})
