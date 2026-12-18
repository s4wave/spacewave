// The approval card from the person's side: the ask on screen open, ready
// to send, sending, refused, answered, closed or expired, and held while
// offline.

type Card = {
  phase: Record<number, string>
  draft: Record<number, string>
  at: number
  online: boolean
}

/** title names the approval card's chart. */
export const title = 'Approval card: answer, send, retry, lapse'

const lapsed: Record<string, string> = {
  sending: 'Sending',
  confirmed: 'Answered',
  closed: 'Closed',
  expired: 'Expired',
}

/**
 * state names what the person sees of the ask on screen. A phase that takes
 * no answer leads; an answerable ask reads Offline without a connection,
 * then Not sent after a refusal, then Ready while it holds an answer.
 */
export const state = (v: Card) => {
  // Phases that take no answer name themselves.
  const phase = v.phase[v.at]
  if (lapsed[phase]) return lapsed[phase]
  if (!v.online) return 'Offline'
  if (phase === 'failed') return 'Not sent'
  return v.draft[v.at] === 'some' ? 'Ready to send' : 'Open'
}

const pressed: Record<string, string> = {
  Send: 'Send',
  Retry: 'Try again',
}

/**
 * step labels an arrow with the press or event behind it. Moving between
 * asks and drafting draw only where they change what the person sees.
 */
export const step = (action: string, from: Card, to: Card) => {
  // Draw only arrows that change what the person sees.
  if (state(from) === state(to)) return null
  if (action === 'Pick')
    return to.phase[to.at] === 'sending' ? 'picks an option' : 'checks'
  if (action === 'Type') return to.draft[to.at] === 'some' ? 'types' : 'clears'
  if (action.startsWith('Settle'))
    return (
      {
        confirmed: 'recorded',
        failed: 'refused',
        closed: 'answered first elsewhere',
      }[to.phase[to.at]] ?? null
    )
  if (action.startsWith('Lapse'))
    return to.phase[to.at] === 'expired' ? 'expires' : 'closed elsewhere'
  if (action === 'Link') return to.online ? 'reconnects' : 'goes offline'
  // Moving between asks redraws the card rather than changing an ask.
  if (action === 'Prev' || action === 'Next_') return null
  return pressed[action] ?? null
}
