import type { ChatMentions } from '@s4wave/sdk/chat/room-summary.js'

// MentionOption is one entry of the mention menu: a person by the ID that
// m.mentions user_ids carries, or the whole room.
export type MentionOption =
  | { kind: 'person'; personId: string }
  | { kind: 'room' }

// MentionQuery is the @ token the caret sits in: the text from start, which
// holds the @, up to end, the caret.
export interface MentionQuery {
  start: number
  end: number
  query: string
}

// ComposedMessage is what a composer sends: the trimmed text and the
// mentions the reader chose that the text still names.
export interface ComposedMessage {
  text: string
  mentions: ChatMentions | null
}

// ComposerState is a composer's draft, its send, and its mention menu.
export interface ComposerState {
  // text is the draft.
  text: string
  // sending reports a send in flight, which locks the draft.
  sending: boolean
  // error says why the last send failed, empty after an edit or a send.
  error: string
  // mention is the @ token being typed, null when the menu is closed.
  mention: MentionQuery | null
  // active is the highlighted menu entry, clamped to the options on read.
  active: number
  // dismissedStart is where the token the reader closed with Escape starts,
  // so the menu stays closed until the caret enters another token.
  dismissedStart: number | null
  // chosen are the mentions picked from the menu since the last send.
  chosen: MentionOption[]
  // caret is where the caret goes after a pick rewrote the draft, null once
  // the textarea holds it.
  caret: number | null
}

// ComposerEvent is a change to a composer from the reader or its send.
export type ComposerEvent =
  | { kind: 'edit'; text: string; caret: number }
  | { kind: 'caret'; caret: number }
  | { kind: 'move'; delta: number; count: number }
  | { kind: 'dismiss' }
  | { kind: 'choose'; option: MentionOption }
  | { kind: 'caret-placed' }
  | { kind: 'send' }
  | { kind: 'sent' }
  | { kind: 'failed'; error: string }

// initialComposerState is an empty composer with its menu closed.
export const initialComposerState: ComposerState = {
  text: '',
  sending: false,
  error: '',
  mention: null,
  active: 0,
  dismissedStart: null,
  chosen: [],
  caret: null,
}

// maxMentionOptions bounds the menu so it fits above a phone keyboard.
const maxMentionOptions = 8

// roomMentionLabel is what a room mention reads as in the text.
const roomMentionLabel = 'room'

// reduceComposer applies one event to a composer.
export function reduceComposer(
  state: ComposerState,
  event: ComposerEvent,
): ComposerState {
  switch (event.kind) {
    case 'edit':
      return {
        ...openMention(state, event.text, event.caret),
        text: event.text,
        error: '',
      }
    case 'caret':
      return openMention(state, state.text, event.caret)
    case 'move':
      if (!state.mention || event.count === 0) return state
      return {
        ...state,
        active:
          (clampActive(state.active, event.count) + event.delta + event.count) %
          event.count,
      }
    case 'dismiss':
      if (!state.mention) return state
      return { ...state, mention: null, dismissedStart: state.mention.start }
    case 'choose': {
      if (!state.mention) return state
      const token = `@${mentionLabel(event.option)} `
      const text =
        state.text.slice(0, state.mention.start) +
        token +
        state.text.slice(state.mention.end)
      return {
        ...state,
        text,
        mention: null,
        active: 0,
        chosen: [...state.chosen, event.option],
        caret: state.mention.start + token.length,
      }
    }
    case 'caret-placed':
      return state.caret === null ? state : { ...state, caret: null }
    case 'send':
      return { ...state, sending: true, error: '', mention: null }
    case 'sent':
      return initialComposerState
    case 'failed':
      return { ...state, sending: false, error: event.error }
  }
}

// openMention opens the menu on the @ token before the caret, keeping it
// closed on the token the reader dismissed and resetting the highlight when
// the query changes.
function openMention(
  state: ComposerState,
  text: string,
  caret: number,
): ComposerState {
  const mention = findMentionQuery(text, caret)
  if (!mention) return { ...state, mention: null, dismissedStart: null }
  if (mention.start === state.dismissedStart) {
    return { ...state, mention: null }
  }
  const active = mention.query === state.mention?.query ? state.active : 0
  return { ...state, mention, active, dismissedStart: null }
}

// findMentionQuery returns the @ token that ends at the caret: an @ at the
// start of the text or after whitespace, followed by no space or @.
export function findMentionQuery(
  text: string,
  caret: number,
): MentionQuery | null {
  const match = /(?:^|\s)@([^\s@]*)$/.exec(text.slice(0, caret))
  if (!match) return null
  const query = match[1] ?? ''
  return { start: caret - query.length - 1, end: caret, query }
}

// filterMentionOptions lists the people whose ID contains the query, prefix
// matches first, then the room when the query starts its name.
export function filterMentionOptions(
  people: readonly string[],
  query: string,
): MentionOption[] {
  // Rank the people by where the query falls in their ID.
  const needle = query.toLowerCase()
  const prefix: MentionOption[] = []
  const inner: MentionOption[] = []
  for (const personId of people) {
    const at = personId.toLowerCase().indexOf(needle)
    if (at === 0) prefix.push({ kind: 'person', personId })
    else if (at > 0) inner.push({ kind: 'person', personId })
  }

  // Offer the room after the people it would outrank.
  const options = [...prefix, ...inner].slice(0, maxMentionOptions - 1)
  if (roomMentionLabel.startsWith(needle)) options.push({ kind: 'room' })
  return options
}

// clampActive returns the highlighted entry within count options.
export function clampActive(active: number, count: number): number {
  return count === 0 ? 0 : Math.min(Math.max(active, 0), count - 1)
}

// mentionLabel is the name an option reads as after its @.
export function mentionLabel(option: MentionOption): string {
  return option.kind === 'room' ? roomMentionLabel : option.personId
}

// mentionOptionKey identifies an option among the menu entries.
export function mentionOptionKey(option: MentionOption): string {
  return option.kind === 'room' ? 'room' : `person:${option.personId}`
}

// composeMessage trims a draft and keeps the chosen mentions its text still
// names as a whole @ token, so deleting a mention from the draft drops it.
export function composeMessage(
  text: string,
  chosen: readonly MentionOption[],
): ComposedMessage {
  // Find the @ tokens the trimmed text names.
  const trimmed = text.trim()
  const named = new Set<string>()
  for (const match of trimmed.matchAll(/(?:^|\s)@([^\s@]+)/g)) {
    named.add((match[1] ?? '').replace(/[.,!?;:)]+$/, ''))
  }

  // Keep each chosen mention that the text still names.
  const userIds = new Set<string>()
  let room = false
  for (const option of chosen) {
    if (!named.has(mentionLabel(option))) continue
    if (option.kind === 'room') room = true
    else userIds.add(option.personId)
  }
  const mentions =
    userIds.size > 0 || room ? { userIds: [...userIds], room } : null
  return { text: trimmed, mentions }
}
