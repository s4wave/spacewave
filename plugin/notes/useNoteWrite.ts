import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useLatestRef } from '@aptre/bldr-react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import type { UnixFSTextFile } from '@s4wave/web/hooks/useUnixFSHandle.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { parseNote, reassembleNote } from './frontmatter.js'
import { mergeText } from './line-merge.js'
import type { NoteFileFormat } from './note-files.js'
import {
  initialNoteSession,
  noteSaveState,
  reduceNoteSession,
  sessionText,
  type NoteSessionEvent,
} from './note-session.js'
import { NoteChangedError, replaceTextFile } from './write-file.js'

interface UseNoteWriteOptions {
  rootHandle: Resource<FSHandle>
  filePath: string
  // file is the stored note as its watch last reported it.
  file: UnixFSTextFile | null
  editing: boolean
  noteFormat: NoteFileFormat
  onToggleEdit: () => void
  onContentSaved?: () => void
}

// useNoteWrite owns one note's editing session: the unsaved draft, the queued
// writes, and the choice a person makes when the note changed elsewhere.
// Callers mount it per file, keyed by path, so a different file starts from
// fresh state. note-session.ts holds the rules.
export function useNoteWrite({
  rootHandle,
  filePath,
  file,
  editing,
  noteFormat,
  onToggleEdit,
  onContentSaved,
}: UseNoteWriteOptions) {
  // Keep the session in a ref as well as in React state, so a queued write
  // decides on what is true when it starts.
  const sessionRef = useRef(initialNoteSession)
  const [session, setSession] = useState(initialNoteSession)
  const dispatch = useCallback((event: NoteSessionEvent) => {
    const next = reduceNoteSession(sessionRef.current, event)
    sessionRef.current = next
    setSession(next)
    return next
  }, [])

  // Take each version of the file that the watch reports.
  useEffect(() => {
    if (file) dispatch({ type: 'read', file })
  }, [file, dispatch])

  // Tell the person when closing the note leaves a draft that was not saved.
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      const { draft, theirs, error, submitted } = sessionRef.current
      if (draft !== null && submitted === null && (theirs || error)) {
        offerLostDraft(filePath, draft)
      }
    }
  }, [filePath])

  // enqueue runs one write after the writes before it. It holds the root until
  // the store decides, so closing the note does not cut a save short.
  const writeTail = useRef<Promise<void> | null>(null)
  const onContentSavedRef = useLatestRef(onContentSaved)
  const enqueue = useCallback(
    (from: string, write: (root: FSHandle) => Promise<void>) => {
      dispatch({ type: 'submit', text: from })
      const root = rootHandle.value
      const held = root && !root.released ? root.hold() : null
      const before = writeTail.current ?? Promise.resolve()
      const operation = before.then(async () => {
        try {
          if (!held) throw new Error('the note is still opening')
          await write(held)
          if (mounted.current) onContentSavedRef.current?.()
        } catch (cause) {
          // A change by another writer is a choice to make, not a failure.
          const error =
            cause instanceof Error ? cause : new Error(String(cause))
          const changed = error instanceof NoteChangedError
          const { draft, submitted } = dispatch({
            type: 'unwritten',
            from,
            error: changed ? '' : error.message,
          })
          if (!mounted.current && submitted === null) {
            offerLostDraft(filePath, draft ?? from)
          }
          throw error
        } finally {
          held?.release()
        }
      })
      writeTail.current = operation.catch(() => {})
      return operation
    },
    [rootHandle.value, filePath, dispatch, onContentSavedRef],
  )

  // save writes text over the version the draft started from, and stops with
  // NoteChangedError when another writer's text is there instead.
  const save = useCallback(
    (text: string) => {
      // Start nothing while the person has a choice to make. Pressing a choice
      // takes the focus from the editor, and a save begun by that would hide
      // the choices under the pointer.
      if (noteSaveState(sessionRef.current) === 'conflict') {
        return Promise.reject(new NoteChangedError())
      }
      return enqueue(text, async (root) => {
        for (;;) {
          // Stop at a change the person has not seen. The same text needs no
          // write, whoever stored it.
          const { base, theirs } = sessionRef.current
          if (!base) throw new Error('the note is still opening')
          const stored = theirs ?? base
          if (stored.version && stored.text === text) {
            const { version } = stored
            dispatch({
              type: 'written',
              from: text,
              text,
              version,
              replaced: null,
            })
            return
          }
          if (theirs) throw new NoteChangedError()

          // Replace the version the draft started from.
          const replaced = base.version
          const result = await replaceTextFile(root, filePath, text, replaced)
          if (result.kind === 'written') {
            const { version } = result
            dispatch({ type: 'written', from: text, text, version, replaced })
            return
          }

          // Take the version that refused the save. Only a change that left
          // the text alone, such as new permissions, goes around again.
          dispatch({ type: 'read', file: result.file })
        }
      })
    },
    [enqueue, filePath, dispatch],
  )

  // resolve writes the person's choice over the version they were shown. A
  // version stored since then stops it, and the person chooses again.
  const resolve = useCallback(
    (choose: (base: string, mine: string, theirs: string) => string) => {
      const { base, theirs, submitted } = sessionRef.current
      if (!base || !theirs || submitted !== null) return
      const mine = sessionText(sessionRef.current)
      const text = choose(base.text, mine, theirs.text)
      const replaced = theirs.version
      void enqueue(mine, async (root) => {
        const result = await replaceTextFile(root, filePath, text, replaced)
        if (result.kind === 'changed') {
          dispatch({ type: 'read', file: result.file })
          throw new NoteChangedError()
        }
        const { version } = result
        dispatch({ type: 'written', from: mine, text, version, replaced })
      }).catch(() => {
        // The session holds the failure or the newer version to show.
      })
    },
    [enqueue, filePath, dispatch],
  )
  const handleKeepBoth = useCallback(() => resolve(mergeText), [resolve])
  const handleKeepMine = useCallback(
    () => resolve((_base, mine) => mine),
    [resolve],
  )
  const handleUseTheirs = useCallback(
    () => dispatch({ type: 'use-theirs' }),
    [dispatch],
  )

  // Split the stored note into its metadata and the body the editor shows.
  const content = session.base?.text ?? ''
  const parsedNote = useMemo(() => {
    if (!content || noteFormat !== 'markdown') return null
    return parseNote(content)
  }, [content, noteFormat])
  const rawMetadata = parsedNote?.rawFrontmatter ?? ''
  const editorContent = parsedNote?.body ?? ''

  // Track the formatted editor's draft, and save it when the editor asks.
  const handleWysiwygDraftChange = useCallback(
    (body: string | null) => {
      const text = body === null ? null : reassembleNote(rawMetadata, body)
      dispatch({ type: 'edit', text })
    },
    [rawMetadata, dispatch],
  )
  const handleWysiwygSave = useCallback(
    async (body: string) => {
      const text = reassembleNote(rawMetadata, body)
      if (dispatch({ type: 'edit', text }).draft !== null) await save(text)
    },
    [rawMetadata, dispatch, save],
  )

  // saveDraft saves the draft, if any, and reports whether the file holds
  // everything the person typed. The session shows why it does not.
  const saveDraft = useCallback(async () => {
    const { draft } = sessionRef.current
    if (draft === null) return true
    try {
      await save(draft)
    } catch {
      return false
    }
    return sessionRef.current.draft === null
  }, [save])

  // Track the source editor's draft, and save it when focus leaves, unless the
  // mode switch that took the focus saves it.
  const skipNextSourceBlurSave = useRef(false)
  const handleSourceChange = useCallback(
    (text: string) => dispatch({ type: 'edit', text }),
    [dispatch],
  )
  const handleSourceBlur = useCallback(() => {
    if (!skipNextSourceBlurSave.current) void saveDraft()
  }, [saveDraft])

  // Leave the source editor only once its draft is saved. The source editor
  // opens on the draft as it stands.
  const [sourceSaving, setSourceSaving] = useState(false)
  const handleTogglePointerDown = useCallback(() => {
    if (editing) skipNextSourceBlurSave.current = true
  }, [editing])
  const handleToggle = useCallback(() => {
    if (!editing) {
      onToggleEdit()
      return
    }
    void (async () => {
      setSourceSaving(true)
      const saved = await saveDraft()
      skipNextSourceBlurSave.current = false
      setSourceSaving(false)
      if (saved) onToggleEdit()
    })()
  }, [editing, onToggleEdit, saveDraft])

  const handleRetrySave = useCallback(() => void saveDraft(), [saveDraft])

  return {
    loaded: session.base !== null,
    text: sessionText(session),
    editorContent,
    load: session.load,
    parsedNote,
    saveState: noteSaveState(session),
    error: session.error,
    theirs: session.theirs,
    sourceSaving,
    handleRetrySave,
    handleKeepBoth,
    handleKeepMine,
    handleUseTheirs,
    handleSourceBlur,
    handleSourceChange,
    handleToggle,
    handleTogglePointerDown,
    handleWysiwygSave,
    handleWysiwygDraftChange,
  }
}

// offerLostDraft says that a closed note's last edits were not saved, and
// offers the text, which only this message still holds.
function offerLostDraft(filePath: string, draft: string) {
  const name = filePath.split('/').pop() || filePath
  toast.error(`Your last edits to ${name} were not saved.`, {
    duration: Infinity,
    action: {
      label: 'Copy my text',
      onClick: () => void navigator.clipboard.writeText(draft),
    },
  })
}
