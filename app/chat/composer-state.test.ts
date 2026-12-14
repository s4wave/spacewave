import { describe, expect, it } from 'vitest'

import {
  composeMessage,
  filterMentionOptions,
  findMentionQuery,
  initialComposerState,
  reduceComposer,
} from './composer-state.js'

describe('findMentionQuery', () => {
  it('finds the @ token that ends at the caret', () => {
    expect(findMentionQuery('@', 1)).toEqual({ start: 0, end: 1, query: '' })
    expect(findMentionQuery('hi @al there', 6)).toEqual({
      start: 3,
      end: 6,
      query: 'al',
    })
    expect(findMentionQuery('mail@example', 12)).toBeNull()
    expect(findMentionQuery('@alice ', 7)).toBeNull()
  })
})

describe('filterMentionOptions', () => {
  it('ranks prefix matches first and offers the room by its name', () => {
    expect(filterMentionOptions(['xavier', 'alex', 'sam'], 'x')).toEqual([
      { kind: 'person', personId: 'xavier' },
      { kind: 'person', personId: 'alex' },
    ])
    expect(filterMentionOptions(['rosa'], 'ro')).toEqual([
      { kind: 'person', personId: 'rosa' },
      { kind: 'room' },
    ])
    expect(filterMentionOptions(['ann'], 'q')).toEqual([])
  })

  it('bounds the menu to eight entries', () => {
    const people = Array.from({ length: 20 }, (_, i) => `p${i}`)
    expect(filterMentionOptions(people, '')).toHaveLength(8)
    expect(filterMentionOptions(people, '').at(-1)).toEqual({ kind: 'room' })
  })
})

describe('reduceComposer', () => {
  it('keeps a dismissed token closed until the caret enters another', () => {
    // Open the menu on @a, then dismiss it.
    let state = reduceComposer(initialComposerState, {
      kind: 'edit',
      text: '@a',
      caret: 2,
    })
    expect(state.mention?.query).toBe('a')
    state = reduceComposer(state, { kind: 'dismiss' })
    expect(state.mention).toBeNull()

    // Typing on in the same token keeps it closed.
    state = reduceComposer(state, { kind: 'edit', text: '@al', caret: 3 })
    expect(state.mention).toBeNull()

    // A new token reopens the menu.
    state = reduceComposer(state, { kind: 'edit', text: '@al @b', caret: 6 })
    expect(state.mention).toEqual({ start: 4, end: 6, query: 'b' })
  })

  it('wraps the highlight and replaces the token on a pick', () => {
    // Open the menu after some text and wrap the highlight upward.
    let state = reduceComposer(initialComposerState, {
      kind: 'edit',
      text: 'ping @b now',
      caret: 7,
    })
    state = reduceComposer(state, { kind: 'move', delta: -1, count: 3 })
    expect(state.active).toBe(2)

    // A pick replaces @b with the mention and parks the caret after it.
    state = reduceComposer(state, {
      kind: 'choose',
      option: { kind: 'person', personId: 'bob' },
    })
    expect(state.text).toBe('ping @bob  now')
    expect(state.caret).toBe(10)
    expect(state.chosen).toEqual([{ kind: 'person', personId: 'bob' }])
    expect(state.mention).toBeNull()

    // Placing the caret clears it, and a send resets the composer.
    state = reduceComposer(state, { kind: 'caret-placed' })
    expect(state.caret).toBeNull()
    state = reduceComposer(state, { kind: 'send' })
    expect(state.sending).toBe(true)
    expect(reduceComposer(state, { kind: 'sent' })).toBe(initialComposerState)
  })
})

describe('composeMessage', () => {
  it('keeps the chosen mentions the text names as whole tokens', () => {
    const chosen = [
      { kind: 'person' as const, personId: 'alice' },
      { kind: 'person' as const, personId: 'al' },
      { kind: 'room' as const },
      { kind: 'person' as const, personId: 'alice' },
    ]
    expect(composeMessage('  hey @alice, see this  ', chosen)).toEqual({
      text: 'hey @alice, see this',
      mentions: { userIds: ['alice'], room: false },
    })
    expect(composeMessage('@room!', chosen)).toEqual({
      text: '@room!',
      mentions: { userIds: [], room: true },
    })
    expect(composeMessage('no one', chosen)).toEqual({
      text: 'no one',
      mentions: null,
    })
  })
})
