import {
  SOConfigChangeType,
  type SOConfigChangeState,
} from '@s4wave/core/sobject/sobject.pb.js'

// ConfigChangeView is what the person sees of this device's undecided change
// to who can use the Space and how. Every such change on this device waits
// while one is undecided, so each state says what it waits for.
export type ConfigChangeView =
  | {
      // uploads waits for Spacewave Cloud to hold this device's earlier edits.
      state: 'uploads'
      title: string
      detail: string
    }
  | {
      // sending is being sent to Spacewave Cloud or checked against it.
      state: 'sending'
      title: string
      detail: string
    }
  | {
      // retrying keeps failing. It retries on its own, or at once on request.
      state: 'retrying'
      title: string
      detail: string
      error: string
    }

// WAITERS names what waits behind an undecided change.
const WAITERS =
  'Invites, member changes and reopening the Space wait until it is confirmed.'

// configChangeView returns the view of the change, or null while no change
// waits.
export function configChangeView(
  change: SOConfigChangeState | undefined,
): ConfigChangeView | null {
  const name = configChangeName(change?.changeType)
  switch (change?.state?.case) {
    case 'uploads':
      return {
        state: 'uploads',
        title: `${name} waits for this device's edits to upload`,
        detail: `It is sent once Spacewave Cloud has the edits made before it. Keep this device online. ${WAITERS}`,
      }
    case 'sending':
      return {
        state: 'sending',
        title: `${name}…`,
        detail: `Confirming with Spacewave Cloud. ${WAITERS}`,
      }
    case 'retrying': {
      const since = change.state.value.failingSince
      const when = since
        ? ` since ${since.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })}`
        : ''
      return {
        state: 'retrying',
        title: `${name} is not confirmed yet`,
        detail: `Spacewave Cloud has not confirmed it${when}. It retries every few seconds. ${WAITERS}`,
        error: change.state.value.error ?? '',
      }
    }
    default:
      return null
  }
}

// configChangeName names a change of type t as an action in progress.
function configChangeName(t: SOConfigChangeType | undefined): string {
  switch (t) {
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_GENESIS:
      return 'Creating the Space'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT:
      return 'Adding a member'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT:
      return 'Removing a member'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_INVITE:
      return 'Creating an invite'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_REVOKE_INVITE:
      return 'Revoking an invite'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_INCREMENT_INVITE_USES:
      return 'Recording an invite use'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SELF_ENROLL_PEER:
      return 'Adding this device'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_TRANSFER_OWNERSHIP:
      return 'Transferring ownership'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SET_ROSTER:
      return 'Updating the members'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SET_SEQUENCER:
      return 'Changing how edits sync'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SET_CONTROL:
      return 'Changing who controls the Space'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_MERGE:
      return 'Merging sharing changes'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SKIP_OPERATION:
      return 'Skipping an edit'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_RECOVER_QUORUM:
      return 'Recovering Space quorum'
    default:
      return 'A sharing change'
  }
}
