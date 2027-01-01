import { useEffect, useEffectEvent, useRef } from 'react'
import { useLexicalComposerContext } from '@lexical/react/LexicalComposerContext'

import { NOTE_LOAD_TAG } from './note-load-tag.js'

interface SavePluginProps {
  savedContent: string
  exportString: () => string
  onSave: (content: string) => void | Promise<void>
  // onDraftChange takes the unsaved text, or null when the editor matches the
  // file again.
  onDraftChange?: (content: string | null) => void
  onDirty?: () => void
  debounceMs?: number
}

// SavePlugin exports text from Lexical state on debounce and blur. It writes
// only after an edit: the baseline is the export of the note as loaded, so an
// export that normalizes the source text, or an update that only moves the
// selection, never reaches onSave.
function SavePlugin({
  savedContent,
  exportString,
  onSave,
  onDraftChange,
  onDirty,
  debounceMs = 2000,
}: SavePluginProps) {
  const [editor] = useLexicalComposerContext()
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)
  // lastExported is the export that matches the file, not the file text itself.
  const lastExported = useRef(savedContent)
  const failedExport = useRef<string | null>(null)
  const pendingExports = useRef(new Set<string>())
  // loads counts the stored texts loaded into the editor, so a save that
  // started before a load does not reset the baseline of the loaded text.
  const loads = useRef(0)

  const doExport = useEffectEvent(async () => {
    let content = ''
    editor.getEditorState().read(() => {
      content = exportString()
    })
    if (
      content === lastExported.current ||
      content === failedExport.current ||
      pendingExports.current.has(content)
    ) {
      return
    }

    onDraftChange?.(content)
    pendingExports.current.add(content)
    const load = loads.current
    try {
      await onSave(content)
      if (load !== loads.current) return
      lastExported.current = content
      failedExport.current = null
    } catch {
      if (load !== loads.current) return
      editor.getEditorState().read(() => {
        const current = exportString()
        failedExport.current = content
        if (current === content) onDraftChange?.(content)
      })
    } finally {
      pendingExports.current.delete(content)
    }
  })

  const markDirty = useEffectEvent(() => {
    onDirty?.()
    editor.getEditorState().read(() => {
      const current = exportString()
      // An edit that was undone leaves nothing to save.
      if (
        current === lastExported.current &&
        pendingExports.current.size === 0
      ) {
        failedExport.current = null
        onDraftChange?.(null)
        return
      }
      // Publish the draft at edit time, not only at debounce fire, so the
      // save pipeline can supersede an in-flight write before it settles a
      // stale status over newer unsaved text.
      onDraftChange?.(current)
      if (failedExport.current !== null) failedExport.current = current
    })
  })

  const markLoaded = useEffectEvent(() => {
    // editor.read first commits the initial state if it is still pending.
    lastExported.current = editor.read(exportString)
  })

  // A stored text replaced the editor's. Take it as the baseline, and drop the
  // save that an edit before it had scheduled.
  const markReplaced = useEffectEvent(() => {
    loads.current += 1
    lastExported.current = editor.getEditorState().read(exportString)
    failedExport.current = null
    if (timer.current) {
      clearTimeout(timer.current)
      timer.current = null
    }
  })

  useEffect(() => {
    lastExported.current = savedContent
    failedExport.current = null
  }, [savedContent])

  // The effect is declared after the savedContent effect so the baseline on
  // mount is the export of the loaded note, not its source text.
  useEffect(() => {
    markLoaded()
  }, [editor])

  useEffect(() => {
    return editor.registerUpdateListener(
      ({ editorState, prevEditorState, dirtyElements, dirtyLeaves, tags }) => {
        if (tags.has(NOTE_LOAD_TAG)) {
          markReplaced()
          return
        }

        // A focus or caret move changes the editor state but not the note.
        if (
          editorState === prevEditorState ||
          (dirtyElements.size === 0 && dirtyLeaves.size === 0)
        ) {
          return
        }

        markDirty()

        if (timer.current) {
          clearTimeout(timer.current)
        }
        timer.current = setTimeout(doExport, debounceMs)
      },
    )
  }, [editor, debounceMs])

  useEffect(() => {
    const rootElement = editor.getRootElement()
    if (!rootElement) return

    const handleBlur = () => {
      if (timer.current) {
        clearTimeout(timer.current)
        timer.current = null
      }
      void doExport()
    }

    rootElement.addEventListener('blur', handleBlur, true)
    return () => {
      rootElement.removeEventListener('blur', handleBlur, true)
      if (timer.current) {
        clearTimeout(timer.current)
      }
    }
  }, [editor])

  return null
}

export default SavePlugin
