import type { SOSyncPeer } from '@s4wave/core/sobject/sobject.pb.js'
import type { SpaceSharingState } from '@s4wave/sdk/space/space.pb.js'
import { cn } from '@s4wave/web/style/utils.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'

import { deviceName } from './device-name.js'

// SyncPeerList shows this device's sync stream with each other device that
// has synced the Space since this device started, and whether the stream still
// runs. A device that drops is ordinary, so a disconnected row stays neutral;
// the transport error and the IDs show only with the technical details.
export function SyncPeerList({
  state,
  peers,
  showDetails,
}: {
  state: SpaceSharingState
  peers: SOSyncPeer[]
  showDetails: boolean
}) {
  return (
    <div className="space-y-1">
      <h4 className="text-foreground-alt text-xs select-none">Other devices</h4>
      {peers.length === 0 ? (
        <p className="text-foreground-alt text-xs">
          No other device has synced since this device started.
        </p>
      ) : (
        <ul
          className="divide-foreground/6 border-foreground/6 divide-y rounded-md border"
          aria-label="Other devices"
        >
          {peers.map((peer) => (
            <SyncPeerRow
              key={peer.peerId}
              state={state}
              peer={peer}
              showDetails={showDetails}
            />
          ))}
        </ul>
      )}
    </div>
  )
}

// SyncPeerRow is one device: a status dot, the device's name and its
// connection state on one line, then its error and IDs under the technical
// details.
function SyncPeerRow({
  state,
  peer,
  showDetails,
}: {
  state: SpaceSharingState
  peer: SOSyncPeer
  showDetails: boolean
}) {
  const name = deviceName(state, peer.peerId ?? '', 'Unknown device')
  return (
    <li className="space-y-1 px-2.5 py-1.5 text-xs">
      <div className="flex min-w-0 items-center gap-2">
        <span
          aria-hidden
          className={cn(
            'size-1.5 shrink-0 rounded-full',
            peer.connected ? 'bg-success' : 'bg-foreground-alt/40',
          )}
        />
        <span className="text-foreground min-w-0 flex-1 truncate" title={name}>
          {name}
        </span>
        <span className="text-foreground-alt shrink-0 tabular-nums">
          {peerStatus(peer)}
        </span>
      </div>
      {showDetails && peer.peerId && (
        <FactList>
          <FactRow label="Peer ID" value={peer.peerId} />
        </FactList>
      )}
      {showDetails && !peer.connected && peer.error && (
        <p className="text-foreground-alt break-words">
          <span className="text-foreground-alt/60">Last error: </span>
          {peer.error}
        </p>
      )}
    </li>
  )
}

// peerStatus says whether the stream runs and since when.
function peerStatus(peer: SOSyncPeer): string {
  const state = peer.connected ? 'Connected' : 'Disconnected'
  if (!peer.since) return state
  const since = peer.since.toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  })
  return `${state} since ${since}`
}
