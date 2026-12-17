import { useEffect, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { AccountCredentialKind, AccountSignInMethod, AccountSignInState, type Account, type AccountCredential, type AccountSignIn } from '@/gen/wi/core/v1/accounts_pb'
import type { PlacementProfile } from '@/gen/wi/core/v1/placements_pb'
import { usePlacements } from '@/lib/queries'
import { accounts, rpcMessage } from '@/lib/rpc'

// The providers an account may name: who bills, never the harness.
export const accountProviders = [
  { provider: 'claude', text: 'Claude subscription' },
  { provider: 'chatgpt', text: 'ChatGPT subscription' },
  { provider: 'openai-api', text: 'OpenAI API key' },
  { provider: 'anthropic-api', text: 'Anthropic API key' },
  { provider: 'gemini', text: 'Gemini API key' },
  { provider: 'openrouter', text: 'OpenRouter API key' },
  { provider: 'xai', text: 'xAI API key' },
  { provider: 'groq', text: 'Groq API key' },
  { provider: 'mistral', text: 'Mistral API key' },
  { provider: 'deepseek', text: 'DeepSeek API key' },
  { provider: 'antigravity', text: 'Antigravity' },
]

// signsIn reports whether wi runs a harness's sign-in; the others take an
// API key, or a login file from the command line (Antigravity).
export const signsIn = (provider: string, driver: string) => (provider === 'claude' && driver === 'claude') || (provider === 'chatgpt' && (driver === 'codex' || driver === 'pi'))
const takesKey = (provider: string) => provider !== 'claude' && provider !== 'chatgpt' && provider !== 'antigravity'

const enclosing = (profile?: PlacementProfile) => !!profile && profile.isolation !== '' && profile.isolation !== 'none'

// AccountSettings lists the accounts that pay for agents and signs their
// harnesses in: the daemon runs the harness's own sign-in on its host, and
// this page shows the link to open and the code to enter or paste back,
// wherever the browser is. Changing accounts is the installation admin's.
export function AccountSettings() {
  const { data, error, isPending } = useQuery({ queryKey: ['accounts'], queryFn: ({ signal }) => accounts.listAccounts({}, { signal }), staleTime: 0 })
  const placements = usePlacements()
  return (
    <div className="flex flex-col gap-6">
      <p className="text-sm text-muted-foreground">
        An account is what pays for agents: a subscription, such as <code className="font-mono text-xs">claude/main</code> or <code className="font-mono text-xs">chatgpt/me</code>, or
        an API key. An agent profile names the account its agents use. Each harness signs in on each placement where it runs: the sign-in runs on wi&apos;s host, and you finish it here.
      </p>
      {error ? (
        <p className="text-sm text-destructive">{rpcMessage(error)}</p>
      ) : isPending ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : data.accounts.length === 0 ? (
        <p className="text-sm text-muted-foreground">No accounts yet.</p>
      ) : (
        <ul className="flex flex-col gap-3">
          {data.accounts.map(account => (
            <AccountRow key={account.name} account={account} placements={placements.data?.profiles ?? []} />
          ))}
        </ul>
      )}
      <AddAccount />
    </div>
  )
}

function AddAccount() {
  const client = useQueryClient()
  const [provider, setProvider] = useState('claude')
  const [name, setName] = useState('')
  const [problem, setProblem] = useState('')
  const add = async () => {
    setProblem('')
    try {
      await accounts.putAccount({ account: `${provider}/${name.trim()}` })
      setName('')
      await client.invalidateQueries({ queryKey: ['accounts'] })
    } catch (error) {
      setProblem(rpcMessage(error))
    }
  }
  return (
    <section className="flex flex-col gap-2" aria-label="Add an account">
      <h2 className="text-sm font-medium">Add an account</h2>
      <div className="flex flex-wrap items-center gap-2">
        <Select value={provider} onValueChange={setProvider}>
          <SelectTrigger className="w-56" aria-label="Provider">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {accountProviders.map(p => (
              <SelectItem key={p.provider} value={p.provider}>
                {p.text} ({p.provider})
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <span className="font-mono text-sm">{provider}/</span>
        <Input className="w-40" placeholder="name" aria-label="Account name" value={name} onChange={event => setName(event.target.value)} />
        <Button size="sm" disabled={!name.trim()} onClick={() => void add()}>
          Add
        </Button>
      </div>
      {problem && <p className="text-sm text-destructive">{problem}</p>}
    </section>
  )
}

function credentialText(c: AccountCredential) {
  switch (c.kind) {
    case AccountCredentialKind.NATIVE:
      return 'its own login where it runs'
    case AccountCredentialKind.TOKEN:
      return c.secretSet ? `token (secret ${c.secret})` : `token not set (secret ${c.secret})`
    case AccountCredentialKind.CONFIG_DIR:
      return `signed in, ${c.configDir}`
    case AccountCredentialKind.LOGIN:
      return c.loginSet ? 'signed in' : 'not signed in yet'
  }
  return 'unknown'
}

function AccountRow({ account, placements }: { account: Account; placements: PlacementProfile[] }) {
  const client = useQueryClient()
  const [problem, setProblem] = useState('')
  const refresh = () => client.invalidateQueries({ queryKey: ['accounts'] })
  const act = async (action: () => Promise<unknown>) => {
    setProblem('')
    try {
      await action()
      await refresh()
    } catch (error) {
      setProblem(rpcMessage(error))
    }
  }
  const harness = (c: AccountCredential) => c.driver || (account.drivers.length === 1 ? account.drivers[0] : 'any harness')
  return (
    <li className="flex flex-col gap-2 rounded-lg border px-4 py-3" data-account={account.name}>
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-mono font-medium">{account.name}</span>
        {account.label && <span className="text-sm text-muted-foreground">{account.label}</span>}
        {account.drivers.map(driver => (
          <Badge key={driver} variant="outline">
            {driver}
          </Badge>
        ))}
        <span className="text-xs text-muted-foreground">{account.profiles.length ? `profiles ${account.profiles.join(', ')}` : 'no profile uses it'}</span>
        <Button className="ml-auto" size="xs" variant="ghost" aria-label={`Remove ${account.name}`} onClick={() => void act(() => accounts.deleteAccount({ account: account.name }))}>
          Remove
        </Button>
      </div>
      {account.credentials.length > 0 ? (
        <ul className="flex flex-col gap-1 text-sm">
          {account.credentials.map(c => (
            <li key={`${c.placement}/${c.driver}`} className="flex flex-wrap items-center gap-2" data-credential={`${c.placement}/${c.driver}`}>
              <span className="font-mono text-xs">{c.placement}</span>
              <span className="text-xs text-muted-foreground">{harness(c)}</span>
              <span className={c.kind === AccountCredentialKind.LOGIN && !c.loginSet ? 'text-amber-300' : ''}>{credentialText(c)}</span>
              {c.old && <span className="text-xs text-amber-300">set over eleven months ago: renew it</span>}
              <Button size="xs" variant="ghost" aria-label={`Sign ${harness(c)} out of ${account.name} on ${c.placement}`} onClick={() => void act(() => accounts.deleteAccountCredential({ account: account.name, placement: c.placement, driver: c.driver }))}>
                Sign out
              </Button>
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-sm text-muted-foreground">Not signed in on any placement.</p>
      )}
      <SignIn account={account} placements={placements} onDone={() => void refresh()} />
      {problem && <p className="text-sm text-destructive">{problem}</p>}
    </li>
  )
}

// SignIn starts a sign-in for one harness on one placement, or sets an API
// key, and follows it.
function SignIn({ account, placements, onDone }: { account: Account; placements: PlacementProfile[]; onDone: () => void }) {
  const [placement, setPlacement] = useState(placements[0]?.name ?? '')
  const [driver, setDriver] = useState(account.drivers[0] ?? '')
  const [method, setMethod] = useState(AccountSignInMethod.UNSPECIFIED)
  const [key, setKey] = useState('')
  const [running, setRunning] = useState<AccountSignIn | null>(null)
  const [problem, setProblem] = useState('')
  const place = placement || placements[0]?.name || ''
  const profile = placements.find(p => p.name === place)
  const claude = account.provider === 'claude'
  const chosenMethod = claude ? (method !== AccountSignInMethod.UNSPECIFIED ? method : enclosing(profile) ? AccountSignInMethod.TOKEN : AccountSignInMethod.LOGIN) : AccountSignInMethod.LOGIN
  const hostOnly = signsIn(account.provider, driver) && chosenMethod === AccountSignInMethod.LOGIN && driver !== 'pi' && enclosing(profile)
  const start = async () => {
    setProblem('')
    try {
      const response = await accounts.startAccountSignIn({ account: account.name, placement: place, driver, method: claude ? chosenMethod : AccountSignInMethod.UNSPECIFIED })
      setRunning(response.signIn ?? null)
    } catch (error) {
      setProblem(rpcMessage(error))
    }
  }
  const setApiKey = async () => {
    setProblem('')
    try {
      await accounts.setAccountCredential({ account: account.name, placement: place, credential: { case: 'token', value: new TextEncoder().encode(key.trim()) } })
      setKey('')
      onDone()
    } catch (error) {
      setProblem(rpcMessage(error))
    }
  }
  if (running) {
    return (
      <SignInProgress
        signIn={running}
        onClose={() => {
          setRunning(null)
          onDone()
        }}
      />
    )
  }
  return (
    <div className="flex flex-col gap-1.5">
      <div className="flex flex-wrap items-center gap-2 text-sm">
        <span className="text-muted-foreground">On</span>
        <Select value={place} onValueChange={setPlacement}>
          <SelectTrigger className="w-40" aria-label="Placement">
            <SelectValue placeholder="placement" />
          </SelectTrigger>
          <SelectContent>
            {placements.map(p => (
              <SelectItem key={p.name} value={p.name}>
                {p.name}
                {enclosing(p) ? ` (${p.isolation})` : ''}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        {account.drivers.length > 1 && (
          <>
            <span className="text-muted-foreground">for</span>
            <Select value={driver} onValueChange={setDriver}>
              <SelectTrigger className="w-28" aria-label="Harness">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {account.drivers.map(d => (
                  <SelectItem key={d} value={d}>
                    {d}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </>
        )}
        {claude && (
          <Select value={String(chosenMethod)} onValueChange={value => setMethod(Number(value) as AccountSignInMethod)}>
            <SelectTrigger className="w-72" aria-label="Method">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={String(AccountSignInMethod.LOGIN)}>Claude login (placements without isolation)</SelectItem>
              <SelectItem value={String(AccountSignInMethod.TOKEN)}>Long-lived token (any placement, such as a VM)</SelectItem>
            </SelectContent>
          </Select>
        )}
        {signsIn(account.provider, driver) && (
          <Button size="sm" disabled={!place || hostOnly} onClick={() => void start()}>
            Sign in
          </Button>
        )}
        {takesKey(account.provider) && (
          <>
            <Input className="w-64" type="password" autoComplete="off" placeholder="API key" aria-label="API key" value={key} onChange={event => setKey(event.target.value)} />
            <Button size="sm" disabled={!place || !key.trim()} onClick={() => void setApiKey()}>
              Set key
            </Button>
          </>
        )}
        {account.provider === 'antigravity' && <span className="text-xs text-muted-foreground">Antigravity signs in from the command line: wi account login --login-file.</span>}
      </div>
      {hostOnly && <p className="text-xs text-amber-300">{`A ${driver} login stays on wi's host: placement ${place} encloses its agents.${driver === 'codex' ? ' Codex there takes an OpenAI API key account.' : ''}`}</p>}
      {problem && <p className="text-sm text-destructive">{problem}</p>}
    </div>
  )
}

const stateText: Record<number, string> = {
  [AccountSignInState.STARTING]: 'Starting the sign-in…',
  [AccountSignInState.WAITING]: 'Waiting for you',
  [AccountSignInState.VERIFYING]: 'Checking the login…',
  [AccountSignInState.DONE]: 'Signed in',
  [AccountSignInState.FAILED]: 'The sign-in failed',
  [AccountSignInState.CANCELLED]: 'Cancelled',
}

const ended = (state: AccountSignInState) => state === AccountSignInState.DONE || state === AccountSignInState.FAILED || state === AccountSignInState.CANCELLED

// SignInProgress follows a sign-in, showing what it asks of the person.
export function SignInProgress({ signIn, onClose }: { signIn: AccountSignIn; onClose: () => void }) {
  const [current, setCurrent] = useState(signIn)
  const [code, setCode] = useState('')
  const [problem, setProblem] = useState('')
  useEffect(() => {
    const controller = new AbortController()
    let version = signIn.version
    const follow = async () => {
      while (!controller.signal.aborted) {
        try {
          const next = (await accounts.getAccountSignIn({ id: signIn.id, afterVersion: version }, { signal: controller.signal })).signIn
          if (!next) return
          version = next.version
          setCurrent(next)
          if (ended(next.state)) return
        } catch (error) {
          if (!controller.signal.aborted) setProblem(rpcMessage(error))
          return
        }
      }
    }
    void follow()
    return () => controller.abort()
  }, [signIn.id, signIn.version])
  const answer = async () => {
    setProblem('')
    try {
      const response = await accounts.answerAccountSignIn({ id: current.id, code: code.trim() })
      setCode('')
      if (response.signIn) setCurrent(response.signIn)
    } catch (error) {
      setProblem(rpcMessage(error))
    }
  }
  const cancel = async () => {
    try {
      await accounts.cancelAccountSignIn({ id: current.id })
    } catch (error) {
      setProblem(rpcMessage(error))
    }
  }
  const done = ended(current.state)
  return (
    <div className="flex flex-col gap-2 rounded-md border border-sky-500/30 bg-sky-500/5 px-3 py-2 text-sm" data-sign-in={current.id}>
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium">
          {current.driver} on {current.placement}
        </span>
        <span className={current.state === AccountSignInState.FAILED ? 'text-destructive' : current.state === AccountSignInState.DONE ? 'text-emerald-300' : 'text-muted-foreground'}>{stateText[current.state] ?? ''}</span>
        <Button className="ml-auto" size="xs" variant="ghost" onClick={() => (done ? onClose() : void cancel())}>
          {done ? 'Close' : 'Cancel'}
        </Button>
      </div>
      {current.url && !done && (
        <p>
          1. Open{' '}
          <a className="break-all text-sky-300 underline" href={current.url} target="_blank" rel="noopener noreferrer">
            {current.url}
          </a>{' '}
          and sign in.
        </p>
      )}
      {current.userCode && !done && (
        <p>
          2. Enter this code there: <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-base">{current.userCode}</code>
        </p>
      )}
      {current.acceptsCode && !done && (
        <div className="flex flex-wrap items-center gap-2">
          <span>2. Paste the code the page gives you:</span>
          <Input className="w-72" type="password" autoComplete="off" aria-label="Sign-in code" value={code} onChange={event => setCode(event.target.value)} />
          <Button size="sm" disabled={!code.trim()} onClick={() => void answer()}>
            Continue
          </Button>
        </div>
      )}
      {current.message && <p className={current.state === AccountSignInState.FAILED ? 'text-destructive' : 'text-muted-foreground'}>{current.message}</p>}
      {problem && <p className="text-destructive">{problem}</p>}
    </div>
  )
}
