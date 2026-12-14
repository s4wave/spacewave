import type { ChatMessageInfo } from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import { messageTimeline } from '@s4wave/sdk/chat/room-summary.js'

// ChatThreadSummary is one thread of a channel as its loaded history holds
// it: the root it answers and its replies in history order.
export interface ChatThreadSummary {
  // rootKey is the object key of the thread root.
  rootKey: string
  // root is the thread root, undefined when the history doesn't hold it.
  root: ChatMessageInfo | undefined
  // replies are the thread's replies in index order, never empty.
  replies: ChatMessageInfo[]
}

// ChannelTimelines splits a channel history into the main timeline and its
// threads, as a channel view shows them.
export interface ChannelTimelines {
  // main is the history without thread replies, in index order.
  main: ChatMessageInfo[]
  // threads maps each thread root key to its thread.
  threads: Map<string, ChatThreadSummary>
  // byKey maps each main timeline message's object key to the message.
  byKey: Map<string, ChatMessageInfo>
}

// splitTimelines moves each thread reply out of the main timeline into its
// thread, keyed by the root its m.thread relation names. Every returned
// array is fresh; the messages are the history's own records.
export function splitTimelines(
  messages: readonly ChatMessageInfo[],
): ChannelTimelines {
  // Index the main timeline by key so each thread finds its root.
  const main: ChatMessageInfo[] = []
  const byKey = new Map<string, ChatMessageInfo>()
  const replies: ChatMessageInfo[] = []
  for (const message of messages) {
    if (messageTimeline(message)) {
      replies.push(message)
      continue
    }
    main.push(message)
    if (message.objectKey) byKey.set(message.objectKey, message)
  }

  // Gather the replies under their roots in history order.
  const threads = new Map<string, ChatThreadSummary>()
  for (const reply of replies) {
    const rootKey = messageTimeline(reply)
    const thread = threads.get(rootKey)
    if (thread) {
      thread.replies.push(reply)
      continue
    }
    threads.set(rootKey, {
      rootKey,
      root: byKey.get(rootKey),
      replies: [reply],
    })
  }
  return { main, threads, byKey }
}

// nextHistoryIndex returns the first history index after the last message,
// the read position that covers every message, or null for no messages.
export function nextHistoryIndex(
  messages: readonly ChatMessageInfo[],
): bigint | null {
  const last = messages.at(-1)
  return last ? (last.index ?? 0n) + 1n : null
}

// listMentionPeople returns the people who wrote in a history, newest writer
// first, without the reader, for the composer to offer as mentions. A person
// is named by the person ID the m.mentions user_ids carry.
export function listMentionPeople(
  messages: readonly ChatMessageInfo[],
  selfPersonId: string,
): string[] {
  const people = new Set<string>()
  for (let i = messages.length - 1; i >= 0; i--) {
    const personId = messages[i]?.personId
    if (personId && personId !== selfPersonId) people.add(personId)
  }
  return [...people]
}
