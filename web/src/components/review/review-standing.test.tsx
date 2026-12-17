import { afterEach, expect, it } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ReviewBadge, reviewSummary, reviewTone } from './review-standing'

afterEach(cleanup)

const names = new Map([['user:ana', 'ana'], ['item:r', 'Review auth']])

it('says who approved, on which revision, and whether it is outdated', () => {
  const review = { revision: 'r4', current: true, approved_by: ['item:r', 'user:ana'], changes_requested_by: [] }
  expect(reviewSummary(review, names)).toBe('Approved by Review auth, ana on r4')
  expect(reviewTone(review).label).toBe('Approved')
  const mixed = { ...review, changes_requested_by: ['user:bo'], carried_from: 'r3' }
  expect(reviewSummary(mixed, names)).toBe('Approved by Review auth, ana; changes requested by user:bo on r4 (given on r3, carried across a rebase)')
  expect(reviewTone(mixed).label).toBe('Changes requested')
  const old = { ...review, current: false }
  expect(reviewSummary(old, names)).toBe('Approved by Review auth, ana on r4. The item changed since.')
  expect(reviewTone(old).label).toBe('Review outdated')
})

it('names user reviewers in the badge', () => {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ReviewBadge review={{ revision: 'r2', current: true, approved_by: ['user:ana'], changes_requested_by: [] }} />
    </QueryClientProvider>,
  )
  expect(screen.getByLabelText('Approved by ana on r2').textContent).toContain('ana')
})
