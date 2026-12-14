import { describe, expect, it } from 'vitest'

import type { ChatMessageInfo } from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import { buildTextEvent } from '@s4wave/sdk/chat/text-event.js'

import {
  listMentionPeople,
  nextHistoryIndex,
  splitTimelines,
} from './channel-timelines.js'

// message builds a history entry at an index, as a thread reply when a root
// is given.
function message(
  index: number,
  personId: string,
  rootKey?: string,
): ChatMessageInfo {
  return {
    objectKey: `chat/general/message/${index}`,
    index: BigInt(index),
    personId,
    content: rootKey
      ? buildTextEvent({
          body: `reply ${index}`,
          thread: { rootKey, fallbackReplyKey: rootKey },
        })
      : { content: { case: 'text', value: `message ${index}` } },
  }
}

describe('splitTimelines', () => {
  it('moves thread replies under their roots in history order', () => {
    const root = 'chat/general/message/0'
    const history = [
      message(0, 'alice'),
      message(1, 'bob', root),
      message(2, 'carol'),
      message(3, 'alice', root),
    ]
    const { main, threads, byKey } = splitTimelines(history)
    expect(main.map((m) => m.index)).toEqual([0n, 2n])
    expect(threads.get(root)?.root).toBe(history[0])
    expect(threads.get(root)?.replies.map((m) => m.index)).toEqual([1n, 3n])
    expect(threads.size).toBe(1)
    expect(byKey.get('chat/general/message/2')).toBe(history[2])
  })
})

describe('nextHistoryIndex', () => {
  it('returns the index after the last message', () => {
    expect(nextHistoryIndex([])).toBeNull()
    expect(nextHistoryIndex([message(0, 'a'), message(4, 'b')])).toBe(5n)
  })
})

describe('listMentionPeople', () => {
  it('lists the newest writers first without the reader', () => {
    const history = [
      message(0, 'alice'),
      message(1, 'bob'),
      message(2, 'me'),
      message(3, 'alice'),
      message(4, ''),
    ]
    expect(listMentionPeople(history, 'me')).toEqual(['alice', 'bob'])
  })
})
