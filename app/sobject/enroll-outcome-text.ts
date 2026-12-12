import {
  SOParticipantAddOutcome,
  SOParticipantRole,
} from '@s4wave/core/sobject/sobject.pb.js'
import type { EnrollSpaceMemberResult } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

const participantRoleNames: Record<number, string> = {
  [SOParticipantRole.SOParticipantRole_READER]: 'reader',
  [SOParticipantRole.SOParticipantRole_WRITER]: 'writer',
  [SOParticipantRole.SOParticipantRole_OWNER]: 'owner',
}

// enrollOutcomeText describes what enrolling an account did across its
// session peers, or returns null when no peer reports an outcome. Added wins
// over raised, which wins over unchanged. The role is the highest held.
export function enrollOutcomeText(
  name: string,
  results: EnrollSpaceMemberResult[],
): string | null {
  const outcomes = results.map((r) => r.outcome ?? 0)
  const held = Math.max(0, ...results.map((r) => r.participantRole ?? 0))
  const role = participantRoleNames[held] ?? 'unknown'
  if (
    outcomes.includes(SOParticipantAddOutcome.SOParticipantAddOutcome_ADDED)
  ) {
    return `Added ${name} as ${role}`
  }
  if (
    outcomes.includes(SOParticipantAddOutcome.SOParticipantAddOutcome_RAISED)
  ) {
    return `${name} is now a ${role}`
  }
  if (
    outcomes.includes(SOParticipantAddOutcome.SOParticipantAddOutcome_UNCHANGED)
  ) {
    return `${name} already has ${role} access`
  }
  return null
}
