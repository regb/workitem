import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { MermaidDiagram } from './mermaid-diagram'

const settings = vi.hoisted(() => [] as unknown[])
vi.mock('mermaid', () => ({
  default: {
    initialize: (options: unknown) => settings.push(options),
    render: async (_id: string, source: string) => {
      if (source.includes('broken')) throw new Error('Parse error')
      return { svg: '<svg data-testid="diagram"><text>A to B</text></svg>' }
    },
  },
}))
vi.mock('./code', () => ({ Code: ({ value, actions }: { value: string; actions?: React.ReactNode }) => <pre>{value}{actions}</pre> }))

afterEach(cleanup)

it('draws a diagram under strict security, with its source a click away', async () => {
  render(<MermaidDiagram value={'flowchart TD\n  A --> B'} />)
  expect(screen.getByText(/A --> B/)).toBeTruthy()
  await waitFor(() => expect(screen.getByTestId('diagram')).toBeTruthy())
  expect(settings).toEqual([expect.objectContaining({ securityLevel: 'strict', startOnLoad: false })])
  fireEvent.click(screen.getByRole('button', { name: 'Source' }))
  expect(screen.getByText(/A --> B/)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: 'Diagram' }))
  expect(screen.getByTestId('diagram')).toBeTruthy()
})

it('shows the source of a diagram it cannot draw', async () => {
  render(<MermaidDiagram value="broken diagram" />)
  await waitFor(() => expect(screen.getByText(/could not be drawn/)).toBeTruthy())
  expect(screen.getByText('broken diagram')).toBeTruthy()
})
