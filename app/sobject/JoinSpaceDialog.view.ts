// The dialog that joins a Space with an invite, as drawn.

type Join = {
  phase:
    | 'form'
    | 'sending'
    | 'failed'
    | 'waiting'
    | 'offline'
    | 'refused'
    | 'joined'
  code: boolean
  server: boolean
  dialog: 'open' | 'closed' | 'space'
}

const phases: Record<Join['phase'], string> = {
  form: 'Invite field',
  sending: 'Joining…',
  failed: 'Invite field, with what went wrong',
  waiting: 'Waiting for the owner',
  offline: 'The owner is offline',
  refused: 'This invite no longer works',
  joined: 'You joined the Space',
}

export const title = 'Join a Space'

export const state = (v: Join) => {
  if (v.dialog === 'closed') return 'The page under the dialog'
  if (v.dialog === 'space') return 'The Space'
  if (v.phase === 'offline' && v.server) return 'Invite and server fields'
  return phases[v.phase]
}

export const step = (action: string, from: Join, to: Join) => {
  if (action === 'Submit') {
    return from.phase === 'offline' || from.phase === 'waiting'
      ? 'the person tries again'
      : 'the person presses Join Space'
  }
  if (action === 'Answer') {
    if (to.phase === 'failed') return 'the invite cannot be read or sent'
    if (to.phase === 'waiting') return 'the owner must approve it'
    if (to.phase === 'offline') return 'nobody answers for the owner'
    if (to.phase === 'refused') return 'it was refused or has expired'
    return 'the owner accepts'
  }
  if (action === 'Edit' && from.phase === 'failed') return 'the person edits it'
  if (action === 'Edit' && from.phase === 'offline') {
    return 'the person changes the server'
  }
  if (action === 'UseAnother') return 'the person uses another invite'
  if (action === 'OpenSpace') return 'the person opens it'
  return null
}
