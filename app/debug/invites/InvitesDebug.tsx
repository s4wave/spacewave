import type { ReactNode } from 'react'

import { InviteForm } from '@s4wave/app/sobject/AddUserDialog.js'
import { JoinSpaceForm } from '@s4wave/app/sobject/JoinSpaceDialog.js'
import type { InviteFlow } from '@s4wave/app/sobject/invite-flow.js'
import {
  initialJoinState,
  joinTitle,
  type JoinState,
} from '@s4wave/app/sobject/join-state.js'
import type { OrgMemberInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

const noop = () => {}
const done = () => Promise.resolve()

const flow: InviteFlow = {
  role: 'writer',
  limits: { maxUses: '1', expiresInHours: 24 },
  inviteResp: null,
  creating: false,
  error: undefined,
  copied: false,
  username: '',
  sentTo: '',
  usernameSent: false,
  hasSession: true,
  maxUses: 1,
  canCreate: true,
  shortCode: '',
  inviteLink: '',
  reset: noop,
  setRole: noop,
  setLimits: noop,
  setUsername: noop,
  createInvite: done,
  sendUsernameInvite: done,
  copy: done,
}

const members: OrgMemberInfo[] = [
  { id: '1', entityId: 'casey', subjectId: 'acct-1', roleId: 'org:owner' },
  { id: '2', entityId: 'alice', subjectId: 'acct-2', roleId: 'org:member' },
  { id: '3', subjectId: '01m94pz34eqysb4tq6a5k8n3xf', roleId: 'org:member' },
  {
    id: '4',
    entityId:
      'a-member-whose-provider-username-runs-far-past-the-width-of-the-dialog',
    subjectId: 'acct-4',
    roleId: 'org:member',
  },
]

const noOrg = { hasOrgTab: false, members: [], loading: false }

const invites: {
  label: string
  flow: Partial<InviteFlow>
  cloud?: boolean
  org?:
    | typeof noOrg
    | { hasOrgTab: true; members: OrgMemberInfo[]; loading: boolean }
}[] = [
  {
    label: 'Organization Space',
    flow: {},
    cloud: true,
    org: { hasOrgTab: true, members, loading: false },
  },
  {
    label: 'Organization members loading',
    flow: {},
    cloud: true,
    org: { hasOrgTab: true, members: [], loading: true },
  },
  { label: 'By username', flow: { username: 'casey' }, cloud: true },
  {
    label: 'Username not found',
    flow: { username: 'cassey', error: 'No account is named cassey' },
    cloud: true,
  },
  { label: 'Link, before it exists', flow: {} },
  {
    label: 'Link, uses not a number',
    flow: {
      limits: { maxUses: 'two', expiresInHours: 24 },
      maxUses: null,
      canCreate: false,
    },
  },
  {
    label: 'Link, ready to copy',
    flow: {
      inviteResp: { inviteMessage: {} },
      inviteLink: `https://spacewave.app/#/join/${'3mJr7AoUXx2Wqd'.repeat(8)}`,
    },
  },
]

const joins: {
  label: string
  state: Partial<JoinState>
  backfill?: boolean
  server?: boolean
}[] = [
  { label: 'Empty', state: {} },
  { label: 'Joining', state: { code: 'K7QX-93FM', phase: 'connecting' } },
  {
    label: 'Failed',
    state: {
      code: 'https://spacewave.app/#/join/3mJr7',
      phase: 'error',
      error:
        'This invite link is incomplete or damaged. Copy the whole link, or ask for a new one.',
    },
  },
  {
    label: 'Waiting for the owner',
    state: { phase: 'pending' },
    backfill: true,
  },
  { label: 'Owner offline', state: { phase: 'owner_online_required' } },
  {
    label: 'Server did not answer',
    state: {
      code: 'https://spacewave.app/#/join/3mJr7AoUXx2Wqd',
      serverAddr: '100.64.0.1:4101',
      phase: 'owner_online_required',
    },
    server: true,
  },
  { label: 'Refused', state: { phase: 'rejected' } },
  { label: 'Joined', state: { phase: 'enrolled', spaceId: 'space-1' } },
]

// DialogFixture frames a dialog's body as the dialog would, so every state
// shows at once.
function DialogFixture({
  label,
  title,
  children,
}: {
  label: string
  title: string
  children: ReactNode
}) {
  return (
    <section aria-label={label} className="w-full max-w-md">
      <h2 className="text-foreground-alt/70 mb-2 text-xs">{label}</h2>
      <div className="bg-background grid gap-4 rounded-lg border p-6 shadow-lg">
        <h3 className="text-lg leading-snug font-semibold">{title}</h3>
        {children}
      </div>
    </section>
  )
}

// InvitesDebug renders the invite and join dialogs in each state as one
// contact sheet, with demonstration data.
export function InvitesDebug() {
  return (
    <main className="bg-background-primary text-foreground h-full w-full overflow-auto px-4 py-8 sm:px-6">
      <h1 className="mb-6 text-sm font-medium">Invites</h1>
      <div className="flex flex-wrap items-start gap-6">
        {invites.map((f) => (
          <DialogFixture
            key={f.label}
            label={f.label}
            title="Invite people to Household"
          >
            <InviteForm
              flow={{ ...flow, ...f.flow }}
              session={null}
              spaceId="space-1"
              isCloudProvider={!!f.cloud}
              org={f.org ?? noOrg}
            />
          </DialogFixture>
        ))}
        {joins.map((f) => (
          <DialogFixture
            key={f.label}
            label={f.label}
            title={joinTitle({ ...initialJoinState, ...f.state })}
          >
            <JoinSpaceForm
              state={{ ...initialJoinState, ...f.state }}
              isCloud={!f.server}
              hasSession
              peerId={
                f.server
                  ? '12D3KooWLongAAAAAAAAAAAAAtB4vmcUS12D3KooWLongAAAAAAAAAAAAAtB4vmcUS'
                  : ''
              }
              showServer={!!f.server}
              backfill={!!f.backfill}
              onBackfillChange={noop}
              onEdit={noop}
              onSubmit={noop}
              onOpen={noop}
              onClose={noop}
            />
          </DialogFixture>
        ))}
      </div>
    </main>
  )
}
