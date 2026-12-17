import { Link, useParams } from '@tanstack/react-router'
import { BarChart3Icon, BotIcon, KeyRoundIcon, BoxesIcon, CalendarClockIcon, ChevronRightIcon, FolderGitIcon, GaugeIcon, ShieldCheckIcon, SlidersHorizontalIcon } from 'lucide-react'
import { AccessSettings } from '@/components/settings/access-settings'
import { AccountSettings } from '@/components/settings/account-settings'
import { AddRepository } from '@/components/settings/add-repository'
import { AgentSettings } from '@/components/settings/agent-settings'
import { GeneralSettingsSection } from '@/components/settings/general-settings'
import { RemoteLine } from '@/components/settings/repository-settings'
import { PlacementSettings } from '@/components/settings/placement-settings'
import { PromptTemplateSettings } from '@/components/settings/prompt-template-settings'
import { ScheduleSettings } from '@/components/settings/schedule-settings'
import { SettingsLayout } from '@/components/settings/settings-layout'
import { TokenUsageSettings } from '@/components/settings/token-usage-settings'
import { UsageSettings } from '@/components/settings/usage-settings'
import { useRepositories } from '@/lib/queries'

// SettingsPage is Wi's own settings, for the whole installation; each
// repository has its settings page apart, reached from Repositories.
export function SettingsPage() {
  const { section } = useParams({ from: '/settings/$section' })
  const current = section === 'repositories' || section === 'agents' || section === 'accounts' || section === 'placements' || section === 'access' || section === 'usage' || section === 'token-usage' || section === 'schedules' || section === 'templates' ? section : 'general'
  const titles = { general: 'General', agents: 'Agents', accounts: 'Accounts', placements: 'Placements', access: "Agents' access", schedules: 'Schedules', templates: 'Prompt templates', usage: 'Quota', 'token-usage': 'Token usage', repositories: 'Repositories' }
  const nav = [
    { label: 'General', icon: SlidersHorizontalIcon, link: { to: '/settings/$section', params: { section: 'general' } }, current: current === 'general' },
    { label: 'Agents', icon: BotIcon, link: { to: '/settings/$section', params: { section: 'agents' } }, current: current === 'agents' },
    { label: 'Accounts', icon: KeyRoundIcon, link: { to: '/settings/$section', params: { section: 'accounts' } }, current: current === 'accounts' },
    { label: 'Placements', icon: BoxesIcon, link: { to: '/settings/$section', params: { section: 'placements' } }, current: current === 'placements' },
    { label: "Agents' access", icon: ShieldCheckIcon, link: { to: '/settings/$section', params: { section: 'access' } }, current: current === 'access' },
    { label: 'Prompt templates', icon: SlidersHorizontalIcon, link: { to: '/settings/$section', params: { section: 'templates' } }, current: current === 'templates' },
    { label: 'Schedules', icon: CalendarClockIcon, link: { to: '/settings/$section', params: { section: 'schedules' } }, current: current === 'schedules' },
    { label: 'Quota', icon: GaugeIcon, link: { to: '/settings/$section', params: { section: 'usage' } }, current: current === 'usage' },
    { label: 'Token usage', icon: BarChart3Icon, link: { to: '/settings/$section', params: { section: 'token-usage' } }, current: current === 'token-usage' },
    { label: 'Repositories', icon: FolderGitIcon, link: { to: '/settings/$section', params: { section: 'repositories' } }, current: current === 'repositories' },
  ] as const
  return (
    <SettingsLayout header={<h1 className="text-xl font-semibold">Settings</h1>} nav={[...nav]} title={titles[current]}>
      {current === 'general' ? (
        <GeneralSettingsSection />
      ) : current === 'agents' ? (
        <AgentSettings />
      ) : current === 'accounts' ? (
        <AccountSettings />
      ) : current === 'placements' ? (
        <PlacementSettings />
      ) : current === 'access' ? (
        <AccessSettings />
      ) : current === 'templates' ? (
        <PromptTemplateSettings />
      ) : current === 'schedules' ? (
        <ScheduleSettings />
      ) : current === 'usage' ? (
        <UsageSettings />
      ) : current === 'token-usage' ? (
        <TokenUsageSettings />
      ) : (
        <>
          <AddRepository />
          <RepositoryList />
        </>
      )}
    </SettingsLayout>
  )
}

// RepositoryList lists registered repositories; each opens its own settings.
function RepositoryList() {
  const { data, error } = useRepositories()
  if (error) return <p className="text-sm text-destructive">{(error as Error).message}</p>
  if (!data) return <p className="text-sm text-muted-foreground">Loading…</p>
  if (!data.length) return <p className="text-sm text-muted-foreground">No repositories are registered. Add one with wi repo add.</p>
  return (
    <ul className="divide-y rounded-lg border">
      {data.map(repository => (
        <li key={repository.id} className="flex items-center gap-3 px-4 py-3" data-repository={repository.id}>
          <div className="flex min-w-0 flex-1 flex-col gap-1">
            <Link to="/repositories/$repo/settings/$section" params={{ repo: repository.id, section: 'general' }} className="w-fit font-medium hover:text-sky-300 hover:underline">
              {repository.name}
            </Link>
            {repository.remote ? <RemoteLine remote={repository.remote} /> : <span className="text-sm text-muted-foreground">Local only</span>}
          </div>
          <Link
            to="/repositories/$repo/settings/$section"
            params={{ repo: repository.id, section: 'general' }}
            aria-label={`${repository.name} settings`}
            className="shrink-0 text-muted-foreground hover:text-foreground"
          >
            <ChevronRightIcon className="size-4" />
          </Link>
        </li>
      ))}
    </ul>
  )
}
