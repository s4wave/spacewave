import { comparePos, type Pos } from '../text/document.js'
import type { Editor, Keymap } from './editor.js'

const wordRight = /[\p{L}\p{N}_]+|[^\p{L}\p{N}_\s]+|$/gu
const maxCountedMatches = 10_000

/** SearchStatus describes PlainKeymap's active in-viewer search state. */
export interface SearchStatus {
  query: string
  /** index is the 0-based index of the current match, or -1 if none or past the count cap. */
  index: number
  /** total is the match count, capped at 10000 for multi-megabyte files. */
  total: number
}

interface MatchRange {
  line: number
  from: number
  to: number
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

function buildSearchPattern(query: string): RegExp {
  return new RegExp(escapeRegExp(query), 'giu')
}

/** PlainKeymap is ordinary text editing with the platform's usual keys and Cmd/Ctrl+F search. */
export class PlainKeymap implements Keymap {
  readonly block = false
  private searching = false
  private searchText = ''
  private searchOrigin: Pos = { line: 0, col: 0 }
  private matchCount = 0
  private matchIndex = -1

  constructor(private readonly editor: Editor) {}

  get mode(): string {
    return this.searching ? 'search' : ''
  }

  get pending(): string {
    return this.searching ? this.searchText : ''
  }

  /** searchStatus returns the active search query and match counts, or null when closed. */
  searchStatus(): SearchStatus | null {
    if (!this.searching) return null
    return {
      query: this.searchText,
      index: this.matchIndex,
      total: this.matchCount,
    }
  }

  /** openSearch opens in-viewer search, pre-filling from a single-line selection if present. */
  openSearch(): void {
    const { editor } = this
    const range = editor.selection()
    this.searching = true
    this.searchOrigin = range ? { ...range.from } : { ...editor.head }
    if (range && range.from.line === range.to.line) {
      const selected = editor.doc.slice(range.from, range.to)
      if (selected) this.searchText = selected
    }
    this.applySearch(this.searchOrigin)
  }

  /** setSearch updates the active search query and jumps to the nearest match from the origin. */
  setSearch(query: string): void {
    this.searching = true
    this.searchText = query.replace(/[\r\n]+/g, '')
    this.applySearch(this.searchOrigin)
  }

  /** stepSearch moves to the next (1) or previous (-1) match wrapping around the file. */
  stepSearch(step: 1 | -1): void {
    if (!this.searchText) return
    const { editor } = this
    editor.query ??= buildSearchPattern(this.searchText)
    const range = editor.selection()
    const start: Pos =
      step > 0
        ? range
          ? { line: range.from.line, col: range.from.col + 1 }
          : { line: editor.head.line, col: editor.head.col + 1 }
        : range
          ? { line: range.from.line, col: range.from.col }
          : { line: editor.head.line, col: editor.head.col }
    const found = this.findMatch(start, step)
    if (!found) {
      this.matchCount = 0
      this.matchIndex = -1
      editor.changed()
      return
    }
    this.selectMatch(found)
  }

  /** closeSearch closes in-viewer search and clears match highlights. */
  closeSearch(): void {
    if (!this.searching && !this.editor.query) return
    this.searching = false
    this.matchCount = 0
    this.matchIndex = -1
    this.editor.query = null
    this.editor.changed()
  }

  key(key: string): boolean {
    const { editor } = this
    const { doc, head } = editor
    const shift = key.startsWith('S-')
    const name = shift ? key.slice(2) : key

    // Cmd+F and Ctrl+F open in-viewer search in both read-only and editable panes.
    if (name === 'M-f' || name === 'C-f') {
      this.openSearch()
      return true
    }

    // While search is open, handle navigation, editing the query, and Escape.
    if (this.searching) {
      if (name === 'Escape') {
        this.closeSearch()
        return true
      }
      if (
        name === 'Enter' ||
        name === 'M-g' ||
        name === 'C-g' ||
        name === 'F3'
      ) {
        this.stepSearch(shift ? -1 : 1)
        return true
      }
      if (name === 'C-G') {
        this.stepSearch(-1)
        return true
      }
      if (name === 'Backspace') {
        this.setSearch(this.searchText.slice(0, -1))
        return true
      }
      if (name === 'C-u') {
        this.setSearch('')
        return true
      }
      return false
    }

    // Repeat the last search with Cmd/Ctrl+G or F3 when a query is active.
    if (
      this.searchText &&
      (name === 'M-g' || name === 'C-g' || name === 'F3' || name === 'C-G')
    ) {
      const backward = shift || name === 'C-G'
      this.stepSearch(backward ? -1 : 1)
      return true
    }

    // Cursor and page motions work in both read-only and editable views.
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

    // Select all works in read-only and editable views.
    if (name === 'M-a' || name === 'C-a') {
      editor.anchor = { line: 0, col: 0 }
      editor.move({ line: doc.lines.length - 1, col: Infinity })
      return true
    }
    if (editor.readOnly) return false

    // Undo and redo cover macOS Cmd+Z/Shift+Cmd+Z and Linux/Windows Ctrl+Z/Ctrl+Shift+Z/Ctrl+Y.
    if (name === 'M-z' || name === 'C-z' || name === 'C-Z' || name === 'C-y') {
      const redo = shift || name === 'C-Z' || name === 'C-y'
      const pos = redo ? doc.redo() : doc.undo()
      editor.anchor = null
      if (pos) editor.move(pos)
      return true
    }

    // Deletions, newline indentation, and tab insertion edit the document.
    if (name === 'Backspace' || name === 'Delete') {
      if (!editor.selection())
        editor.anchor = name === 'Delete' ? this.right(head) : this.left(head)
      this.replace('')
      return true
    }
    if (name === 'A-Backspace') {
      if (!editor.selection()) editor.anchor = this.word(head, -1)
      this.replace('')
      return true
    }
    if (name === 'Enter') {
      this.replace(
        '\n' + /^\s*/.exec(doc.lines[head.line].slice(0, head.col))![0],
      )
      return true
    }
    if (name === 'Tab') {
      this.replace(
        doc.lines.some((l, i) => i < 500 && l.startsWith('\t')) ? '\t' : '  ',
      )
      return true
    }
    return false
  }

  text(text: string): void {
    if (this.searching) {
      const clean = text.replace(/[\r\n]+/g, '')
      if (clean) this.setSearch(this.searchText + clean)
      return
    }
    if (!this.editor.readOnly) this.replace(text)
  }

  private applySearch(from: Pos): void {
    const { editor } = this
    if (!this.searchText) {
      editor.query = null
      this.matchCount = 0
      this.matchIndex = -1
      editor.changed()
      return
    }
    editor.query = buildSearchPattern(this.searchText)
    const found = this.findMatch(from, 1)
    if (!found) {
      this.matchCount = 0
      this.matchIndex = -1
      editor.changed()
      return
    }
    this.selectMatch(found)
  }

  private selectMatch(found: MatchRange): void {
    const { editor } = this
    this.countMatches(found)
    editor.anchor = { line: found.line, col: found.from }
    editor.move({ line: found.line, col: found.to })
  }

  private findMatch(start: Pos, step: 1 | -1): MatchRange | null {
    const { lines } = this.editor.doc
    const count = lines.length
    if (count === 0 || !this.searchText) return null
    const startLine = Math.max(0, Math.min(start.line, count - 1))
    const pattern = this.editor.query ?? buildSearchPattern(this.searchText)
    for (let offset = 0; offset <= count; offset++) {
      const line = (startLine + offset * step + count) % count
      const text = lines[line]
      const matches = lineMatches(text, this.searchText, pattern)
      if (matches.length === 0) continue
      if (offset === 0) {
        if (step > 0) {
          const hit = matches.find((m) => m.from >= start.col)
          if (hit) return { line, from: hit.from, to: hit.to }
        } else {
          for (let i = matches.length - 1; i >= 0; i--) {
            if (matches[i].from < start.col)
              return { line, from: matches[i].from, to: matches[i].to }
          }
        }
        continue
      }
      const chosen = step > 0 ? matches[0] : matches[matches.length - 1]
      return { line, from: chosen.from, to: chosen.to }
    }
    return null
  }

  private countMatches(target: MatchRange): void {
    const { lines } = this.editor.doc
    const pattern = this.editor.query ?? buildSearchPattern(this.searchText)
    let total = 0
    let index = -1
    for (
      let line = 0;
      line < lines.length && total < maxCountedMatches;
      line++
    ) {
      const matches = lineMatches(lines[line], this.searchText, pattern)
      for (const m of matches) {
        if (line === target.line && m.from === target.from) index = total
        total++
        if (total >= maxCountedMatches) break
      }
    }
    this.matchCount = total
    this.matchIndex = index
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
    const by = (lines: number) => ({
      pos: {
        line: Math.max(0, Math.min(head.line + lines, doc.lines.length - 1)),
        col: goal,
      },
      vertical: true,
    })
    switch (name) {
      case 'ArrowLeft':
        return at(this.left(head))
      case 'ArrowRight':
        return at(this.right(head))
      case 'ArrowUp':
        return by(-1)
      case 'ArrowDown':
        return by(1)
      case 'PageUp':
        return by(-page.rows + 2)
      case 'PageDown':
        return by(page.rows - 2)
      case 'A-ArrowLeft':
        return at(this.word(head, -1))
      case 'A-ArrowRight':
        return at(this.word(head, 1))
      case 'M-ArrowLeft':
      case 'Home': {
        const indent = /^\s*/.exec(doc.lines[head.line])![0].length
        return at({ line: head.line, col: head.col === indent ? 0 : indent })
      }
      case 'M-ArrowRight':
      case 'End':
        return at({ line: head.line, col: Infinity })
      case 'M-ArrowUp':
        return at({ line: 0, col: 0 })
      case 'M-ArrowDown':
        return at({ line: doc.lines.length - 1, col: Infinity })
      default:
        return null
    }
  }

  private left({ line, col }: Pos): Pos {
    const { lines } = this.editor.doc
    if (col === 0)
      return line
        ? { line: line - 1, col: lines[line - 1].length }
        : { line, col }
    return { line, col: previousChar(lines[line], col) }
  }

  private right({ line, col }: Pos): Pos {
    const { lines } = this.editor.doc
    if (col >= lines[line].length)
      return line + 1 < lines.length
        ? { line: line + 1, col: 0 }
        : { line, col }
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

function lineMatches(
  text: string,
  query: string,
  pattern: RegExp,
): { from: number; to: number }[] {
  const out: { from: number; to: number }[] = []
  if (!query || !text) return out
  const lowerQuery = query.toLowerCase()
  const lowerText = text.toLowerCase()
  if (lowerQuery.length === query.length && lowerText.length === text.length) {
    let at = lowerText.indexOf(lowerQuery, 0)
    while (at >= 0) {
      out.push({ from: at, to: at + lowerQuery.length })
      at = lowerText.indexOf(lowerQuery, at + lowerQuery.length)
    }
    return out
  }
  pattern.lastIndex = 0
  for (let match = pattern.exec(text); match; match = pattern.exec(text)) {
    if (match[0])
      out.push({ from: match.index, to: match.index + match[0].length })
    else pattern.lastIndex++
  }
  return out
}

const segments = new Intl.Segmenter(undefined, { granularity: 'grapheme' })
const ascii = (code: number) => code >= 0x20 && code < 0x7f

/** nextChar returns the column after the character at col, which may be several units long. */
export function nextChar(text: string, col: number): number {
  if (col >= text.length) return text.length
  if (
    ascii(text.charCodeAt(col)) &&
    (col + 1 >= text.length || text.charCodeAt(col + 1) < 0x300)
  )
    return col + 1
  const window = text.slice(col, col + 64)
  return col + (segments.segment(window).containing(0)?.segment.length ?? 1)
}

/** previousChar returns the column where the character before col starts. */
export function previousChar(text: string, col: number): number {
  if (col <= 0) return 0
  if (ascii(text.charCodeAt(col - 1))) return col - 1
  const from = Math.max(0, col - 64)
  const window = text.slice(from, col)
  return (
    from +
    (segments.segment(window).containing(window.length - 1)?.index ??
      window.length - 1)
  )
}
