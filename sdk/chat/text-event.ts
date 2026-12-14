import type { ChatMessageContent } from './content/content.pb.js'
import type { ChatMentions } from './room-summary.js'

// ChatTextEvent is what a composer sends as a Matrix m.room.message: its
// body, the people and room it mentions, and the thread it replies in.
export interface ChatTextEvent {
  // body is the plain text of the message.
  body: string
  // mentions are the users and room the body mentions, written to
  // m.mentions in the form parseMentions reads.
  mentions?: ChatMentions | null
  // thread places the message in a thread: rootKey is the thread root and
  // fallbackReplyKey the message a client without threads shows it answering.
  thread?: { rootKey: string; fallbackReplyKey: string } | null
}

// buildTextEvent encodes a composed message as m.room.message event content.
// m.mentions is always present, as Matrix asks of a client that supports
// mentions, holding user_ids and room only when they mention anyone. A thread
// reply carries the native m.thread relation the channel indexes threads by.
export function buildTextEvent(message: ChatTextEvent): ChatMessageContent {
  // Write the body with the mentions it names.
  const mentions: { user_ids?: string[]; room?: true } = {}
  const userIds = [...new Set(message.mentions?.userIds ?? [])]
  if (userIds.length > 0) mentions.user_ids = userIds
  if (message.mentions?.room) mentions.room = true
  const contentJson = JSON.stringify({
    msgtype: 'm.text',
    body: message.body,
    'm.mentions': mentions,
  })

  // Route a thread reply to its root, falling back to a plain reply.
  const thread = message.thread
  const relation = thread
    ? {
        type: 'm.thread',
        targetKey: thread.rootKey,
        replyToKey: thread.fallbackReplyKey,
        isFallingBack: true,
      }
    : undefined
  return {
    content: {
      case: 'event',
      value: { type: 'm.room.message', contentJson, relation },
    },
  }
}

// readTextEventBody returns the body of m.room.message event content, or
// null for other content or an event without a string body.
export function readTextEventBody(
  content: ChatMessageContent | undefined,
): string | null {
  // Select the m.room.message events, the ones with a readable body.
  const value = content?.content
  if (value?.case !== 'event' || value.value.type !== 'm.room.message') {
    return null
  }

  // Read the body from the event's JSON object.
  let body: unknown
  try {
    body = JSON.parse(value.value.contentJson ?? '')
  } catch {
    return null
  }
  if (typeof body !== 'object' || body === null) return null
  const text = (body as Record<string, unknown>)['body']
  return typeof text === 'string' ? text : null
}
