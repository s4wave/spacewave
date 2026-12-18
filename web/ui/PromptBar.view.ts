// The prompt bar from the person's side: an empty or written field, the
// source and command menus a word opens, a send in flight, and a running
// reply with Stop.

type Bar = {
  draft: string
  rows: string
  dismissed: boolean
  cmd: string
  run: string
}

/** title names the prompt bar's chart. */
export const title = 'Prompt bar: write, complete, send, stop'

/**
 * state names what the person sees. A send in flight and a stop in flight
 * lead, since they lock what the bar offers; then an open menu, then the
 * field. A running reply marks the field it sits under.
 */
export const state = (v: Bar) => {
  // Locking states lead; a running reply suffixes the field's state.
  if (v.cmd === 'sending') return 'Sending'
  if (v.run === 'stopping') return 'Stopping'
  const running = v.run === 'running' ? ', Stop' : ''
  if (!v.dismissed && v.draft === 'atWord') return `Source menu${running}`
  if (!v.dismissed && v.draft === 'slashWord') return `Command menu${running}`
  if (v.draft === 'empty') return `Empty${running}`
  return `Composing${running}`
}

const pressed: Record<string, string> = {
  Pick: 'pick',
  Dismiss: 'Escape',
  Send: 'Send',
  Stop: 'Stop',
}

/**
 * step labels an arrow with the press or event behind it. Typing reaches
 * every field state from every other, so it draws only where it opens a
 * menu.
 */
export const step = (action: string, from: Bar, to: Bar) => {
  // Draw only arrows that change what the person sees.
  if (state(from) === state(to)) return null
  if (action === 'Type') {
    if (to.draft === 'atWord') return 'types @'
    if (to.draft === 'slashWord') return 'types /'
    return null
  }
  if (action === 'SendEnds')
    return to.draft === 'empty' ? 'accepted' : 'refused'
  if (action === 'Work')
    return to.run === 'idle' ? 'reply ends' : 'stop not taken'
  return pressed[action] ?? null
}
