import { useEffect, useLayoutEffect, useRef, type Ref } from 'react'

import { Editor, type Keymap } from '../editor/editor.js'
import { PlainKeymap, type SearchStatus } from '../editor/plain.js'
import type { Language } from '../highlight/language.js'
import { plain } from '../highlight/registry.js'
import type { Pos } from '../text/document.js'
import { spectrum, type Theme } from '../theme.js'
import '../view/view.css'
import { View } from '../view/view.js'

/** CodeViewStatus describes the editor keymap mode, pending keys, and plain search state. */
export interface CodeViewStatus {
  mode: string
  pending: string
  search: SearchStatus | null
}

/** CodeViewProps are the props for CodeView. */
export interface CodeViewProps {
  /** text is the file. A new value replaces the editor and its undo history. */
  text: string
  language?: Language
  theme?: Theme
  readOnly?: boolean
  /** wrap breaks long lines at the edge instead of scrolling sideways. */
  wrap?: boolean
  /** keymap builds the keymap: plain by default, or vim. */
  keymap?: (editor: Editor) => Keymap
  /** at is where the cursor starts. */
  at?: Pos
  /** highlightLine is a 1-based line number to jump to, center, and mark. */
  highlightLine?: number
  /** ariaLabel sets the accessible label on the code surface. */
  ariaLabel?: string
  /** onEdit reports the first edit and each later one. Read the text with editor.doc.text(). */
  onEdit?: (editor: Editor) => void
  /** onStatusChange fires only when keymap mode, pending text, or search status changes. */
  onStatusChange?: (status: CodeViewStatus) => void
  /** tabSize is the visual width of a tab stop in columns (default 4). */
  tabSize?: number
  /** editorRef receives the live editor, for a status line or a save. */
  editorRef?: Ref<Editor>
  /** viewRef receives the live View, for focus restoration. */
  viewRef?: Ref<View>
}

function assignRef<T>(ref: Ref<T> | undefined, value: T | null): void {
  if (typeof ref === 'function') ref(value)
  else if (ref) ref.current = value
}

function readStatus(editor: Editor): CodeViewStatus {
  const { keymap } = editor
  const search = keymap instanceof PlainKeymap ? keymap.searchStatus() : null
  return { mode: keymap.mode, pending: keymap.pending, search }
}

function sameStatus(a: CodeViewStatus | null, b: CodeViewStatus): boolean {
  if (!a) return false
  if (a.mode !== b.mode || a.pending !== b.pending) return false
  if (a.search === b.search) return true
  if (!a.search || !b.search) return false
  return (
    a.search.query === b.search.query &&
    a.search.index === b.search.index &&
    a.search.total === b.search.total
  )
}

/**
 * CodeView shows and edits text. React mounts it once and then stays out of
 * the way: typing and scrolling render no component. Updating readOnly,
 * keymap, or highlightLine mutates the live editor in place so cursor
 * position, draft edits, and undo history stay intact.
 */
export function CodeView({
  text,
  language = plain,
  theme = spectrum,
  readOnly,
  wrap,
  tabSize,
  keymap,
  at,
  highlightLine,
  ariaLabel,
  onEdit,
  onStatusChange,
  editorRef,
  viewRef,
}: CodeViewProps) {
  const host = useRef<HTMLDivElement>(null)
  const edited = useRef(onEdit)
  const statusCb = useRef(onStatusChange)
  const keymapRef = useRef(keymap)
  const readOnlyRef = useRef(readOnly)
  const highlightLineRef = useRef(highlightLine)
  const editorOutRef = useRef(editorRef)
  const viewOutRef = useRef(viewRef)
  const mountedKeymapRef = useRef<((editor: Editor) => Keymap) | undefined>(
    keymap,
  )
  const instanceRef = useRef<{ editor: Editor; view: View } | null>(null)

  useEffect(() => {
    edited.current = onEdit
    statusCb.current = onStatusChange
    keymapRef.current = keymap
    readOnlyRef.current = readOnly
    highlightLineRef.current = highlightLine
    editorOutRef.current = editorRef
    viewOutRef.current = viewRef
  })

  useLayoutEffect(() => {
    // Build the editor, keymap, and imperative view once per document identity.
    const editor = new Editor(text, language, Boolean(readOnlyRef.current))
    const currentKeymap = keymapRef.current
    mountedKeymapRef.current = currentKeymap
    editor.keymap = currentKeymap?.(editor) ?? new PlainKeymap(editor)
    if (at && highlightLineRef.current === undefined) editor.move(at)
    const view = new View(host.current!, editor, theme, {
      wrap,
      tabSize,
      ariaLabel,
      highlightLine: highlightLineRef.current,
    })

    // Forward document edits and status transitions without re-rendering on normal typing.
    const releaseDoc = editor.doc.onChange(() => edited.current?.(editor))
    let lastStatus: CodeViewStatus | null = null
    const emitStatus = () => {
      const next = readStatus(editor)
      if (sameStatus(lastStatus, next)) return
      lastStatus = next
      statusCb.current?.(next)
    }
    const releaseEditor = editor.onChange(emitStatus)
    emitStatus()

    // Expose live handles to the parent and clean up everything on unmount.
    instanceRef.current = { editor, view }
    assignRef(editorOutRef.current, editor)
    assignRef(viewOutRef.current, view)
    return () => {
      releaseDoc()
      releaseEditor()
      instanceRef.current = null
      assignRef(editorOutRef.current, null)
      assignRef(viewOutRef.current, null)
      view.dispose()
      editor.dispose()
    }
    // The start position only matters when the editor is made; readOnly, keymap,
    // and highlightLine update the live instance in place below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [text, language, theme, wrap, tabSize, ariaLabel])

  useEffect(() => {
    // Update read-only state in place so saving never tears down the draft editor.
    const inst = instanceRef.current
    if (!inst) return
    if (inst.editor.readOnly !== Boolean(readOnly)) {
      inst.view.setReadOnly(Boolean(readOnly))
    }
  }, [readOnly])

  useEffect(() => {
    // Swap keymap in place so toggling Vim preserves edits and undo history.
    const inst = instanceRef.current
    if (!inst || mountedKeymapRef.current === keymap) return
    mountedKeymapRef.current = keymap
    inst.editor.doc.commit(inst.editor.head)
    inst.editor.keymap = keymap?.(inst.editor) ?? new PlainKeymap(inst.editor)
    inst.editor.anchor = null
    inst.editor.lines = false
    inst.editor.query = null
    inst.view.syncInputReadOnly()
    inst.editor.changed()
  }, [keymap])

  useEffect(() => {
    // Move and mark the highlighted line in place without recreating the editor.
    const inst = instanceRef.current
    if (!inst) return
    inst.view.setHighlightLine(highlightLine)
  }, [highlightLine])

  return <div ref={host} className="h-full min-h-0" />
}
