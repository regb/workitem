import { ApprovalKind } from '@/gen/wi/core/v1/reviews_pb'
import { useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Button } from '@/components/ui/button'
import { getIntent, setIntent } from '@/lib/review-rpc'
import { newClientID } from '@/lib/session'
import type { ReviewMutation } from '@/lib/review-discussion'
import { reviewKey, type CheckpointSelection } from '@/lib/review'
import { rpcMessage } from '@/lib/rpc'
import { useReviewerNames } from './review-standing'

type Verdict = { id: string; kind: ApprovalKind; revision_id: string; actor?: string; message?: string; created_at?: string; carried_from_revision_id?: string }
type Intent = { version?: number; approved?: boolean; approvals?: Verdict[] }

const verdictKinds = [ApprovalKind.APPROVE, ApprovalKind.REQUEST_CHANGES, ApprovalKind.WITHDRAW_APPROVAL]

// standingVerdicts is each reviewer's latest verdict, in the order they
// first gave one; a withdrawn approval leaves none.
export function standingVerdicts(approvals: Verdict[]): Verdict[] {
  const latest = new Map<string, Verdict>()
  for (const a of approvals) if (verdictKinds.includes(a.kind)) latest.set(a.actor ?? '', a)
  return [...latest.values()].filter(v => v.kind !== ApprovalKind.WITHDRAW_APPROVAL)
}
export function ReviewIntent({ id, selected, commit }: { id: string; selected: CheckpointSelection; commit: string }) {
  const client = useQueryClient()
  const intent = useQuery({
    queryKey: [...reviewKey(id), 'intent', selected.revision],
    queryFn: ({ signal }): Promise<Intent> => getIntent(id, selected.revision, signal),
    refetchInterval: 5000,
    retry: false,
  })
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const attempt = useRef<object | undefined>(undefined)
  const busy = useRef(false)
  const send = async () => {
    if (!attempt.current || busy.current) return
    busy.current = true
    setPending(true)
    setError('')
    try {
      const outcome: { result: ReviewMutation } = await setIntent(id, attempt.current)
      if (!outcome.result) throw new Error('Decision response incomplete; retry the same operation.')
      attempt.current = undefined
      setNotice('Verdict recorded for this revision.')
      void client.invalidateQueries({ queryKey: reviewKey(id) })
    } catch (error) {
      setError(rpcMessage(error))
    } finally {
      busy.current = false
      setPending(false)
    }
  }
  const decide = (kind: ApprovalKind) => {
    if (attempt.current || !intent.data) return
    attempt.current = { operation_id: newClientID(), revision_id: selected.revision, kind, expected_version: intent.data.version ?? 0 }
    void send()
  }
  const ready = !pending && !error && !!commit && !!intent.data
  const verdicts = standingVerdicts(intent.data?.approvals ?? [])
  return (
    <section aria-label="Verdict" className="space-y-2 rounded border p-3 text-xs">
      <p>{intent.data?.approved ? `${selected.revision} is approved.` : verdicts.length ? `${selected.revision} is not approved.` : `No verdict on ${selected.revision}.`}</p>
      {verdicts.length > 0 && <VerdictList verdicts={verdicts} />}
      <p className="text-muted-foreground">Verdicts never block closing or an ordinary merge; wi merge --approved requires an approval and no request for changes.</p>
      <div className="flex flex-wrap gap-1">
        <Button size="sm" variant="outline" disabled={!ready || !!intent.data?.approved} onClick={() => decide(ApprovalKind.APPROVE)}>
          Approve
        </Button>
        <Button size="sm" variant="ghost" disabled={!ready} onClick={() => decide(ApprovalKind.REQUEST_CHANGES)}>
          Request changes
        </Button>
        {intent.data?.approved && (
          <Button size="sm" variant="ghost" disabled={!ready} onClick={() => decide(ApprovalKind.WITHDRAW_APPROVAL)}>
            Withdraw approval
          </Button>
        )}
      </div>
      {notice && <p role="status">{notice}</p>}
      {intent.error && <p role="alert">{intent.error.message}</p>}
      {error && (
        <div role="alert">
          <p>{error}</p>
          <Button size="sm" variant="outline" disabled={pending} onClick={() => void send()}>
            Retry decision
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={pending}
            onClick={() => {
              attempt.current = undefined
              setError('')
              void client.invalidateQueries({ queryKey: reviewKey(id) })
            }}
          >
            Refresh decision context
          </Button>
        </div>
      )}
    </section>
  )
}

// VerdictList names each reviewer's standing verdict: who, what, when, and
// the revision it was given on when carried across a rebase.
function VerdictList({ verdicts }: { verdicts: Verdict[] }) {
  const names = useReviewerNames(verdicts.map(v => v.actor ?? ''))
  return (
    <ul aria-label="Reviewers" className="space-y-1">
      {verdicts.map(v => (
        <li key={v.id} className="flex flex-wrap items-baseline gap-x-1.5">
          <span className={v.kind === ApprovalKind.APPROVE ? 'text-emerald-300' : 'text-red-300'}>{v.kind === ApprovalKind.APPROVE ? 'Approved' : 'Changes requested'}</span>
          <span>by {names.get(v.actor ?? '') ?? v.actor}</span>
          {v.created_at && <time className="text-muted-foreground" dateTime={v.created_at}>{new Date(v.created_at).toLocaleString()}</time>}
          {v.carried_from_revision_id && <span className="text-muted-foreground">(given on {v.carried_from_revision_id}, carried across a rebase)</span>}
          {v.message && <span className="w-full whitespace-pre-wrap text-muted-foreground">{v.message}</span>}
        </li>
      ))}
    </ul>
  )
}
