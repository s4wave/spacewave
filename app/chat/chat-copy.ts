import type { ChatMessageContent } from '@s4wave/sdk/chat/content/content.pb.js'
import { readTextEventBody } from '@s4wave/sdk/chat/text-event.js'

// errorText returns an error's own words, or a plain fallback when it has
// none.
export function errorText(err: unknown): string {
  if (err instanceof Error && err.message) return err.message
  if (typeof err === 'string' && err) return err
  return 'Something went wrong.'
}

// chatFailure leads an error with what didn't happen, so the owner reads the
// outcome before the error's own words.
export function chatFailure(lead: string, err: unknown): string {
  return `${lead}: ${errorText(err)}`
}

// sentence ends text with a full stop unless it already ends a sentence.
export function sentence(text: string): string {
  return /[.!?]$/.test(text) ? text : `${text}.`
}

// channelTitle names a channel, or says Channel while its name loads or when
// it has none.
export function channelTitle(name?: string): string {
  return name?.trim() || 'Channel'
}

// senderLabel shortens a sender's peer ID to its ends, so a row names who
// sent a message without a 50-character ID.
export function senderLabel(peerId?: string): string {
  if (!peerId) return 'Unknown sender'
  if (peerId.length <= 14) return peerId
  return `${peerId.slice(0, 7)}…${peerId.slice(-5)}`
}

// ChatBodyFields are the message fields that decide what its body reads.
export interface ChatBodyFields {
  text?: string
  content?: ChatMessageContent
  redactedByKey?: string
}

// ChatBody is what a message row shows: the sender's text, or a muted line
// saying why there is none.
export interface ChatBody {
  text: string
  muted: boolean
}

// messageBody says what a message holds: its text, or that it was removed,
// is encrypted or records a change to the channel. A Matrix m.room.message
// reads as its body, since the channel's own text for an event only says it
// has no text form.
export function messageBody(message: ChatBodyFields): ChatBody {
  // A removed message keeps no body to show.
  if (message.redactedByKey) {
    return { text: 'This message was removed.', muted: true }
  }

  // Show the sender's words from a text event, text content or the text the
  // channel reported.
  const content = message.content?.content
  const text =
    readTextEventBody(message.content) ||
    message.text ||
    (content?.case === 'text' ? content.value : undefined)
  if (text) return { text, muted: false }

  // Say why a message without words has none.
  switch (content?.case) {
    case 'ciphertext':
      return { text: "Encrypted message you can't read here.", muted: true }
    case 'stateChange':
    case 'annotation':
      return { text: 'Updated the channel.', muted: true }
    case 'redaction':
      return { text: 'Removed a message.', muted: true }
    case 'event':
      return { text: 'Sent an update.', muted: true }
    default:
      return { text: 'Empty message.', muted: true }
  }
}

// replyPreview says which message a reply answers: its sender and the start
// of its text, or that the earlier message isn't loaded.
export function replyPreview(original?: {
  senderPeerId?: string
  text?: string
  content?: ChatMessageContent
  redactedByKey?: string
}): string {
  if (!original) return 'Reply to an earlier message'
  const body = messageBody(original)
  return `Reply to ${senderLabel(original.senderPeerId)}: ${body.text}`
}

// sameDay reports whether two dates fall on the same local calendar day.
function sameDay(a: Date, b: Date): boolean {
  return (
    a.getFullYear() === b.getFullYear() &&
    a.getMonth() === b.getMonth() &&
    a.getDate() === b.getDate()
  )
}

const clockFormat = new Intl.DateTimeFormat(undefined, {
  hour: 'numeric',
  minute: '2-digit',
})

const dayFormat = new Intl.DateTimeFormat(undefined, {
  month: 'short',
  day: 'numeric',
  hour: 'numeric',
  minute: '2-digit',
})

const fullFormat = new Intl.DateTimeFormat(undefined, {
  dateStyle: 'full',
  timeStyle: 'short',
})

// messageTime shows a message's time of day, with its date when it was sent
// on another day than now.
export function messageTime(date: Date | undefined, now = new Date()): string {
  if (!date) return ''
  return sameDay(date, now) ? clockFormat.format(date) : dayFormat.format(date)
}

// messageTimeFull spells out a message's date and time in full, for a
// tooltip or a fact row.
export function messageTimeFull(date: Date | undefined): string {
  return date ? fullFormat.format(date) : ''
}
