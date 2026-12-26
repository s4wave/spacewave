import { useMemo } from 'react'

import { EmailSection } from '@s4wave/app/session/dashboard/EmailSection.js'
import { SessionsSection } from '@s4wave/app/session/dashboard/SessionsSection.js'
import type { Account } from '@s4wave/sdk/account/account.js'
import {
  AccountSessionKind,
  type AccountSession,
} from '@s4wave/sdk/account/account.pb.js'
import type { EmailInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import {
  SessionContext,
  SessionRouteContext,
} from '@s4wave/web/contexts/resource-contexts.js'

import { held, never, ready, refused } from '../fixture-watch.js'

const cloud =
  AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_CLOUD_AUTH_SESSION
const local =
  AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_LOCAL_SESSION
const seen = new Date('2026-12-20T12:00:00Z')

interface Fixture {
  label: string
  // sessions is undefined while the devices load, or why they did not.
  sessions?: AccountSession[] | Error
  emails?: EmailInfo[]
}

// fixtures lists the two sections for accounts with no, one and many entries.
// The data is a demonstration.
const fixtures: Fixture[] = [
  { label: 'Loading' },
  { label: 'Nothing yet', sessions: [], emails: [] },
  {
    label: 'One device, one email',
    sessions: [
      { peerId: 'a', label: 'This device', currentSession: true, kind: local },
    ],
    emails: [{ email: 'casey@example.com', verified: true, primary: true }],
  },
  {
    label: 'Several of each',
    sessions: [
      {
        peerId: 'b',
        label: 'Safari on iPhone',
        kind: cloud,
        deviceType: 'web',
        clientName: 'Safari',
        os: 'iOS',
        location: 'Portland, OR',
        lastSeenAt: seen,
      },
      {
        peerId: 'a',
        label: 'Studio desktop',
        currentSession: true,
        kind: cloud,
        deviceType: 'desktop',
        clientName: 'Spacewave Desktop',
        os: 'macOS',
      },
      {
        peerId:
          '12D3KooWLongAAAAAAAAAAAAAtB4vmcUS12D3KooWLongAAAAAAAAAAAAAtB4vmcUS',
        kind: local,
        deviceType: 'linked',
        createdAt: seen,
      },
    ],
    emails: [
      { email: 'casey@example.com', verified: true, primary: true },
      { email: 'casey.studio@example.com', verified: true },
      {
        email:
          'a-new-address-that-runs-past-the-panel@long-company.example.com',
      },
    ],
  },
  {
    label: 'Devices failed',
    sessions: new Error('connection closed'),
    emails: [{ email: 'casey@example.com', verified: true, primary: true }],
  },
]

const route = { basePath: '/', navigate: () => {} }

// failing is a watch that ends with an error.
async function* failing<T>(error: Error): AsyncGenerator<T> {
  yield await Promise.reject<T>(error)
}

function AccountListsFixture({ label, sessions, emails }: Fixture) {
  const account = useMemo(
    () =>
      ready({
        watchSessions: (_: unknown, signal: AbortSignal) => {
          if (sessions instanceof Error) return failing(sessions)
          return sessions ? held({ sessions }, signal) : never(signal)
        },
        revokeSession: refused,
      } as unknown as Account),
    [sessions],
  )
  const session = useMemo(
    () =>
      ready({
        spacewave: {
          watchEmails: (signal: AbortSignal) =>
            emails ? held({ emails }, signal) : never(signal),
          sendVerificationEmail: () => Promise.resolve({ retryAfter: 60 }),
          verifyEmailCode: refused,
          addEmail: refused,
          removeEmail: refused,
          setPrimaryEmail: refused,
        },
      } as unknown as Session),
    [emails],
  )
  return (
    <section aria-label={label} className="w-full max-w-sm">
      <h2 className="text-foreground-alt/70 mb-3 text-xs">{label}</h2>
      <SessionContext.Provider resource={session}>
        <div className="space-y-6">
          <SessionsSection account={account} isLocal />
          <EmailSection />
        </div>
      </SessionContext.Provider>
    </section>
  )
}

// AccountListsDebug renders the Devices and Email sections of the account
// settings in each fixture state as one contact sheet.
export function AccountListsDebug() {
  return (
    <main className="bg-background-primary text-foreground h-full w-full overflow-auto px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-sm font-medium">Devices and email</h1>
      <SessionRouteContext.Provider value={route}>
        <div className="flex flex-wrap items-start gap-6">
          {fixtures.map((f) => (
            <AccountListsFixture key={f.label} {...f} />
          ))}
        </div>
      </SessionRouteContext.Provider>
    </main>
  )
}
