import {
  spliceLines,
  type Change,
  type TextDocument,
} from '../text/document.js'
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
  // depths[i] is the open bracket depth where line i starts. The first
  // depthValid entries match the prefix scan over nets and lows.
  private depths: number[]
  private depthValid = 1
  /** depthScans counts lines scanned by depth(), for tests. */
  depthScans = 0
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
    this.depths = Array.from({ length: n + 1 }, () => 0)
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

    // Lex lines from the dirty frontier until target or the time budget expires.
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
      this.balance(at, scratch)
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
    const target = Math.max(0, Math.min(line, this.nets.length))
    if (this.depthValid <= target) {
      const { depths, nets, lows } = this
      let depth = depths[this.depthValid - 1]
      for (let i = this.depthValid - 1; i < target; i++) {
        // A closer with no opener leaves the depth at zero.
        const low = depth + lows[i]
        depth += nets[i]
        if (low < 0) depth -= low
        depths[i + 1] = depth
        this.depthScans++
      }
      this.depthValid = target + 1
    }
    return this.depths[target]
  }

  /** bracketsOf returns a line's bracket balance and lowest point. */
  bracketsOf(line: number): { net: number; low: number } {
    return { net: this.nets[line], low: this.lows[line] }
  }

  private balance(line: number, tokens: Tokens): void {
    // Tally the line's net bracket balance and lowest intermediate point.
    let net = 0
    let low = 0
    for (let i = 1; i < tokens.length; i += 2) {
      if (tokens[i] === Kind.Open) net++
      else if (tokens[i] === Kind.Close && --net < low) low = net
    }

    // Invalidate prefix depths only when this line's summary changed.
    if (this.nets[line] !== net || this.lows[line] !== low) {
      this.nets[line] = net
      this.lows[line] = low
      if (this.depthValid > line + 1) this.depthValid = line + 1
    }

    // Advance the prefix cache in lockstep during sequential highlighting.
    if (this.depthValid === line + 1) {
      const prev = this.depths[line]
      const min = prev + low
      this.depths[line + 1] = min < 0 ? prev + net - min : prev + net
      this.depthValid = line + 2
    }
  }

  private changed({ first, removed, added }: Change): void {
    // Resize per-line arrays and pull the depth watermark back to the edit point.
    if (added !== removed) {
      const fresh = Math.max(0, added - 1)
      spliceLines(
        this.states,
        first + 1,
        removed - 1,
        Array.from({ length: fresh }, (): State | null => null),
      )
      spliceLines(
        this.nets,
        first + 1,
        removed - 1,
        Array.from({ length: fresh }, () => 0),
      )
      spliceLines(
        this.lows,
        first + 1,
        removed - 1,
        Array.from({ length: fresh }, () => 0),
      )
      const needed = this.doc.lines.length + 1
      if (this.depths.length > needed) {
        this.depths.length = needed
      } else {
        while (this.depths.length < needed) this.depths.push(0)
      }
      this.depthValid = Math.min(this.depthValid, first + 1)
    }

    // Keep states through first and retain a trailing agreeing run when settled.
    const shifted = this.old + added - removed
    if (this.known <= first) {
      this.old = Math.min(this.old, first + 1)
      return
    }
    const settled = this.known === this.old
    this.known = first + 1
    this.old = settled && shifted > first + added ? shifted : this.known
    // The edited lines' own states cannot stop a rerun early.
    for (let i = first + 1; i < first + added && i < this.old; i++) {
      this.states[i] = null
    }
  }
}
