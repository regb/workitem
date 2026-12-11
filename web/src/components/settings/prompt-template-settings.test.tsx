import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { create } from '@bufbuild/protobuf'
import { PromptTemplateSchema } from '@/gen/wi/core/v1/prompt_templates_pb'
import { PromptTemplateSettings } from './prompt-template-settings'

const state = vi.hoisted(() => ({ calls: [] as Array<{ method: string; request: unknown }>, repository: '', failure: '' }))
vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  promptTemplates: new Proxy({}, { get: (_, method: string) => async (request: unknown) => {
    state.calls.push({ method, request })
    if (state.failure) throw new Error(state.failure)
    return {}
  } }),
}))
vi.mock('@/lib/queries', async original => ({
  ...(await original<object>()),
  usePromptTemplates: (repository: string) => {
    state.repository = repository
    return { data: [
      create(PromptTemplateSchema, { name: 'review', revision: 4, content: '---\nagent: pi\n---\nReview {{repo}}', description: 'Review a change', includes: ['review-method'], inputs: [{ name: 'pr', description: 'Pull request number', required: true }, { name: 'focus', default: 'correctness', declaredIn: 'review-method' }] }),
      ...(repository ? [create(PromptTemplateSchema, { name: 'triage', repositoryId: repository, revision: 2, content: 'Triage failures' })] : []),
    ] }
  },
}))
vi.mock('@/components/confirm', () => ({ useConfirm: () => async () => true }))

beforeEach(() => { state.calls.length = 0; state.failure = '' })
afterEach(cleanup)

it('shows the original Markdown including frontmatter', () => {
  render(<PromptTemplateSettings />)
  expect(state.repository).toBe('')
  fireEvent.click(screen.getByRole('button', { name: 'Show review' }))
  expect(screen.getByText('---\nagent: pi\n---\nReview {{repo}}', { normalizer: text => text })).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: 'Hide review' }))
  expect(screen.queryByText('---\nagent: pi\n---\nReview {{repo}}', { normalizer: text => text })).toBeNull()
})

it('creates a global template', async () => {
  render(<PromptTemplateSettings />)
  fireEvent.click(screen.getByRole('button', { name: 'Add template' }))
  fireEvent.change(screen.getByLabelText('Name'), { target: { value: ' daily ' } })
  fireEvent.change(screen.getByLabelText('Template Markdown'), { target: { value: 'Summarize {{repo}}' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save template' }))
  await waitFor(() => expect(state.calls).toEqual([{ method: 'putPromptTemplate', request: { template: { name: 'daily', repositoryId: '', content: 'Summarize {{repo}}' }, expectedRevision: 0 } }]))
})

it('edits and removes a global template with its revision', async () => {
  render(<PromptTemplateSettings />)
  fireEvent.click(screen.getByRole('button', { name: 'Edit review' }))
  expect((screen.getByLabelText('Name') as HTMLInputElement).disabled).toBe(true)
  fireEvent.change(screen.getByLabelText('Template Markdown'), { target: { value: 'Review carefully' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save template' }))
  await waitFor(() => expect(state.calls[0]).toEqual({ method: 'putPromptTemplate', request: { template: { name: 'review', repositoryId: '', content: 'Review carefully' }, expectedRevision: 4 } }))
  fireEvent.click(screen.getByRole('button', { name: 'Remove review' }))
  await waitFor(() => expect(state.calls[1]).toEqual({ method: 'deletePromptTemplate', request: { name: 'review', repositoryId: '', expectedRevision: 4 } }))
})

it('shows inherited globals read-only and creates a repository override', async () => {
  render(<PromptTemplateSettings repositoryId="repo" />)
  expect(state.repository).toBe('repo')
  expect(screen.getByText('Global')).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Remove review' })).toBeNull()
  expect(screen.queryByRole('button', { name: 'Edit review' })).toBeNull()
  fireEvent.click(screen.getByRole('button', { name: 'Override review' }))
  expect((screen.getByLabelText('Template Markdown') as HTMLTextAreaElement).value).toBe('---\nagent: pi\n---\nReview {{repo}}')
  fireEvent.click(screen.getByRole('button', { name: 'Save template' }))
  await waitFor(() => expect(state.calls[0]).toEqual({ method: 'putPromptTemplate', request: { template: { name: 'review', repositoryId: 'repo', content: '---\nagent: pi\n---\nReview {{repo}}' }, expectedRevision: 0 } }))
})

it('edits and removes only the repository template in repository settings', async () => {
  render(<PromptTemplateSettings repositoryId="repo" />)
  fireEvent.click(screen.getByRole('button', { name: 'Edit triage' }))
  fireEvent.click(screen.getByRole('button', { name: 'Save template' }))
  await waitFor(() => expect(state.calls[0]).toEqual({ method: 'putPromptTemplate', request: { template: { name: 'triage', repositoryId: 'repo', content: 'Triage failures' }, expectedRevision: 2 } }))
  fireEvent.click(screen.getByRole('button', { name: 'Remove triage' }))
  await waitFor(() => expect(state.calls[1]).toEqual({ method: 'deletePromptTemplate', request: { name: 'triage', repositoryId: 'repo', expectedRevision: 2 } }))
})

it('keeps a failed edit and reports the daemon error', async () => {
  state.failure = 'template revision changed'
  render(<PromptTemplateSettings />)
  fireEvent.click(screen.getByRole('button', { name: 'Edit review' }))
  fireEvent.click(screen.getByRole('button', { name: 'Save template' }))
  await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('template revision changed'))
  expect(screen.getByLabelText('Template Markdown')).toBeTruthy()
})

// A template says what it needs: its inputs, required or with a default,
// those of templates it includes, and what it includes.
it('shows a template\'s description, inputs and includes', () => {
  render(<PromptTemplateSettings />)
  expect(screen.getByText('Review a change')).toBeTruthy()
  const inputs = screen.getByLabelText('Inputs of review')
  expect(inputs.textContent).toContain('pr required · Pull request number')
  expect(inputs.textContent).toContain('focus default “correctness” · from review-method')
  expect(inputs.textContent).toContain('Includes review-method')
})
