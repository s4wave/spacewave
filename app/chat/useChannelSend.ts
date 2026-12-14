import { useCallback } from 'react'

import type { ChatHandle } from '@s4wave/sdk/chat/chat.js'
import { buildTextEvent } from '@s4wave/sdk/chat/text-event.js'

import type { ChatThreadSummary } from './channel-timelines.js'
import type { ComposedMessage } from './composer-state.js'

// ChannelSenders send a channel view's composed messages.
interface ChannelSenders {
  // sendToChannel sends to the main timeline.
  sendToChannel: (message: ComposedMessage) => Promise<void>
  // sendToThread replies in the open thread.
  sendToThread: (message: ComposedMessage) => Promise<void>
}

/**
 * useChannelSend returns the senders for a channel's composers. A channel
 * message without mentions goes as text; one with mentions goes as an
 * m.room.message event, since only an event carries m.mentions. A thread
 * reply always goes as an event, whose m.thread relation names the root and
 * whose fallback reply names the thread's newest message.
 */
export function useChannelSend(
  chat: ChatHandle | null | undefined,
  threadRootKey: string | null,
  openThread: ChatThreadSummary | undefined,
): ChannelSenders {
  // Send to the main timeline, as an event when the message mentions anyone.
  const sendToChannel = useCallback(
    async (message: ComposedMessage) => {
      if (!chat) throw new Error("This channel isn't open yet")
      if (!message.mentions) {
        await chat.sendMessage(message.text)
        return
      }
      await chat.sendContent(
        buildTextEvent({ body: message.text, mentions: message.mentions }),
      )
    },
    [chat],
  )

  // Reply in the open thread, answering its newest message for clients
  // without threads.
  const fallbackReplyKey =
    openThread?.replies.at(-1)?.objectKey ?? threadRootKey ?? ''
  const sendToThread = useCallback(
    async (message: ComposedMessage) => {
      if (!chat) throw new Error("This channel isn't open yet")
      if (!threadRootKey) throw new Error('No thread is open')
      await chat.sendContent(
        buildTextEvent({
          body: message.text,
          mentions: message.mentions,
          thread: { rootKey: threadRootKey, fallbackReplyKey },
        }),
      )
    },
    [chat, fallbackReplyKey, threadRootKey],
  )
  return { sendToChannel, sendToThread }
}
