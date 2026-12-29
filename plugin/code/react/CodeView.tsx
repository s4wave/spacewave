import { useEffect, useLayoutEffect, useRef, type Ref } from 'react'

import { Editor, type Keymap } from '../editor/editor.js'
import { PlainKeymap } from '../editor/plain.js'
import type { Language } from '../highlight/language.js'
import { plain } from '../highlight/registry.js'
import type { Pos } from '../text/document.js'
import { spectrum, type Theme } from '../theme.js'
import '../view/view.css'
import { View } from '../view/view.js'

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
  /** onEdit reports the first edit and each later one. Read the text with editor.doc.text(). */
  onEdit?: (editor: Editor) => void
  /** tabSize is the visual width of a tab stop in columns (default 4). */
  tabSize?: number
  /** editorRef receives the live editor, for a status line or a save. */
  editorRef?: Ref<Editor>
}

/**
 * CodeView shows and edits text. React mounts it once and then stays out of
 * the way: typing and scrolling render no component.
 */
export function CodeView({ text, language = plain, theme = spectrum, readOnly, wrap, tabSize, keymap, at, onEdit, editorRef }: CodeViewProps) {
  const host = useRef<HTMLDivElement>(null)
  const edited = useRef(onEdit)
  useEffect(() => {
    edited.current = onEdit
  }, [onEdit])

  useLayoutEffect(() => {
    const editor = new Editor(text, language, readOnly)
    editor.keymap = keymap?.(editor) ?? new PlainKeymap(editor)
    if (at) editor.move(at)
    const view = new View(host.current!, editor, theme, { wrap, tabSize })
    const release = editor.doc.onChange(() => edited.current?.(editor))
    if (typeof editorRef === 'function') editorRef(editor)
    else if (editorRef) editorRef.current = editor
    return () => {
      release()
      view.dispose()
      editor.dispose()
    }
    // The start position only matters when the editor is made.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [text, language, theme, readOnly, wrap, tabSize, keymap, editorRef])

  return <div ref={host} className="h-full min-h-0" />
}
