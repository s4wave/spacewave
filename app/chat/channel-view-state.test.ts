import { describe, expect, it } from 'vitest'

import type { WatchReadPositionsResponse } from '@s4wave/sdk/chat/rpc/rpc.pb.js'

import {
  initialChannelViewState,
  isSameReadRequest,
  reduceChannelView,
  selectReadRequests,
} from './channel-view-state.js'

// receipts reports alice's position as the read position watch does.
function receipts(
  nextIndex: bigint,
  threads: Record<string, bigint> = {},
): WatchReadPositionsResponse {
  return {
    personId: 'alice',
    positions: {
      alice: {
        nextIndex,
        threadPositions: Object.fromEntries(
          Object.entries(threads).map(([root, index]) => [
            root,
            { nextIndex: index },
          ]),
        ),
      },
    },
  }
}

describe('reduceChannelView', () => {
  it('opens and closes a thread and returns the same state for no change', () => {
    const open = reduceChannelView(initialChannelViewState, {
      kind: 'open-thread',
      rootKey: 'root',
    })
    expect(open.threadRootKey).toBe('root')
    expect(
      reduceChannelView(open, { kind: 'open-thread', rootKey: 'root' }),
    ).toBe(open)
    const closed = reduceChannelView(open, { kind: 'close-thread' })
    expect(closed.threadRootKey).toBeNull()
    expect(reduceChannelView(closed, { kind: 'close-thread' })).toBe(closed)
  })

  it('keeps the thread and the moderators panel exclusive', () => {
    const thread = reduceChannelView(initialChannelViewState, {
      kind: 'open-thread',
      rootKey: 'root',
    })
    const moderators = reduceChannelView(thread, { kind: 'open-moderators' })
    expect(moderators.moderatorsOpen).toBe(true)
    expect(moderators.threadRootKey).toBeNull()
    expect(reduceChannelView(moderators, { kind: 'open-moderators' })).toBe(
      moderators,
    )
    const back = reduceChannelView(moderators, {
      kind: 'open-thread',
      rootKey: 'root',
    })
    expect(back.moderatorsOpen).toBe(false)
    expect(back.threadRootKey).toBe('root')
    const closed = reduceChannelView(moderators, { kind: 'close-moderators' })
    expect(closed.moderatorsOpen).toBe(false)
    expect(reduceChannelView(closed, { kind: 'close-moderators' })).toBe(closed)
  })

  it('only grows the watermarks', () => {
    let state = reduceChannelView(initialChannelViewState, {
      kind: 'saw-main',
      nextIndex: 5n,
    })
    expect(state.seen).toBe(5n)
    expect(reduceChannelView(state, { kind: 'saw-main', nextIndex: 3n })).toBe(
      state,
    )
    state = reduceChannelView(state, {
      kind: 'saw-thread',
      rootKey: 'root',
      nextIndex: 9n,
    })
    expect(
      reduceChannelView(state, {
        kind: 'saw-thread',
        rootKey: 'root',
        nextIndex: 9n,
      }),
    ).toBe(state)
    expect(state.seenThreads).toEqual({ root: 9n })
  })
})

describe('selectReadRequests', () => {
  it('asks for a watermark only until the watch reports it', () => {
    // The reader saw through index 6 while the watch reports 4.
    const state = reduceChannelView(initialChannelViewState, {
      kind: 'saw-main',
      nextIndex: 7n,
    })
    const pending = selectReadRequests(state, receipts(4n))
    expect(pending).toEqual({ main: { nextIndex: 7n }, thread: null })

    // Once the watch reports the advance, nothing more is asked.
    expect(selectReadRequests(state, receipts(7n))).toEqual({
      main: null,
      thread: null,
    })
  })

  it('asks nothing for an anonymous reader', () => {
    const state = reduceChannelView(initialChannelViewState, {
      kind: 'saw-main',
      nextIndex: 7n,
    })
    expect(selectReadRequests(state, { positions: {} })).toEqual({
      main: null,
      thread: null,
    })
    expect(selectReadRequests(state, null)).toEqual({
      main: null,
      thread: null,
    })
  })

  it('asks a person without a position yet for the first one', () => {
    const state = reduceChannelView(initialChannelViewState, {
      kind: 'saw-main',
      nextIndex: 2n,
    })
    expect(
      selectReadRequests(state, { personId: 'alice', positions: {} }).main,
    ).toEqual({ nextIndex: 2n })
  })

  it('advances the open thread past both its own and the channel position', () => {
    // The reader saw the open thread through index 12.
    let state = reduceChannelView(initialChannelViewState, {
      kind: 'open-thread',
      rootKey: 'root',
    })
    state = reduceChannelView(state, {
      kind: 'saw-thread',
      rootKey: 'root',
      nextIndex: 13n,
    })
    expect(selectReadRequests(state, receipts(4n)).thread).toEqual({
      nextIndex: 13n,
      threadRootKey: 'root',
    })

    // A thread or channel position that covers it asks nothing.
    expect(
      selectReadRequests(state, receipts(4n, { root: 13n })).thread,
    ).toBeNull()
    expect(selectReadRequests(state, receipts(20n)).thread).toBeNull()

    // A closed thread asks nothing.
    state = reduceChannelView(state, { kind: 'close-thread' })
    expect(selectReadRequests(state, receipts(4n)).thread).toBeNull()
  })

  it('compares requests by index and timeline', () => {
    expect(isSameReadRequest({ nextIndex: 1n }, { nextIndex: 1n })).toBe(true)
    expect(
      isSameReadRequest(
        { nextIndex: 1n },
        { nextIndex: 1n, threadRootKey: 'root' },
      ),
    ).toBe(false)
  })
})
