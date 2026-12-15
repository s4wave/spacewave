import type { WatchReadPositionsResponse } from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import { personReadPosition } from '@s4wave/sdk/chat/room-summary.js'

// ChannelViewState is what a channel view shows and what its reader has
// seen: the open thread or moderators panel, whether each list rests at its newest message, and
// the read watermarks the reader reached while the view was visible.
export interface ChannelViewState {
  // threadRootKey is the root of the open thread, null with none open.
  threadRootKey: string | null
  // moderatorsOpen reports that the moderators panel is open. It shares the
  // side of the view with the thread, so opening one closes the other.
  moderatorsOpen: boolean
  // mainAtLatest reports that the main timeline rests at its newest message.
  mainAtLatest: boolean
  // threadAtLatest reports that the open thread rests at its newest reply.
  threadAtLatest: boolean
  // seen is the first history index after everything the reader saw in the
  // main timeline. It only grows, so a read position request never repeats.
  seen: bigint
  // seenThreads maps a thread root to the first index after the replies the
  // reader saw in it. Each only grows.
  seenThreads: Record<string, bigint>
}

// ChannelViewEvent is a change to a channel view from the reader.
export type ChannelViewEvent =
  | { kind: 'open-thread'; rootKey: string }
  | { kind: 'close-thread' }
  | { kind: 'open-moderators' }
  | { kind: 'close-moderators' }
  | { kind: 'main-at-latest'; atLatest: boolean }
  | { kind: 'thread-at-latest'; atLatest: boolean }
  | { kind: 'saw-main'; nextIndex: bigint }
  | { kind: 'saw-thread'; rootKey: string; nextIndex: bigint }

// initialChannelViewState is a view with no panel open, resting at the
// newest message and having seen nothing.
export const initialChannelViewState: ChannelViewState = {
  threadRootKey: null,
  moderatorsOpen: false,
  mainAtLatest: true,
  threadAtLatest: true,
  seen: 0n,
  seenThreads: {},
}

// reduceChannelView applies one event to a channel view. An event that
// changes nothing returns the same state.
export function reduceChannelView(
  state: ChannelViewState,
  event: ChannelViewEvent,
): ChannelViewState {
  switch (event.kind) {
    case 'open-thread':
      if (state.threadRootKey === event.rootKey && !state.moderatorsOpen) {
        return state
      }
      return {
        ...state,
        threadRootKey: event.rootKey,
        moderatorsOpen: false,
        threadAtLatest: true,
      }
    case 'close-thread':
      if (state.threadRootKey === null) return state
      return { ...state, threadRootKey: null }
    case 'open-moderators':
      if (state.moderatorsOpen) return state
      return { ...state, moderatorsOpen: true, threadRootKey: null }
    case 'close-moderators':
      if (!state.moderatorsOpen) return state
      return { ...state, moderatorsOpen: false }
    case 'main-at-latest':
      if (state.mainAtLatest === event.atLatest) return state
      return { ...state, mainAtLatest: event.atLatest }
    case 'thread-at-latest':
      if (state.threadAtLatest === event.atLatest) return state
      return { ...state, threadAtLatest: event.atLatest }
    case 'saw-main':
      if (event.nextIndex <= state.seen) return state
      return { ...state, seen: event.nextIndex }
    case 'saw-thread': {
      const prior = state.seenThreads[event.rootKey] ?? 0n
      if (event.nextIndex <= prior) return state
      return {
        ...state,
        seenThreads: { ...state.seenThreads, [event.rootKey]: event.nextIndex },
      }
    }
  }
}

// ReadPositionRequest is one read position advance for the reader.
export interface ReadPositionRequest {
  // nextIndex is the first unread history index after the advance.
  nextIndex: bigint
  // threadRootKey limits the advance to a thread; undefined covers the
  // whole channel.
  threadRootKey?: string
}

// selectReadRequests returns the read position advances the view owes the
// reader: the main watermark when it passes the person's channel position,
// and the open thread's when it passes both the channel and thread
// positions. A watermark the read position watch already reports needs no
// request, and an anonymous reader holds no position to advance.
export function selectReadRequests(
  state: ChannelViewState,
  receipts: WatchReadPositionsResponse | null | undefined,
): { main: ReadPositionRequest | null; thread: ReadPositionRequest | null } {
  // An anonymous reader has no read position.
  if (!receipts?.personId) return { main: null, thread: null }

  // Advance the channel position to the main watermark.
  const position = personReadPosition(receipts)
  const channel = position?.nextIndex ?? 0n
  const main = state.seen > channel ? { nextIndex: state.seen } : null

  // Advance the open thread's position to its watermark.
  const rootKey = state.threadRootKey
  const seenThread = rootKey ? (state.seenThreads[rootKey] ?? 0n) : 0n
  const threadPosition = rootKey
    ? (position?.threadPositions?.[rootKey]?.nextIndex ?? 0n)
    : 0n
  const covered = channel > threadPosition ? channel : threadPosition
  const thread =
    rootKey && seenThread > covered
      ? { nextIndex: seenThread, threadRootKey: rootKey }
      : null
  return { main, thread }
}

// isSameReadRequest reports whether two advances ask for the same position,
// so a re-render with an unchanged watermark sends nothing.
export function isSameReadRequest(
  a: ReadPositionRequest,
  b: ReadPositionRequest,
): boolean {
  return a.nextIndex === b.nextIndex && a.threadRootKey === b.threadRootKey
}
