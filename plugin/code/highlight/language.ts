import { Kind } from './kind.js'

/**
 * Tokens is a flat list of [end, kind, end, kind, ...]. Each token starts where
 * the one before it ended, so tokens cover the line and cannot overlap.
 */
export type Tokens = number[]

/** State is what a line inherits from the lines above. Equal states are the same object. */
export type State = object

/**
 * Language tokenizes one line at a time. It is the only contract a pluggable
 * highlighter meets: a hand-written scanner, a Grammar or an adapter over
 * another library all fit it.
 */
export interface Language {
  id: string
  start: State
  /** line appends the line's tokens to out and returns the next line's state. */
  line(text: string, state: State, out: Tokens): State
}

/** Word classifies an identifier, and may enter a mode for what follows it. */
type Word = Kind | [kind: Kind, enter: string]

/** Rule matches text in a mode. */
export interface Rule {
  /** match is the pattern. It uses no capturing groups except with until. */
  match: RegExp
  /** kind is the token's kind. Omit it to look the text up in the words table. */
  kind?: Kind
  /** enter pushes a mode, pop leaves the mode. */
  enter?: string
  pop?: boolean
  /** until pushes enter with the match's first group, which ends the mode. */
  until?: boolean
}

/** Mode is a set of rules, tried in order at each position. */
export interface Mode {
  rules: Rule[]
  /** kind is the kind of text no rule matches. */
  kind?: Kind
  /** line ends the mode at the end of its line. */
  line?: boolean
  /** end builds the pattern that ends a mode entered with until. */
  end?: (arg: string) => RegExp
  /** embed names the language of the mode's text, given the until group. */
  embed?: (arg: string) => string
}

/** GrammarSpec declares a language as data. */
export interface GrammarSpec {
  id: string
  /** names are other names and file extensions the registry finds it by. */
  names: string[]
  words?: Partial<Record<keyof typeof Kind, string>>
  /** enters maps a word to the mode that follows it, such as fn to a name. */
  enters?: Record<string, string>
  /** ident classifies an identifier that is not in the words table. */
  ident?: (word: string, text: string, start: number, end: number) => Kind
  modes: { root: Mode } & Record<string, Mode>
}

interface Compiled {
  name: string
  regex: RegExp
  rules: Rule[]
  kind: Kind
  line: boolean
  mode: Mode
}

/** Frame is one entry of the mode stack. Frames are interned, so === compares stacks. */
interface Frame {
  mode: Compiled
  parent: Frame | null
  arg: string
  end: RegExp | null
  embed: Language | null
  inner: State | null
  children: Map<string, Frame>
  inners: Map<State, Frame>
}

/** Grammar runs a GrammarSpec. */
export class Grammar implements Language {
  readonly id: string
  readonly start: Frame
  private readonly modes = new Map<string, Compiled>()
  private readonly words = new Map<string, Word>()

  constructor(
    private readonly spec: GrammarSpec,
    private readonly find: (name: string) => Language | null = () => null,
  ) {
    this.id = spec.id
    for (const [kind, words] of Object.entries(spec.words ?? {})) {
      for (const word of words.split(' ')) {
        const enter = spec.enters?.[word]
        const value = Kind[kind as keyof typeof Kind]
        this.words.set(word, enter ? [value, enter] : value)
      }
    }
    for (const [name, mode] of Object.entries(spec.modes)) {
      // Each rule is one group, so the first group that matched names the rule.
      const source = mode.rules.map((r) => `(${r.match.source})`).join('|')
      this.modes.set(name, {
        name,
        regex: new RegExp(source || '(?!)', mode.rules.some((r) => r.match.unicode) ? 'gu' : 'g'),
        rules: mode.rules.flatMap((r) => (r.until ? [r, r] : [r])),
        kind: mode.kind ?? Kind.Text,
        line: mode.line ?? false,
        mode,
      })
    }
    this.start = this.frame('root', null, '')
  }

  line(text: string, state: State, out: Tokens): State {
    let frame = state as Frame
    let at = 0
    const size = text.length
    // steps bounds rules that match nothing, so a bad grammar cannot hang.
    for (let steps = 0; steps < size * 2 + 16; steps++) {
      // Find where a mode with its own end stops on this line.
      let stop = size
      let endLength = -1
      if (frame.end) {
        frame.end.lastIndex = at
        const end = frame.end.exec(text)
        if (end) {
          stop = end.index
          endLength = end[0].length
        }
      }

      // Give the segment to the embedded language, which keeps its own state.
      if (frame.embed) {
        if (stop > at || size === 0) {
          const segment: Tokens = []
          const inner = frame.embed.line(text.slice(at, stop), frame.inner!, segment)
          for (let i = 0; i < segment.length; i += 2) push(out, at + segment[i], segment[i + 1] as Kind)
          push(out, stop, Kind.Text)
          frame = this.withInner(frame, inner)
        }
        if (endLength < 0) return frame
        push(out, stop + endLength, frame.mode.kind)
        at = stop + endLength
        frame = frame.parent!
        continue
      }

      const { regex, rules, kind } = frame.mode
      regex.lastIndex = at
      const match = at < size ? regex.exec(text) : null
      if (!match || match.index >= stop) {
        push(out, stop, kind)
        if (endLength >= 0) {
          push(out, stop + endLength, kind)
          at = stop + endLength
          frame = frame.parent!
          continue
        }
        break
      }
      if (match.index > at) push(out, match.index, kind)
      const end = match.index + match[0].length

      // Classify the match by its rule, or by the words table.
      let group = 1
      while (match[group] === undefined) group++
      const rule = rules[group - 1]
      let enter = rule.enter
      let token = rule.kind
      if (token === undefined) {
        const word = this.words.get(match[0])
        if (word === undefined) token = this.spec.ident?.(match[0], text, match.index, end) ?? kind
        else if (typeof word === 'number') token = word
        else [token, enter] = word
      }
      push(out, end, token)
      at = end
      if (rule.pop) frame = frame.parent ?? frame
      if (enter) frame = this.frame(enter, frame, rule.until ? (match[group + 1] ?? '') : '')
    }
    while (frame.mode.line && frame.parent) frame = frame.parent
    return frame
  }

  private frame(name: string, parent: Frame | null, arg: string): Frame {
    const key = `${name}\0${arg}`
    let frame = parent?.children.get(key)
    if (frame) return frame
    const mode = this.modes.get(name)!
    const embed = mode.mode.embed ? this.find(mode.mode.embed(arg)) : null
    frame = {
      mode,
      parent,
      arg,
      end: mode.mode.end ? new RegExp(mode.mode.end(arg).source, 'g') : null,
      embed,
      inner: embed?.start ?? null,
      children: new Map(),
      inners: new Map(),
    }
    parent?.children.set(key, frame)
    return frame
  }

  private withInner(frame: Frame, inner: State): Frame {
    if (frame.inner === inner) return frame
    let next = frame.inners.get(inner)
    if (!next) {
      // Frames of one embed share inners, so equal states stay the same object.
      next = { ...frame, inner }
      frame.inners.set(inner, next)
      if (!frame.inners.has(frame.inner!)) frame.inners.set(frame.inner!, frame)
    }
    return next
  }
}

/** push appends a token, joining it to the last one of the same kind. */
export function push(out: Tokens, end: number, kind: Kind): void {
  const n = out.length
  if (end <= (n ? out[n - 2] : 0)) return
  // Brackets stay single, because depth colors each one.
  if (n && out[n - 1] === kind && kind !== Kind.Open && kind !== Kind.Close) {
    out[n - 2] = end
    return
  }
  out.push(end, kind)
}
