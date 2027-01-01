import { describe, expect, it } from 'vitest'

import {
  initialNoteSession,
  noteSaveState,
  reduceNoteSession,
  sessionText,
  type NoteSession,
  type NoteSessionEvent,
} from './note-session.js'

// file is a stored version of a note.
const file = (text: string, version: number | null) => ({
  text,
  version: version === null ? null : new Uint8Array([version]),
})

// play applies events to a note whose first read is version 1, holding 'base'.
function play(...events: NoteSessionEvent[]): NoteSession {
  return [
    { type: 'read' as const, file: file('base', 1) },
    ...events,
  ].reduce<NoteSession>(reduceNoteSession, initialNoteSession)
}

// written is a completed write of text at version, over the version before.
const written = (
  text: string,
  version: number,
  from = text,
): NoteSessionEvent => ({
  type: 'written',
  from,
  text,
  version: new Uint8Array([version]),
  replaced: new Uint8Array([version - 1]),
})

describe('reduceNoteSession', () => {
  it('shows a newer version in a clean editor', () => {
    const note = play({ type: 'read', file: file('base\ntheirs', 2) })
    expect(sessionText(note)).toBe('base\ntheirs')
    expect(note.load).toBe(1)
    expect(noteSaveState(note)).toBe('idle')
  })

  it('keeps a draft beside a newer version', () => {
    const note = play(
      { type: 'edit', text: 'mine' },
      { type: 'read', file: file('theirs', 2) },
    )
    expect(sessionText(note)).toBe('mine')
    expect(note.theirs?.text).toBe('theirs')
    expect(noteSaveState(note)).toBe('conflict')
  })

  it('moves a draft onto a version that changed only metadata', () => {
    const note = play(
      { type: 'edit', text: 'mine' },
      { type: 'read', file: file('base', 2) },
    )
    expect(note.base?.version).toEqual(new Uint8Array([2]))
    expect(noteSaveState(note)).toBe('idle')
  })

  it('takes its own write from the watch before the write returns', () => {
    const note = play(
      { type: 'edit', text: 'mine' },
      { type: 'submit', text: 'mine' },
      { type: 'read', file: file('mine', 2) },
      written('mine', 2),
    )
    expect(noteSaveState(note)).toBe('saved')
    expect(note.theirs).toBeNull()
    expect(note.load).toBe(0)
  })

  it('ignores a late read of a version it replaced', () => {
    const note = play(
      { type: 'edit', text: 'mine' },
      { type: 'submit', text: 'mine' },
      written('mine', 2),
      { type: 'read', file: file('base', 1) },
    )
    expect(sessionText(note)).toBe('mine')
    expect(noteSaveState(note)).toBe('saved')
  })

  it('shows a version stored right after its own write', () => {
    const note = play(
      { type: 'edit', text: 'mine' },
      { type: 'submit', text: 'mine' },
      { type: 'read', file: file('mine\ntheirs', 3) },
      written('mine', 2),
    )
    expect(sessionText(note)).toBe('mine\ntheirs')
  })

  it('keeps text typed while a merge was being written', () => {
    const note = play(
      { type: 'edit', text: 'mine' },
      { type: 'read', file: file('theirs', 2) },
      { type: 'submit', text: 'mine' },
      { type: 'edit', text: 'mine, newer' },
      written('mine\ntheirs', 3, 'mine'),
    )
    expect(sessionText(note)).toBe('mine, newer')
    expect(note.theirs?.text).toBe('mine\ntheirs')
    expect(noteSaveState(note)).toBe('conflict')
  })

  it('keeps an undone edit as a draft while the edit is being written', () => {
    const note = play(
      { type: 'edit', text: 'mine' },
      { type: 'submit', text: 'mine' },
      { type: 'edit', text: null },
      written('mine', 2),
    )
    expect(sessionText(note)).toBe('base')
    expect(note.draft).toBe('base')
  })

  it('never shows an empty note for a removed file', () => {
    const note = play({ type: 'read', file: file('', null) })
    expect(sessionText(note)).toBe('base')
    expect(noteSaveState(note)).toBe('conflict')
    expect(reduceNoteSession(note, { type: 'use-theirs' })).toBe(note)
  })
})
