import { useMemo } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  SessionDashboard,
  type SessionDashboardProps,
} from '@s4wave/app/session/dashboard/SessionDashboard.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import type { StorageBackendInfo } from '@s4wave/sdk/session/session.pb.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'

import { held, never, ready, refused } from '../fixture-watch.js'

interface Fixture extends SessionDashboardProps {
  label: string
  backends?: StorageBackendInfo[]
}

const personal = [
  { name: 'Household', source: 'created' },
  { name: 'Studio recordings', source: 'created', objectType: 'unixfs/fs' },
  {
    name: 'A shared Space whose name runs far past the width of the list it is in',
    source: 'shared',
  },
].map((space, i) => ({ id: `01m94pz${i}space0000000000000`, ...space }))

const many = Array.from({ length: 12 }, (_, i) => ({
  id: `01m94q${String(i).padStart(2, '0')}space000000000000`,
  name: `Project ${i + 1}`,
  source: 'created',
}))

// fixtures lists the home page for each kind of account, with no, a few and
// many Spaces. The data is a demonstration.
const fixtures: Fixture[] = [
  { label: 'New cloud account', spaces: [], isCloud: true },
  { label: 'New local account', spaces: [] },
  { label: 'Loading', spaces: undefined },
  { label: 'A few Spaces', spaces: personal },
  {
    label: 'Many Spaces, two organizations, a storage backend',
    isCloud: true,
    spaces: [
      ...many,
      { id: '01m94r0org00000000000000a', name: 'Roadmap', orgId: 'org-1' },
    ],
    orgs: [
      { id: 'org-1', displayName: 'Aperture Robotics' },
      { id: 'org-2', displayName: 'Night shift' },
    ],
    backends: [{ backend: { id: 'backend-1', displayName: 'Team bucket' } }],
  },
  { label: 'Read only, no Spaces', spaces: [], readOnly: true },
]

function HomeFixture({ label, backends, ...props }: Fixture) {
  const session = useMemo<Resource<Session>>(
    () =>
      ready({
        watchStorageBackends: (signal: AbortSignal) =>
          backends
            ? held({ storageBackends: backends }, signal)
            : never(signal),
        setLockMode: refused,
        spacewave: { createOrganization: refused },
      } as unknown as Session),
    [backends],
  )
  return (
    <section aria-label={label} className="w-full max-w-2xl">
      <h2 className="text-foreground-alt/70 mb-2 text-xs">{label}</h2>
      <div className="border-foreground/10 h-180 overflow-hidden rounded-lg border">
        <SessionContext.Provider resource={session}>
          <SessionDashboard {...props} />
        </SessionContext.Provider>
      </div>
    </section>
  )
}

// HomeDebug renders the session home page in each fixture state as one contact
// sheet.
export function HomeDebug() {
  return (
    <main className="bg-background-primary text-foreground h-full w-full overflow-auto px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-sm font-medium">Home</h1>
      <div className="flex flex-wrap gap-6">
        {fixtures.map((f) => (
          <HomeFixture key={f.label} {...f} />
        ))}
      </div>
    </main>
  )
}
