import { useMemo, type ReactNode } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { Config as BlockEncConfig } from '@go/github.com/s4wave/spacewave/db/block/transform/blockenc/blockenc.pb.js'
import { BlockEnc } from '@go/github.com/s4wave/spacewave/db/util/blockenc/blockenc.pb.js'
import { SpaceSettings } from '@s4wave/app/space/SpaceSettings.js'
import {
  SOConfigChangeType,
  SOParticipantRole,
  type SharedObjectHealth,
} from '@s4wave/core/sobject/sobject.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import type { StorageBackendInfo } from '@s4wave/sdk/session/session.pb.js'
import type { SharedObject } from '@s4wave/sdk/sobject/sobject.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import type { SpaceContents } from '@s4wave/sdk/space/contents.js'
import {
  SpaceControl,
  SpacePluginLifecycleState,
  SpaceSequencer,
  type QuorumHealthState,
  type SpaceContentsState,
  type SpaceSharingState,
  type SpaceState,
} from '@s4wave/sdk/space/space.pb.js'
import type { EngineWorldState } from '@s4wave/sdk/world/engine-state.js'
import {
  SessionContext,
  SharedObjectContext,
  SpaceContentsContext,
  SpaceContext,
} from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'

const spaceId = '01m94pz0space0000000000000'
const selfPeer = '12D3KooWSelfAAAAAAAAAAAAswAPozWD'
const alicePeer = '12D3KooWAliceAAAAAAAAAAAbT3q9axu'
const bobPeer = '12D3KooWBobAAAAAAAAAAAAAA5VeEMzc2'

// Fixture is one state of the Space settings: the watched state each section
// reads, as demonstration data.
interface Fixture {
  label: string
  sharing: SpaceSharingState
  spaceState: SpaceState
  quorum?: QuorumHealthState
  health?: SharedObjectHealth
  backfill?: boolean
  backends: StorageBackendInfo[]
  contents?: SpaceContentsState
  orgId?: string
  // viewer leaves out the actions that export and delete the Space.
  viewer?: boolean
}

const encrypted: SpaceState['transformInfo'] = {
  steps: [
    {
      id: 'hydra/transform/blockenc',
      config: BlockEncConfig.toBinary({
        blockEnc: BlockEnc.BlockEnc_AES_256_GCM,
      }),
    },
  ],
  grantCount: 3,
  storageBytes: 48_234_496n,
}

const members: SpaceSharingState['participantInfo'] = [
  {
    entityId: 'casey',
    peerIds: [selfPeer],
    role: SOParticipantRole.SOParticipantRole_OWNER,
    isSelf: true,
  },
  {
    entityId: 'alice',
    peerIds: [alicePeer],
    role: SOParticipantRole.SOParticipantRole_OWNER,
  },
  {
    entityId: 'bob',
    peerIds: [bobPeer],
    role: SOParticipantRole.SOParticipantRole_WRITER,
  },
]

// fixtures lists the settings for an owner of a quiet Space, a voter in a
// group-controlled Space with everything waiting or failing at once, and a
// member who can change nothing whose device has not read most state yet.
const fixtures: Fixture[] = [
  {
    label: 'Owner: quiet Space on Spacewave Cloud',
    sharing: {
      canManage: true,
      canSetControl: true,
      control: SpaceControl.SpaceControl_OWNER,
      sequencer: SpaceSequencer.SpaceSequencer_MERGE,
      sequencerChoices: [
        SpaceSequencer.SpaceSequencer_MERGE,
        SpaceSequencer.SpaceSequencer_PROVIDER,
      ],
      participantInfo: members,
    },
    spaceState: {
      ready: true,
      settings: { indexPath: 'object-layout/main' },
      transformInfo: encrypted,
    },
    quorum: {
      hasRecoveryEnvelope: true,
      recoverySharesHandedOut: true,
      sharesNeeded: 2,
      totalShares: 3,
    },
    health: {
      syncPeers: [{ peerId: alicePeer, connected: true, since: new Date() }],
    },
    backfill: false,
    backends: [],
    contents: {
      plugins: [
        {
          pluginId: 'spacewave-notes',
          loaded: true,
          state: SpacePluginLifecycleState.SpacePluginLifecycleState_LOADED,
        },
        {
          pluginId: 'spacewave-v86',
          state: SpacePluginLifecycleState.SpacePluginLifecycleState_LOADING,
        },
      ],
    },
  },
  {
    label: 'Voter: group control, lost main device, degraded quorum',
    sharing: {
      canVote: true,
      canSetControl: true,
      control: SpaceControl.SpaceControl_GROUP,
      totalWeight: 3n,
      quorumWeight: 3n,
      sequencer: SpaceSequencer.SpaceSequencer_OTHER_DEVICE,
      sequencerPeerId: alicePeer,
      sequencerChoices: [
        SpaceSequencer.SpaceSequencer_MERGE,
        SpaceSequencer.SpaceSequencer_THIS_DEVICE,
      ],
      participantInfo: members,
      groupChanges: [
        {
          hash: new Uint8Array([1, 2]),
          changeType:
            SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT,
          removedPeerIds: [bobPeer],
          control: SpaceControl.SpaceControl_GROUP,
          weight: 2n,
        },
        {
          hash: new Uint8Array([3, 4]),
          changeType: SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT,
          control: SpaceControl.SpaceControl_GROUP,
          weight: 1n,
          viewerAgreed: true,
        },
      ],
    },
    spaceState: {
      ready: true,
      settings: {},
      transformInfo: encrypted,
    },
    quorum: {
      degraded: true,
      hasRecoveryEnvelope: true,
      sharesNeeded: 2,
      totalShares: 3,
      unreachableVoterPeerIds: [alicePeer],
    },
    health: {
      unorderedCount: 3,
      syncPeers: [
        { peerId: bobPeer, connected: true, since: new Date() },
        {
          peerId: alicePeer,
          connected: false,
          since: new Date(),
          error: 'stream reset by peer',
        },
      ],
      configChange: {
        changeType: SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_INVITE,
        state: {
          case: 'retrying',
          value: { error: 'unauthorized', failingSince: new Date() },
        },
      },
    },
    backfill: true,
    backends: [
      {
        backend: {
          id: 'backend-1',
          displayName: 'Team bucket',
          s3: {
            endpoint: 'https://s3.us-west-002.backblazeb2.com',
            region: 'us-west-002',
            bucket: 'aperture-spaces',
          },
        },
        placedSpaces: [{ spaceId }],
      },
    ],
    contents: {
      requestedPluginIds: ['glados-core'],
      plugins: [
        {
          pluginId: 'spacewave-notes',
          loaded: true,
          account: true,
          state: SpacePluginLifecycleState.SpacePluginLifecycleState_LOADED,
        },
        {
          pluginId: 'spacewave-chat',
          description: 'Realtime chat rooms',
          state: SpacePluginLifecycleState.SpacePluginLifecycleState_FAILED,
          detail: 'fetch plugin manifest: copy failed',
        },
        {
          pluginId: 'spacewave-v86',
          state: SpacePluginLifecycleState.SpacePluginLifecycleState_RETRYING,
        },
      ],
      availablePlugins: [{ pluginId: 'spacewave-v86', background: true }],
    },
    orgId: 'org-1',
  },
  {
    label: 'Member: nothing to change, state still arriving',
    sharing: {
      control: SpaceControl.SpaceControl_OWNER,
      sequencer: SpaceSequencer.SpaceSequencer_PROVIDER,
      sequencerChoices: [],
      participantInfo: members,
    },
    spaceState: { ready: true, settings: {} },
    backends: [],
    viewer: true,
  },
]

// held yields one value and then stays open until the watcher leaves, as a
// watch stream with no further change does.
async function* held<T>(value: T, signal: AbortSignal): AsyncGenerator<T> {
  yield value
  await new Promise<void>((resolve) =>
    signal.addEventListener('abort', () => resolve(), { once: true }),
  )
}

// never is a watch whose first value has not arrived.
function never<T>(signal: AbortSignal): AsyncIterable<T> {
  const done = new Promise<IteratorResult<T>>((resolve) =>
    signal.addEventListener(
      'abort',
      () => resolve({ done: true, value: undefined }),
      { once: true },
    ),
  )
  return { [Symbol.asyncIterator]: () => ({ next: () => done }) }
}

// refused is the outcome of every write the demonstration offers.
function refused(): Promise<never> {
  return Promise.reject(new Error('Demonstration data cannot be changed'))
}

function ready<T>(value: T): Resource<T> {
  return { value, loading: false, error: null, retry: () => {} }
}

// fakeSession answers the watches and reads the settings sections make on the
// Session, from the fixture.
function fakeSession(f: Fixture): Session {
  return {
    watchSharedObjectHealth: (_: unknown, signal: AbortSignal) =>
      f.health ? held({ health: f.health }, signal) : never(signal),
    watchStorageBackends: (signal: AbortSignal) =>
      held({ storageBackends: f.backends }, signal),
    watchSpaceStorage: (_: string, signal: AbortSignal) =>
      held(
        {
          storageBackendId: 'backend-1',
          pendingBlocks: 12n,
          pendingBytes: 3_145_728n,
        },
        signal,
      ),
    watchResourcesList: (_: unknown, signal: AbortSignal) =>
      held({ spacesList: [] }, signal),
    getSessionInfo: () =>
      Promise.resolve({
        sessionRef: {
          providerResourceRef: {
            providerId: 'spacewave',
            providerAccountId: 'casey',
          },
        },
      }),
    setBackgroundPlugin: refused,
    spacewave: { retrySharedObjectConfigChange: refused },
  } as unknown as Session
}

// fakeSpace answers the Space watches from the fixture and refuses writes.
function fakeSpace(f: Fixture): Space {
  return {
    id: 1,
    watchSpaceBackfill: (_: unknown, signal: AbortSignal) =>
      f.backfill === undefined
        ? never(signal)
        : held({ backfill: f.backfill }, signal),
    setSpaceBackfill: refused,
    setSpaceSequencer: refused,
    setSpaceControl: refused,
    approveSpaceChange: refused,
    executeQuorumRecovery: refused,
    createRecoveryShares: () =>
      Promise.resolve({
        sharesNeeded: 2,
        shares: ['A', 'B', 'C'].map((c) => `SWREC1-${c.repeat(91)}`),
      }),
    confirmRecoveryShares: () => Promise.resolve({ accepted: false }),
    addSpacePlugin: refused,
    removeSpacePlugin: refused,
    importSpacePlugin: refused,
    buildSpacePlugin: refused,
  } as unknown as Space
}

function FixtureProviders({
  f,
  children,
}: {
  f: Fixture
  children: ReactNode
}) {
  const session = useMemo(() => ready(fakeSession(f)), [f])
  const space = useMemo(() => ready(fakeSpace(f)), [f])
  const contents = useMemo(
    () =>
      ready({
        watchState: (_: unknown, signal: AbortSignal) =>
          f.contents ? held(f.contents, signal) : never(signal),
      } as unknown as SpaceContents),
    [f],
  )
  const sharedObject = useMemo(
    () =>
      ready({
        meta: {
          sharedObjectId: spaceId,
          blockStoreId: '01m94pz0blocks000000000000',
          peerId: selfPeer,
        },
      } as unknown as SharedObject),
    [],
  )
  const world = useMemo<Resource<EngineWorldState>>(
    () => ({ value: null, loading: true, error: null, retry: () => {} }),
    [],
  )
  return (
    <SessionContext.Provider resource={session}>
      <SharedObjectContext.Provider resource={sharedObject}>
        <SpaceContext.Provider resource={space}>
          <SpaceContentsContext.Provider resource={contents}>
            <SpaceContainerContext.Provider
              spaceId={spaceId}
              spaceState={f.spaceState}
              spaceSharingState={f.sharing}
              quorumHealthState={f.quorum}
              orgState={
                f.orgId
                  ? {
                      organization: {
                        displayName: 'Aperture Robotics',
                        role: 'org:owner',
                      },
                    }
                  : undefined
              }
              spaceWorldResource={world}
              spaceWorld={{} as EngineWorldState}
              navigateToRoot={() => {}}
              navigateToObjects={() => {}}
              openObjectInNewTab={() => {}}
              navigateToSubPath={() => {}}
            >
              {children}
            </SpaceContainerContext.Provider>
          </SpaceContentsContext.Provider>
        </SpaceContext.Provider>
      </SharedObjectContext.Provider>
    </SessionContext.Provider>
  )
}

const noop = () => {}

// SpaceSettingsDebug renders the Settings lens of the Space Inspector in each
// fixture state as one contact sheet, with demonstration data. Writes are
// refused, so a pressed choice returns to the watched one.
export function SpaceSettingsDebug() {
  return (
    <main className="bg-background-primary text-foreground h-full w-full overflow-auto px-6 py-8">
      <h1 className="mb-1 text-sm font-medium">Space settings</h1>
      <p className="text-foreground-alt/60 mb-6 text-xs">
        Demonstration data. Each column is the Settings lens in one state.
      </p>
      <div className="flex flex-wrap items-start gap-6">
        {fixtures.map((f) => (
          <section
            key={f.label}
            aria-label={f.label}
            className="w-full max-w-md"
          >
            <h2 className="text-foreground-alt/70 mb-3 text-xs">{f.label}</h2>
            <FixtureProviders f={f}>
              <SpaceSettings
                orgId={f.orgId}
                onExport={f.viewer ? undefined : noop}
                onDelete={f.viewer ? undefined : noop}
              />
            </FixtureProviders>
          </section>
        ))}
      </div>
    </main>
  )
}
