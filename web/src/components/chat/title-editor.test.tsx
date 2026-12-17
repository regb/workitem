import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { TitleEditor } from './title-editor'

const renames = vi.hoisted(() => [] as unknown[])
vi.mock('@/lib/actions', () => ({
  renameItem: async (...args: unknown[]) => {
    renames.push(args)
    return true
  },
}))

afterEach(() => {
  cleanup()
  renames.length = 0
})

const edit = () => {
  fireEvent.click(screen.getByRole('button', { name: 'Edit title' }))
  return screen.getByRole('textbox', { name: 'Title' }) as HTMLInputElement
}

it('saves a new title with Enter, trimmed, at the revision it was read at', async () => {
  render(<TitleEditor itemId="i1" title="Old title" revision={7} />)
  const field = edit()
  expect(field.value).toBe('Old title')
  fireEvent.change(field, { target: { value: '  New title ' } })
  fireEvent.keyDown(field, { key: 'Enter' })
  await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
  expect(renames).toEqual([['i1', 'New title', 7]])
})

it('cancels with Escape, and saves nothing empty or unchanged', async () => {
  render(<TitleEditor itemId="i1" title="Old title" revision={7} />)
  let field = edit()
  fireEvent.change(field, { target: { value: 'Something else' } })
  fireEvent.keyDown(field, { key: 'Escape' })
  expect(screen.queryByRole('textbox')).toBeNull()
  field = edit()
  fireEvent.change(field, { target: { value: '   ' } })
  expect((screen.getByRole('button', { name: 'Save title' }) as HTMLButtonElement).disabled).toBe(true)
  fireEvent.keyDown(field, { key: 'Enter' })
  await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
  field = edit()
  fireEvent.blur(field)
  await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
  expect(renames).toEqual([])
})

it('saves a changed title when the field is left, but not for its own cancel', async () => {
  render(<TitleEditor itemId="i1" title="Old title" revision={3} />)
  let field = edit()
  fireEvent.change(field, { target: { value: 'Left behind' } })
  fireEvent.blur(field, { relatedTarget: screen.getByRole('button', { name: 'Cancel' }) })
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
  expect(renames).toEqual([])
  field = edit()
  fireEvent.change(field, { target: { value: 'Left behind' } })
  fireEvent.blur(field)
  await waitFor(() => expect(renames).toEqual([['i1', 'Left behind', 3]]))
})
