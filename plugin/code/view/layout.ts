import { spliceLines, type Change, type TextDocument } from '../text/document.js'

/** Place is where a column is drawn: a row within its line and an offset in pixels. */
export interface Place {
  row: number
  x: number
}

const simple = /^[\t\x20-\x7e]*$/
const graphemes = new Intl.Segmenter(undefined, { granularity: 'grapheme' })

/**
 * Layout says which rows each line takes. Unwrapped, line n is row n and no
 * table exists. Wrapped, a line breaks at the edge as Emacs breaks it, so
 * its row count is arithmetic and never needs the browser's layout.
 */
export class Layout {
  // cols is how many cells a row holds, or 0 when lines do not wrap.
  private cols = 0
  private counts: number[] = []
  // tops[i] is the first row of line i. The first valid entries are right.
  private tops: number[] = []
  private valid = 0
  private readonly release: () => void

  constructor(
    private readonly doc: TextDocument,
    private readonly cell: number,
    private readonly tab: number,
    private readonly measure: (text: string) => number,
  ) {
    this.release = doc.onChange((change) => this.changed(change))
  }

  dispose(): void {
    this.release()
  }

  /** wrap sets the row width in cells. Zero turns wrapping off. */
  wrap(cols: number): boolean {
    if (cols === this.cols) return false
    this.cols = cols
    this.counts = cols ? this.doc.lines.map((text) => this.count(text)) : []
    this.valid = 0
    return true
  }

  /** width is the wrapped row width in pixels, or 0. */
  get width(): number {
    return this.cols * this.cell
  }

  /** total is how many rows the file takes. */
  get total(): number {
    return this.cols ? this.top(this.doc.lines.length) : this.doc.lines.length
  }

  /** top returns a line's first row. */
  top(line: number): number {
    if (!this.cols) return line
    const { tops, counts } = this
    if (!this.valid) { tops[0] = 0; this.valid = 1 }
    for (; this.valid <= line; this.valid++) tops[this.valid] = tops[this.valid - 1] + counts[this.valid - 1]
    return tops[line]
  }

  /** rows returns how many rows a line takes. */
  rows(line: number): number {
    return this.cols ? this.counts[line] : 1
  }

  /** lineAt returns the line drawn at a row. */
  lineAt(row: number): number {
    const last = this.doc.lines.length - 1
    if (!this.cols) return Math.max(0, Math.min(row, last))
    this.top(last + 1)
    let low = 0
    let high = last
    while (low < high) {
      const mid = (low + high + 1) >> 1
      if (this.tops[mid] <= row) low = mid
      else high = mid - 1
    }
    return low
  }

  /** place returns where a column is drawn. */
  place(line: number, col: number): Place {
    const text = this.doc.lines[line]
    const at = Math.min(col, text.length)
    if (!this.cols) return { row: 0, x: this.offset(text, at) }
    if (simple.test(text) && !text.includes('\t')) {
      // The cursor past a full last row stays at that row's edge.
      const row = Math.min(Math.floor(at / this.cols), this.counts[line] - 1)
      return { row, x: (at - row * this.cols) * this.cell }
    }
    const starts = this.starts(text)
    let row = starts.length - 1
    while (starts[row] > at) row--
    return { row, x: this.offset(text.slice(starts[row], at), at - starts[row]) }
  }

  private offset(text: string, col: number): number {
    if (!simple.test(text)) return this.measure(text.slice(0, col))
    if (!text.includes('\t')) return col * this.cell
    let cell = 0
    for (let i = 0; i < col && i < text.length; i++) cell += text.charCodeAt(i) === 9 ? this.tab - (cell % this.tab) : 1
    return cell * this.cell
  }

  private count(text: string): number {
    if (text.length * this.tab <= this.cols) return 1
    if (simple.test(text) && !text.includes('\t')) return Math.max(1, Math.ceil(text.length / this.cols))
    return this.starts(text).length
  }

  // starts returns the column each row of a line starts at.
  private starts(text: string): number[] {
    const starts = [0]
    const { width, cell, tab } = this
    let x = 0
    for (const { segment, index } of graphemes.segment(text)) {
      let wide = segment === '\t' ? (tab - (Math.round(x / cell) % tab)) * cell : simple.test(segment) ? cell : this.measure(segment)
      if (x > 0 && x + wide > width + 0.01) {
        starts.push(index)
        x = 0
        if (segment === '\t') wide = tab * cell
      }
      x += wide
    }
    return starts
  }

  private changed({ first, removed, added }: Change): void {
    if (!this.cols) return
    const fresh = this.doc.lines.slice(first, first + added).map((text) => this.count(text))
    if (removed === added && fresh.every((n, i) => n === this.counts[first + i])) return
    spliceLines(this.counts, first, removed, fresh)
    this.valid = Math.min(this.valid, first + 1)
  }
}
