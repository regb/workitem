import { useQueryClient } from '@tanstack/react-query'
import type { AccessLevel } from '@/gen/wi/core/v1/items_pb'
import { MentionNote, grantPending, pendingFor } from './mention-access'
import { forwardRef, useEffect, useImperativeHandle, useRef, useState } from 'react'
import { ArrowUpIcon, ChevronDownIcon, ClockIcon, CornerDownRightIcon, ForwardIcon, ListPlusIcon, SquareIcon, WifiOffIcon } from 'lucide-react'
import { useConfirm } from '@/components/confirm'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuSeparator, DropdownMenuShortcut, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { useMoveOn } from '@/hooks/use-move-on'
import { AttachButton, Attached, useAttachments } from './attachments'
import { uploadFiles, withFiles } from '@/lib/attached-files'
import { MentionField } from './mention-field'
import { findModel, ModelPicker, shownSettings } from './model-picker'
import { scheduleMessage, stopTurn, type Delivery } from '@/lib/actions'
import { TimeDialog } from '@/components/wait-time-dialog'
import { waitInstant } from '@/lib/wait-time'
import { ScheduledMessage, scheduledMessages } from './scheduled-message'
import type { AgentSettings, Chat } from '@/lib/views'
import { knownMatches, type OutboxMessage } from '@/lib/history'
import { useAgentSettings } from '@/lib/queries'
import { heldKeys, shortcut, touchKeyboard, useHeldKeys, type HeldKeys } from '@/lib/keys'
import { forgetMessages, shownMessages, usePendingMessages, useSendMessage, type SentMessage } from '@/lib/send'
import { newClientID } from '@/lib/session'
import { drafts, saveMessage } from '@/lib/drafts'
import { clearError, reportError } from '@/lib/ui-state'
import { rpcMessage } from '@/lib/rpc'
import { cn } from '@/lib/utils'

export type ComposerHandle = { restore: (message: OutboxMessage) => void }

// How a message is sent: the default for the agent's state, queued for the
// end of the turn, or sent before moving on to the next item.
type SendAction = 'send' | 'queue' | 'next'

const queueKeys = { mod: true }
const nextKeys = { alt: true }

// The send button's mode, chosen from its caret, is kept in this browser.
// Enter ignores it.
const modeKey = 'wi.send-mode'

// When a message can be scheduled for, besides a custom time.
const scheduleChoices = [
  ['1h', 'In 1 hour'],
  ['tomorrow', 'Tomorrow 9:00'],
  ['monday', 'Monday 9:00'],
] as const
function readMode(): SendAction {
  try {
    const mode = localStorage.getItem(modeKey)
    return mode === 'queue' || mode === 'next' ? mode : 'send'
  } catch {
    return 'send'
  }
}
function saveMode(mode: SendAction) {
  try {
    localStorage.setItem(modeKey, mode)
  } catch {
    // The mode lasts for this page only.
  }
}

export const Composer = forwardRef<ComposerHandle, { chat: Chat; compact?: boolean }>(function Composer({ chat, compact = false }, ref) {
  const confirm = useConfirm()
  const id = chat.item.id
  // The draft survives leaving the conversation; item mentions in it are
  // kept in their sent form.
  const [text, setText] = useState(() => drafts.messages.get(id) ?? '')
  // Access chosen for the agent above the box is granted with the message.
  const [grants, setGrants] = useState<Record<string, AccessLevel>>({})
  const client = useQueryClient()
  const send = useSendMessage(id, confirm)
  const { goNext } = useMoveOn(id)
  const held = useHeldKeys()
  const [mode, setMode] = useState(readMode)
  const [uploading, setUploading] = useState(false)
  const pending = send.isPending || uploading
  // While the agent works, an empty box offers to stop it, as in ChatGPT;
  // typing turns the button back into send, to queue a follow-up.
  const sending = usePendingMessages(id).some(message => message.status === 'sending')
  const agentWorking = chat.item.state === 'active' && (chat.status === 'busy' || sending)
  const [stopping, setStopping] = useState(false)
  const stop = async () => {
    setStopping(true)
    await stopTurn(confirm, id)
    setStopping(false)
  }
  const input = useRef<HTMLTextAreaElement>(null)
  const capabilities = chat.runtime.capabilities
  const { data: settings } = useAgentSettings(id)
  const imageInput = chat.runtime.online ? !!capabilities.image_input : startsWithImages(settings)
  const attached = useAttachments(imageInput)

  useImperativeHandle(ref, () => ({
    restore(message) {
      changeText(message.text)
      attached.restore(message.images)
      forgetMessages(id, new Set([message.client_id]))
      input.current?.focus()
    },
  }))

  // Opening a conversation is for writing to it: with a keyboard, typing goes
  // straight to the message box. Touch devices are left alone, as focusing
  // would pop up their keyboard over the conversation.
  useEffect(() => {
    if (!touchKeyboard()) input.current?.focus({ preventScroll: true })
  }, [])

  const changeText = (value: string) => {
    setText(value)
    saveMessage(id, value)
  }

  // Sending takes control: an offline or terminal-only runtime is restarted
  // headless, so only an online structured runtime limits delivery modes.
  const structured = chat.control?.status.channels.control === 'structured'
  // Sending means now: to a working agent that can be steered, the message
  // joins the turn in progress. Queueing waits for the turn to end, so it is
  // offered only while the agent works.
  const steering = agentWorking && chat.runtime.online && !!capabilities.steering
  const delivery = (action: SendAction): Delivery => (action === 'queue' ? 'follow_up' : steering ? 'steer' : 'prompt')
  const supported = (sent: Delivery) => !chat.runtime.online || !structured || !!(sent === 'prompt' ? capabilities.prompt : sent === 'steer' ? capabilities.steering : capabilities.follow_up)
  const canQueue = agentWorking && supported('follow_up')
  // Enter sends; with ⌘ it queues, and with ⌥ (Alt) it sends and moves on.
  const actionFor = (keys: HeldKeys): SendAction => (keys.alt ? 'next' : keys.mod && canQueue ? 'queue' : 'send')
  // A click does what the button's mode says, unless modifiers say otherwise.
  // Queueing to an idle agent would wait forever, so it sends instead.
  const clickAction = (keys: HeldKeys): SendAction => (keys.mod ? actionFor(keys) : mode === 'queue' && !canQueue ? 'send' : mode)
  // The composer shows for active and backlog items. A message to a backlog
  // item starts it, with the message as its prompt.
  const backlog = chat.item.state === 'backlog'
  const hasContent = !!text.trim() || attached.attached.length > 0
  // A scheduled message is sent once the item stops waiting, unless the item
  // is prompted first, so it holds the composer as a scheduled email would:
  // sending something else means cancelling it first.
  const scheduled = scheduledMessages(chat.item.blockers)
  // The daemon refuses messages to an agent it cannot reach.
  const lost = chat.runtime.online ? chat.runtime.connection : undefined
  const canSend = (action: SendAction) => !lost && !pending && !scheduled.length && hasContent && supported(delivery(action))
  // Only text and files can be scheduled: images ride with a prompt. The
  // daemon sends follow-ups only to active items, so a backlog item's
  // message would wait forever.
  const canSchedule = !backlog && !pending && !scheduled.length && hasContent && !attached.images().length
  const [customTime, setCustomTime] = useState(false)

  // The message shows at once as a pending send; history confirms it later.
  // Moving on waits until the server took the message, so a refusal is seen
  // here.
  // Files go to the item first, so the message that names them finds them.
  // A failed upload sends nothing and keeps the message in the box.
  // uploaded sends the attached files to the item and returns the message
  // naming them, or nothing when an upload failed.
  const uploaded = async () => {
    const files = attached.files()
    let names: string[] = []
    if (files.length) {
      setUploading(true)
      try {
        names = await uploadFiles(id, files)
      } catch (error) {
        reportError(rpcMessage(error))
        return undefined
      } finally {
        setUploading(false)
      }
    }
    return withFiles(text.trim(), names)
  }
  // schedule leaves the message with the item, to be sent at until.
  const schedule = async (until: string) => {
    if (!canSchedule) return
    const sentText = await uploaded()
    if (sentText === undefined) return
    const granting = pendingFor(text, id, grants)
    await grantPending(id, granting)
    void client.invalidateQueries({ queryKey: ['access'] })
    if (await scheduleMessage(id, until, sentText)) {
      changeText('')
      attached.clear()
      setGrants({})
    }
  }
  const submit = async (action: SendAction) => {
    if (!canSend(action)) return
    const sentText = await uploaded()
    if (sentText === undefined) return
    const message: SentMessage = {
      client_id: newClientID(),
      text: sentText,
      images: attached.images(),
      known: knownMatches(shownMessages.get(id) ?? chat.history.messages, sentText),
      delivery: delivery(action),
      runtime_id: chat.runtime.runtime?.id ?? '',
    }
    changeText('')
    attached.clear()
    clearError()
    const granting = pendingFor(text, id, grants)
    setGrants({})
    void grantPending(id, granting).then(() => {
      void client.invalidateQueries({ queryKey: ['access'] })
      send.mutate(message, action === 'next' ? { onSuccess: () => void goNext() } : undefined)
    })
  }
  const label = (action: SendAction) => (action === 'next' ? 'Send and go to next' : action === 'queue' ? 'Queue next' : steering ? 'Steer now' : 'Send')
  const shown = clickAction(held)
  const icon = (action: SendAction) => (action === 'next' ? <ForwardIcon /> : action === 'queue' ? <ListPlusIcon /> : steering ? <CornerDownRightIcon /> : <ArrowUpIcon />)
  const hint = [
    `Click to ${label(shown).toLowerCase()}`,
    `${shortcut('Enter')} to ${label('send').toLowerCase()}`,
    canQueue && `${shortcut('Enter', queueKeys)} or ${shortcut('click', queueKeys)} to queue next`,
    `${shortcut('Enter', nextKeys)} or ${shortcut('click', nextKeys)} to send and go to next`,
  ].filter((line): line is string => !!line)
  // A touch screen has no shortcuts to show.
  const keys = !touchKeyboard()

  return (
    <>
      <form
        className={cn('mx-auto w-full max-w-3xl', compact ? 'px-2 pb-2' : 'px-3 pb-3 sm:px-4')}
        onSubmit={event => {
          event.preventDefault()
          void submit('send')
        }}
      >
        <div className="relative flex flex-col rounded-xl border bg-input/20 focus-within:border-ring">
          {lost && <ConnectionNotice connection={lost} since={chat.runtime.connection_lost_at} />}
          {scheduled.map(blocker => (
            <ScheduledMessage
              key={blocker.id}
              id={id}
              blocker={blocker}
              onEdit={value => {
                changeText(value)
                input.current?.focus()
              }}
            />
          ))}
          <Attached attached={attached.attached} onRemove={attached.remove} />
          <MentionField
            note={ref => <MentionNote subject={`item:${id}`} item={ref} pending={grants} onPending={setGrants} />}
            ref={input}
            aria-label="Message"
            placeholder={scheduled.length ? 'Cancel or send the scheduled message to send another' : backlog ? 'Message the agent to start this item' : 'Message agent'}
            value={text}
            onValueChange={changeText}
            onSubmit={keys => void submit(actionFor(keys))}
            files={{ item: id }}
            exclude={id}
            box={compact ? 'px-3 py-2 text-sm' : 'px-3.5 py-3 text-base md:text-sm'}
            rows={compact ? 2 : 3}
            onPaste={attached.paste}
            className={cn('resize-none border-0 bg-transparent shadow-none focus-visible:ring-0 dark:bg-transparent', compact ? 'max-h-[30vh] min-h-16' : 'max-h-[40vh] min-h-24')}
          />
          <div className="flex items-center gap-1 p-1.5">
            <AttachButton onFiles={files => void attached.add(files)} disabled={pending} />
            <span className="flex-1" />
            <ModelPicker id={id} compact={compact} />
            {/* One button, joined to a caret that sets what a click does: the
                only way to queue or move on from a touch screen. */}
            <div className="flex">
              {agentWorking && !hasContent ? (
                <Button type="button" size="icon-sm" className="rounded-e-none" aria-label="Stop the agent" title="Stop the agent" disabled={stopping} onClick={stop}>
                  <SquareIcon className="fill-current" />
                </Button>
              ) : (
                <Tooltip delayDuration={500}>
                  <TooltipTrigger asChild>
                    <Button
                      type="button"
                      size="icon-sm"
                      className="rounded-e-none"
                      aria-label={label(shown)}
                      data-send-action={shown}
                      disabled={!canSend(shown)}
                      onClick={event => void submit(clickAction(heldKeys(event)))}
                    >
                      {icon(shown)}
                    </Button>
                  </TooltipTrigger>
                  {keys && (
                    <TooltipContent side="top" align="end" collisionPadding={8}>
                      <span className="flex flex-col gap-0.5">
                        {hint.map(line => (
                          <span key={line}>{line}</span>
                        ))}
                      </span>
                    </TooltipContent>
                  )}
                </Tooltip>
              )}
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button type="button" size="icon-sm" aria-label="Choose what the send button does" className="w-5 rounded-s-none border-s border-s-primary-foreground/25">
                    <ChevronDownIcon className="size-3" />
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end" side="top" className="w-max whitespace-nowrap">
                  <DropdownMenuLabel className="text-xs text-muted-foreground">Send button</DropdownMenuLabel>
                  <DropdownMenuRadioGroup
                    value={mode}
                    onValueChange={value => {
                      setMode(value as SendAction)
                      saveMode(value as SendAction)
                    }}
                  >
                    {(['send', 'queue', 'next'] as const).map(action => (
                      <DropdownMenuRadioItem key={action} value={action}>
                        {icon(action)} {action === 'send' ? (steering ? 'Send or steer' : 'Send') : label(action)}
                        {keys && <DropdownMenuShortcut className="ps-6">{shortcut('Enter', action === 'queue' ? queueKeys : action === 'next' ? nextKeys : {})}</DropdownMenuShortcut>}
                      </DropdownMenuRadioItem>
                    ))}
                  </DropdownMenuRadioGroup>
                  <DropdownMenuSeparator />
                  <DropdownMenuLabel className="text-xs text-muted-foreground">Schedule send</DropdownMenuLabel>
                  {scheduleChoices.map(([until, label]) => (
                    <DropdownMenuItem key={until} disabled={!canSchedule} onSelect={() => void schedule(waitInstant(until))}>
                      <ClockIcon /> {label}
                    </DropdownMenuItem>
                  ))}
                  {/* The dialog opens once the menu has closed and returned focus. */}
                  <DropdownMenuItem disabled={!canSchedule} onSelect={() => setTimeout(() => setCustomTime(true))}>
                    <ClockIcon /> Custom time…
                  </DropdownMenuItem>
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          </div>
        </div>
      </form>
      {customTime && (
        <TimeDialog
          title="Schedule send"
          action="Schedule"
          followUp={false}
          onOpenChange={open => !open && setCustomTime(false)}
          onWait={until => {
            setCustomTime(false)
            void schedule(until)
          }}
        />
      )}
    </>
  )
})

// startsWithImages says whether an agent that is not running, such as a
// backlog item's, will read images: its model's catalog entry says (the
// field is left out when false), and an unknown model is given the benefit
// of the doubt, as the agent checks on delivery. chosen is a model picked
// for new work, instead of the one the settings show.
export function startsWithImages(settings: AgentSettings | undefined, chosen = '') {
  const model = settings && findModel(settings, chosen || shownSettings(settings, settings.running).model)
  return model ? !!model.image_input : true
}

// ConnectionNotice says that the agent, on a machine or in a container of its
// own, cannot be reached: it works on, and what it says arrives once the
// connection is back.
function ConnectionNotice({ connection, since }: { connection: 'reconnecting' | 'unreachable'; since?: string }) {
  const at = since ? new Date(since).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : ''
  return (
    <div role="status" className="flex items-center gap-2 border-b px-3.5 py-2 text-xs text-amber-300">
      <WifiOffIcon className="size-3.5 shrink-0" />
      <span>
        {connection === 'reconnecting' ? 'Reconnecting to the agent…' : `The agent is unreachable${at ? ` since ${at}` : ''}; reconnecting goes on.`} It keeps working, and what it says arrives once it is
        back. Messages can be sent then.
      </span>
    </div>
  )
}
