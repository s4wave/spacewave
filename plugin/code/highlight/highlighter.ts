import { spliceLines, type Change, type TextDocument } from '../text/document.js'
import { Kind } from './kind.js'
import { push, type Language, type State, type Tokens } from './language.js'
import { maxTokenizeLength } from './lines.js'

/**
 * Highlighter keeps the state each line starts in, never its tokens: a view
 * asks for the tokens of the lines it draws. After an edit it reruns lines only
 * until a line starts in the state it had before.
 */
export class Highlighter {
  // states[i] is the state line i starts in. The first known entries are right.
  private states: (State | null)[]
  private known = 1
  // old bounds the entries past known that agree with one another, so a rerun
  // that meets one of them may stop.
  private old = 1
  // nets and lows hold each line's bracket balance and its lowest point.
  private nets: number[]
  private lows: number[]
  private readonly release: () => void
  private readonly scratch: Tokens = []

  constructor(
    private readonly doc: TextDocument,
    readonly language: Language,
  ) {
    const n = doc.lines.length
    this.states = Array.from({ length: n + 1 }, (): State | null => null)
    this.states[0] = language.start
    this.nets = Array.from({ length: n }, () => 0)
    this.lows = Array.from({ length: n }, () => 0)
    this.release = doc.onChange((change) => this.changed(change))
  }

  dispose(): void {
    this.release()
  }

  /** done reports whether every line's state is known. */
  get done(): boolean {
    return this.known > this.doc.lines.length
  }

  /**
   * advance learns states up to a line, for at most ms, and reports whether it
   * got there.
   */
  advance(line: number, ms: number): boolean {
    const target = Math.min(line + 1, this.doc.lines.length + 1)
    if (this.known >= target) return true
    const { states, doc, language, scratch } = this
    const deadline = performance.now() + ms
    let at = this.known - 1
    while (at + 1 < target) {
      scratch.length = 0
      const lineText = doc.lines[at]
      let next: State
      if (lineText.length > maxTokenizeLength) {
        push(scratch, lineText.length, Kind.Text)
        next = states[at]!
      } else {
        next = language.line(lineText, states[at]!, scratch)
      }
      this.balance(at, lineText, scratch)
      at++
      // Meeting a state from before the edit makes the rest of them right.
      if (at < this.old && states[at] === next) {
        this.known = this.old
        at = this.known - 1
        continue
      }
      states[at] = next
      this.known = at + 1
      if (this.known > this.old) this.old = this.known
      if ((at & 63) === 0 && performance.now() > deadline) return false
    }
    return true
  }

  /** tokens appends a line's tokens, guessing its state when it is not known yet. */
  tokens(line: number, out: Tokens): void {
    const text = this.doc.lines[line]
    if (text.length > maxTokenizeLength) {
      push(out, text.length, Kind.Text)
      return
    }
    this.language.line(text, this.stateOf(line), out)
  }

  /** stateOf returns the state a line would be drawn with. */
  stateOf(line: number): State {
    return this.states[line] ?? this.language.start
  }

  /** depth returns how many brackets are open where a line starts. */
  depth(line: number): number {
    let depth = 0
    const { nets, lows } = this
    for (let i = 0; i < line; i++) {
      // A closer with no opener leaves the depth at zero.
      const low = depth + lows[i]
      depth += nets[i]
      if (low < 0) depth -= low
    }
    return depth
  }

  /** bracketsOf returns a line's bracket balance and lowest point. */
  bracketsOf(line: number): { net: number; low: number } {
    return { net: this.nets[line], low: this.lows[line] }
  }

  private balance(line: number, text: string, tokens: Tokens): void {
    let net = 0
    let low = 0
    for (let i = 1; i < tokens.length; i += 2) {
      if (tokens[i] === Kind.Open) net++
      else if (tokens[i] === Kind.Close && --net < low) low = net
    }
    this.nets[line] = net
    this.lows[line] = low
  }

  private changed({ first, removed, added }: Change): void {
    if (added !== removed) {
      const fresh = Math.max(0, added - 1)
      spliceLines(this.states, first + 1, removed - 1, Array.from({ length: fresh }, (): State | null => null))
      spliceLines(this.nets, first + 1, removed - 1, Array.from({ length: fresh }, () => 0))
      spliceLines(this.lows, first + 1, removed - 1, Array.from({ length: fresh }, () => 0))
    }
    // Lines through first keep their states. A later run of agreeing states
    // survives only when no rerun is still pending inside it.
    const shifted = this.old + added - removed
    if (this.known <= first) {
      this.old = Math.min(this.old, first + 1)
      return
    }
    const settled = this.known === this.old
    this.known = first + 1
    this.old = settled && shifted > first + added ? shifted : this.known
    // The edited lines' own states cannot stop a rerun early.
    for (let i = first + 1; i < first + added && i < this.old; i++) this.states[i] = null
  }
}
