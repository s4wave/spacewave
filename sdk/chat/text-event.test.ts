import { describe, expect, it } from 'vitest'

import type { ChatMessageInfo } from './rpc/rpc.pb.js'
import {
  messageMentionsPerson,
  messageTimeline,
  parseMentions,
} from './room-summary.js'
import { buildTextEvent, readTextEventBody } from './text-event.js'

// sent wraps built content as the message the channel would hold for it.
function sent(content: ReturnType<typeof buildTextEvent>): ChatMessageInfo {
  return {
    objectKey: 'chat/general/message/4',
    index: 4n,
    personId: 'bob',
    content,
  }
}

describe('buildTextEvent', () => {
  it('writes user mentions that parseMentions and the unread badge read back', () => {
    // Mention alice twice and the room not at all.
    const content = buildTextEvent({
      body: '@alice can you look?',
      mentions: { userIds: ['alice', 'alice'], room: false },
    })

    // The event is an m.room.message whose m.mentions names alice once.
    const event = content.content
    expect(event?.case).toBe('event')
    if (event?.case !== 'event') return
    expect(event.value.type).toBe('m.room.message')
    expect(JSON.parse(event.value.contentJson ?? '')).toEqual({
      msgtype: 'm.text',
      body: '@alice can you look?',
      'm.mentions': { user_ids: ['alice'] },
    })
    expect(parseMentions(event.value.contentJson)).toEqual({
      userIds: ['alice'],
      room: false,
    })

    // Alice's room list counts it as a mention; carol's does not.
    expect(messageMentionsPerson(sent(content), 'alice')).toBe(true)
    expect(messageMentionsPerson(sent(content), 'carol')).toBe(false)
    expect(readTextEventBody(content)).toBe('@alice can you look?')
  })

  it('writes a room mention that mentions every person', () => {
    const content = buildTextEvent({
      body: '@room standup in five',
      mentions: { userIds: [], room: true },
    })
    const event = content.content
    if (event?.case !== 'event') throw new Error('expected an event')
    expect(JSON.parse(event.value.contentJson ?? '')['m.mentions']).toEqual({
      room: true,
    })
    expect(messageMentionsPerson(sent(content), 'anyone')).toBe(true)
  })

  it('keeps an empty m.mentions on a message that mentions no one', () => {
    const content = buildTextEvent({ body: 'plain' })
    const event = content.content
    if (event?.case !== 'event') throw new Error('expected an event')
    expect(parseMentions(event.value.contentJson)).toEqual({
      userIds: [],
      room: false,
    })
    expect(event.value.relation).toBeUndefined()
    expect(messageTimeline(sent(content))).toBe('')
  })

  it('routes a thread reply to its root with a fallback reply', () => {
    // Reply in the thread rooted at message 1, after its reply at message 3.
    const content = buildTextEvent({
      body: 'agreed',
      thread: {
        rootKey: 'chat/general/message/1',
        fallbackReplyKey: 'chat/general/message/3',
      },
    })

    // The relation is the native m.thread the channel indexes threads by.
    const event = content.content
    if (event?.case !== 'event') throw new Error('expected an event')
    expect(event.value.relation).toEqual({
      type: 'm.thread',
      targetKey: 'chat/general/message/1',
      replyToKey: 'chat/general/message/3',
      isFallingBack: true,
    })
    expect(messageTimeline(sent(content))).toBe('chat/general/message/1')
  })
})

describe('readTextEventBody', () => {
  it('reads only the string body of an m.room.message event', () => {
    expect(readTextEventBody(undefined)).toBeNull()
    expect(
      readTextEventBody({ content: { case: 'text', value: 'hi' } }),
    ).toBeNull()
    expect(
      readTextEventBody({
        content: {
          case: 'event',
          value: { type: 'm.reaction', contentJson: '{"body":"x"}' },
        },
      }),
    ).toBeNull()
    expect(
      readTextEventBody({
        content: {
          case: 'event',
          value: { type: 'm.room.message', contentJson: 'not json' },
        },
      }),
    ).toBeNull()
    expect(
      readTextEventBody({
        content: {
          case: 'event',
          value: { type: 'm.room.message', contentJson: '{"body":7}' },
        },
      }),
    ).toBeNull()
    expect(
      readTextEventBody({
        content: {
          case: 'event',
          value: { type: 'm.room.message', contentJson: '{"body":"hey"}' },
        },
      }),
    ).toBe('hey')
  })
})
