import type { SpaceSharingState } from '@s4wave/sdk/space/space.pb.js'
import { shortPeer } from '@s4wave/app/prom/prom-view.js'

// memberName returns the name of the member whose session holds peerId:
// "you" for this member, otherwise their username, or a short peer ID when no
// participant lists peerId.
export function memberName(
  state: SpaceSharingState | null,
  peerId: string,
  myPeerId: string,
): string {
  if (peerId && peerId === myPeerId) return 'you'
  const info = state?.participantInfo?.find((p) => p.peerIds?.includes(peerId))
  if (info?.isSelf) return 'you'
  return info?.entityId || info?.accountId || `peer ${shortPeer(peerId)}`
}
