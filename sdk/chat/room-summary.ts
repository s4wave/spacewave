import type { IChatHandle } from './chat.js'
import type {
  ChatMessageInfo,
  WatchReadPositionsResponse,
} from './rpc/rpc.pb.js'
import type { ChatReadPosition } from './state/state.pb.js'

// ChatMentions is the m.mentions object of a Matrix event body: the users it
// mentions and whether it mentions the whole room.
export interface ChatMentions {
  userIds: string[]
  room: boolean
}

// parseMentions reads m.mentions from an event's JSON body. It returns null
// for a body that isn't a JSON object or has no m.mentions object, and keeps
// only the user IDs that are non-empty strings.
export function parseMentions(
  contentJson: string | undefined,
): ChatMentions | null {
  if (!contentJson) return null
  let body: unknown
  try {
    body = JSON.parse(contentJson)
  } catch {
    return null
  }
  if (!isRecord(body)) return null
  const mentions = body['m.mentions']
  if (!isRecord(mentions)) return null
  const rawUserIds = mentions['user_ids']
  const userIds = Array.isArray(rawUserIds)
    ? rawUserIds.filter(
        (id): id is string => typeof id === 'string' && id !== '',
      )
    : []
  return { userIds, room: mentions['room'] === true }
}

// matrixLocalpart returns the localpart of a Matrix user ID of the form
// @localpart:server, or null for any other string.
export function matrixLocalpart(userId: string): string | null {
  if (!userId.startsWith('@')) return null
  const colon = userId.indexOf(':')
  if (colon <= 1) return null
  return userId.slice(1, colon)
}

// isPersonUserId reports whether a mentioned user ID names the person: the
// person ID itself, or a Matrix user ID whose localpart is the person ID.
// Matrix localparts are lowercase, so the localpart compares without case.
// An author reading for the person has its own ID, person.author, and
// mentioning it doesn't mention the person.
export function isPersonUserId(userId: string, personId: string): boolean {
  if (!personId) return false
  if (userId === personId) return true
  const localpart = matrixLocalpart(userId)
  return (
    localpart !== null && localpart.toLowerCase() === personId.toLowerCase()
  )
}

// messageMentionsPerson reports whether an intact event's m.mentions names
// the person or the whole room.
export function messageMentionsPerson(
  message: ChatMessageInfo,
  personId: string,
): boolean {
  const content = message.content?.content
  if (message.redactedByKey || content?.case !== 'event') return false
  const mentions = parseMentions(content.value.contentJson)
  if (!mentions) return false
  return (
    mentions.room || mentions.userIds.some((id) => isPersonUserId(id, personId))
  )
}

// unreadEventTypes are the event types a person reads, as opposed to state,
// reactions and receipts.
const unreadEventTypes = new Set([
  'm.room.message',
  'm.room.encrypted',
  'm.sticker',
])

// isReadableMessage reports whether a message is something a person reads in
// the timeline: text, an encrypted body, or a message event. Removed
// messages, edits, reactions, state changes and redactions aren't.
export function isReadableMessage(message: ChatMessageInfo): boolean {
  if (message.redactedByKey) return false
  const content = message.content?.content
  switch (content?.case) {
    case 'text':
      return true
    case 'ciphertext':
      return content.value.relation?.type !== 'm.replace'
    case 'event':
      return (
        unreadEventTypes.has(content.value.type ?? '') &&
        content.value.relation?.type !== 'm.replace'
      )
    case undefined:
      return Boolean(message.text)
    default:
      return false
  }
}

// countsTowardUnread reports whether a message counts as unread for the
// person until read: a readable message someone else sent. A message an
// author sent for the person, such as an agent's, counts too.
export function countsTowardUnread(
  message: ChatMessageInfo,
  personId: string,
): boolean {
  if (personId && message.personId === personId && !message.author) {
    return false
  }
  return isReadableMessage(message)
}

// messageTimeline returns the timeline key a message belongs to: its thread
// root for a thread reply, or the empty key for the main timeline.
export function messageTimeline(message: ChatMessageInfo): string {
  const content = message.content?.content
  const relation =
    content?.case === 'event' || content?.case === 'ciphertext'
      ? content.value.relation
      : undefined
  return relation?.type === 'm.thread' ? (relation.targetKey ?? '') : ''
}

// isMessageRead reports whether a read position covers a message: the
// channel position passed it, or its timeline's position did.
export function isMessageRead(
  message: ChatMessageInfo,
  position: ChatReadPosition | undefined,
): boolean {
  if (!position) return false
  const index = message.index ?? 0n
  if (index < (position.nextIndex ?? 0n)) return true
  const timeline = position.threadPositions?.[messageTimeline(message)]
  return timeline ? index < (timeline.nextIndex ?? 0n) : false
}

// personReadPosition returns the position of the person a read-position
// watch reads for, undefined when the person has none or is anonymous.
export function personReadPosition(
  receipts: WatchReadPositionsResponse | null | undefined,
): ChatReadPosition | undefined {
  const personId = receipts?.personId ?? ''
  if (!personId) return undefined
  return receipts?.positions?.[personId]
}

// readPositionKey encodes a read position as a string that changes exactly
// when the position does, for use as a hook dependency.
export function readPositionKey(
  position: ChatReadPosition | undefined,
): string {
  if (!position) return ''
  const threads = Object.entries(position.threadPositions ?? {})
    .map(([root, thread]) => `${root}=${thread.nextIndex ?? 0n}`)
    .sort()
  return [String(position.nextIndex ?? 0n), ...threads].join('|')
}

// ChatRoomTail is the end of a channel's history read back to the person's
// read position, or as far as the read limit allowed.
export interface ChatRoomTail {
  // messages are the read messages in index order.
  messages: ChatMessageInfo[]
  // fromIndex is the index of the first read message, the history length
  // when no message was read.
  fromIndex: bigint
  // complete reports that the read reached the read position, so every
  // unread message is in messages.
  complete: boolean
}

// chatRoomTailPageSize is the page size the tail read requests, the server's
// page bound.
const chatRoomTailPageSize = 50

// defaultChatRoomTailLimit bounds how many messages one tail read loads, so
// a long-unread channel costs a few pages rather than its whole history.
export const defaultChatRoomTailLimit = 200

// readChatRoomTail reads a channel's history back from its end, page by page,
// until it reaches the read position or the limit. It always reads the
// newest page, which holds the channel's latest activity.
export async function readChatRoomTail(
  chat: Pick<IChatHandle, 'listMessages' | 'listMessagesBefore'>,
  position: ChatReadPosition | undefined,
  abortSignal?: AbortSignal,
  limit = defaultChatRoomTailLimit,
): Promise<ChatRoomTail> {
  const floor = position?.nextIndex ?? 0n
  const pages: ChatMessageInfo[][] = []
  let read = 0
  let fromIndex: bigint | null = null
  let hasMore = true
  while (hasMore && read < limit) {
    const page: { messages?: ChatMessageInfo[]; hasMore?: boolean } =
      fromIndex === null
        ? await chat.listMessages(undefined, chatRoomTailPageSize, abortSignal)
        : await chat.listMessagesBefore(
            fromIndex,
            chatRoomTailPageSize,
            abortSignal,
          )
    const messages = page.messages ?? []
    if (messages.length === 0) break
    pages.unshift(messages)
    read += messages.length
    fromIndex = messages[0].index ?? 0n
    hasMore = (page.hasMore ?? false) && fromIndex > floor
  }
  const start = fromIndex ?? 0n
  return { messages: pages.flat(), fromIndex: start, complete: start <= floor }
}

// ChatUnreadSummary counts a channel's unread messages and the mentions of
// the person among them.
export interface ChatUnreadSummary {
  // unreadCount is the number of unread messages that count toward unread.
  unreadCount: number
  // mentionCount is the number of unread messages mentioning the person.
  mentionCount: number
  // exact reports that every unread message was read. Otherwise the history
  // below the tail counts as unread and its mentions are unknown.
  exact: boolean
}

// summarizeUnread counts the unread messages and mentions in a history tail
// for the person at a read position.
export function summarizeUnread(
  tail: ChatRoomTail,
  position: ChatReadPosition | undefined,
  personId: string,
): ChatUnreadSummary {
  let unreadCount = 0
  let mentionCount = 0
  for (const message of tail.messages) {
    if (isMessageRead(message, position)) continue
    if (!countsTowardUnread(message, personId)) continue
    unreadCount++
    if (messageMentionsPerson(message, personId)) mentionCount++
  }
  if (!tail.complete) {
    const below = tail.fromIndex - (position?.nextIndex ?? 0n)
    if (below > 0n) unreadCount += Number(below)
  }
  return { unreadCount, mentionCount, exact: tail.complete }
}

// ChatRoomSummary is what a room list shows for a channel: its unread and
// mention counts and its latest activity.
export interface ChatRoomSummary extends ChatUnreadSummary {
  // lastMessage is the newest readable message, or the newest message when
  // the tail holds no readable one.
  lastMessage: ChatMessageInfo | null
  // lastActivityAt is when the newest message was sent.
  lastActivityAt: Date | null
}

// summarizeChatRoom derives a room's summary from its history tail and the
// read positions the watch reported.
export function summarizeChatRoom(
  tail: ChatRoomTail,
  receipts: WatchReadPositionsResponse | null | undefined,
): ChatRoomSummary {
  const personId = receipts?.personId ?? ''
  const position = personReadPosition(receipts)
  const newest = tail.messages.at(-1) ?? null
  const lastReadable = tail.messages.findLast(isReadableMessage) ?? newest
  return {
    ...summarizeUnread(tail, position, personId),
    lastMessage: lastReadable,
    lastActivityAt: newest?.createdAt ?? null,
  }
}

// readChatRoomSummary reads a channel's history tail and summarizes it for
// the person the read positions are reported for.
export async function readChatRoomSummary(
  chat: Pick<IChatHandle, 'listMessages' | 'listMessagesBefore'>,
  receipts: WatchReadPositionsResponse | null | undefined,
  abortSignal?: AbortSignal,
  limit?: number,
): Promise<ChatRoomSummary> {
  const tail = await readChatRoomTail(
    chat,
    personReadPosition(receipts),
    abortSignal,
    limit,
  )
  return summarizeChatRoom(tail, receipts)
}

// isRecord reports whether a parsed JSON value is an object.
function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}
