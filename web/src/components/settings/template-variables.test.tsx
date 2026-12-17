import { useState } from 'react'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'
import { TemplateVariables, validVariables, variableMap, variableRows } from './template-variables'

afterEach(cleanup)

it('preserves custom variable names and literal values', () => {
  const values = { 'team.name': '{{untouched}}', 'report-day': '' }
  expect(variableMap(variableRows(values))).toEqual(values)
  expect(validVariables(variableRows(values))).toBe(true)
})

it('rejects duplicate, blank and trusted context names', () => {
  for (const name of ['', ' ', ' repo ', 'repo', 'date', 'time', 'datetime', 'weekday', 'item.id', 'target.title']) {
    expect(validVariables([{ name, value: '' }])).toBe(false)
  }
  expect(validVariables([{ name: 'team', value: 'a' }, { name: 'team', value: 'b' }])).toBe(false)
  expect(validVariables([])).toBe(true)
})

it('adds, edits and removes variable rows', () => {
  function Form() {
    const [rows, setRows] = useState(variableRows())
    return <TemplateVariables rows={rows} onChange={setRows} />
  }
  render(<Form />)
  fireEvent.click(screen.getByRole('button', { name: 'Add variable' }))
  expect(screen.getByRole('alert')).toBeTruthy()
  fireEvent.change(screen.getByLabelText('Variable 1 name'), { target: { value: 'team' } })
  fireEvent.change(screen.getByLabelText('Variable 1 value'), { target: { value: 'infra' } })
  expect(screen.queryByRole('alert')).toBeNull()
  expect((screen.getByLabelText('Variable 1 value') as HTMLInputElement).value).toBe('infra')
  fireEvent.click(screen.getByRole('button', { name: 'Remove variable 1' }))
  expect(screen.queryByLabelText('Variable 1 name')).toBeNull()
})
