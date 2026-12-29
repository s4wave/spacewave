/** Pos is a zero-based line and UTF-16 column. */
export interface Pos {
  line: number
  col: number
}

/** Change says which whole lines an edit replaced. */
export interface Change {
  first: number
  removed: number
  added: number
}

interface Edit {
  at: Pos
  removed: string
  inserted: string
}

interface Step {
  edits: Edit[]
  before: Pos
  after: Pos
}

/** comparePos orders two positions. */
export function comparePos(a: Pos, b: Pos): number {
  return a.line - b.line || a.col - b.col
}

/** endOf returns where text inserted at a position ends. */
export function endOf(at: Pos, text: string): Pos {
  const last = text.lastIndexOf('\n')
  if (last < 0) return { line: at.line, col: at.col + text.length }
  let lines = 0
  for (let i = text.indexOf('\n'); i >= 0; i = text.indexOf('\n', i + 1))
    lines++
  return { line: at.line + lines, col: text.length - last - 1 }
}

/**
 * TextDocument holds a file as an array of lines and its undo history. An edit
 * reads and writes only the lines it touches, plus one array splice. Positions
 * are line and column, so no offset index needs an update after an edit.
 */
export class TextDocument {
  readonly lines: string[]
  /** eol preserves the file's original line ending for saving. */
  readonly eol: '\n' | '\r\n'
  /** rev increments on every edit, undo, or redo. */
  rev = 0
  private undos: Step[] = []
  private redos: Step[] = []
  private open: Step | null = null
  private readonly listeners = new Set<(change: Change) => void>()

  constructor(text: string) {
    this.eol = text.includes('\r\n') ? '\r\n' : '\n'
    this.lines = text.split(/\r?\n/)
  }

  /** dirty reports whether the document has un-undone edits since creation. */
  get dirty(): boolean {
    return this.undos.length > 0 || (this.open?.edits.length ?? 0) > 0
  }

  /** text joins the file, for a save. */
  text(): string {
    return this.lines.join(this.eol)
  }

  /** onChange calls back after each edit and returns its release. */
  onChange(listener: (change: Change) => void): () => void {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  /** clamp moves a position onto the text. */
  clamp(pos: Pos): Pos {
    const line = Math.max(0, Math.min(pos.line, this.lines.length - 1))
    return {
      line,
      col: Math.max(0, Math.min(pos.col, this.lines[line].length)),
    }
  }

  /** slice returns the text between two positions. */
  slice(from: Pos, to: Pos): string {
    if (from.line === to.line)
      return this.lines[from.line].slice(from.col, to.col)
    const parts = this.lines.slice(from.line, to.line + 1)
    parts[0] = parts[0].slice(from.col)
    parts[parts.length - 1] = parts[parts.length - 1].slice(0, to.col)
    return parts.join('\n')
  }

  /** begin opens an undo step that lasts until commit. */
  begin(cursor: Pos): void {
    this.open ??= { edits: [], before: cursor, after: cursor }
  }

  /** commit closes the open undo step. */
  commit(cursor: Pos): void {
    const step = this.open
    this.open = null
    if (!step?.edits.length) return
    step.after = cursor
    this.undos.push(step)
    this.redos = []
  }

  /** replace edits a range and returns where the inserted text ends. */
  replace(from: Pos, to: Pos, inserted: string): Pos {
    const normalized = inserted.includes('\r')
      ? inserted.replace(/\r\n?/g, '\n')
      : inserted
    const removed = this.slice(from, to)
    const end = endOf(from, normalized)
    if (removed === normalized) return end
    const alone = !this.open
    this.begin(from)
    this.record({ at: from, removed, inserted: normalized })
    this.open!.after = end
    this.apply(from, to, normalized)
    if (alone) this.commit(end)
    return end
  }

  /** top is the first line the last undo or redo changed. */
  top = 0

  /** undo reverts one step and returns the cursor from before it. */
  undo(): Pos | null {
    if (this.open) this.commit(this.open.after)
    const step = this.undos.pop()
    if (!step) return null
    this.redos.push(step)
    this.top = Math.min(...step.edits.map((e) => e.at.line))
    for (let i = step.edits.length - 1; i >= 0; i--) {
      const { at, removed, inserted } = step.edits[i]
      this.apply(at, endOf(at, inserted), removed)
    }
    return step.before
  }

  /** redo applies one undone step again and returns the cursor after it. */
  redo(): Pos | null {
    if (this.open) this.commit(this.open.after)
    const step = this.redos.pop()
    if (!step) return null
    this.undos.push(step)
    this.top = Math.min(...step.edits.map((e) => e.at.line))
    for (const { at, removed, inserted } of step.edits) {
      this.apply(at, endOf(at, removed), inserted)
    }
    return step.after
  }

  // record joins typing into the last edit, so a long insert stays one entry.
  private record(edit: Edit): void {
    const edits = this.open!.edits
    const last = edits.at(-1)
    if (
      last &&
      !edit.removed &&
      comparePos(endOf(last.at, last.inserted), edit.at) === 0
    ) {
      last.inserted += edit.inserted
      return
    }
    edits.push(edit)
  }

  private apply(from: Pos, to: Pos, text: string): void {
    this.rev++
    const { lines } = this
    const head = lines[from.line].slice(0, from.col)
    const tail = lines[to.line].slice(to.col)
    const removed = to.line - from.line + 1
    if (!text.includes('\n') && removed === 1) {
      lines[from.line] = head + text + tail
      this.emit({ first: from.line, removed: 1, added: 1 })
      return
    }
    const fresh = (head + text + tail).split('\n')
    spliceLines(lines, from.line, removed, fresh)
    this.emit({ first: from.line, removed, added: fresh.length })
  }

  private emit(change: Change): void {
    for (const listener of this.listeners) listener(change)
  }
}

/** spliceLines splices without spreading, which overflows the stack on a large paste. */
export function spliceLines<T>(
  array: T[],
  at: number,
  removed: number,
  fresh: T[],
): void {
  if (fresh.length < 10_000) {
    array.splice(at, removed, ...fresh)
    return
  }
  const tail = array.slice(at + removed)
  array.length = at
  for (const item of fresh) array.push(item)
  for (const item of tail) array.push(item)
}
