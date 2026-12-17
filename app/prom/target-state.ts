import { isTargetStale } from '@s4wave/sdk/prom/prom.js'
import type { TargetInfo, TargetStatus } from '@s4wave/sdk/prom/prom.pb.js'
import type { SpaceSharingState } from '@s4wave/sdk/space/space.pb.js'

// TargetState is what a member sees of a Scrape target. The process binding
// is local to each Device, so approved says only whether this Device
// approved the target.
export type TargetState =
  // No Device has scraped the target, and this Device has not approved it.
  | { state: 'unapproved' }
  // This Device approved the target and has not committed a scrape of it yet,
  // or is standing by for the Device that does.
  | { state: 'waiting' }
  // The latest scrape succeeded.
  | { state: 'up'; status: TargetStatus }
  // The latest scrape failed.
  | { state: 'down'; status: TargetStatus }
  // The scraping Device stopped committing.
  | { state: 'stale'; status: TargetStatus }
  // The scraping Device is no longer a member of the Space, so no Device
  // scrapes the target.
  | { state: 'departed'; status: TargetStatus }

// targetState derives the target's state from its info, whether this Device
// approved it, the time, and the Space's member peers. members is null while
// the membership is unknown, which claims no departure.
export function targetState(
  info: TargetInfo | undefined,
  approved: boolean,
  myPeerId: string,
  nowMs: number,
  members: ReadonlySet<string> | null = null,
): TargetState {
  const status = info?.status
  if (!info || !status)
    return approved ? { state: 'waiting' } : { state: 'unapproved' }
  // A Device removed from the Space commits no more scrapes. An approved
  // Device takes over at once and waits for its own first scrape.
  const peer = status.devicePeerId ?? ''
  if (members && peer && peer !== myPeerId && !members.has(peer)) {
    return approved ? { state: 'waiting' } : { state: 'departed', status }
  }
  if (isTargetStale(info, nowMs)) {
    // An approved Device stands by until the old writer goes stale, then
    // takes over. The approved Device is waiting for its own first scrape.
    if (approved && status.devicePeerId !== myPeerId)
      return { state: 'waiting' }
    return { state: 'stale', status }
  }
  return status.up ? { state: 'up', status } : { state: 'down', status }
}

// TargetAction is the one approval action a member can take on a target.
export type TargetAction = 'scrape-here' | 'take-over' | 'stop' | null

// targetAction returns the approval action offered in state: only a writer
// on a desktop Device changes approval, and taking over a live target is not
// offered.
export function targetAction(
  state: TargetState,
  approved: boolean,
  canApprove: boolean,
): TargetAction {
  if (!canApprove) return null
  if (approved) return 'stop'
  switch (state.state) {
    case 'unapproved':
    case 'waiting':
    case 'departed':
      return 'scrape-here'
    case 'stale':
      return 'take-over'
    case 'up':
    case 'down':
      return null
  }
}

// spaceMembers returns the session peers of the Space's members, or null
// while the sharing state is unknown or lists no member, which claims no
// departure.
export function spaceMembers(
  sharing: SpaceSharingState | null | undefined,
): ReadonlySet<string> | null {
  const peers = new Set<string>()
  for (const p of sharing?.participants ?? []) {
    if (p.peerId) peers.add(p.peerId)
  }
  for (const info of sharing?.participantInfo ?? []) {
    for (const id of info.peerIds ?? []) peers.add(id)
  }
  return peers.size > 0 ? peers : null
}
