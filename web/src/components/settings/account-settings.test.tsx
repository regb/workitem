import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { AccountCredentialKind, AccountSignInMethod, AccountSignInState } from '@/gen/wi/core/v1/accounts_pb'

const signIn = (state: AccountSignInState, extra: object = {}) => ({
  id: 'S1',
  account: 'claude/vm',
  placement: 'box',
  driver: 'claude',
  method: AccountSignInMethod.TOKEN,
  state,
  url: '',
  userCode: '',
  acceptsCode: false,
  message: '',
  version: 0n,
  ...extra,
})

const calls = vi.hoisted(() => ({ answered: [] as string[], started: [] as unknown[], reads: 0 }))

vi.mock('@/lib/rpc', async original => ({
  ...(await original<object>()),
  accounts: {
    listAccounts: async () => ({
      accounts: [
        {
          name: 'chatgpt/me',
          provider: 'chatgpt',
          label: '',
          drivers: ['codex', 'pi'],
          profiles: ['pi'],
          credentials: [{ placement: 'local', driver: 'codex', kind: AccountCredentialKind.NATIVE, secret: '', secretSet: false, loginSet: false, configDir: '', old: false }],
        },
      ],
    }),
    startAccountSignIn: async (request: unknown) => {
      calls.started.push(request)
      return { signIn: signIn(AccountSignInState.STARTING) }
    },
    getAccountSignIn: async () => {
      calls.reads++
      if (calls.answered.length) return { signIn: signIn(AccountSignInState.DONE, { version: 9n }) }
      if (calls.reads > 3) return new Promise(() => {})
      return { signIn: signIn(AccountSignInState.WAITING, { url: 'https://claude.ai/oauth/authorize?x=1', acceptsCode: true, version: 1n }) }
    },
    answerAccountSignIn: async ({ code }: { code: string }) => {
      calls.answered.push(code)
      return { signIn: signIn(AccountSignInState.VERIFYING, { version: 2n }) }
    },
    cancelAccountSignIn: async () => ({ signIn: signIn(AccountSignInState.CANCELLED) }),
  },
}))
vi.mock('@/lib/queries', async original => ({
  ...(await original<object>()),
  usePlacements: () => ({ data: { profiles: [{ name: 'local', isolation: 'none' }, { name: 'box', isolation: 'vm' }] } }),
}))

afterEach(cleanup)

describe('AccountSettings', () => {
  it('lists accounts by who bills, with each harness’s sign-in per placement', async () => {
    const { AccountSettings } = await import('./account-settings')
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AccountSettings />
      </QueryClientProvider>,
    )
    expect(await screen.findByText('its own login where it runs')).toBeTruthy()
    expect(document.querySelector('[data-account="chatgpt/me"]')).toBeTruthy()
    expect(screen.getByLabelText('Harness')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Sign in' })).toBeTruthy()
    expect(screen.queryByLabelText('API key')).toBeNull()
  })
})

describe('SignInProgress', () => {
  it('shows the link, takes the pasted code, and ends signed in', async () => {
    const { SignInProgress } = await import('./account-settings')
    render(<SignInProgress signIn={signIn(AccountSignInState.STARTING) as never} onClose={() => {}} />)
    const link = await screen.findByRole('link')
    expect(link.getAttribute('href')).toBe('https://claude.ai/oauth/authorize?x=1')
    fireEvent.change(screen.getByLabelText('Sign-in code'), { target: { value: ' the-code ' } })
    fireEvent.click(screen.getByRole('button', { name: 'Continue' }))
    await waitFor(() => expect(calls.answered).toEqual(['the-code']))
  })
})

describe('signsIn', () => {
  it('runs the sign-ins wi knows, and no other', async () => {
    const { signsIn } = await import('./account-settings')
    expect(signsIn('claude', 'claude')).toBe(true)
    expect(signsIn('chatgpt', 'codex')).toBe(true)
    expect(signsIn('chatgpt', 'pi')).toBe(true)
    expect(signsIn('openai-api', 'pi')).toBe(false)
    expect(signsIn('antigravity', 'antigravity')).toBe(false)
  })
})
