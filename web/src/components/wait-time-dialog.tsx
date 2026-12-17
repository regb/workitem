import { useState } from 'react'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { waitInstant } from '@/lib/wait-time'

// FollowUpField is the optional message a blocker sends the agent once the
// item no longer waits.
export function FollowUpField({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  return (
    <label className="flex flex-col gap-1.5 text-sm">
      <span className="text-muted-foreground">Then send the agent (optional)</span>
      <Textarea
        aria-label="Then send the agent"
        rows={3}
        maxLength={16384}
        placeholder="A message sent once the item no longer waits"
        value={value}
        onChange={change => onChange(change.target.value)}
      />
    </label>
  )
}

// TimeDialog picks a custom time to wait until; with followUp false, as for
// a scheduled message, it asks only for the time.
export function TimeDialog({
  onOpenChange,
  onWait,
  title = 'Wait until',
  action = 'Wait',
  followUp: askFollowUp = true,
}: {
  onOpenChange: (open: boolean) => void
  onWait: (until: string, followUp: string) => void
  title?: string
  action?: string
  followUp?: boolean
}) {
  const [value, setValue] = useState('')
  const [followUp, setFollowUp] = useState('')
  const [error, setError] = useState('')
  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent>
        <form
          className="flex flex-col gap-4"
          onSubmit={event => {
            event.preventDefault()
            try {
              onWait(waitInstant(value), followUp.trim())
            } catch (error) {
              setError((error as Error).message)
            }
          }}
        >
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>Choose a time in your local timezone.</DialogDescription>
          </DialogHeader>
          <Input aria-label={title} type="datetime-local" value={value} onChange={event => setValue(event.target.value)} required />
          {askFollowUp && <FollowUpField value={followUp} onChange={setFollowUp} />}
          {error && (
            <p role="alert" className="text-sm text-destructive">
              {error}
            </p>
          )}
          <DialogFooter>
            <Button type="submit">{action}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
