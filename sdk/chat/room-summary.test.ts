import { describe, expect, it, vi } from 'vitest'

import type { ChatMessageInfo, ListMessagesResponse } from './rpc/rpc.pb.js'
import {
  countsTowardUnread,
  isMessageRead,
  isPersonUserId,
  matrixLocalpart,
  messageMentionsPerson,
  parseMentions,
  readChatRoomSummary,
  readChatRoomTail,
  readPositionKey,
  summarizeUnread,
} from './room-summary.js'

// text builds a plain text message at an index from a person.
function text(index: number, personId = 'bob', body = 'hi'): ChatMessageInfo {
  return {
    objectKey: `chat/general/message/${index}`,
    index: BigInt(index),
    personId,
    content: { content: { case: 'text', value: body } },
    createdAt: new Date(Date.UTC(2026, 11, 1, 12, index)),
  }
}

// event builds a Matrix event message at an index.
function event(
  index: number,
  contentJson: string,
  opts: {
    personId?: string
    type?: string
    relation?: { type: string; targetKey: string }
  } = {},
): ChatMessageInfo {
  return {
    objectKey: `chat/general/message/${index}`,
    index: BigInt(index),
    personId: opts.personId ?? 'bob',
    content: {
      content: {
        case: 'event',
        value: {
          type: opts.type ?? 'm.room.message',
          contentJson,
          relation: opts.relation,
        },
      },
    },
    createdAt: new Date(Date.UTC(2026, 11, 1, 12, index)),
  }
}

// fakeChat serves ListMessages pages over a history like the server does:
// the newest page without a cursor and the page below beforeIndex with one.
function fakeChat(history: ChatMessageInfo[]) {
  const page = (end: number, limit: number): ListMessagesResponse => {
    const start = Math.max(0, end - limit)
    return { messages: history.slice(start, end), hasMore: start > 0 }
  }
  return {
    listMessages: vi.fn((_beforeKey?: string, limit = 50) =>
      Promise.resolve(page(history.length, limit)),
    ),
    listMessagesBefore: vi.fn((beforeIndex: bigint, limit = 50) =>
      Promise.resolve(page(Number(beforeIndex), limit)),
    ),
  }
}

describe('parseMentions', () => {
  it('reads user IDs and the room flag', () => {
    expect(
      parseMentions(
        JSON.stringify({
          body: 'hi',
          'm.mentions': { user_ids: ['@alice:example.org'], room: true },
        }),
      ),
    ).toEqual({ userIds: ['@alice:example.org'], room: true })
  })

  it('handles missing, malformed and mistyped mentions safely', () => {
    expect(parseMentions(undefined)).toBeNull()
    expect(parseMentions('')).toBeNull()
    expect(parseMentions('{not json')).toBeNull()
    expect(parseMentions('[1,2]')).toBeNull()
    expect(parseMentions('"text"')).toBeNull()
    expect(parseMentions('{"body":"hi"}')).toBeNull()
    expect(parseMentions('{"m.mentions":null}')).toBeNull()
    expect(parseMentions('{"m.mentions":["@alice:x"]}')).toBeNull()
    expect(
      parseMentions('{"m.mentions":{"user_ids":"@alice:x","room":"yes"}}'),
    ).toEqual({ userIds: [], room: false })
    expect(
      parseMentions('{"m.mentions":{"user_ids":[7,null,"","@alice:x"]}}'),
    ).toEqual({ userIds: ['@alice:x'], room: false })
  })
})

describe('isPersonUserId', () => {
  it('matches the person ID or a Matrix ID with its localpart', () => {
    expect(matrixLocalpart('@alice:example.org')).toBe('alice')
    expect(matrixLocalpart('alice')).toBeNull()
    expect(matrixLocalpart('@:example.org')).toBeNull()
    expect(isPersonUserId('alice', 'alice')).toBe(true)
    expect(isPersonUserId('@alice:example.org', 'alice')).toBe(true)
    expect(isPersonUserId('@alice:example.org', 'Alice')).toBe(true)
    expect(isPersonUserId('@bob:example.org', 'alice')).toBe(false)
    expect(isPersonUserId('@alice.glados:example.org', 'alice')).toBe(false)
    expect(isPersonUserId('@alice:example.org', '')).toBe(false)
  })
})

describe('messageMentionsPerson', () => {
  it('counts a user mention and a room mention, and ignores others', () => {
    const mine = event(0, '{"m.mentions":{"user_ids":["@alice:hs"]}}')
    const room = event(1, '{"m.mentions":{"room":true}}')
    const other = event(2, '{"m.mentions":{"user_ids":["@carol:hs"]}}')
    const none = event(3, '{"body":"@alice:hs in the body only"}')
    const bad = event(4, '{"m.mentions":')
    expect(messageMentionsPerson(mine, 'alice')).toBe(true)
    expect(messageMentionsPerson(room, 'alice')).toBe(true)
    expect(messageMentionsPerson(other, 'alice')).toBe(false)
    expect(messageMentionsPerson(none, 'alice')).toBe(false)
    expect(messageMentionsPerson(bad, 'alice')).toBe(false)
    expect(messageMentionsPerson(text(5), 'alice')).toBe(false)
    expect(
      messageMentionsPerson({ ...mine, redactedByKey: 'redaction' }, 'alice'),
    ).toBe(false)
  })
})

describe('countsTowardUnread', () => {
  it('counts readable messages from others and from authors for the person', () => {
    expect(countsTowardUnread(text(0, 'bob'), 'alice')).toBe(true)
    expect(countsTowardUnread(text(0, 'alice'), 'alice')).toBe(false)
    expect(
      countsTowardUnread({ ...text(0, 'alice'), author: 'glados' }, 'alice'),
    ).toBe(true)
    expect(countsTowardUnread(event(0, '{}'), 'alice')).toBe(true)
    expect(
      countsTowardUnread(event(0, '{}', { type: 'm.reaction' }), 'alice'),
    ).toBe(false)
    expect(
      countsTowardUnread(
        event(0, '{}', { relation: { type: 'm.replace', targetKey: 'k' } }),
        'alice',
      ),
    ).toBe(false)
    expect(
      countsTowardUnread({ ...text(0), redactedByKey: 'r' }, 'alice'),
    ).toBe(false)
    expect(
      countsTowardUnread(
        {
          index: 0n,
          content: {
            content: {
              case: 'stateChange',
              value: { type: 'm.room.name', contentJson: '{}' },
            },
          },
        },
        'alice',
      ),
    ).toBe(false)
  })
})

describe('isMessageRead', () => {
  it('reads the channel position and the message timeline position', () => {
    const reply = event(4, '{}', {
      relation: { type: 'm.thread', targetKey: 'root' },
    })
    const main = text(5)
    const position = {
      nextIndex: 3n,
      threadPositions: { root: { nextIndex: 5n } },
    }
    expect(isMessageRead(text(2), position)).toBe(true)
    expect(isMessageRead(reply, position)).toBe(true)
    expect(isMessageRead(main, position)).toBe(false)
    expect(isMessageRead(text(0), undefined)).toBe(false)
  })
})

describe('summarizeUnread', () => {
  const history = [text(0), text(1), text(2), text(3), text(4)]
  const tail = { messages: history, fromIndex: 0n, complete: true }

  it('counts every message unread without a read position', () => {
    expect(summarizeUnread(tail, undefined, 'alice')).toEqual({
      unreadCount: 5,
      mentionCount: 0,
      exact: true,
    })
  })

  it('counts the exact remainder after a partial read', () => {
    expect(summarizeUnread(tail, { nextIndex: 3n }, 'alice').unreadCount).toBe(
      2,
    )
  })

  it('counts nothing once caught up', () => {
    expect(summarizeUnread(tail, { nextIndex: 5n }, 'alice').unreadCount).toBe(
      0,
    )
  })

  it('skips the person own messages and counts mentions among the unread', () => {
    const mixed = {
      messages: [
        text(0, 'alice'),
        event(1, '{"m.mentions":{"user_ids":["@alice:hs"]}}'),
        event(2, '{"m.mentions":{"room":true}}'),
        event(3, '{"m.mentions":{"user_ids":["@alice:hs"]}}', {
          personId: 'alice',
        }),
      ],
      fromIndex: 0n,
      complete: true,
    }
    expect(summarizeUnread(mixed, undefined, 'alice')).toEqual({
      unreadCount: 2,
      mentionCount: 2,
      exact: true,
    })
    expect(summarizeUnread(mixed, { nextIndex: 2n }, 'alice')).toEqual({
      unreadCount: 1,
      mentionCount: 1,
      exact: true,
    })
  })

  it('counts unread history below an incomplete tail', () => {
    expect(
      summarizeUnread(
        { messages: [text(10), text(11)], fromIndex: 10n, complete: false },
        { nextIndex: 4n },
        'alice',
      ),
    ).toEqual({ unreadCount: 8, mentionCount: 0, exact: false })
  })
})

describe('readChatRoomTail', () => {
  const history = Array.from({ length: 120 }, (_, i) => text(i))

  it('reads back page by page to the read position', async () => {
    const chat = fakeChat(history)
    const tail = await readChatRoomTail(chat, { nextIndex: 30n })
    expect(tail.complete).toBe(true)
    expect(tail.fromIndex).toBe(20n)
    expect(tail.messages.map((m) => Number(m.index))).toEqual(
      Array.from({ length: 100 }, (_, i) => i + 20),
    )
    expect(chat.listMessages).toHaveBeenCalledTimes(1)
    expect(chat.listMessagesBefore).toHaveBeenCalledWith(70n, 50, undefined)
  })

  it('reads only the newest page when caught up', async () => {
    const chat = fakeChat(history)
    const tail = await readChatRoomTail(chat, { nextIndex: 120n })
    expect(tail.complete).toBe(true)
    expect(tail.messages).toHaveLength(50)
    expect(chat.listMessagesBefore).not.toHaveBeenCalled()
  })

  it('stops at the limit for a long unread history', async () => {
    const chat = fakeChat(history)
    const tail = await readChatRoomTail(chat, undefined, undefined, 60)
    expect(tail.complete).toBe(false)
    expect(tail.fromIndex).toBe(20n)
    expect(summarizeUnread(tail, undefined, 'alice').unreadCount).toBe(120)
  })

  it('settles an empty channel', async () => {
    const tail = await readChatRoomTail(fakeChat([]), undefined)
    expect(tail).toEqual({ messages: [], fromIndex: 0n, complete: true })
  })
})

describe('readChatRoomSummary', () => {
  it('summarizes for the person the receipts are read for', async () => {
    const history = [
      text(0),
      text(1, 'alice'),
      event(2, '{"m.mentions":{"user_ids":["@alice:hs"]}}'),
      {
        ...text(3),
        content: {
          content: {
            case: 'annotation' as const,
            value: { targetKey: 'k', key: '+1' },
          },
        },
      },
    ]
    const summary = await readChatRoomSummary(fakeChat(history), {
      personId: 'alice',
      positions: { alice: { nextIndex: 1n }, bob: { nextIndex: 4n } },
    })
    expect(summary.unreadCount).toBe(1)
    expect(summary.mentionCount).toBe(1)
    expect(summary.lastMessage?.index).toBe(2n)
    expect(summary.lastActivityAt).toEqual(history[3].createdAt)
  })

  it('reads all as unread for an anonymous reader', async () => {
    const summary = await readChatRoomSummary(fakeChat([text(0), text(1)]), {
      personId: '',
      positions: { bob: { nextIndex: 2n } },
    })
    expect(summary.unreadCount).toBe(2)
  })
})

describe('readPositionKey', () => {
  it('changes exactly when the position does', () => {
    const a = readPositionKey({
      nextIndex: 2n,
      threadPositions: { b: { nextIndex: 4n }, a: { nextIndex: 3n } },
    })
    const b = readPositionKey({
      nextIndex: 2n,
      threadPositions: { a: { nextIndex: 3n }, b: { nextIndex: 4n } },
    })
    expect(a).toBe(b)
    expect(readPositionKey({ nextIndex: 3n })).not.toBe(
      readPositionKey({ nextIndex: 2n }),
    )
    expect(readPositionKey(undefined)).toBe('')
  })
})
