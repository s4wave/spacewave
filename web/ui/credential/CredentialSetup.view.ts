// The credential card from the person's side: the form, the check with
// the service, a refusal, and the connected keys.

type Card = { phase: string; err: string[]; refused: string }

/** title names the credential card's chart. */
export const title = 'Credential setup: connect, refuse, replace'

/**
 * state names what the person sees: the form, the form with what is
 * wrong, the check, or the masked keys.
 */
export const state = (v: Card) => {
  // Name the phase, and on the form whether something is marked wrong.
  if (v.phase === 'checking') return 'Checking the keys'
  if (v.phase === 'connected') return 'Connected'
  if (v.refused !== 'none') return 'Refused by the service'
  return v.err.length ? 'Form with errors' : 'Form'
}

/** step labels an arrow with the press or reply behind it. */
export const step = (action: string, from: Card, to: Card) => {
  // Draw only arrows that change what the person sees.
  if (state(from) === state(to)) return null
  const words: Record<string, string> = {
    Connect: 'Connect',
    Accept: 'service accepts',
    Refuse: 'service refuses',
    Replace: 'Replace keys',
    Cancel: 'Cancel',
    Edit: 'edits',
    Paste: 'pastes',
  }
  return words[action] ?? null
}
