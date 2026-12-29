import type { Tokens } from '../highlight/language.js'

/** Metrics is the cell grid in CSS pixels. */
export interface Metrics {
  width: number
  height: number
  /** font is the CSS font family list. */
  font: string
  size: number
}

/** Mark overrides the color of one bracket and makes it bold. */
export interface Mark {
  col: number
  color: string
}

/** Row is one line to draw. */
export interface Row {
  line: number
  text: string
  tokens: Tokens
  depth: number
  marks: Mark[]
}

/** Frame is what a painter draws: the rows of the lines from first to last. */
export interface Frame {
  first: number
  last: number
  scrollTop: number
  scrollLeft: number
  width: number
  height: number
  gutter: number
  current: number
  /** highlightLine is a 0-based target line to mark with data-line and aria-current, or -1. */
  highlightLine?: number
  /** top returns where a line starts, in pixels. */
  top(line: number): number
  row(line: number): Row
  /** key identifies a row's look, so an unchanged row is skipped. */
  same(line: number, before: RowKey | undefined): RowKey | null
}

/** RowKey is everything a row's look depends on, compared by identity. */
export interface RowKey {
  text: string
  state: object | null
  depth: number
  marks: string
}

/** Painter draws rows of text. The view draws the cursor, selection and scrollbar. */
export interface Painter {
  /** overscan is how many lines past the viewport to draw. */
  readonly overscan: number
  paint(frame: Frame): void
  dispose(): void
}
