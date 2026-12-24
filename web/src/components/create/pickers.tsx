import { useRef, useState, type ReactNode } from 'react'
import { BracesIcon, CheckIcon, ChevronDownIcon, MonitorIcon } from 'lucide-react'
import { DriverLogo, driverNames } from '@/components/agent-logo'
import { findModel, levelsFor, modelLabel, ModelList, shownSettings, ThinkingLevels } from '@/components/chat/model-picker'
import { Button } from '@/components/ui/button'
import { Command, CommandEmpty, CommandInput, CommandItem, CommandList } from '@/components/ui/command'
import { Drawer, DrawerContent, DrawerHeader, DrawerTitle, DrawerTrigger } from '@/components/ui/drawer'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { useIsMobile } from '@/hooks/use-mobile'
import type { AgentProfile } from '@/gen/wi/core/v1/profiles_pb'
import type { PlacementProfile } from '@/gen/wi/core/v1/placements_pb'
import type { Environment } from '@/gen/wi/core/v1/repositories_pb'
import type { AgentSettings, Project } from '@/lib/views'
import { machineName } from '@/lib/placements'
import { useProfileModels } from '@/lib/queries'
import { cn } from '@/lib/utils'

const chip = 'h-7 border-0 bg-transparent px-2 text-xs text-muted-foreground shadow-none hover:bg-foreground/10 hover:text-foreground dark:bg-transparent dark:hover:bg-foreground/10'

// Chips shrink and truncate rather than push the create box wider than a
// phone's screen.
const chipShrink = 'min-w-0 shrink justify-start'

// Picker opens its content in a popover beside the chip, or on a phone in a
// drawer from the bottom of the screen, where a list is easy to scroll and
// tap.
function Picker({ open, onOpenChange, trigger, title, children, popover }: { open: boolean; onOpenChange: (open: boolean) => void; trigger: ReactNode; title: string; children: ReactNode; popover?: string }) {
  const mobile = useIsMobile()
  // Closing by a click elsewhere leaves focus where the click went, rather
  // than on the chip, which would refocus the create box.
  const outside = useRef(false)
  if (mobile) {
    return (
      <Drawer open={open} onOpenChange={onOpenChange}>
        <DrawerTrigger asChild>{trigger}</DrawerTrigger>
        <DrawerContent>
          <DrawerHeader className="pb-1">
            <DrawerTitle>{title}</DrawerTitle>
          </DrawerHeader>
          <div className="min-h-0 overflow-y-auto pb-[env(safe-area-inset-bottom)]">{children}</div>
        </DrawerContent>
      </Drawer>
    )
  }
  return (
    <Popover open={open} onOpenChange={onOpenChange}>
      <PopoverTrigger asChild>{trigger}</PopoverTrigger>
      <PopoverContent
        align="end"
        className={cn('w-72 p-0', popover)}
        onInteractOutside={() => {
          outside.current = true
        }}
        onCloseAutoFocus={event => {
          if (outside.current) event.preventDefault()
          outside.current = false
        }}
      >
        {children}
      </PopoverContent>
    </Popover>
  )
}

// ProjectPicker is the compact repository chip of the create boxes: a
// searchable list of the repositories.
export function ProjectPicker({ projects, value, onChange, disabled }: { projects: Project[]; value: string; onChange: (id: string) => void; disabled?: boolean }) {
  const [open, setOpen] = useState(false)
  const current = projects.find(project => project.id === value)
  return (
    <Picker
      open={open}
      onOpenChange={setOpen}
      title="Repository"
      trigger={
        <Button type="button" variant="ghost" size="sm" disabled={disabled} aria-label={`Repository: ${current?.name || 'none'}`} className={cn(chip, 'min-w-0 max-w-36 shrink-0 justify-start gap-1 md:max-w-48')}>
          <span className="truncate">{current?.name || 'Repository'}</span>
          <ChevronDownIcon className="opacity-60" />
        </Button>
      }
    >
      <Command>
        {projects.length > 6 && <CommandInput placeholder="Search repositories" />}
        <CommandList className="max-h-[60vh] md:max-h-72">
          <CommandEmpty>No repository matches.</CommandEmpty>
          {projects.map(project => (
            <CommandItem
              key={project.id}
              value={project.name}
              onSelect={() => {
                onChange(project.id)
                setOpen(false)
              }}
              className="py-2.5 md:py-1.5"
            >
              <span className="min-w-0 flex-1 truncate">{project.name}</span>
              {project.id === value && <CheckIcon className="size-4" />}
            </CommandItem>
          ))}
        </CommandList>
      </Command>
    </Picker>
  )
}

// AgentChoice is what new work runs with: a profile and, when chosen, a model
// and thinking level that override the profile's.
export type AgentChoice = { agent: string; model: string; level: string }

// AgentPicker is the create box's agent chip: the driver's logo, the profile,
// and its model and thinking level, all chosen in one popover. Choices apply
// as they are picked; nothing runs until the task starts.
export function AgentPicker({ agents, value, onChange, disabled }: { agents: AgentProfile[]; value: AgentChoice; onChange: (value: AgentChoice) => void; disabled?: boolean }) {
  const [open, setOpen] = useState(false)
  const { data: settings } = useProfileModels(value.agent)
  const profile = agents.find(agent => agent.name === value.agent)
  const shown = settings ? shownSettings(settings, undefined) : { model: '', level: '' }
  const model = value.model || shown.model
  const level = value.level || shown.level
  const selected = settings ? findModel(settings, model) : undefined
  const levels = settings ? levelsFor(settings, selected) : []
  const label = [profile?.label || value.agent, settings && model ? modelLabel(settings, model) : '', levels.length ? level : ''].filter(Boolean).join(' · ')
  return (
    <Picker
      open={open}
      onOpenChange={setOpen}
      title="Agent"
      popover="w-80"
      trigger={
        <Button type="button" variant="ghost" size="sm" disabled={disabled || !agents.length} aria-label={`Agent: ${label || 'none'}`} className={cn(chip, chipShrink, 'h-7 max-w-64 gap-1.5')}>
          <DriverLogo driver={profile?.driver} />
          <span className="truncate">{label || 'Agent'}</span>
          <ChevronDownIcon className="opacity-60" />
        </Button>
      }
    >
        <div className="p-1" role="radiogroup" aria-label="Agent profile">
          {agents.map(agent => (
            <button
              key={agent.name}
              type="button"
              role="radio"
              aria-checked={agent.name === value.agent}
              onClick={() => onChange({ agent: agent.name, model: '', level: '' })}
              className={cn('flex w-full items-center gap-2 rounded-md px-2 py-2.5 text-left text-sm hover:bg-muted md:py-1.5', agent.name === value.agent && 'bg-muted')}
            >
              <DriverLogo driver={agent.driver} />
              <span className="min-w-0 flex-1 truncate">{agent.label || agent.name}</span>
              <span className="text-xs text-muted-foreground">{driverNames[agent.driver ?? ''] ?? agent.driver}</span>
            </button>
          ))}
        </div>
        <div className="border-t">
          <div className="px-3 pt-2 text-xs text-muted-foreground">Model</div>
          {settings ? (
            <ModelList catalog={settings.catalog} error={settings.catalog_error} selected={selected} onSelect={next => onChange({ ...value, model: next, level: value.level })} />
          ) : (
            <p className="p-3 text-sm text-muted-foreground">Loading models…</p>
          )}
        </div>
        <ThinkingLevels levels={levels} value={level} onSelect={next => onChange({ ...value, level: next })} />
    </Picker>
  )
}

// choiceOverrides is what a new item sends: only a model or level that
// differs from the profile's own.
export function choiceOverrides(value: AgentChoice, settings: AgentSettings | undefined): { model?: string; reasoning?: string } {
  const own = settings ? shownSettings(settings, undefined) : { model: '', level: '' }
  return { ...(value.model && value.model !== own.model ? { model: value.model } : {}), ...(value.level && value.level !== own.level ? { reasoning: value.level } : {}) }
}

// EnvironmentPicker chooses the named environment an item is given, over its
// repository's default, or none. compact is the create box's chip; otherwise
// a plain outlined button, as in an item's details.
export function EnvironmentPicker({
  environments,
  value,
  onChange,
  disabled,
  compact = true,
}: {
  environments: Environment[]
  value: string
  onChange: (name: string) => void
  disabled?: boolean
  compact?: boolean
}) {
  const [open, setOpen] = useState(false)
  const choose = (name: string) => {
    setOpen(false)
    if (name !== value) onChange(name)
  }
  const options = [{ name: '', description: "The repository's default variables only" }, ...environments]
  return (
    <Picker
      open={open}
      onOpenChange={setOpen}
      title="Environment"
      trigger={
        <Button
          type="button"
          variant={compact ? 'ghost' : 'outline'}
          size={compact ? 'sm' : 'xs'}
          disabled={disabled}
          aria-label={`Environment: ${value || 'none'}`}
          className={compact ? cn(chip, chipShrink, 'max-w-36 gap-1') : 'max-w-full justify-start gap-1'}
        >
          <BracesIcon className="size-3.5 shrink-0" />
          <span className="truncate">{value ? (compact ? value : `${value}, over the default`) : compact ? 'Default env' : 'Default only'}</span>
          <ChevronDownIcon className="size-3 shrink-0 opacity-60" />
        </Button>
      }
    >
      <div className="flex flex-col p-1" role="radiogroup" aria-label="Environments">
        {options.map(option => (
          <button
            key={option.name || 'none'}
            type="button"
            role="radio"
            aria-checked={option.name === value}
            onClick={() => choose(option.name)}
            className={cn('flex w-full items-start gap-2 rounded-md px-2 py-2.5 text-left text-sm hover:bg-muted md:py-1.5', option.name === value && 'bg-muted')}
          >
            <CheckIcon className={cn('mt-0.5 size-4 shrink-0', option.name === value ? 'opacity-100' : 'opacity-0')} />
            <span className="min-w-0 flex-1">
              <span className="block truncate">{option.name || 'Default only'}</span>
              {option.description && <span className="block truncate text-xs text-muted-foreground">{option.description}</span>}
            </span>
          </button>
        ))}
      </div>
    </Picker>
  )
}

// MachinePicker chooses the machine new work runs on. logins names those the
// chosen agent has a login on, when known; the others say they have none.
export function MachinePicker({ machines, value, fallback, logins, onChange, disabled }: { machines: PlacementProfile[]; value: string; fallback: string; logins?: string[]; onChange: (name: string) => void; disabled?: boolean }) {
  const [open, setOpen] = useState(false)
  const current = machines.find(machine => machine.name === value)
  const label = current ? machineName(current) : value
  return (
    <Picker
      open={open}
      onOpenChange={setOpen}
      title="Machine"
      trigger={
        <Button type="button" variant="ghost" size="sm" disabled={disabled} aria-label={`Machine: ${label}`} className={cn(chip, chipShrink, 'max-w-36 gap-1')}>
          <MonitorIcon className="size-3.5 shrink-0" />
          <span className="truncate">{label}</span>
          <ChevronDownIcon className="size-3 shrink-0 opacity-60" />
        </Button>
      }
    >
      <div className="flex max-h-[60vh] flex-col overflow-y-auto p-1 md:max-h-72" role="radiogroup" aria-label="Machines">
        {machines.map(machine => {
          const about = [logins && !logins.includes(machine.name) && 'No login for this agent', machine.name === fallback && 'Default', machine.name === 'local' ? 'Where wi runs' : machine.driver].filter(Boolean).join(' · ')
          return (
            <button
              key={machine.name}
              type="button"
              role="radio"
              aria-checked={machine.name === value}
              onClick={() => {
                setOpen(false)
                onChange(machine.name)
              }}
              className={cn('flex w-full items-start gap-2 rounded-md px-2 py-2.5 text-left text-sm hover:bg-muted md:py-1.5', machine.name === value && 'bg-muted')}
            >
              <CheckIcon className={cn('mt-0.5 size-4 shrink-0', machine.name === value ? 'opacity-100' : 'opacity-0')} />
              <span className="min-w-0 flex-1">
                <span className="block truncate">{machineName(machine)}</span>
                <span className="block truncate text-xs text-muted-foreground">{about}</span>
              </span>
            </button>
          )
        })}
      </div>
    </Picker>
  )
}

// ProfilePicker chooses an existing item's agent profile among those that
// can take it over.
export function ProfilePicker({ profiles, value, onChange, disabled }: { profiles: AgentProfile[]; value: string; onChange: (name: string) => void; disabled?: boolean }) {
  const [open, setOpen] = useState(false)
  const current = profiles.find(p => p.name === value)
  const choose = (name: string) => {
    setOpen(false)
    if (name !== value) onChange(name)
  }
  return (
    <Picker
      open={open}
      onOpenChange={setOpen}
      title="Agent"
      trigger={
        <Button type="button" variant="outline" size="xs" disabled={disabled} aria-label={`Agent: ${value}`} className="max-w-full justify-start gap-1">
          <DriverLogo driver={current?.driver} />
          <span className="truncate">{current?.label || value}</span>
          <ChevronDownIcon className="size-3 shrink-0 opacity-60" />
        </Button>
      }
    >
      <div className="flex flex-col p-1" role="radiogroup" aria-label="Agents">
        {profiles.map(profile => (
          <button
            key={profile.name}
            type="button"
            role="radio"
            aria-checked={profile.name === value}
            onClick={() => choose(profile.name)}
            className={cn('flex w-full items-center gap-2 rounded-md px-2 py-2.5 text-left text-sm hover:bg-muted md:py-1.5', profile.name === value && 'bg-muted')}
          >
            <DriverLogo driver={profile.driver} />
            <span className="min-w-0 flex-1 truncate">{profile.label || profile.name}</span>
            <span className="text-xs text-muted-foreground">{driverNames[profile.driver ?? ''] ?? profile.driver}</span>
          </button>
        ))}
      </div>
    </Picker>
  )
}
