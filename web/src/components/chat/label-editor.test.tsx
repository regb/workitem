import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { LabelEditor } from './label-editor'

Element.prototype.scrollIntoView ??= () => {}

const edits = vi.hoisted(() => [] as unknown[])
vi.mock('@/lib/actions', () => ({
  editLabels: async (id: string, change: unknown) => {
    edits.push([id, change])
    return true
  },
}))
vi.mock('@/lib/queries', () => ({
  useWorkList: () => ({ data: { display_sections: [{ name: 'A', items: [{ labels: ['backend', 'bug'] }, { labels: ['backend', 'web'] }] }], projects: [], warnings: [] } }),
}))

afterEach(() => {
  cleanup()
  edits.length = 0
})

it('lists labels in use on focus, narrows as you type, and adds the pick', async () => {
  render(<LabelEditor itemId="i1" labels={['web']} />)
  const field = screen.getByRole('combobox', { name: 'Add a label' })
  fireEvent.focus(field)
  expect(screen.getAllByRole('option').map(option => option.textContent)).toEqual(['backend', 'bug'])
  fireEvent.change(field, { target: { value: 'bu' } })
  expect(screen.getAllByRole('option').map(option => option.textContent?.trim())).toEqual(['bug', 'Create bu'])
  fireEvent.keyDown(field, { key: 'Enter' })
  await waitFor(() => expect(edits).toEqual([['i1', { add: ['bug'], remove: [] }]]))
})

it('creates a new label from what was typed', async () => {
  render(<LabelEditor itemId="i1" labels={[]} />)
  const field = screen.getByRole('combobox', { name: 'Add a label' })
  fireEvent.focus(field)
  fireEvent.change(field, { target: { value: 'Needs Review' } })
  fireEvent.click(screen.getByRole('option', { name: /Create needs-review/ }).querySelector('button')!)
  await waitFor(() => expect(edits).toEqual([['i1', { add: ['needs-review'], remove: [] }]]))
})

it('removes a label', async () => {
  render(<LabelEditor itemId="i1" labels={['web', 'bug']} />)
  fireEvent.click(screen.getByRole('button', { name: 'Remove label bug' }))
  await waitFor(() => expect(edits).toEqual([['i1', { add: [], remove: ['bug'] }]]))
})

it('says what a label may hold', () => {
  render(<LabelEditor itemId="i1" labels={[]} />)
  const field = screen.getByRole('combobox', { name: 'Add a label' })
  fireEvent.focus(field)
  fireEvent.change(field, { target: { value: 'bad!' } })
  expect(screen.getByText(/Labels use letters/)).toBeTruthy()
})
