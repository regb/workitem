import type { ReactNode } from 'react'
import { Badge } from '@/components/ui/badge'
import type { PlacementProfile, SlotDriver } from '@/gen/wi/core/v1/placements_pb'
import { settingText } from '@/lib/placements'
import { usePlacements } from '@/lib/queries'

// PlacementSettings shows the placement profiles the caller may view, the
// same list as wi placement profile list, with the repositories each is the
// default of, and the slot drivers they can name. It only reads: profiles
// are changed with wi placement profile.
export function PlacementSettings() {
  const { data, error } = usePlacements()
  if (error) return <p className="text-sm text-destructive">{(error as Error).message}</p>
  if (!data) return <p className="text-sm text-muted-foreground">Loading…</p>
  return (
    <div className="flex flex-col gap-6">
      <p className="text-sm text-muted-foreground">
        A placement decides where an item's checkout and agent run, and with what environment. An item keeps the placement it was created with. Change profiles with{' '}
        <code className="font-mono text-xs">wi placement profile</code>; sandboxes and environments are the installation admin's.
      </p>
      <section className="flex flex-col gap-2" aria-label="Profiles">
        <h2 className="text-sm font-medium">Profiles</h2>
        <ul className="divide-y rounded-lg border">
          {data.profiles.map(profile => (
            <ProfileRow key={profile.name} profile={profile} defaults={data.defaults[profile.name] ?? []} installation={profile.name === data.installationDefault} />
          ))}
        </ul>
      </section>
      <section className="flex flex-col gap-2" aria-label="Slot drivers">
        <h2 className="text-sm font-medium">Slot drivers</h2>
        {data.drivers.length ? (
          <ul className="divide-y rounded-lg border">
            {data.drivers.map(driver => (
              <DriverRow key={driver.name} driver={driver} />
            ))}
          </ul>
        ) : (
          <p className="text-sm text-muted-foreground">No slot drivers.</p>
        )}
      </section>
    </div>
  )
}

function ProfileRow({ profile, defaults, installation }: { profile: PlacementProfile; defaults: string[]; installation: boolean }) {
  const settings = Object.entries(profile.config ?? {})
  const environment = Object.entries(profile.environment).sort(([a], [b]) => a.localeCompare(b))
  return (
    <li className="flex flex-col gap-2 px-4 py-3" data-placement={profile.name}>
      <span className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{profile.label || profile.name}</span>
        <span className="font-mono text-xs text-muted-foreground">{profile.name}</span>
        <Badge variant="outline">{profile.driver}</Badge>
        {installation && <Badge variant="outline">default</Badge>}
        {profile.isolation !== 'none' && <Badge className="bg-emerald-500/15 text-emerald-300">{profile.isolation} isolation</Badge>}
      </span>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-0.5 text-xs">
        <Entry name="checkout">{profile.checkoutMode}</Entry>
        {settings.map(([key, value]) => (
          <Entry key={key} name={key} mono>
            {settingText(value)}
          </Entry>
        ))}
        {environment.map(([name, value]) => (
          <Entry key={`env-${name}`} name="environment" mono>
            {name}={value}
          </Entry>
        ))}
        {profile.passEnvironment.length > 0 && (
          <Entry name="passes" mono>
            {profile.passEnvironment.join(', ')}
          </Entry>
        )}
      </dl>
      <span className="text-xs text-muted-foreground">{defaults.length ? `Default for ${defaults.join(', ')}` : 'Default for no repository'}</span>
    </li>
  )
}

function DriverRow({ driver }: { driver: SlotDriver }) {
  if (driver.error)
    return (
      <li className="flex flex-col gap-1 px-4 py-3" data-driver={driver.name}>
        <span className="font-medium">{driver.name}</span>
        <span className="text-xs text-destructive">{driver.error}</span>
      </li>
    )
  const features = [driver.mount && 'mounts', driver.sockets && 'sockets', driver.tty && 'terminals', driver.stop && 'stop', driver.persistent && 'persistent'].filter(Boolean)
  return (
    <li className="flex flex-col gap-1 px-4 py-3" data-driver={driver.name}>
      <span className="flex flex-wrap items-center gap-2">
        <span className="font-medium">{driver.name}</span>
        <span className="text-xs text-muted-foreground">
          isolation up to {driver.isolation}
          {!driver.builtIn && ', says its executable'}
        </span>
        {driver.version && <span className="font-mono text-xs text-muted-foreground">{driver.version}</span>}
      </span>
      {features.length > 0 && <span className="text-xs text-muted-foreground">{features.join(' · ')}</span>}
      {driver.settings.length > 0 && (
        <details className="text-xs">
          <summary className="cursor-pointer text-muted-foreground">Settings</summary>
          <dl className="mt-1 grid grid-cols-[auto_1fr] gap-x-4 gap-y-0.5">
            {driver.settings.map(setting => (
              <Entry key={setting.name} name={setting.name}>
                {setting.description}
                {setting.values.length > 0 && `: ${setting.values.join(', ')}`}
                <span className="text-muted-foreground"> ({[setting.secret ? 'secret' : setting.type, setting.required && 'required'].filter(Boolean).join(', ')})</span>
              </Entry>
            ))}
          </dl>
        </details>
      )}
    </li>
  )
}

function Entry({ name, mono, children }: { name: string; mono?: boolean; children: ReactNode }) {
  return (
    <div className="contents">
      <dt className="text-muted-foreground">{name}</dt>
      <dd className={`min-w-0 break-all ${mono ? 'font-mono' : ''}`}>{children}</dd>
    </div>
  )
}
