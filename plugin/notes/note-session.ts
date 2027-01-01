import {
  sameUnixFSVersion,
  type UnixFSTextFile,
} from '@s4wave/web/hooks/useUnixFSHandle.js'

/**
 * NoteSession is one open note: the person's unsaved draft, and which stored
 * version the draft started from. Storage owns the file. The session replaces
 * only the version it knows, so another writer's change always reaches the
 * person before a save can touch it.
 */
export interface NoteSession {
  /** base is the stored version the editor's text started from. */
  base: UnixFSTextFile | null
  /** draft is the whole unsaved note, or null while the editor matches base. */
  draft: string | null
  /** theirs is a newer stored version that the editor does not show yet. */
  theirs: UnixFSTextFile | null
  /** submitted is the latest draft handed to a write that has not settled. */
  submitted: string | null
  /** replaced holds versions this session wrote over, which a late read may still bring. */
  replaced: Uint8Array[]
  /** error is the last write's failure, or empty. */
  error: string
  /** saved is set while the last thing that happened was a completed save. */
  saved: boolean
  /** load counts the times the editor must take base's text in place of its own. */
  load: number
}

/** NoteSessionEvent is one thing that happened to an open note. */
export type NoteSessionEvent =
  /** read: storage reported the file, from the watch or after a refused write. */
  | { type: 'read'; file: UnixFSTextFile }
  /** edit: the person changed the text. Null means it matches base again. */
  | { type: 'edit'; text: string | null }
  | { type: 'submit'; text: string }
  /**
   * written: a write of text, made from the draft from, replaced the version
   * replaced. text differs from the draft when the write merged theirs in.
   */
  | {
      type: 'written'
      from: string
      text: string
      version: Uint8Array
      replaced: Uint8Array | null
    }
  /** unwritten: the write of from stored nothing. error is empty when another writer's change stopped it. */
  | { type: 'unwritten'; from: string; error: string }
  | { type: 'use-theirs' }

/** initialNoteSession is a note whose file has not been read. */
export const initialNoteSession: NoteSession = {
  base: null,
  draft: null,
  theirs: null,
  submitted: null,
  replaced: [],
  error: '',
  saved: false,
  load: 0,
}

/** sessionText is the whole note as the editor shows it. */
export function sessionText(session: NoteSession): string {
  return session.draft ?? session.base?.text ?? ''
}

// settle resolves what needs no choice, once no write is in flight: a draft
// equal to the stored text is no draft, and a clean editor takes a newer
// version. A draft beside a different version stays a conflict, and so does a
// removed file, whose text only the editor still holds.
function settle(session: NoteSession): NoteSession {
  const { base, draft, theirs, submitted } = session
  if (submitted !== null) return session
  if (draft !== null && draft === base?.text) {
    return settle({ ...session, draft: null, error: '' })
  }
  if (!theirs?.version) return session
  if (draft === theirs.text) {
    return { ...session, base: theirs, draft: null, theirs: null, error: '' }
  }
  return draft === null ? showTheirs(session, theirs) : session
}

// showTheirs moves the editor onto theirs, dropping any draft.
function showTheirs(session: NoteSession, theirs: UnixFSTextFile): NoteSession {
  return {
    ...session,
    base: theirs,
    draft: null,
    theirs: null,
    error: '',
    saved: false,
    load: session.load + 1,
  }
}

// takeRead records a stored version, ignoring one this session already knows or
// has replaced. A change that left the text alone only moves base.
function takeRead(session: NoteSession, file: UnixFSTextFile): NoteSession {
  const { base, theirs, replaced } = session
  if (!base) return { ...session, base: file }
  if (sameUnixFSVersion(file.version, base.version)) {
    return replaced.length > 0 ? { ...session, replaced: [] } : session
  }
  if (theirs && sameUnixFSVersion(file.version, theirs.version)) return session
  if (replaced.some((v) => sameUnixFSVersion(v, file.version))) return session
  if (file.version && file.text === base.text) {
    return settle({ ...session, base: file, theirs: null })
  }
  return settle({ ...session, theirs: file })
}

// takeWritten records a completed write. The file now holds event.text, so any
// version seen before the write is gone and only a newer one stays.
function takeWritten(
  session: NoteSession,
  event: Extract<NoteSessionEvent, { type: 'written' }>,
): NoteSession {
  const file = { text: event.text, version: event.version }
  const settled = {
    ...session,
    submitted: session.submitted === event.from ? null : session.submitted,
    replaced: event.replaced
      ? [...session.replaced, event.replaced]
      : session.replaced,
    error: '',
  }

  // A merge that landed after the person typed again holds lines the newer
  // draft lacks, so the draft meets it as another version.
  const merged = event.text !== event.from
  const current = sessionText(session) === event.from
  if (merged && !current) return settle({ ...settled, theirs: file })

  const { theirs } = session
  const newer =
    theirs &&
    !sameUnixFSVersion(theirs.version, event.version) &&
    !sameUnixFSVersion(theirs.version, event.replaced)
  return settle({
    ...settled,
    base: file,
    draft: current ? null : session.draft,
    theirs: newer ? theirs : null,
    saved: current,
    load: merged ? session.load + 1 : session.load,
  })
}

/** reduceNoteSession applies one event to an open note. */
export function reduceNoteSession(
  session: NoteSession,
  event: NoteSessionEvent,
): NoteSession {
  switch (event.type) {
    case 'read':
      return takeRead(session, event.file)
    case 'edit': {
      const text = event.text ?? session.base?.text ?? ''
      if (text === sessionText(session)) return session
      return settle({ ...session, draft: text, saved: false })
    }
    case 'submit':
      return { ...session, submitted: event.text }
    case 'written':
      return takeWritten(session, event)
    case 'unwritten':
      return settle({
        ...session,
        submitted: session.submitted === event.from ? null : session.submitted,
        error: event.error,
      })
    case 'use-theirs':
      if (!session.theirs?.version || session.submitted !== null) return session
      return showTheirs(session, session.theirs)
  }
}

/** NoteSaveState is what the editor says about its text and the file. */
export type NoteSaveState = 'idle' | 'saving' | 'saved' | 'failed' | 'conflict'

/** noteSaveState derives the save state the person sees. */
export function noteSaveState(session: NoteSession): NoteSaveState {
  const { submitted, theirs, error, saved } = session
  if (submitted !== null) {
    return submitted === sessionText(session) ? 'saving' : 'idle'
  }
  if (theirs) return 'conflict'
  if (error) return 'failed'
  return saved ? 'saved' : 'idle'
}
