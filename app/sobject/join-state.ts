// The states of the join dialog, as in JoinSpaceDialog.tla.

type JoinPhase =
  | 'input'
  | 'resolving'
  | 'connecting'
  | 'pending'
  | 'owner_online_required'
  | 'rejected'
  | 'enrolled'
  | 'error'

export interface JoinState {
  code: string
  // serverAddr is the owner's UDP host:port a dev build may join through.
  serverAddr: string
  phase: JoinPhase
  error: string | undefined
  spaceId: string | undefined
}

export type JoinAction =
  | { type: 'reset' }
  | { type: 'set_code'; code: string }
  | { type: 'set_server_addr'; serverAddr: string }
  | { type: 'resolving' }
  | { type: 'connecting' }
  | { type: 'pending' }
  | { type: 'owner_online_required' }
  | { type: 'rejected' }
  | { type: 'enrolled'; spaceId: string }
  | { type: 'error'; message: string }

export const initialJoinState: JoinState = {
  code: '',
  serverAddr: '',
  phase: 'input',
  error: undefined,
  spaceId: undefined,
}

export function joinReducer(state: JoinState, action: JoinAction): JoinState {
  switch (action.type) {
    case 'reset':
      return initialJoinState
    case 'set_code':
      return {
        ...state,
        code: action.code,
        phase: 'input',
        error: undefined,
        spaceId: undefined,
      }
    case 'set_server_addr':
      return {
        ...state,
        serverAddr: action.serverAddr,
        phase: 'input',
        error: undefined,
        spaceId: undefined,
      }
    case 'resolving':
      return { ...state, phase: 'resolving', error: undefined }
    case 'connecting':
      return { ...state, phase: 'connecting' }
    case 'pending':
      return { ...state, phase: 'pending' }
    case 'owner_online_required':
      return { ...state, phase: 'owner_online_required' }
    case 'rejected':
      return { ...state, phase: 'rejected' }
    case 'enrolled':
      return { ...state, phase: 'enrolled', spaceId: action.spaceId }
    case 'error':
      return { ...state, phase: 'error', error: action.message }
  }
}

/** joinTitle names where the join is; an ending is its own title. */
export function joinTitle({ phase, serverAddr }: JoinState): string {
  switch (phase) {
    case 'enrolled':
      return 'You joined the Space'
    case 'pending':
      return 'Waiting for the owner'
    case 'owner_online_required':
      return serverAddr.trim()
        ? 'The server did not answer'
        : 'The owner is offline'
    case 'rejected':
      return 'This invite no longer works'
    default:
      return 'Join a Space'
  }
}
