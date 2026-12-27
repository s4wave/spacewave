import { SOParticipantRole } from '@s4wave/core/sobject/sobject.pb.js'
import {
  SpaceControl,
  type SpaceParticipantInfo,
  type SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import {
  type PanelState,
  SpaceMembersPanelView,
} from '@s4wave/app/sobject/SpaceMembersPanel.js'

const owner = SOParticipantRole.SOParticipantRole_OWNER
const writer = SOParticipantRole.SOParticipantRole_WRITER
const reader = SOParticipantRole.SOParticipantRole_READER

// Demonstration members: one of each kind the sharing state lists.
const self: SpaceParticipantInfo = {
  entityId: 'casey',
  accountId: '01m94pz0self00000000000000',
  peerIds: ['12D3KooWSelfAAAAAAAAAAAAswAPozWD'],
  role: owner,
  isSelf: true,
}
const named: SpaceParticipantInfo = {
  entityId: 'alice',
  accountId: '01m94pz6qg6cd6t4mfwxd7n71a',
  peerIds: [
    '12D3KooWAliceAAAAAAAAAAAbT3q9axu',
    '12D3KooWAliceBBBBBBBBBBBB5VeEMzc2',
  ],
  role: writer,
}
const unnamed: SpaceParticipantInfo = {
  accountId: '01m94pz34eqysb4tq6a5k8n3xf',
  peerIds: [
    '12D3KooWUnnamedAAAAAAAAAwtHC8cuP',
    '12D3KooWUnnamedBBBBBBBBB6JEj8FEk',
  ],
  role: writer,
}
const bare: SpaceParticipantInfo = {
  peerIds: ['12D3KooWBareAAAAAAAAAAAAAwLmetuDw'],
  role: owner,
}
const disputed: SpaceParticipantInfo = {
  accountId: '01m94q7c70g64q09nj9mgzaza7',
  accountDisputed: true,
  peerIds: ['12D3KooWClaimAAAAAAAAAAAAdE2Jih9d'],
  role: writer,
}
const longName: SpaceParticipantInfo = {
  entityId:
    'a-member-whose-provider-username-runs-far-past-the-width-of-the-panel',
  accountId: '01m94q7c70g64q09nj9mgzzzzz',
  peerIds: ['12D3KooWLongAAAAAAAAAAAAAtB4vmcUS'],
  role: reader,
}

const many = [unnamed, bare, named, disputed, self, longName]

const idle: PanelState = {
  confirmingMember: undefined,
  removingMember: undefined,
  revokingInvite: undefined,
  processingEntry: undefined,
  error: undefined,
}

interface Fixture {
  label: string
  sharing: SpaceSharingState | undefined
  state?: PanelState
  narrow?: boolean
}

const managed = (participantInfo: SpaceParticipantInfo[]) => ({
  canManage: true,
  participantInfo,
})

// fixtures lists the panel in each state SpaceMembersPanel.tla reaches, for
// a manager and a viewer, with empty, one and many members.
const fixtures: Fixture[] = [
  { label: 'Loading members', sharing: undefined },
  { label: 'Manager: only you listed', sharing: managed([self]) },
  { label: 'Manager: many members', sharing: managed(many) },
  {
    label: 'Viewer: many members, nothing to press',
    sharing: { canManage: false, participantInfo: many },
  },
  {
    label: 'Manager: asked to confirm',
    sharing: managed(many),
    state: { ...idle, confirmingMember: named.accountId },
  },
  {
    label: 'Voter under group control: asked to confirm',
    sharing: {
      control: SpaceControl.SpaceControl_GROUP,
      canVote: true,
      participantInfo: many,
    },
    state: { ...idle, confirmingMember: named.accountId },
  },
  {
    label: 'Manager: removing',
    sharing: managed(many),
    state: { ...idle, removingMember: named.accountId },
  },
  {
    label: 'Manager: removal failed',
    sharing: managed(many),
    state: { ...idle, error: 'The Space is read only until it opens' },
  },
  {
    label: 'Manager: a request to join and two invites',
    sharing: {
      ...managed([self, named]),
      mailboxEntries: [
        {
          id: 7n,
          status: 'pending',
          entityId: 'dana',
          accountId: '01m94q9d2k7r5v8w1x3y6z0abc',
          peerId: '12D3KooWDanaAAAAAAAAAAAAAk4RtYpQs',
          inviteId: '01m94qinvite0000000000001',
        },
      ],
      invites: [
        {
          inviteId: '01m94qinvite0000000000001',
          uses: 1,
          maxUses: 5,
          role: writer,
        },
        { inviteId: '01m94qinvite0000000000002', role: reader },
      ],
    },
  },
  {
    label: 'Manager: narrow panel, asked to confirm',
    sharing: managed(many),
    state: { ...idle, confirmingMember: unnamed.accountId },
    narrow: true,
  },
]

const noop = () => {}

// SpaceMembersDebug renders the Space members panel in each reachable state
// as one contact sheet, with demonstration members.
export function SpaceMembersDebug() {
  return (
    <main className="bg-background-primary text-foreground h-full w-full overflow-auto px-6 py-8">
      <h1 className="mb-1 text-sm font-medium">Space members</h1>
      <p className="text-foreground-alt/60 mb-6 text-xs">
        Demonstration data. Each panel is one state of SpaceMembersPanel.tla.
      </p>
      <div className="flex flex-wrap gap-6">
        {fixtures.map((f) => (
          <section
            key={f.label}
            aria-label={f.label}
            className={f.narrow ? 'w-72 max-w-full' : 'w-full max-w-md'}
          >
            <h2 className="text-foreground-alt/70 mb-2 text-xs">{f.label}</h2>
            <SpaceMembersPanelView
              sharingState={f.sharing}
              state={f.state ?? idle}
              onAskRemove={noop}
              onCancelRemove={noop}
              onRemove={noop}
              onRevoke={noop}
              onProcess={noop}
            />
          </section>
        ))}
      </div>
    </main>
  )
}
