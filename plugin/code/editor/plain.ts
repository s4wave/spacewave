import { comparePos, type Pos } from '../text/document.js'
import type { Editor, Keymap } from './editor.js'

const wordRight = /[\p{L}\p{N}_]+|[^\p{L}\p{N}_\s]+|$/gu

/** PlainKeymap is ordinary text editing with the platform's usual keys. */
export class PlainKeymap implements Keymap {
  readonly mode = ''
  readonly block = false
  readonly pending = ''

  constructor(private readonly editor: Editor) {}

  key(key: string): boolean {
    const { editor } = this
    const { doc, head } = editor
    const shift = key.startsWith('S-')
    const name = shift ? key.slice(2) : key
    const target = this.motion(name)
    if (target) {
      const { pos, vertical } = target
      // An arrow without Shift leaves a selection from its edge.
      const range = editor.selection()
      if (shift) editor.anchor ??= head
      else editor.anchor = null
      if (!shift && range && (name === 'ArrowLeft' || name === 'ArrowRight')) {
        editor.move(name === 'ArrowLeft' ? range.from : range.to)
        return true
      }
      editor.move(pos, vertical)
      return true
    }
    if (name === 'M-a') {
      editor.anchor = { line: 0, col: 0 }
      editor.move({ line: doc.lines.length - 1, col: Infinity })
      return true
    }
    if (editor.readOnly) return false
    if (name === 'M-z') {
      const pos = shift ? doc.redo() : doc.undo()
      editor.anchor = null
      if (pos) editor.move(pos)
      return true
    }
    if (name === 'Backspace' || name === 'Delete') {
      if (!editor.selection()) editor.anchor = name === 'Delete' ? this.right(head) : this.left(head)
      this.replace('')
      return true
    }
    if (name === 'A-Backspace') {
      if (!editor.selection()) editor.anchor = this.word(head, -1)
      this.replace('')
      return true
    }
    if (name === 'Enter') {
      this.replace('\n' + /^\s*/.exec(doc.lines[head.line].slice(0, head.col))![0])
      return true
    }
    if (name === 'Tab') {
      this.replace(doc.lines.some((l, i) => i < 500 && l.startsWith('\t')) ? '\t' : '  ')
      return true
    }
    return false
  }

  text(text: string): void {
    if (!this.editor.readOnly) this.replace(text)
  }

  private replace(text: string): void {
    const { editor } = this
    const range = editor.selection() ?? { from: editor.head, to: editor.head }
    editor.anchor = null
    editor.move(editor.doc.replace(range.from, range.to, text))
  }

  private motion(name: string): { pos: Pos; vertical: boolean } | null {
    const { doc, head, goal, page } = this.editor
    const at = (pos: Pos) => ({ pos, vertical: false })
    const by = (lines: number) => ({ pos: { line: Math.max(0, Math.min(head.line + lines, doc.lines.length - 1)), col: goal }, vertical: true })
    switch (name) {
      case 'ArrowLeft': return at(this.left(head))
      case 'ArrowRight': return at(this.right(head))
      case 'ArrowUp': return by(-1)
      case 'ArrowDown': return by(1)
      case 'PageUp': return by(-page.rows + 2)
      case 'PageDown': return by(page.rows - 2)
      case 'A-ArrowLeft': return at(this.word(head, -1))
      case 'A-ArrowRight': return at(this.word(head, 1))
      case 'M-ArrowLeft': case 'Home': {
        const indent = /^\s*/.exec(doc.lines[head.line])![0].length
        return at({ line: head.line, col: head.col === indent ? 0 : indent })
      }
      case 'M-ArrowRight': case 'End': return at({ line: head.line, col: Infinity })
      case 'M-ArrowUp': return at({ line: 0, col: 0 })
      case 'M-ArrowDown': return at({ line: doc.lines.length - 1, col: Infinity })
      default: return null
    }
  }

  private left({ line, col }: Pos): Pos {
    const { lines } = this.editor.doc
    if (col === 0) return line ? { line: line - 1, col: lines[line - 1].length } : { line, col }
    return { line, col: previousChar(lines[line], col) }
  }

  private right({ line, col }: Pos): Pos {
    const { lines } = this.editor.doc
    if (col >= lines[line].length) return line + 1 < lines.length ? { line: line + 1, col: 0 } : { line, col }
    return { line, col: nextChar(lines[line], col) }
  }

  private word(from: Pos, step: 1 | -1): Pos {
    const text = this.editor.doc.lines[from.line]
    const next = step < 0 ? this.left(from) : this.right(from)
    if (next.line !== from.line || comparePos(next, from) === 0) return next
    let best = 0
    wordRight.lastIndex = 0
    for (const match of text.matchAll(wordRight)) {
      const end = match.index + match[0].length
      if (step > 0 && end > from.col) return { line: from.line, col: end }
      if (step < 0 && match[0] && match.index < from.col) best = match.index
    }
    return { line: from.line, col: step > 0 ? text.length : best }
  }
}

const segments = new Intl.Segmenter(undefined, { granularity: 'grapheme' })
const ascii = (code: number) => code >= 0x20 && code < 0x7f

/** nextChar returns the column after the character at col, which may be several units long. */
export function nextChar(text: string, col: number): number {
  if (col >= text.length) return text.length
  if (ascii(text.charCodeAt(col)) && (col + 1 >= text.length || text.charCodeAt(col + 1) < 0x300)) return col + 1
  const window = text.slice(col, col + 64)
  return col + (segments.segment(window).containing(0)?.segment.length ?? 1)
}

/** previousChar returns the column where the character before col starts. */
export function previousChar(text: string, col: number): number {
  if (col <= 0) return 0
  if (ascii(text.charCodeAt(col - 1))) return col - 1
  const from = Math.max(0, col - 64)
  const window = text.slice(from, col)
  return from + (segments.segment(window).containing(window.length - 1)?.index ?? window.length - 1)
}
