import type { SpaceSharingState } from '@s4wave/sdk/space/space.pb.js'

// deviceName identifies the member whose device holds peerID, or returns
// fallback when no participant lists that peer. Only the provider-attested
// username names a member: an account ID is an opaque key, so a member known
// only by one reads as "A member" and the ID stays in technical details.
export function deviceName(
  state: SpaceSharingState,
  peerID: string,
  fallback: string,
): string {
  const info = state.participantInfo?.find((p) => p.peerIds?.includes(peerID))
  if (!info) return fallback
  if (info.isSelf) return 'Your other device'
  return `${info.entityId || 'A member'}'s device`
}
