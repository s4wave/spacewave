import { Highlighter } from '../highlight/highlighter.js'
import { Kind } from '../highlight/kind.js'
import type { Language, Tokens } from '../highlight/language.js'
import { comparePos, TextDocument, type Pos } from '../text/document.js'

/** Keymap turns keys into edits. Plain input and Vim are the two we ship. */
export interface Keymap {
  /** mode names the mode for the status line, or is empty. */
  readonly mode: string
  /** block draws a block cursor on a character rather than a bar between two. */
  readonly block: boolean
  /** pending is the unfinished command or the search line. */
  readonly pending: string
  /** key handles a key such as a, Enter or C-r, and reports whether it did. */
  key(key: string): boolean
  /** text inserts typed, pasted or composed text. */
  text(text: string): void
}

/** Pair is one bracket pair. */
export interface Pair {
  open: Pos
  close: Pos
}

/** Editor owns one open file: its text, highlighting, selection and keymap. */
export class Editor {
  readonly doc: TextDocument
  readonly highlighter: Highlighter
  keymap!: Keymap
  /** head is the cursor, and anchor the selection's other end. */
  head: Pos = { line: 0, col: 0 }
  anchor: Pos | null = null
  /** lines selects whole lines. */
  lines = false
  /** goal is the column vertical motion aims for. */
  goal = 0
  /** query is the current search, drawn over its matches. */
  query: RegExp | null = null
  /** page is the first visible line and how many fit, set by the view. */
  page = { top: 0, rows: 40 }
  /** scrollTo asks the view to put a line at its top. */
  scrollTo: number | null = null
  private readonly listeners = new Set<() => void>()

  constructor(text: string, language: Language, public readOnly = false) {
    this.doc = new TextDocument(text)
    this.highlighter = new Highlighter(this.doc, language)
    this.doc.onChange(() => this.changed())
  }

  /** onChange calls back after the text, selection or mode changes. */
  onChange(listener: () => void): () => void {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  changed(): void {
    for (const listener of this.listeners) listener()
  }

  dispose(): void {
    this.highlighter.dispose()
    this.listeners.clear()
  }

  /** move puts the cursor somewhere and keeps the goal column unless told not to. */
  move(pos: Pos, keepGoal = false): void {
    this.head = this.doc.clamp(pos)
    if (!keepGoal) this.goal = this.head.col
    this.changed()
  }

  /** selection returns the selected range in order, or null. */
  selection(): { from: Pos; to: Pos } | null {
    const { anchor, head } = this
    if (!anchor) return null
    const [from, to] = comparePos(anchor, head) <= 0 ? [anchor, head] : [head, anchor]
    if (this.lines) return { from: { line: from.line, col: 0 }, to: { line: to.line, col: this.doc.lines[to.line].length } }
    // A block cursor selects the character it is on.
    return { from, to: this.keymap.block ? { line: to.line, col: Math.min(to.col + 1, this.doc.lines[to.line].length) } : to }
  }

  /**
   * enclosing returns the bracket pairs around the cursor, innermost first. It
   * skips lines by their stored balance, so only lines that hold a pair's
   * brackets are tokenized.
   */
  enclosing(limit: number): Pair[] {
    const { head } = this
    const pairs: Pair[] = []
    let up: Pos = head
    let down: Pos = head
    while (pairs.length < limit) {
      const open = this.scan(up, -1)
      const close = open && this.scan(down, 1)
      if (!open || !close) break
      pairs.push({ open, close })
      up = open
      down = { line: close.line, col: close.col + 1 }
    }
    return pairs
  }

  // scan finds the nearest unmatched bracket before or from a position.
  private scan(from: Pos, step: 1 | -1): Pos | null {
    const { highlighter, doc } = this
    const tokens: Tokens = []
    let depth = 0
    for (let line = from.line, seen = 0; line >= 0 && line < doc.lines.length && seen < 20_000; line += step, seen++) {
      const { net, low } = highlighter.bracketsOf(line)
      if (line !== from.line) {
        const reach = step < 0 ? net - low : -low
        if (reach <= depth) {
          depth -= step < 0 ? net : -net
          continue
        }
      }
      tokens.length = 0
      highlighter.tokens(line, tokens)
      for (let i = step < 0 ? tokens.length - 2 : 0; i >= 0 && i < tokens.length; i += 2 * step) {
        const kind = tokens[i + 1]
        if (kind !== Kind.Open && kind !== Kind.Close) continue
        const col = tokens[i] - 1
        if (line === from.line && (step < 0 ? col >= from.col : col < from.col)) continue
        if (kind === (step < 0 ? Kind.Close : Kind.Open)) depth++
        else if (depth-- === 0) return { line, col }
      }
    }
    return null
  }
}
