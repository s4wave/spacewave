import { SOParticipantRole } from '@s4wave/core/sobject/sobject.pb.js'

// hasSpaceRoles returns true when the provider projects participant roles.
//
// Local and cloud Spaces share one shared-object participant model, so the
// viewer's role governs both: a local reader who joined by invite is no
// more privileged than a cloud reader.
function hasSpaceRoles(providerId: string | undefined): boolean {
  return providerId === 'local' || providerId === 'spacewave'
}

// canRenameSpace returns true when the current session can rename the space.
export function canRenameSpace(
  providerId: string | undefined,
  canManageSharing: boolean,
): boolean {
  return hasSpaceRoles(providerId) && canManageSharing
}

// canDeleteSpaceObject returns true when the current session can mutate objects.
export function canDeleteSpaceObject(
  providerId: string | undefined,
  viewerRole: SOParticipantRole | undefined,
): boolean {
  return (
    hasSpaceRoles(providerId) &&
    (viewerRole === SOParticipantRole.SOParticipantRole_WRITER ||
      viewerRole === SOParticipantRole.SOParticipantRole_OWNER)
  )
}
