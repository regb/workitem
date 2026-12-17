import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ProfilePicker, ProjectPicker } from './pickers'
import type { AgentProfile } from '@/gen/wi/core/v1/profiles_pb'
import type { Project } from '@/lib/views'

afterEach(cleanup)

// cmdk measures its list; jsdom has neither of these.
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver
Element.prototype.scrollIntoView ??= () => {}

const projects = ['albus-peak', 'biskoui', 'inox', 'mach9', 'open3', 'please-fix', 'workitem'].map(name => ({ id: `id-${name}`, name }) as unknown as Project)

describe('ProjectPicker', () => {
  it('lists the repositories with a search, and picks one', () => {
    const onChange = vi.fn()
    render(<ProjectPicker projects={projects} value="id-inox" onChange={onChange} />)
    fireEvent.click(screen.getByRole('button', { name: 'Repository: inox' }))
    const search = screen.getByPlaceholderText('Search repositories')
    fireEvent.change(search, { target: { value: 'work' } })
    expect(screen.queryByText('biskoui')).toBeNull()
    fireEvent.click(screen.getByText('workitem'))
    expect(onChange).toHaveBeenCalledWith('id-workitem')
  })
})

describe('ProfilePicker', () => {
  const profiles = [
    { name: 'claude', driver: 'claude', label: '' },
    { name: 'claude-second', driver: 'claude', label: 'Claude (second)' },
  ] as unknown as AgentProfile[]

  it('moves the item to another profile, and not to the one it has', () => {
    const onChange = vi.fn()
    render(<ProfilePicker profiles={profiles} value="claude" onChange={onChange} />)
    fireEvent.click(screen.getByRole('button', { name: 'Agent: claude' }))
    fireEvent.click(screen.getByRole('radio', { name: /^claude/ }))
    expect(onChange).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Agent: claude' }))
    fireEvent.click(screen.getByRole('radio', { name: /Claude \(second\)/ }))
    expect(onChange).toHaveBeenCalledWith('claude-second')
  })

  it('is disabled while the agent runs', () => {
    render(<ProfilePicker profiles={profiles} value="claude" onChange={vi.fn()} disabled />)
    expect((screen.getByRole('button', { name: 'Agent: claude' }) as HTMLButtonElement).disabled).toBe(true)
  })
})
